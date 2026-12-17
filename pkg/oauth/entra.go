package oauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/clouddiscovery"
	"golang.org/x/oauth2"
)

// EntraAuthority is the fixed Microsoft Entra ID login host. Endpoints are
// never taken from deployment metadata; only the tenant ID is.
const EntraAuthority = "https://login.microsoftonline.com"

// EntraLoginTimeout bounds how long an interactive login waits for the user.
const EntraLoginTimeout = 10 * time.Minute

// EntraConfig returns the OAuth config of a validated CLI policy: the tenant's
// fixed v2.0 endpoints, the public client (no secret) and the policy's API
// scopes plus offline_access for a refresh token.
func EntraConfig(p *clouddiscovery.CLIPolicy) *oauth2.Config {
	base := EntraAuthority + "/" + p.TenantID + "/oauth2/v2.0"
	scopes := append(append([]string{}, p.Scopes...), "offline_access")
	return &oauth2.Config{
		ClientID: p.ClientID,
		Scopes:   scopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:       base + "/authorize",
			DeviceAuthURL: base + "/devicecode",
			TokenURL:      base + "/token",
			AuthStyle:     oauth2.AuthStyleInParams,
		},
	}
}

// EntraClient is the HTTP client of token requests: it follows no redirects
// and, unlike httpx.Client, never logs bodies (they carry tokens) in debug mode.
func EntraClient(rt http.RoundTripper) *http.Client {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return &http.Client{
		Transport:     rt,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Interaction is how a login talks to the user.
type Interaction struct {
	// Out receives instructions (stderr).
	Out io.Writer
	// Browser reports whether launching a browser on this machine is worth a
	// try. It is not proof that one opens: OpenBrowser's error decides.
	Browser bool
	// SSH reports whether the CLI runs in an SSH session.
	SSH bool
	// OpenBrowser launches a browser for a URL; an error (or nil OpenBrowser)
	// means no usable browser: the login falls back to another allowed way.
	OpenBrowser func(string) error
	// Client sends the token requests.
	Client *http.Client
}

// HasLocalBrowser guesses whether trying to launch a browser where the CLI runs
// makes sense: not in an SSH session, and on Linux/BSD only with a display. A
// display is no proof of a usable browser; the launch result decides.
func HasLocalBrowser() bool {
	if InSSHSession() {
		return false
	}
	switch runtime.GOOS {
	case "darwin", "windows":
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// LaunchBrowser opens url with the platform's browser launcher. The launcher's
// stdin, stdout and stderr are discarded (no package-global writers are
// changed) and the URL is never logged. A start error or a non-zero exit
// within launchGrace means no usable browser. A launcher still running after
// launchGrace (some are the browser itself) counts as launched: it is never
// waited for or killed, only reaped in the background when it exits.
func LaunchBrowser(url string) error {
	cmd := browserCommand(url)
	if cmd == nil {
		return errors.New("no browser launcher found")
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t := time.NewTimer(launchGrace)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		return nil
	}
}

// launchGrace is how long LaunchBrowser waits for a launcher to fail. Replaced in tests.
var launchGrace = 3 * time.Second

// callbackDrain bounds how long teardown waits for a callback response.
const callbackDrain = 2 * time.Second

// startBrowser runs OpenBrowser without blocking the login: the result arrives
// on the returned channel (errNoBrowser at once if no launch is tried).
func startBrowser(in Interaction, url string) <-chan error {
	ch := make(chan error, 1)
	if !in.Browser || in.OpenBrowser == nil {
		ch <- errNoBrowser
		return ch
	}
	go func() { ch <- in.OpenBrowser(url) }()
	return ch
}

// browserCommand builds the launcher command for url, nil if none. Replaced in tests.
var browserCommand = func(url string) *exec.Cmd {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url)
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	}
	for _, name := range []string{"xdg-open", "x-www-browser", "www-browser", "wslview"} {
		if path, err := exec.LookPath(name); err == nil {
			return exec.Command(path, url)
		}
	}
	return nil
}

// InSSHSession reports whether the CLI runs in an SSH session.
func InSSHSession() bool {
	return os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_CLIENT") != "" || os.Getenv("SSH_TTY") != ""
}

// ChooseFlow picks the flow: PKCE with a local browser, else Device Code if
// allowed, else PKCE with SSH port-forwarding guidance. Only allowed flows.
func ChooseFlow(p *clouddiscovery.CLIPolicy, browser bool) string {
	switch {
	case p.Allows(clouddiscovery.FlowPKCE) && browser:
		return clouddiscovery.FlowPKCE
	case p.Allows(clouddiscovery.FlowDeviceCode):
		return clouddiscovery.FlowDeviceCode
	default:
		return clouddiscovery.FlowPKCE
	}
}

// EntraLogin signs in with the flow ChooseFlow picks and returns the API token.
func EntraLogin(ctx context.Context, p *clouddiscovery.CLIPolicy, in Interaction) (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(ctx, EntraLoginTimeout)
	defer cancel()
	if in.Client == nil {
		in.Client = EntraClient(nil)
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, in.Client)
	cfg := EntraConfig(p)
	var (
		tok *oauth2.Token
		err error
	)
	if ChooseFlow(p, in.Browser) == clouddiscovery.FlowPKCE {
		tok, err = loginPKCE(ctx, cfg, in, p.Allows(clouddiscovery.FlowDeviceCode))
		if errors.Is(err, errNoBrowser) {
			// the launcher failed: Device Code is allowed, don't launch again
			in.Browser = false
			tok, err = loginDeviceCode(ctx, cfg, in)
		}
	} else {
		tok, err = loginDeviceCode(ctx, cfg, in)
	}
	if err != nil {
		return nil, err
	}
	if tok.AccessToken == "" || !strings.EqualFold(tok.Type(), "bearer") {
		return nil, errors.New("sign-in returned no bearer access token")
	}
	return tok, nil
}

func loginDeviceCode(ctx context.Context, cfg *oauth2.Config, in Interaction) (*oauth2.Token, error) {
	resp, err := cfg.DeviceAuth(ctx)
	if err != nil {
		return nil, tokenError("device code request", err)
	}
	if resp.VerificationURIComplete != "" {
		fmt.Fprintf(in.Out, "To sign in, open %s\nand check that it shows the code %s\n", resp.VerificationURIComplete, resp.UserCode)
	} else {
		fmt.Fprintf(in.Out, "To sign in, open %s\nand enter the code %s\n", resp.VerificationURI, resp.UserCode)
	}
	page := resp.VerificationURIComplete
	if page == "" {
		page = resp.VerificationURI
	}
	// best effort and never waited for: polling starts at once, and a failed or
	// hanging launch only leaves the printed instructions
	launch := startBrowser(in, page)
	fmt.Fprintln(in.Out, "Waiting for sign-in ...")
	tok, err := cfg.DeviceAccessToken(ctx, resp)
	select {
	case <-launch:
	default:
	}
	if err != nil {
		return nil, tokenError("sign-in", err)
	}
	return tok, nil
}

// errNoBrowser makes EntraLogin fall back to Device Code after a failed launch.
var errNoBrowser = errors.New("no usable browser")

type callback struct {
	code string
	err  error
}

// loginPKCE signs in with the browser. If launching it fails, it returns
// errNoBrowser when deviceCode is allowed, else it shows the manual link.
func loginPKCE(ctx context.Context, cfg *oauth2.Config, in Interaction, deviceCode bool) (*oauth2.Token, error) {
	// loopback only: the callback is never reachable from the network
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("starting the local sign-in callback: %w", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	c := *cfg
	c.RedirectURL = fmt.Sprintf("http://localhost:%d", port)

	state, err := randomString()
	if err != nil {
		return nil, err
	}
	verifier := oauth2.GenerateVerifier()
	authURL := c.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))

	result := make(chan callback, 1)
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handleCallback(w, r, state, result) }),
	}
	go func() { _ = srv.Serve(ln) }()
	// Let an in-flight callback response finish, bounded and independent of
	// ctx (it may already be cancelled), then force-close the rest.
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), callbackDrain)
		defer cancel()
		_ = srv.Shutdown(sctx)
		_ = srv.Close()
	}()

	// The launch runs concurrently: an accepted callback, the timeout or a
	// cancellation never waits for a launcher that doesn't return.
	launch := startBrowser(in, authURL)
	var (
		cb       callback
		got      bool
		launched bool
	)
	select {
	case err := <-launch:
		launched = err == nil
	case cb = <-result:
		got, launched = true, true
	case <-ctx.Done():
		return nil, fmt.Errorf("sign-in not completed: %w", ctx.Err())
	}
	switch {
	case got:
	case launched:
		fmt.Fprintf(in.Out, "Opened the browser to sign in. If it didn't open, open this link:\n%s\n", authURL)
	case in.Browser && deviceCode:
		fmt.Fprintln(in.Out, "Couldn't open a browser; signing in with a code instead.")
		return nil, errNoBrowser
	case in.SSH:
		fmt.Fprintf(in.Out, `This deployment allows only browser sign-in, and there is no browser here.
1. On the machine with your browser, open a second terminal and forward local port %[1]d
   to the same loopback port on this SSH host, e.g.:
     ssh -N -L 127.0.0.1:%[1]d:127.0.0.1:%[1]d <user>@<this-ssh-host>
2. Then open this link in the browser on that machine:
%[2]s
Keep the tunnel open until this command confirms the login.
`, port, authURL)
	default:
		fmt.Fprintf(in.Out, "Open this link in a browser on this machine to sign in (callback on 127.0.0.1:%d):\n%s\n", port, authURL)
	}
	if !got {
		fmt.Fprintln(in.Out, "Waiting for sign-in ...")
		select {
		case cb = <-result:
		case <-ctx.Done():
			return nil, fmt.Errorf("sign-in not completed: %w", ctx.Err())
		}
	}
	if cb.err != nil {
		return nil, cb.err
	}
	tok, err := c.Exchange(ctx, cb.code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, tokenError("token request", err)
	}
	return tok, nil
}

func handleCallback(w http.ResponseWriter, r *http.Request, state string, result chan<- callback) {
	if r.URL.Path != "/" || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	if q.Get("state") == "" && q.Get("code") == "" && q.Get("error") == "" {
		http.Error(w, "not a sign-in callback", http.StatusBadRequest)
		return
	}
	var cb callback
	switch {
	case subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1:
		cb.err = errors.New("sign-in callback with a wrong state; aborted")
	case q.Get("error") != "":
		cb.err = fmt.Errorf("sign-in refused: %s", safeCode(q.Get("error")))
	case q.Get("code") == "":
		cb.err = errors.New("sign-in callback without a code")
	default:
		cb.code = q.Get("code")
	}
	// Answer before signalling: the login tears the server down once it has
	// the result, and the browser must still get a complete response.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if cb.err != nil {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintln(w, "Sign-in failed, see the terminal.")
	} else {
		fmt.Fprintln(w, "Signed in. You can close this tab and return to the terminal.")
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	select {
	case result <- cb:
	default: // only the first callback counts
	}
}

func randomString() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// tokenError keeps only the OAuth error code: descriptions and bodies are
// untrusted and may echo request data.
func tokenError(what string, err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		code := re.ErrorCode
		if code == "" && re.Response != nil {
			code = fmt.Sprintf("HTTP %d", re.Response.StatusCode)
		}
		return fmt.Errorf("%s failed: %s", what, safeCode(code))
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s not completed: %w", what, err)
	}
	return fmt.Errorf("%s failed", what)
}

func safeCode(s string) string {
	var b strings.Builder
	for _, c := range s {
		if b.Len() >= 64 {
			break
		}
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == ' ' {
			b.WriteRune(c)
		}
	}
	if b.Len() == 0 {
		return "unknown error"
	}
	return b.String()
}
