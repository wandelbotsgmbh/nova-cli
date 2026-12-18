package oauth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

// R2 finding 1: without an active profile session, a configured profile's
// destinations get neither basic auth nor the portal login; on-prem hosts
// keep basic auth and portal instances the portal login.
func TestLegacyAuthSkipsProfileDestinations(t *testing.T) {
	keyring.MockInit()
	if err := keyring.Set("wandelbots_novacli_basic_auth", "basic-user", "basic-secret"); err != nil {
		t.Fatal(err)
	}
	r2Config(t, sessionCloud, "https://api.portal.wb.wandelbots.io")

	for _, host := range []string{
		"novacloud.wb.wandelbots.io", "api.portal.wb.wandelbots.io", "c1.wb.wandelbots.io",
		"C1.WB.wandelbots.io:443", "wb.wandelbots.io",
	} {
		req, _ := http.NewRequest(http.MethodGet, "https://"+host+"/api/v2/cells", nil)
		if err := SetAuthForRequest(req); !errors.Is(err, ErrForeignHost) {
			t.Errorf("%s: err = %v", host, err)
		}
		if a := req.Header.Get("Authorization"); a != "" {
			t.Errorf("%s: legacy credential %q", host, a)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, "http://192.168.1.5/api/v2/cells", nil)
	if err := SetAuthForRequest(req); err != nil || !strings.HasPrefix(req.Header.Get("Authorization"), "Basic ") {
		t.Errorf("on-prem: %v %q", err, req.Header.Get("Authorization"))
	}
	req, _ = http.NewRequest(http.MethodGet, "https://x.instance.wandelbots.io/api", nil)
	if err := SetAuthForRequest(req); err != nil || req.Header.Get("Authorization") != "Bearer legacy-at" {
		t.Errorf("portal instance: %v %q", err, req.Header.Get("Authorization"))
	}
}

// R2 finding 2: a stored Portal API (or NOVA Cloud) origin that is not the one
// discovery derives never starts a session nor is renewed.
func TestNonCanonicalOriginsRejected(t *testing.T) {
	for name, o := range map[string][2]string{
		"foreign portal":  {sessionCloud, "https://api.portal.evil.wandelbots.io"},
		"portal as cloud": {sessionCloud, sessionCloud},
		"other prefix":    {sessionCloud, "https://portal.wb.wandelbots.io"},
		"cloud no label":  {"https://wb.wandelbots.io", "https://api.portal.wandelbots.io"},
		"cloud slash":     {sessionCloud + "/", "https://api.portal.wb.wandelbots.io"},
	} {
		t.Run(name, func(t *testing.T) {
			r2Config(t, o[0], o[1])
			p := mustLoad(t, "wb")
			if _, err := NewProfileSession(p, nil); !errors.Is(err, ErrSignInRequired) {
				t.Errorf("session: %v", err)
			}
			rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Error("renewal request sent")
				return nil, errors.New("no")
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := RenewProfile(ctx, p, rt); !errors.Is(err, ErrSignInRequired) {
				t.Errorf("renew: %v", err)
			}
		})
	}
}

// r2Config: the legacy prod login, basic auth user and profile wb with the
// given origins and an expired token.
func r2Config(t *testing.T, cloud, portal string) {
	t.Helper()
	withProfileConfig(t, `basic_user: basic-user
token:
  authenvironment: prod
  oauth2token:
    accesstoken: legacy-at
profiles:
  wb:
    cloud-url: `+cloud+`
    portal-api-url: `+portal+`
    tenant-id: `+testTenant+`
    client-id: `+testClient+`
    scopes: [`+testScope+`]
    token:
      access-token: old-at
      refresh-token: rt-0
      token-type: Bearer
      expiry: `+time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)+`
`)
	SetActiveSession(nil)
	t.Cleanup(func() { SetActiveSession(nil) })
}
