package oauth

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// IC-1551 R3 finding 1: a legacy request to a parent host that redirects into
// a configured profile's destination is not followed (net/http would keep its
// Authorization header there); other legacy redirects still are.
func TestLegacyRedirectIntoProfileNotFollowed(t *testing.T) {
	r2Config(t, sessionCloud, "https://api.portal.wb.wandelbots.io")
	var mu sync.Mutex
	got := map[string]string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got[r.Host] = r.Header.Get("Authorization")
		mu.Unlock()
		switch r.Host {
		case "wandelbots.io":
			http.Redirect(w, r, "https://c1.wb.wandelbots.io/x", http.StatusFound)
		case "a.wandelbots.io":
			http.Redirect(w, r, "https://b.a.wandelbots.io/x", http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // local test server only
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
	for name, policy := range map[string]func(*http.Request, []*http.Request) error{
		"NoRedirectIntoProfile": NoRedirectIntoProfile, "NoProfileRedirect": NoProfileRedirect,
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			clear(got)
			mu.Unlock()
			c := &http.Client{Transport: tr, CheckRedirect: policy}
			for _, u := range []string{"https://wandelbots.io/", "https://a.wandelbots.io/"} {
				req, _ := http.NewRequest(http.MethodGet, u, nil)
				req.Header.Set("Authorization", "Bearer legacy-at")
				resp, err := c.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			}
			mu.Lock()
			defer mu.Unlock()
			if a, ok := got["c1.wb.wandelbots.io"]; ok {
				t.Errorf("redirect into profile followed (auth %q)", a)
			}
			if got["b.a.wandelbots.io"] != "Bearer legacy-at" {
				t.Errorf("unrelated legacy redirect changed: %v", got)
			}
		})
	}
}

// IC-1551 R3 finding 3: profiles.<name>: null (or a non-map profiles) is
// configured, i.e. malformed, not absent.
func TestProfileConfiguredNull(t *testing.T) {
	for cfg, want := range map[string]bool{
		"profiles:\n  default: null\n":            true,
		"profiles:\n  default: ~\n":               true,
		"profiles:\n  Default:\n":                 true,
		"profiles: 5\n":                           true,
		"profiles:\n  other:\n    cloud-url: x\n": false,
		"profiles: null\n":                        false,
		"editor: vi\n":                            false,
	} {
		withProfileConfig(t, cfg)
		if got := ProfileConfigured(DefaultProfile); got != want {
			t.Errorf("%q: configured = %v", cfg, got)
		}
		if _, err := LoadProfile(DefaultProfile); err == nil {
			t.Errorf("%q: loaded", cfg)
		} else if !errors.Is(err, ErrNoProfile) {
			t.Logf("%q: %v", cfg, err)
		}
	}
}
