package oauth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/clouddiscovery"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth/entratest"
)

const (
	testTenant = "11111111-2222-3333-4444-555555555555"
	testClient = "66666666-7777-8888-9999-000000000000"
	testScope  = "api://nova-portal/Portal.Access"
)

func testPolicy(flows ...string) *clouddiscovery.CLIPolicy {
	return &clouddiscovery.CLIPolicy{TenantID: testTenant, ClientID: testClient, Flows: flows, Scopes: []string{testScope}}
}

// syncBuffer is written by the login and read by the test's fake browser.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// browserFor signs in at the opened page and calls the loopback callback.
// The test waits for the fake browser, so it never reports after the test ends.
func browserFor(t *testing.T, idp *entratest.IdP) func(string) error {
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	return func(authURL string) error {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cb, err := idp.Authorize(authURL)
			if err != nil {
				t.Error(err)
				return
			}
			resp, err := http.Get(cb)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if _, err := io.Copy(io.Discard, resp.Body); err != nil {
				t.Error("callback response not completed:", err)
			}
		}()
		return nil
	}
}

func TestChooseFlow(t *testing.T) {
	pk, dc := clouddiscovery.FlowPKCE, clouddiscovery.FlowDeviceCode
	for _, tc := range []struct {
		flows   []string
		browser bool
		want    string
	}{
		{[]string{pk, dc}, true, pk},
		{[]string{pk, dc}, false, dc},
		{[]string{dc}, true, dc},
		{[]string{pk}, false, pk}, // SSH guidance, never a disallowed flow
	} {
		if got := ChooseFlow(testPolicy(tc.flows...), tc.browser); got != tc.want {
			t.Errorf("flows %v browser %v: %s, want %s", tc.flows, tc.browser, got, tc.want)
		}
	}
}

func TestEntraConfigFixedEndpoints(t *testing.T) {
	c := EntraConfig(testPolicy(clouddiscovery.FlowPKCE))
	if c.ClientSecret != "" || c.Endpoint.TokenURL != "https://login.microsoftonline.com/"+testTenant+"/oauth2/v2.0/token" {
		t.Errorf("unexpected config %+v", c)
	}
	if strings.Join(c.Scopes, " ") != testScope+" offline_access" {
		t.Errorf("scopes %v", c.Scopes)
	}
}

func TestPKCEWithBrowser(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient}
	var out syncBuffer
	tok, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowPKCE, clouddiscovery.FlowDeviceCode), Interaction{
		Out: &out, Browser: true, OpenBrowser: browserFor(t, idp), Client: EntraClient(idp),
	})
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "test-access-token-1" {
		t.Errorf("token %q", tok.AccessToken)
	}
	if strings.Contains(out.String(), tok.AccessToken) || strings.Contains(out.String(), "test-refresh") {
		t.Error("output leaks a token")
	}
	for _, r := range idp.Requests {
		if strings.Contains(r, "devicecode") {
			t.Error("device code used although the browser flow was possible")
		}
	}
	if idp.Scopes[0] != testScope+" offline_access" {
		t.Errorf("requested scopes %q", idp.Scopes[0])
	}
}

// A failing browser launch only shows the link; the login keeps waiting.
func TestPKCEBrowserLaunchFails(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient}
	var out syncBuffer
	user := browserFor(t, idp)
	_, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowPKCE), Interaction{
		Out: &out, Browser: true, Client: EntraClient(idp),
		OpenBrowser: func(u string) error { _ = user(u); return errors.New("no browser") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Open this link") || !strings.Contains(out.String(), "https://login.microsoftonline.com/") {
		t.Errorf("manual link missing:\n%s", out.String())
	}
	for _, r := range idp.Requests {
		if strings.Contains(r, "devicecode") {
			t.Error("device code used although not allowed")
		}
	}
}

// A display without a usable browser: the failed launch falls back to an
// allowed Device Code without launching again.
func TestPKCELaunchFailsFallsBackToDeviceCode(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient}
	var out syncBuffer
	launches := 0
	tok, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowPKCE, clouddiscovery.FlowDeviceCode), Interaction{
		Out: &out, Browser: true, Client: EntraClient(idp),
		OpenBrowser: func(string) error { launches++; return errors.New("no browser") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken == "" || launches != 1 {
		t.Errorf("token %q, launches %d", tok.AccessToken, launches)
	}
	used := false
	for _, r := range idp.Requests {
		used = used || strings.Contains(r, "devicecode")
	}
	if !used || !strings.Contains(out.String(), "ABCD-EFGH") {
		t.Errorf("no device code login; requests %v, output:\n%s", idp.Requests, out.String())
	}
}

// PKCE only over SSH: link, real port and a loopback-only forwarding example,
// completed without a browser on the remote host.
func TestPKCEOverSSH(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient}
	out := &syncBuffer{}
	opened := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		re := regexp.MustCompile(`ssh -N -L 127\.0\.0\.1:(\d+):127\.0\.0\.1:(\d+) `)
		link := regexp.MustCompile(`https://login\.microsoftonline\.com/\S+`)
		for {
			s := out.String()
			if m := re.FindStringSubmatch(s); m != nil && link.MatchString(s) {
				if m[1] != m[2] {
					t.Errorf("forward %s to %s", m[1], m[2])
				}
				_ = browserFor(t, idp)(link.FindString(s)) // the user's local browser through the tunnel
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	_, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowPKCE), Interaction{
		Out: out, SSH: true, Client: EntraClient(idp),
		OpenBrowser: func(string) error { opened = true; return nil },
	})
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if opened {
		t.Error("opened a browser on the SSH host")
	}
	if !strings.Contains(out.String(), "Keep the tunnel open") {
		t.Errorf("guidance missing:\n%s", out.String())
	}
}

func TestPKCEStateMismatchAborts(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient}
	_, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowPKCE), Interaction{
		Out: &syncBuffer{}, Browser: true, Client: EntraClient(idp),
		OpenBrowser: func(authURL string) error {
			go func() {
				cb, _ := idp.Authorize(authURL)
				cb = regexp.MustCompile(`state=[^&]+`).ReplaceAllString(cb, "state=forged")
				if resp, err := http.Get(cb); err == nil {
					resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "wrong state") {
		t.Fatalf("err = %v", err)
	}
	for _, r := range idp.Requests {
		if strings.HasSuffix(r, "/token") {
			t.Error("code redeemed despite a wrong state")
		}
	}
}

func TestPKCEDenied(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient, Deny: true}
	_, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowPKCE), Interaction{
		Out: &syncBuffer{}, Browser: true, OpenBrowser: browserFor(t, idp), Client: EntraClient(idp),
	})
	if err == nil || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("err = %v", err)
	}
}

func TestDeviceCode(t *testing.T) {
	for _, complete := range []bool{true, false} {
		idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient, CompleteURI: complete}
		var out syncBuffer
		var opened string
		tok, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowDeviceCode), Interaction{
			Out: &out, Browser: true, Client: EntraClient(idp),
			OpenBrowser: func(u string) error { opened = u; return errors.New("launch failed") },
		})
		if err != nil {
			t.Fatal(err)
		}
		if tok.AccessToken == "" {
			t.Fatal("no token")
		}
		s := out.String()
		if !strings.Contains(s, "ABCD-EFGH") || strings.Contains(s, "launch failed") {
			t.Errorf("complete=%v output:\n%s", complete, s)
		}
		want := "https://microsoft.com/devicelogin"
		if complete {
			want += "?otc=ABCD-EFGH"
		}
		if !strings.Contains(s, want) || opened != want {
			t.Errorf("complete=%v: opened %q, output:\n%s", complete, opened, s)
		}
	}
}

func TestDeviceCodeDeniedRedactsDescription(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient, Deny: true}
	_, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowDeviceCode), Interaction{Out: &syncBuffer{}, Client: EntraClient(idp)})
	if err == nil || !strings.Contains(err.Error(), "access_denied") || strings.Contains(err.Error(), "secret-description") {
		t.Fatalf("err = %v", err)
	}
}

// holdOpen is an OpenBrowser that never returns until the test ends, like a
// synchronous launcher that stays open; first runs before it blocks.
func holdOpen(t *testing.T, first func(string)) func(string) error {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	return func(u string) error {
		if first != nil {
			first(u)
		}
		<-release
		return nil
	}
}

// A held-open launcher doesn't block the PKCE exchange of an accepted callback.
func TestPKCEHeldOpenLauncher(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient}
	user := browserFor(t, idp)
	tok, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowPKCE, clouddiscovery.FlowDeviceCode), Interaction{
		Out: &syncBuffer{}, Browser: true, Client: EntraClient(idp),
		OpenBrowser: holdOpen(t, func(u string) { _ = user(u) }),
	})
	if err != nil || tok.AccessToken == "" {
		t.Fatalf("token %v, err %v", tok, err)
	}
}

// A held-open launcher doesn't block Device Code polling.
func TestDeviceCodeHeldOpenLauncher(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient, CompleteURI: true}
	tok, err := EntraLogin(context.Background(), testPolicy(clouddiscovery.FlowDeviceCode), Interaction{
		Out: &syncBuffer{}, Browser: true, Client: EntraClient(idp), OpenBrowser: holdOpen(t, nil),
	})
	if err != nil || tok.AccessToken == "" {
		t.Fatalf("token %v, err %v", tok, err)
	}
}

// Timeout/cancel ends a login with a held-open launcher and closes the callback listener.
func TestPKCEHeldOpenLauncherCancel(t *testing.T) {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient}
	ports := make(chan string, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := EntraLogin(ctx, testPolicy(clouddiscovery.FlowPKCE), Interaction{
		Out: &syncBuffer{}, Browser: true, Client: EntraClient(idp),
		OpenBrowser: holdOpen(t, func(u string) {
			pu, _ := url.Parse(u)
			ru, _ := url.Parse(pu.Query().Get("redirect_uri"))
			ports <- ru.Port()
		}),
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("returned after %v", d)
	}
	if c, err := net.Dial("tcp", "127.0.0.1:"+<-ports); err == nil {
		c.Close()
		t.Error("callback listener still open after the login ended")
	}
	for _, r := range idp.Requests {
		if strings.HasSuffix(r, "/token") || strings.Contains(r, "devicecode") {
			t.Errorf("unexpected request %s", r)
		}
	}
}
