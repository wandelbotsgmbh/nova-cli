package oauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth/entratest"
)

// renewConfig is a config with the expiring profile "c" bound to cloud
// (https://novacloud.<domain>) and its derived Portal API, plus unrelated
// settings that a renewal must keep.
func renewConfig(cloud, access, refresh string, expiry time.Time) string {
	portal := strings.Replace(cloud, "://novacloud.", "://api.portal.", 1)
	return fmt.Sprintf(`token:
  token:
    access_token: legacy
current-instance: a
profiles:
  c:
    cloud-url: %[1]s
    portal-api-url: %[8]s
    tenant-id: %[2]s
    client-id: %[3]s
    scopes: [%[4]q]
    future-setting: keep-me
    token:
      access-token: %[5]s
      refresh-token: %[6]s
      token-type: Bearer
      expiry: %[7]s
  other:
    cloud-url: https://novacloud.b.example
    token:
      access-token: other-at
`, cloud, testTenant, testClient, testScope, access, refresh, expiry.UTC().Format(time.RFC3339), portal)
}

func newIdP(refresh string) *entratest.IdP {
	idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient}
	idp.AllowRefresh(refresh)
	return idp
}

func mustLoad(t *testing.T, name string) Profile {
	t.Helper()
	p, err := LoadProfile(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// An expired session is renewed silently, the rotation is stored without
// touching anything else, and an API call with the new token succeeds.
func TestRenewProfileRotatesAndAuthenticates(t *testing.T) {
	var gotAuth string
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if gotAuth != "Bearer test-access-token-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"instances":[]}`))
	}))
	defer api.Close()
	file := withProfileConfig(t, renewConfig("https://novacloud.a.example", "old-at", "rt-0", time.Now().Add(-time.Hour)))
	idp := newIdP("rt-0")

	p, err := RenewProfile(context.Background(), mustLoad(t, "c"), idp)
	if err != nil {
		t.Fatal(err)
	}
	if p.Token.AccessToken != "test-access-token-1" || p.Token.RefreshToken != "test-refresh-token-1" || !fresh(&p.Token) {
		t.Fatalf("token %+v", p.Token)
	}
	if len(idp.Requests) != 1 || idp.Requests[0] != "POST "+idp.Base()+"/token" {
		t.Errorf("requests %v", idp.Requests)
	}
	if want := testScope + " offline_access"; len(idp.Scopes) != 1 || idp.Scopes[0] != want {
		t.Errorf("scopes %v", idp.Scopes)
	}
	b, _ := os.ReadFile(file)
	for _, want := range []string{"access_token: legacy", "current-instance: a", "future-setting: keep-me", "other-at", "access-token: test-access-token-1", "refresh-token: test-refresh-token-1"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("config lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "rt-0") || strings.Contains(string(b), "old-at") {
		t.Errorf("old session kept:\n%s", b)
	}
	if mustLoad(t, "c").Token.AccessToken != "test-access-token-1" {
		t.Error("this process doesn't see the renewal")
	}

	// the profile's Portal API, served by the test server
	req, _ := http.NewRequest("GET", "https://api.portal.a.example/v1/instances", nil)
	if err := p.AuthorizeRequest(req); err != nil {
		t.Fatal(err)
	}
	tr := api.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.ServerName = "example.com"
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("API call after renewal: %d (%s)", resp.StatusCode, gotAuth)
	}
}

func TestRenewProfileKeepsFreshToken(t *testing.T) {
	withProfileConfig(t, renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(time.Hour)))
	idp := newIdP("rt-0")
	p, err := RenewProfile(context.Background(), mustLoad(t, "c"), idp)
	if err != nil || p.Token.AccessToken != "at" || len(idp.Requests) != 0 {
		t.Fatalf("%v %q %v", err, p.Token.AccessToken, idp.Requests)
	}
}

// Within the margin, or with an unreadable expiry, the token counts as expired.
func TestRenewProfileNearOrUnknownExpiry(t *testing.T) {
	for name, cfg := range map[string]string{
		"margin":    renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(30*time.Second)),
		"malformed": strings.Replace(renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(time.Hour)), "expiry: 2", "expiry: x2", 1),
	} {
		t.Run(name, func(t *testing.T) {
			withProfileConfig(t, cfg)
			idp := newIdP("rt-0")
			if p, err := RenewProfile(context.Background(), mustLoad(t, "c"), idp); err != nil || idp.Refreshes != 1 || p.Token.AccessToken == "at" {
				t.Fatalf("%v %d", err, idp.Refreshes)
			}
		})
	}
}

func TestRenewProfileRetainsRefreshTokenWhenNotRotated(t *testing.T) {
	file := withProfileConfig(t, renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(-time.Minute)))
	idp := newIdP("rt-0")
	idp.KeepRefreshToken = true
	p, err := RenewProfile(context.Background(), mustLoad(t, "c"), idp)
	if err != nil || p.Token.RefreshToken != "rt-0" {
		t.Fatalf("%v %q", err, p.Token.RefreshToken)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "refresh-token: rt-0") {
		t.Errorf("refresh token lost:\n%s", b)
	}
}

// Failures keep the stored session, tell sign-in-required from transient
// failures and leak neither tokens nor the IdP's description.
func TestRenewProfileFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		code      string
		refresh   string // the IdP's accepted token; "" = revoked
		signIn    bool
		transient bool
	}{
		{name: "revoked", refresh: "", signIn: true},
		{name: "interaction", status: 400, code: "interaction_required", refresh: "rt-0", signIn: true},
		{name: "unavailable", status: 503, refresh: "rt-0", transient: true},
		{name: "throttled", status: 429, refresh: "rt-0", transient: true},
		{name: "temporarily", status: 400, code: "temporarily_unavailable", refresh: "rt-0", transient: true},
		{name: "redirect", status: 302, refresh: "rt-0"},
		{name: "server error on 400", status: 400, code: "server_error", refresh: "rt-0", transient: true},
		{name: "unknown code", status: 400, code: "evil123", refresh: "rt-0", signIn: true},
		{name: "unknown code 401", status: 401, code: "evilCode", refresh: "rt-0", signIn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := withProfileConfig(t, renewConfig("https://novacloud.a.example", "old-at", "rt-0", time.Now().Add(-time.Hour)))
			before, _ := os.ReadFile(file)
			idp := &entratest.IdP{Tenant: testTenant, ClientID: testClient, Status: tc.status, ErrorCode: tc.code}
			if tc.refresh != "" {
				idp.AllowRefresh(tc.refresh)
			}
			_, err := RenewProfile(context.Background(), mustLoad(t, "c"), idp)
			if err == nil {
				t.Fatal("renewed")
			}
			if errors.Is(err, ErrSignInRequired) != tc.signIn || errors.Is(err, ErrRenewalUnavailable) != tc.transient {
				t.Errorf("classification: %v", err)
			}
			if tc.signIn && !strings.Contains(err.Error(), "run 'nova login --profile c'") {
				t.Errorf("no sign-in guidance: %v", err)
			}
			for _, secret := range []string{"rt-0", "old-at", "secret-description", "evil"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error leaks %q: %v", secret, err)
				}
			}
			if len(idp.Requests) != 1 {
				t.Errorf("requests %v (redirects must not be followed)", idp.Requests)
			}
			if after, _ := os.ReadFile(file); string(after) != string(before) {
				t.Errorf("config changed:\n%s", after)
			}
		})
	}
}

// A 200 whose fields don't have their types is no token: the stored session,
// including its refresh token, stays as it is.
func TestRenewProfileMalformedSuccess(t *testing.T) {
	for name, body := range map[string]string{
		"numeric refresh token":     `{"access_token":"new-at","token_type":"Bearer","expires_in":3600,"refresh_token":12345}`,
		"null refresh token":        `{"access_token":"new-at","token_type":"Bearer","expires_in":3600,"refresh_token":null}`,
		"empty refresh token":       `{"access_token":"new-at","token_type":"Bearer","expires_in":3600,"refresh_token":""}`,
		"numeric access token":      `{"access_token":1,"token_type":"Bearer","expires_in":3600}`,
		"string expiry":             `{"access_token":"new-at","token_type":"Bearer","expires_in":"3600"}`,
		"no token type":             `{"access_token":"new-at","expires_in":3600}`,
		"not an object":             `["new-at"]`,
		"expiry overflows duration": `{"access_token":"new-at","token_type":"Bearer","expires_in":9223372037}`,
		"expiry max int64":          `{"access_token":"new-at","token_type":"Bearer","expires_in":9223372036854775807}`,
	} {
		t.Run(name, func(t *testing.T) {
			file := withProfileConfig(t, renewConfig("https://novacloud.a.example", "old-at", "rt-0", time.Now().Add(-time.Hour)))
			before, _ := os.ReadFile(file)
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			_, err := RenewProfile(context.Background(), mustLoad(t, "c"), rt)
			if !errors.Is(err, ErrRenewalUnavailable) || strings.Contains(err.Error(), "new-at") || strings.Contains(err.Error(), "12345") {
				t.Fatal(err)
			}
			if after, _ := os.ReadFile(file); string(after) != string(before) {
				t.Errorf("config changed:\n%s", after)
			}
		})
	}
}

func TestRenewProfileUnreachable(t *testing.T) {
	withProfileConfig(t, renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(-time.Hour)))
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("dial rt-0") })
	_, err := RenewProfile(context.Background(), mustLoad(t, "c"), rt)
	if !errors.Is(err, ErrRenewalUnavailable) || errors.Is(err, ErrSignInRequired) || strings.Contains(err.Error(), "rt-0") {
		t.Fatal(err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Without a usable stored session nothing is sent: the user must sign in.
func TestRenewProfileNeedsSignInWithoutRequest(t *testing.T) {
	base := renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(-time.Hour))
	for name, cfg := range map[string]string{
		"no refresh token": strings.Replace(base, "refresh-token: rt-0", "refresh-token: \"\"", 1),
		"tenant":           strings.Replace(base, "tenant-id: "+testTenant, "tenant-id: evil.example/x", 1),
		"client":           strings.Replace(base, "client-id: "+testClient, "client-id: x", 1),
		"origin":           strings.ReplaceAll(base, "https://novacloud.a.example", "http://novacloud.a.example"),
		"scopes":           strings.Replace(base, fmt.Sprintf("scopes: [%q]", testScope), "scopes: []", 1),
		"identity only":    strings.Replace(base, fmt.Sprintf("scopes: [%q]", testScope), "scopes: [openid, offline_access]", 1),
		"bare scope":       strings.Replace(base, fmt.Sprintf("scopes: [%q]", testScope), "scopes: [User.Read]", 1),
		"graph":            strings.Replace(base, fmt.Sprintf("scopes: [%q]", testScope), "scopes: [\"https://graph.microsoft.com/User.Read\"]", 1),
		"graph guid":       strings.Replace(base, fmt.Sprintf("scopes: [%q]", testScope), "scopes: [\"00000003-0000-0000-c000-000000000000/User.Read\"]", 1),
		".default":         strings.Replace(base, fmt.Sprintf("scopes: [%q]", testScope), "scopes: [\"api://nova-portal/.default\"]", 1),
		"two resources":    strings.Replace(base, fmt.Sprintf("scopes: [%q]", testScope), fmt.Sprintf("scopes: [%q, \"api://other/X\"]", testScope), 1),
	} {
		t.Run(name, func(t *testing.T) {
			withProfileConfig(t, cfg)
			idp := newIdP("rt-0")
			_, err := RenewProfile(context.Background(), mustLoad(t, "c"), idp)
			if !errors.Is(err, ErrSignInRequired) || len(idp.Requests) != 0 {
				t.Fatalf("%v %v", err, idp.Requests)
			}
		})
	}
	withProfileConfig(t, base)
	gone := mustLoad(t, "c")
	gone.Name = "gone"
	if _, err := RenewProfile(context.Background(), gone, newIdP("rt-0")); !errors.Is(err, ErrSignInRequired) {
		t.Fatal(err)
	}
}

// The file's profile was rebound by another process: no renewal, no token.
func TestRenewProfileRefusesRebound(t *testing.T) {
	file := withProfileConfig(t, renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(-time.Hour)))
	p := mustLoad(t, "c")
	if err := os.WriteFile(file, []byte(renewConfig("https://novacloud.b.example", "at", "rt-0", time.Now().Add(-time.Hour))), 0o600); err != nil {
		t.Fatal(err)
	}
	idp := newIdP("rt-0")
	if _, err := RenewProfile(context.Background(), p, idp); !errors.Is(err, ErrProfileRetarget) || len(idp.Requests) != 0 {
		t.Fatalf("%v %v", err, idp.Requests)
	}
}

// Concurrent callers renew once: the rotated refresh token is never redeemed twice.
func TestRenewProfileConcurrent(t *testing.T) {
	withProfileConfig(t, renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(-time.Hour)))
	idp := newIdP("rt-0")
	stale := mustLoad(t, "c")
	var wg sync.WaitGroup
	errs := make([]error, 8)
	got := make([]string, 8)
	for i := range errs {
		wg.Go(func() {
			p, err := RenewProfile(context.Background(), stale, idp)
			errs[i], got[i] = err, p.Token.AccessToken
		})
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || got[i] != "test-access-token-1" {
			t.Errorf("caller %d: %v %q", i, errs[i], got[i])
		}
	}
	if idp.Refreshes != 1 {
		t.Errorf("%d refreshes", idp.Refreshes)
	}
}

// Processes sharing the config renew once: each one's IdP would accept the
// old refresh token, so only the config lock prevents a second redemption.
func TestRenewProfileAcrossProcesses(t *testing.T) {
	if os.Getenv("NOVA_RENEW_HELPER") != "" {
		viper.Reset()
		viper.SetConfigFile(os.Getenv("NOVA_RENEW_HELPER"))
		if err := viper.ReadInConfig(); err != nil {
			t.Fatal(err)
		}
		idp := newIdP("rt-0")
		if _, err := RenewProfile(context.Background(), mustLoad(t, "c"), idp); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("REFRESHES=%d\n", idp.Refreshes)
		return
	}
	file := withProfileConfig(t, renewConfig("https://novacloud.a.example", "at", "rt-0", time.Now().Add(-time.Hour)))
	var wg sync.WaitGroup
	out := make([]string, 4)
	errs := make([]error, 4)
	for i := range out {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^TestRenewProfileAcrossProcesses$", "-test.count=1")
			cmd.Env = append(os.Environ(), "NOVA_RENEW_HELPER="+file)
			b, err := cmd.Output()
			out[i], errs[i] = string(b), err
		})
	}
	wg.Wait()
	total := 0
	for i := range out {
		if errs[i] != nil {
			t.Fatalf("process %d: %v\n%s", i, errs[i], out[i])
		}
		switch {
		case strings.Contains(out[i], "REFRESHES=1"):
			total++
		case !strings.Contains(out[i], "REFRESHES=0"):
			t.Fatalf("process %d: %s", i, out[i])
		}
	}
	if total != 1 {
		t.Errorf("%d processes renewed", total)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "refresh-token: test-refresh-token-1") {
		t.Errorf("config:\n%s", b)
	}
}
