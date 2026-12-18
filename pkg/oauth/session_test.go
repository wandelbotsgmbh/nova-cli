package oauth

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"
)

const sessionCloud = "https://novacloud.wb.wandelbots.io"

func sessionProfile(t *testing.T) Profile {
	t.Helper()
	withProfileConfig(t, `token:
  authenvironment: prod
  oauth2token:
    accesstoken: legacy-at
profiles:
  wb:
    cloud-url: `+sessionCloud+`
    portal-api-url: https://api.portal.wb.wandelbots.io
    tenant-id: `+testTenant+`
    client-id: `+testClient+`
    scopes: [`+testScope+`]
    token:
      access-token: old-at
      refresh-token: rt-0
      token-type: Bearer
      expiry: `+time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)+`
`)
	t.Cleanup(func() { SetActiveSession(nil) })
	return mustLoad(t, "wb")
}

func TestInstanceHostname(t *testing.T) {
	p := Profile{Name: "wb", CloudURL: sessionCloud}
	for host, want := range map[string]string{
		"c1.wb.wandelbots.io":             "c1.wb.wandelbots.io",
		"https://C1.wb.wandelbots.io/":    "c1.wb.wandelbots.io",
		"https://c1.wb.wandelbots.io:443": "c1.wb.wandelbots.io",
	} {
		if got, err := p.InstanceHostname(host); err != nil || got != want {
			t.Errorf("%q: %q %v", host, got, err)
		}
	}
	for _, host := range []string{
		"wb.wandelbots.io", "evilwb.wandelbots.io", "c1.wandelbots.io", "c1.wb.wandelbots.io.evil.example",
		"http://c1.wb.wandelbots.io", "https://u:p@c1.wb.wandelbots.io", "https://c1.wb.wandelbots.io:8443",
		"https://c1.wb.wandelbots.io/api", "https://c1.wb.wandelbots.io?x=1", "10.0.0.1", "",
	} {
		if _, err := p.InstanceHostname(host); !errors.Is(err, ErrUntrustedHost) {
			t.Errorf("%q accepted: %v", host, err)
		}
	}
}

// While a profile session is active, the portal login is never handed out;
// the legacy *.wandelbots.io rule never covers a profile's hosts.
func TestProfileSessionIsolatesLogins(t *testing.T) {
	p := sessionProfile(t)
	for host, want := range map[string]bool{
		"api.portal.wandelbots.io":    true,
		"x.instance.wandelbots.io":    true,
		"api.portal.wb.wandelbots.io": false,
		"novacloud.wb.wandelbots.io":  false,
		"c1.wb.wandelbots.io":         false,
	} {
		if SendsTokenTo(host) != want {
			t.Errorf("SendsTokenTo(%s) != %v", host, want)
		}
	}
	idp := newIdP("rt-0")
	s, err := NewProfileSession(p, idp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TrustInstanceHost("c1.wb.wandelbots.io"); err != nil {
		t.Fatal(err)
	}
	SetActiveSession(s)
	if _, err := LoadToken(); !errors.Is(err, ErrProfileSessionActive) {
		t.Errorf("LoadToken: %v", err)
	}

	// concurrent requests of the session renew once and all carry the renewed
	// token (SetAuthForRequest itself reads viper: callers serialize it, as mcp does)
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://c1.wb.wandelbots.io/api/v2/cells", nil)
			if err := s.Authorize(req); err != nil {
				t.Error(err)
			}
			got[i] = req.Header.Get("Authorization")
		}()
	}
	wg.Wait()
	for _, a := range got {
		if a != "Bearer test-access-token-1" {
			t.Errorf("auth %q", a)
		}
	}
	if idp.Refreshes != 1 {
		t.Errorf("refreshes: %d", idp.Refreshes)
	}
	// other hosts get no token at all, neither the profile's nor the portal login
	for _, u := range []string{"https://api.portal.wandelbots.io/v1/instances", "https://c2.wb.wandelbots.io/api", "http://c1.wb.wandelbots.io/api"} {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		err := SetAuthForRequest(req)
		if a := req.Header.Get("Authorization"); a != "" {
			t.Errorf("%s got %q (%v)", u, a, err)
		}
	}
	if err := RefreshTokenOrLogin("https://api.portal.wandelbots.io/"); err != nil {
		t.Errorf("RefreshTokenOrLogin for a foreign host: %v", err)
	}
}

func TestProfileSessionRejectsMalformedProfile(t *testing.T) {
	p := sessionProfile(t)
	p.TenantID = "../evil"
	if _, err := NewProfileSession(p, nil); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("err = %v", err)
	}
}
