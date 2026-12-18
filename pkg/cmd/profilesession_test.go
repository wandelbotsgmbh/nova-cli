package cmd

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/debug"
	"github.com/wandelbotsgmbh/nova-cli/pkg/httpx"
	"github.com/wandelbotsgmbh/nova-cli/pkg/mcp/novaapi"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth/entratest"
)

// The simulated deployments: a customer-hosted NOVA Cloud below wandelbots.io
// (like the WB environment, so the legacy *.wandelbots.io rule would match its
// hosts), and portal.wandelbots.io (prod) with one legacy instance.
const (
	wbCloud      = "https://novacloud.wb.wandelbots.io"
	wbPortal     = "api.portal.wb.wandelbots.io"
	legacyPortal = "api.portal.wandelbots.io"
	legacyHost   = "leg.instance.wandelbots.io"
)

// sessionConfig: the legacy prod login (valid, no expiry), a selected legacy
// cloud entry and the profile "wb" whose access token has expired.
func sessionConfig(extra string) string {
	return `default-env: prod
token:
  authenvironment: prod
  oauth2token:
    accesstoken: legacy-at
    tokentype: Bearer
current-instance: legacy
instances:
  - name: legacy
    kind: cloud
    env: prod
    id: L1
    host: ` + legacyHost + `
profiles:
  wb:
    cloud-url: ` + wbCloud + `
    portal-api-url: https://` + wbPortal + `
    tenant-id: ` + tTenant + `
    client-id: ` + tClient + `
    scopes: [` + tScope + `]
    token:
      access-token: expired-at
      refresh-token: rt-0
      token-type: Bearer
      expiry: ` + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + `
` + extra
}

type seenRequest struct{ method, host, path, auth string }

// fakeNet routes every HTTPS request of the CLI (http.DefaultTransport) to one
// local server that plays the Portals and the instances by Host, and records
// each request with its Authorization header.
type fakeNet struct {
	mu   sync.Mutex
	seen []seenRequest
	// customer Portal instances and its answer to create
	wbInstances []map[string]any
	wbCreate    map[string]any
	wbRedirect  bool
	// instances redirect to a subdomain (net/http keeps Authorization there)
	instRedirect bool
	// the legacy Portal redirects here (R3: into a profile's destination)
	legacyRedirect string
	extended       int
}

func (f *fakeNet) requests() []seenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seenRequest(nil), f.seen...)
}

func withFakeNet(t *testing.T, idp *entratest.IdP) *fakeNet {
	t.Helper()
	f := &fakeNet{
		wbInstances: []map[string]any{{"instance_id": "c1", "host": "c1.wb.wandelbots.io", "status": "running", "sandbox_name": "one"}},
		wbCreate:    map[string]any{"instance_id": "c2", "host": "c2.wb.wandelbots.io"},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, seenRequest{r.Method, r.Host, r.URL.Path, r.Header.Get("Authorization")})
		wbList, wbCreate, redirect, instRedirect, legacyRedirect := f.wbInstances, f.wbCreate, f.wbRedirect, f.instRedirect, f.legacyRedirect
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		profileAuth := strings.HasPrefix(auth, "Bearer test-access-token-")
		switch {
		case legacyRedirect != "" && r.Host == legacyPortal:
			w.Header().Set("Location", legacyRedirect)
			w.WriteHeader(http.StatusFound)
		case instRedirect && r.Host == "c1.wb.wandelbots.io":
			w.Header().Set("Location", "https://leak.c1.wb.wandelbots.io"+r.URL.Path)
			w.WriteHeader(http.StatusFound)
		case r.Host == wbPortal && redirect:
			w.Header().Set("Location", "https://evil.example/v1/instances")
			w.WriteHeader(http.StatusFound)
		case r.Host == wbPortal && !profileAuth, strings.HasSuffix(r.Host, ".wb.wandelbots.io") && !profileAuth:
			w.WriteHeader(http.StatusUnauthorized)
		case r.Host == wbPortal && r.Method == http.MethodGet && r.URL.Path == "/v1/instances":
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": wbList})
		case r.Host == wbPortal && r.Method == http.MethodPost && r.URL.Path == "/v1/instances":
			_ = json.NewEncoder(w).Encode(wbCreate)
		case r.Host == wbPortal && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/lifetime"):
			f.mu.Lock()
			f.extended++
			f.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case r.Host == legacyPortal && auth == "Bearer legacy-at" && r.URL.Path == "/v1/instances":
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []map[string]any{{"instance_id": "L1", "host": legacyHost, "status": "running"}}})
		case (strings.HasSuffix(r.Host, ".wb.wandelbots.io") || r.Host == legacyHost) && r.URL.Path == "/api/v2/system/version":
			_ = json.NewEncoder(w).Encode("26.1.0")
		case (strings.HasSuffix(r.Host, ".wb.wandelbots.io") || r.Host == legacyHost) && r.URL.Path == "/api/v2/cells":
			_ = json.NewEncoder(w).Encode([]string{"cell-of-" + strings.Split(r.Host, ".")[0]})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	orig := http.DefaultTransport
	http.DefaultTransport = &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // local test server only
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
	origRT := profileTransport
	profileTransport = idp
	t.Cleanup(func() { http.DefaultTransport, profileTransport = orig, origRT })
	return f
}

func newRenewingIdP() *entratest.IdP {
	idp := &entratest.IdP{Tenant: tTenant, ClientID: tClient}
	idp.AllowRefresh("rt-0")
	return idp
}

// checkIsolation: the legacy login never reaches a host of the customer
// cloud, the profile's login never reaches any other host.
func checkIsolation(t *testing.T, f *fakeNet) {
	t.Helper()
	for _, r := range f.requests() {
		customer := strings.HasSuffix(r.host, ".wb.wandelbots.io")
		if customer && strings.Contains(r.auth, "legacy-at") {
			t.Errorf("legacy login sent to %s%s", r.host, r.path)
		}
		if !customer && strings.Contains(r.auth, "test-access-token-") {
			t.Errorf("profile login sent to %s%s", r.host, r.path)
		}
		if r.host == "evil.example" || strings.HasPrefix(r.host, "leak.") {
			t.Errorf("redirect followed to %s", r.host)
		}
	}
}

func TestProfileListSelectSwitchAndBack(t *testing.T) {
	path := withConfig(t, sessionConfig(""))
	idp := newRenewingIdP()
	f := withFakeNet(t, idp)

	// listing through the profile's derived Portal renews the expired token
	// silently and shows the Portal's instance bound to the profile
	out := mustRun(t, "--profile", "wb", "instance", "list", "-o", "json")
	var list []instanceJSON
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(list) != 2 || list[1].ID != "c1" || list[1].Profile != "wb" || list[1].Env != "" || list[1].Local {
		t.Errorf("list: %+v", list)
	}
	if idp.Refreshes != 1 {
		t.Errorf("refreshes: %d", idp.Refreshes)
	}
	cfg := readConfig(t, path)
	if strings.Contains(cfg, "rt-0") || !strings.Contains(cfg, "test-refresh-token-1") || !strings.Contains(cfg, "legacy-at") {
		t.Errorf("rotation not stored or legacy login lost:\n%s", cfg)
	}

	// selecting a listed instance binds it to the profile, with an https host
	mustRun(t, "--profile", "wb", "instance", "select", "c1")
	cfg = readConfig(t, path)
	if !strings.Contains(cfg, "profile: wb") || !strings.Contains(cfg, "host: https://c1.wb.wandelbots.io") || !strings.Contains(cfg, "env: prod") {
		t.Errorf("config:\n%s", cfg)
	}

	// the selected entry uses its profile automatically: no --profile needed
	if out := mustRun(t, "cell", "list"); out != "cell-of-c1\n" {
		t.Errorf("cell list on c1: %q", out)
	}
	// switching back restores the portal.wandelbots.io login and host
	mustRun(t, "instance", "select", "legacy")
	if out := mustRun(t, "cell", "list"); out != "cell-of-leg\n" {
		t.Errorf("cell list on legacy: %q", out)
	}
	// and a single invocation can target the other one without changing the selection
	if out := mustRun(t, "--instance", "c1", "cell", "list"); out != "cell-of-c1\n" {
		t.Errorf("--instance c1: %q", out)
	}
	if idp.Refreshes != 1 {
		t.Errorf("a fresh token was renewed again: %d", idp.Refreshes)
	}

	var saw = map[string]string{}
	for _, r := range f.requests() {
		saw[r.host+r.path] = r.auth
	}
	if saw["c1.wb.wandelbots.io/api/v2/cells"] != "Bearer test-access-token-1" ||
		saw[legacyHost+"/api/v2/cells"] != "Bearer legacy-at" ||
		saw[wbPortal+"/v1/instances"] != "Bearer test-access-token-1" {
		t.Errorf("requests: %+v", f.requests())
	}
	checkIsolation(t, f)
}

func TestProfileCreateRoutesToDerivedPortal(t *testing.T) {
	path := withConfig(t, sessionConfig(""))
	f := withFakeNet(t, newRenewingIdP())

	out := mustRun(t, "--profile", "wb", "instance", "create", "--name", "x", "--no-wait", "--no-select", "-o", "json")
	var created instanceJSON
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if created.ID != "c2" || created.Profile != "wb" || created.Host != "https://c2.wb.wandelbots.io" || created.Selected {
		t.Errorf("created: %+v", created)
	}
	for _, r := range f.requests() {
		if r.host == legacyPortal {
			t.Errorf("legacy portal used: %+v", r)
		}
	}
	if cfg := readConfig(t, path); !strings.Contains(cfg, "current-instance: legacy") {
		t.Errorf("selection changed:\n%s", cfg)
	}
	checkIsolation(t, f)
}

// With a profile "default", cloud operations without an entry use it; --env
// keeps the portal.wandelbots.io login reachable.
func TestDefaultProfileForUnboundCloudOperations(t *testing.T) {
	cfg := strings.Replace(sessionConfig(""), "\n  wb:\n", "\n  default:\n", 1)
	withConfig(t, cfg)
	f := withFakeNet(t, newRenewingIdP())

	out := mustRun(t, "instance", "list", "--cloud")
	if !strings.HasPrefix(out, "c1 c1.wb.wandelbots.io running") {
		t.Errorf("default profile listing: %q", out)
	}
	out = mustRun(t, "--env", "prod", "instance", "list", "--cloud")
	if !strings.HasPrefix(out, "L1 "+legacyHost) {
		t.Errorf("--env prod listing: %q", out)
	}
	checkIsolation(t, f)
}

func TestProfileSelectorConflictsFail(t *testing.T) {
	bound := `  - name: c1
    kind: cloud
    profile: wb
    id: c1
    host: https://c1.wb.wandelbots.io
`
	cfg := strings.Replace(sessionConfig(""), "profiles:\n", bound+"profiles:\n", 1)
	for name, tc := range map[string]struct {
		env  map[string]string
		args []string
		want string
	}{
		"profile and env":           {nil, []string{"--profile", "wb", "--env", "prod", "instance", "list"}, "can't be combined"},
		"NOVA_PROFILE and NOVA_ENV": {map[string]string{oauth.ProfileEnvVar: "wb", envVarName: "dev"}, []string{"instance", "list"}, "can't be combined"},
		"unknown profile":           {nil, []string{"--profile", "nope", "instance", "list"}, "no such profile"},
		"NOVA_PROFILE on legacy":    {map[string]string{oauth.ProfileEnvVar: "nope"}, []string{"cell", "list"}, "portal.wandelbots.io instance"},
		"unknown NOVA_PROFILE":      {map[string]string{oauth.ProfileEnvVar: "nope"}, []string{"instance", "list"}, "no such profile"},
		"profile on legacy entry":   {nil, []string{"--profile", "wb", "cell", "list"}, "portal.wandelbots.io instance"},
		"env on profile entry":      {nil, []string{"--instance", "c1", "--env", "prod", "cell", "list"}, "belongs to profile"},
		"other profile on entry":    {map[string]string{oauth.ProfileEnvVar: "other"}, []string{"--instance", "c1", "cell", "list"}, "belongs to profile"},
	} {
		t.Run(name, func(t *testing.T) {
			path := withConfig(t, cfg)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			f := withFakeNet(t, newRenewingIdP())
			before := readConfig(t, path)
			_, _, err := runWithConfig(t, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(f.requests()) != 0 {
				t.Errorf("requests sent: %+v", f.requests())
			}
			if readConfig(t, path) != before {
				t.Error("config changed")
			}
		})
	}
}

func TestProfileNegativeControls(t *testing.T) {
	t.Run("host outside the cluster domain", func(t *testing.T) {
		path := withConfig(t, sessionConfig(""))
		f := withFakeNet(t, newRenewingIdP())
		f.wbCreate = map[string]any{"instance_id": "c9", "host": "c9.wandelbots.io.evil.example"}
		_, _, err := runWithConfig(t, "--profile", "wb", "instance", "create", "--no-wait", "-o", "json")
		if !errors.Is(err, oauth.ErrUntrustedHost) {
			t.Fatalf("err = %v", err)
		}
		if strings.Contains(readConfig(t, path), "c9") {
			t.Error("untrusted instance registered")
		}
		checkIsolation(t, f)
	})
	t.Run("suffix without a dot boundary", func(t *testing.T) {
		withConfig(t, sessionConfig(""))
		f := withFakeNet(t, newRenewingIdP())
		f.wbInstances = []map[string]any{{"instance_id": "c8", "host": "evilwb.wandelbots.io"}}
		if _, _, err := runWithConfig(t, "--profile", "wb", "instance", "select", "c8"); !errors.Is(err, oauth.ErrUntrustedHost) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("Portal redirect is not followed", func(t *testing.T) {
		withConfig(t, sessionConfig(""))
		f := withFakeNet(t, newRenewingIdP())
		f.wbRedirect = true
		if _, _, err := runWithConfig(t, "--profile", "wb", "instance", "list", "--cloud"); err == nil {
			t.Fatal("no error")
		}
		checkIsolation(t, f)
	})
	t.Run("revoked session asks for sign-in without a browser", func(t *testing.T) {
		withConfig(t, sessionConfig(""))
		idp := &entratest.IdP{Tenant: tTenant, ClientID: tClient} // rt-0 revoked
		f := withFakeNet(t, idp)
		_, _, err := runWithConfig(t, "--profile", "wb", "instance", "list", "--cloud")
		if !errors.Is(err, oauth.ErrSignInRequired) || !strings.Contains(err.Error(), "nova login --profile wb") || strings.Contains(err.Error(), "secret-description") {
			t.Fatalf("err = %v", err)
		}
		for _, r := range f.requests() {
			if r.host == wbPortal {
				t.Errorf("Portal called without a token: %+v", r)
			}
		}
	})
}

// IDs shared by a profile's instance and an entry of another NOVA Cloud are
// refused instead of overwriting or shadowing the existing entry.
func TestProfileIDCollisionRefused(t *testing.T) {
	path := withConfig(t, sessionConfig(""))
	f := withFakeNet(t, newRenewingIdP())
	f.wbCreate = map[string]any{"instance_id": "L1", "host": "l1.wb.wandelbots.io"}
	before := readConfig(t, path)
	_, _, err := runWithConfig(t, "--profile", "wb", "instance", "create", "--no-wait")
	if err == nil || !strings.Contains(err.Error(), "another NOVA Cloud") {
		t.Fatalf("err = %v", err)
	}
	after := readConfig(t, path)
	if strings.Count(after, "id: L1") != 1 || !strings.Contains(after, "host: "+legacyHost) {
		t.Errorf("legacy entry changed:\n%s\nbefore:\n%s", after, before)
	}

	// two entries with one id in different deployments: the id alone is ambiguous
	cfg := strings.Replace(sessionConfig(""), "profiles:\n", `  - name: l1-wb
    kind: cloud
    profile: wb
    id: L1
    host: https://l1.wb.wandelbots.io
profiles:
`, 1)
	withConfig(t, cfg)
	if _, _, err := runWithConfig(t, "instance", "select", "L1"); err == nil || !strings.Contains(err.Error(), "several NOVA Clouds") {
		t.Fatalf("select by ambiguous id: %v", err)
	}
	mustRun(t, "instance", "select", "l1-wb") // by name it works
}

// MCP: every request is authorized by the login of the instance its tool call
// is pinned to; switching back restores the original login, and a call pinned
// to one deployment can't send its token to another.
func TestMCPSessionPinsLoginPerTarget(t *testing.T) {
	cfg := strings.Replace(sessionConfig(""), "profiles:\n", `  - name: c1
    kind: cloud
    profile: wb
    id: c1
    host: https://c1.wb.wandelbots.io
profiles:
`, 1)
	withConfig(t, cfg)
	idp := newRenewingIdP()
	withFakeNet(t, idp)
	mustRun(t, "config", "view") // loads the config like a command does

	m := &mcpSession{current: "legacy"}
	m.client = novaapi.NewClient("https://"+legacyHost+"/api/v2", httpx.Client(), m.auth, nil)
	m.client.SwitchTarget(novaapi.Target{BaseURL: "https://" + legacyHost + "/api/v2", Env: "prod"})

	authFor := func(ctx context.Context, host string) (string, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/api/v2/cells", nil)
		err := m.auth(ctx, req)
		return req.Header.Get("Authorization"), err
	}
	legacyCtx := m.client.Pin(context.Background())
	if _, err := m.Use("c1"); err != nil {
		t.Fatal(err)
	}
	profileCtx := m.client.Pin(context.Background())
	if _, err := m.Use("legacy"); err != nil {
		t.Fatal(err)
	}
	backCtx := m.client.Pin(context.Background())

	var wg sync.WaitGroup
	results := make([]string, 6)
	errs := make([]error, 6)
	for i, c := range []struct {
		ctx  context.Context
		host string
	}{
		{profileCtx, "c1.wb.wandelbots.io"}, {legacyCtx, legacyHost}, {backCtx, legacyHost},
		{profileCtx, legacyHost}, {legacyCtx, "c1.wb.wandelbots.io"}, {profileCtx, "c1.wb.wandelbots.io"},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = authFor(c.ctx, c.host)
		}()
	}
	wg.Wait()
	if results[0] != "Bearer test-access-token-1" || results[5] != results[0] || errs[0] != nil {
		t.Errorf("profile target: %q %v", results[0], errs[0])
	}
	if results[1] != "Bearer legacy-at" || results[2] != "Bearer legacy-at" {
		t.Errorf("legacy targets: %q %q", results[1], results[2])
	}
	if !errors.Is(errs[3], oauth.ErrForeignHost) || strings.Contains(results[3], "test-access") {
		t.Errorf("profile call to a legacy host: %q %v", results[3], errs[3])
	}
	if results[4] != "" {
		t.Errorf("legacy call to a customer host carried %q", results[4])
	}
	if idp.Refreshes != 1 {
		t.Errorf("refreshes: %d", idp.Refreshes)
	}
}

// Help and output contract (ADR-0010) of the changed commands.
func TestProfileRoutingHelpAndOutputContract(t *testing.T) {
	withConfig(t, sessionConfig(""))
	withFakeNet(t, newRenewingIdP())
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"instance", "--help"}, []string{"--profile", "NOVA_PROFILE", `profile "default"`, "nova --profile acme instance select"}},
		{[]string{"instance", "list", "--help"}, []string{"profile:<name>"}},
		{[]string{"instance", "create", "--help"}, []string{"nova --profile acme instance create", "below the cloud's domain"}},
		{[]string{"instance", "select", "--help"}, []string{"bound to the profile", "ambiguous"}},
		{[]string{"login", "--help"}, []string{"renewed silently", "nova login --profile NAME"}},
		{[]string{"mcp", "--help"}, []string{"nova login --profile NAME"}},
	} {
		out := mustRun(t, tc.args...)
		for _, w := range tc.want {
			if !strings.Contains(out, w) {
				t.Errorf("%v: missing %q", tc.args, w)
			}
		}
	}
	stdout, stderr, err := runAsProcess(t, "--profile", "wb", "instance", "list", "--cloud", "-o", "json")
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	var got []map[string]any
	if json.Unmarshal([]byte(stdout), &got) != nil || len(got) != 1 || got[0]["id"] != "c1" || stderr != "" {
		t.Errorf("stdout %q stderr %q", stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "test-access-token") || strings.Contains(stdout+stderr, "refresh-token") {
		t.Error("token in output")
	}
}

// --debug logs the routing but no token of either login.
func TestProfileRoutingDebugRedacts(t *testing.T) {
	withConfig(t, sessionConfig(""))
	withFakeNet(t, newRenewingIdP())
	t.Cleanup(func() { debug.Enable(false) })
	_, stderr, err := runAsProcess(t, "--debug", "--profile", "wb", "instance", "list", "--cloud")
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if !strings.Contains(stderr, `login: profile "wb"`) || !strings.Contains(stderr, wbPortal) {
		t.Errorf("debug output:\n%s", stderr)
	}
	for _, secret := range []string{"test-access-token-1", "test-refresh-token-1", "rt-0", "expired-at", "legacy-at"} {
		if strings.Contains(stderr, secret) {
			t.Errorf("debug output leaks %q", secret)
		}
	}
}

// keep-alive/extend of a profile's instance use its Portal with a silently
// renewed token, never a browser.
func TestProfileExtendRenewsSilently(t *testing.T) {
	cfg := strings.Replace(sessionConfig(""), "profiles:\n", `  - name: c1
    kind: cloud
    profile: wb
    id: c1
    host: https://c1.wb.wandelbots.io
profiles:
`, 1)
	withConfig(t, cfg)
	idp := newRenewingIdP()
	f := withFakeNet(t, idp)
	f.wbInstances = []map[string]any{{"instance_id": "c1", "host": "c1.wb.wandelbots.io", "status": "running", "expires_at": time.Now().Add(10 * time.Minute).Unix()}}
	_, stderr, err := runWithConfig(t, "instance", "extend", "c1")
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if f.extended != 1 || idp.Refreshes != 1 {
		t.Errorf("extended %d, refreshes %d", f.extended, idp.Refreshes)
	}
	checkIsolation(t, f)
}
