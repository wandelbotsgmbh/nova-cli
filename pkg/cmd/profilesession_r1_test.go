package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/httpx"
	"github.com/wandelbotsgmbh/nova-cli/pkg/mcp/novaapi"
	"github.com/wandelbotsgmbh/nova-cli/pkg/nova"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
	"github.com/zalando/go-keyring"
)

// boundConfig: sessionConfig with the cloud entry c1 bound to profile wb and
// synthetic basic auth credentials (user in the config, password in a mock
// keyring).
func boundConfig(t *testing.T, extra string) string {
	t.Helper()
	keyring.MockInit()
	if err := keyring.Set("wandelbots_novacli_basic_auth", "basic-user", "basic-secret"); err != nil {
		t.Fatal(err)
	}
	return "basic_user: basic-user\n" + strings.Replace(sessionConfig(extra), "profiles:\n", `  - name: c1
    kind: cloud
    profile: wb
    id: c1
    host: https://c1.wb.wandelbots.io
profiles:
`, 1)
}

// startWB makes the profile wb with its entry host the active session.
func startWB(t *testing.T) *oauth.ProfileSession {
	t.Helper()
	s, err := startProfileSession("wb", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TrustInstanceHost("c1.wb.wandelbots.io"); err != nil {
		t.Fatal(err)
	}
	oauth.SetActiveSession(s)
	t.Cleanup(func() { oauth.SetActiveSession(nil) })
	return s
}

// Finding 1: the generated instance clients (shared by all service-manager
// commands) never follow a redirect with a profile's login.
func TestProfileInstanceClientNoRedirect(t *testing.T) {
	withConfig(t, boundConfig(t, ""))
	f := withFakeNet(t, newRenewingIdP())
	f.instRedirect = true
	mustRun(t, "config", "view")
	startWB(t)

	_, _ = nova.ListAppsV2Impl("https://c1.wb.wandelbots.io", "cell")
	got := false
	for _, r := range f.requests() {
		got = got || (r.host == "c1.wb.wandelbots.io" && strings.HasPrefix(r.auth, "Bearer test-access-token-"))
	}
	if !got {
		t.Errorf("no authorized request to the instance: %+v", f.requests())
	}
	checkIsolation(t, f)
}

// Finding 1: the MCP server's client never follows a redirect of a request
// carrying a profile's login, pinned or not.
func TestMCPProfileNoRedirect(t *testing.T) {
	withConfig(t, boundConfig(t, ""))
	f := withFakeNet(t, newRenewingIdP())
	f.instRedirect = true
	mustRun(t, "config", "view")

	m := &mcpSession{current: "legacy"}
	hc := httpx.Client()
	hc.CheckRedirect = m.checkRedirect
	m.client = novaapi.NewClient("https://"+legacyHost+"/api/v2", hc, m.auth, nil)
	m.client.SwitchTarget(novaapi.Target{BaseURL: "https://" + legacyHost + "/api/v2", Env: "prod"})
	if _, err := m.Use("c1"); err != nil {
		t.Fatal(err)
	}
	ctx := m.client.Pin(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://c1.wb.wandelbots.io/api/v2/cells", nil)
	if err := m.auth(ctx, req); err != nil {
		t.Fatal(err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("status %d, want the redirect itself", resp.StatusCode)
	}
	checkIsolation(t, f)
}

// Findings 2-3: while a profile is active, no legacy credential (basic auth,
// portal login) is read or sent, also concurrently with renewals that reload
// the config (run with -race).
func TestProfileSetAuthNeverSendsLegacyConcurrently(t *testing.T) {
	withConfig(t, boundConfig(t, ""))
	idp := newRenewingIdP()
	withFakeNet(t, idp)
	mustRun(t, "config", "view")
	startWB(t)

	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			host := []string{"c1.wb.wandelbots.io", legacyHost, "evil.example", "api.portal.wandelbots.io"}[i%4]
			req, _ := http.NewRequest(http.MethodGet, "https://"+host+"/api/v2/cells", nil)
			err := oauth.SetAuthForRequest(req)
			auth := req.Header.Get("Authorization")
			switch {
			case host == "c1.wb.wandelbots.io" && (err != nil || !strings.HasPrefix(auth, "Bearer test-access-token-")):
				errs <- fmt.Errorf("%s: %q %v", host, auth, err)
			case host != "c1.wb.wandelbots.io" && (err != nil || auth != ""):
				errs <- fmt.Errorf("%s got credentials %q %v", host, auth, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if idp.Refreshes != 1 {
		t.Errorf("refreshes: %d", idp.Refreshes)
	}
}

// Findings 2-3 for nova mcp: concurrent pinned calls and instance switches;
// profile calls never carry basic auth or the portal login.
func TestMCPPinnedSwitchesNoLegacyOnProfile(t *testing.T) {
	withConfig(t, boundConfig(t, ""))
	withFakeNet(t, newRenewingIdP())
	mustRun(t, "config", "view")

	m := &mcpSession{current: "legacy"}
	m.client = novaapi.NewClient("https://"+legacyHost+"/api/v2", httpx.Client(), m.auth, nil)
	m.client.SwitchTarget(novaapi.Target{BaseURL: "https://" + legacyHost + "/api/v2", Env: "prod"})
	if _, err := m.Use("c1"); err != nil {
		t.Fatal(err)
	}
	profileCtx := m.client.Pin(context.Background())

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 32 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = m.Use([]string{"legacy", "c1"}[i%2])
		}()
		go func() {
			defer wg.Done()
			host := []string{"c1.wb.wandelbots.io", legacyHost}[i%2]
			req, _ := http.NewRequestWithContext(profileCtx, http.MethodGet, "https://"+host+"/api/v2/cells", nil)
			err := m.auth(profileCtx, req)
			auth := req.Header.Get("Authorization")
			if strings.HasPrefix(auth, "Basic ") || strings.Contains(auth, "legacy-at") {
				errs <- fmt.Errorf("%s: legacy credential %q", host, auth)
			}
			if host == legacyHost && !errors.Is(err, oauth.ErrForeignHost) {
				errs <- fmt.Errorf("profile call to legacy host: %v", err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// Finding 4: selecting an existing entry the invocation's login contradicts
// fails before anything is written.
func TestSelectExistingEntryLoginMismatch(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		args []string
	}{
		"env on profile entry":      {nil, []string{"--env", "prod", "instance", "select", "c1"}},
		"NOVA_ENV on profile entry": {map[string]string{envVarName: "dev"}, []string{"instance", "select", "c1"}},
		"profile on legacy entry":   {nil, []string{"--profile", "wb", "instance", "select", "legacy"}},
		"other env on legacy entry": {map[string]string{envVarName: "dev"}, []string{"instance", "select", "legacy"}},
		"other profile on entry":    {map[string]string{oauth.ProfileEnvVar: "other"}, []string{"instance", "select", "c1"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := withConfig(t, boundConfig(t, ""))
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			f := withFakeNet(t, newRenewingIdP())
			before := readConfig(t, path)
			if _, _, err := runWithConfig(t, tc.args...); err == nil {
				t.Fatal("selected despite the mismatch")
			}
			if readConfig(t, path) != before {
				t.Error("config changed")
			}
			if len(f.requests()) != 0 {
				t.Errorf("requests sent: %+v", f.requests())
			}
		})
	}
	t.Run("matching selection still works", func(t *testing.T) {
		path := withConfig(t, boundConfig(t, ""))
		withFakeNet(t, newRenewingIdP())
		mustRun(t, "--profile", "wb", "instance", "select", "c1")
		if !strings.Contains(readConfig(t, path), "current-instance: c1") {
			t.Error("not selected")
		}
	})
}

// Finding 5: 'login token' prints the token of the target's login: the
// profile's for a profile entry, never the portal login.
func TestLoginTokenUsesTargetSession(t *testing.T) {
	withConfig(t, boundConfig(t, ""))
	f := withFakeNet(t, newRenewingIdP())
	out := mustRun(t, "--instance", "c1", "login", "token")
	if strings.TrimSpace(out) != "test-access-token-1" {
		t.Errorf("profile target token: %q", out)
	}
	if _, _, err := runWithConfig(t, "--profile", "wb", "login", "token"); err == nil {
		t.Error("--profile on the legacy target accepted")
	}
	out = mustRun(t, "login", "token")
	if strings.TrimSpace(out) != "legacy-at" {
		t.Errorf("legacy target token: %q", out)
	}
	if _, _, err := runWithConfig(t, "--instance", "c1", "--env", "prod", "login", "token"); err == nil {
		t.Error("--env on a profile entry accepted")
	}
	checkIsolation(t, f)
}

// Finding 6: a configured but malformed profile "default" fails unbound cloud
// operations instead of falling back to the portal login; only an absent one
// means the portal login.
func TestMalformedDefaultProfileFails(t *testing.T) {
	for name, def := range map[string]string{
		"no cloud-url":   "  default:\n    tenant-id: " + tTenant + "\n",
		"http cloud-url": "  default:\n    cloud-url: http://novacloud.wb.wandelbots.io\n    portal-api-url: https://" + wbPortal + "\n    tenant-id: " + tTenant + "\n    client-id: " + tClient + "\n    scopes: [" + tScope + "]\n",
		"invalid name":   "  default: broken\n",
	} {
		t.Run(name, func(t *testing.T) {
			withConfig(t, sessionConfig(def))
			f := withFakeNet(t, newRenewingIdP())
			if _, _, err := runWithConfig(t, "instance", "list", "--cloud"); err == nil {
				t.Fatal("listed despite the malformed default profile")
			}
			for _, r := range f.requests() {
				if r.host == legacyPortal {
					t.Errorf("fell back to the portal login: %+v", r)
				}
			}
		})
	}
	t.Run("absent default uses the portal login", func(t *testing.T) {
		withConfig(t, sessionConfig(""))
		withFakeNet(t, newRenewingIdP())
		if out := mustRun(t, "instance", "list", "--cloud"); !strings.HasPrefix(out, "L1 ") {
			t.Errorf("listing: %q", out)
		}
	})
}

type failingLifetime struct {
	err error
}

func (f *failingLifetime) lifetime() (lifetimeState, error) {
	return lifetimeState{}, f.err
}
func (f *failingLifetime) extend() error { return f.err }

// Finding 7: a profile needing a new sign-in stops keep-alive before the child
// starts; a temporarily unavailable renewal is still retried.
func TestKeepAliveSignInRequiredIsTerminal(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	k := &keeper{client: &failingLifetime{err: fmt.Errorf("profile: %w", oauth.ErrSignInRequired)}, name: "c1", margin: time.Minute, log: io.Discard, now: time.Now}
	err := k.runWith(rootCmd, []string{"sh", "-c", "touch " + marker})
	if !errors.Is(err, oauth.ErrSignInRequired) {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("child started")
	}
	if err := k.run(context.Background()); !errors.Is(err, oauth.ErrSignInRequired) {
		t.Errorf("run: %v", err)
	}

	transient := &keeper{client: &failingLifetime{err: fmt.Errorf("profile: %w", oauth.ErrRenewalUnavailable)}, name: "c1", margin: time.Minute, log: io.Discard, now: time.Now}
	d, err := transient.check()
	if err != nil || d != keepAliveMinCheck {
		t.Errorf("transient: %v %v", d, err)
	}
}
