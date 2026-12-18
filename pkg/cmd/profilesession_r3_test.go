package cmd

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// euProfile: a profile whose cluster domain is nested below the legacy Portal
// host, so net/http would keep the legacy Authorization header on a redirect.
const euProfile = `  eu:
    cloud-url: https://novacloud.eu.api.portal.wandelbots.io
    portal-api-url: https://api.portal.eu.api.portal.wandelbots.io
    tenant-id: ` + tTenant + `
    client-id: ` + tClient + `
    scopes: [` + tScope + `]
`

// IC-1551 R3 finding 1: the legacy Portal client doesn't follow a redirect
// into a configured profile's (nested) domain with the legacy login.
func TestLegacyPortalRedirectIntoProfileNotFollowed(t *testing.T) {
	withConfig(t, sessionConfig(euProfile))
	f := withFakeNet(t, newRenewingIdP())
	f.legacyRedirect = "https://api.portal.eu.api.portal.wandelbots.io/v1/instances"
	_, _, _ = runWithConfig(t, "instance", "list", "--cloud")
	var legacyAsked bool
	for _, r := range f.requests() {
		legacyAsked = legacyAsked || r.host == legacyPortal
		if strings.HasSuffix(r.host, "eu.api.portal.wandelbots.io") {
			t.Errorf("redirect into profile followed: %+v", r)
		}
	}
	if !legacyAsked {
		t.Fatal("legacy Portal not asked")
	}
}

// IC-1551 R3 finding 1 for nova mcp: a legacy-pinned request is not redirected
// into a profile's domain; unrelated legacy redirects keep the default policy.
func TestMCPLegacyRedirectIntoProfileRefused(t *testing.T) {
	withConfig(t, boundConfig(t, ""))
	withFakeNet(t, newRenewingIdP())
	mustRun(t, "config", "view")
	m := &mcpSession{current: "legacy"}
	via := []*http.Request{{URL: mustURL(t, "https://wandelbots.io/x")}}
	if err := m.checkRedirect(&http.Request{URL: mustURL(t, "https://c1.wb.wandelbots.io/x")}, via); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("into profile: %v", err)
	}
	if err := m.checkRedirect(&http.Request{URL: mustURL(t, "https://b.a.wandelbots.io/x")}, via); err != nil {
		t.Errorf("unrelated: %v", err)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req.URL
}

// IC-1551 R3 finding 3: profiles: {default: null} is configured but malformed:
// unbound cloud operations fail and never fall back to the portal login.
func TestNullDefaultProfileFails(t *testing.T) {
	withConfig(t, sessionConfig("  default: null\n"))
	f := withFakeNet(t, newRenewingIdP())
	_, _, err := runWithConfig(t, "instance", "list", "--cloud")
	if err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("err = %v", err)
	}
	for _, r := range f.requests() {
		if r.host == legacyPortal {
			t.Errorf("fell back to the portal login: %+v", r)
		}
	}
}

// IC-1551 R3 finding 4: named operations validate --profile against the entry
// they name, not the unrelated current one; true conflicts still fail.
func TestNamedOperationsValidateNamedEntry(t *testing.T) {
	cfg := strings.Replace(sessionConfig(""), "profiles:\n", `  - name: c1
    kind: cloud
    profile: wb
    id: c1
    host: https://c1.wb.wandelbots.io
profiles:
`, 1) // current-instance: legacy (portal.wandelbots.io)
	withConfig(t, cfg)
	f := withFakeNet(t, newRenewingIdP())
	f.wbInstances = []map[string]any{{"instance_id": "c1", "host": "c1.wb.wandelbots.io", "status": "running", "expires_at": time.Now().Add(10 * time.Minute).Unix()}}

	for _, args := range [][]string{
		{"--profile", "wb", "instance", "extend", "c1"},
		{"--profile", "wb", "instance", "info", "c1", "--host"},
		{"--profile", "wb", "instance", "keep-alive", "c1", "--", "true"},
	} {
		if _, stderr, err := runWithConfig(t, args...); err != nil {
			t.Errorf("%v: %v\n%s", args, err, stderr)
		}
	}
	for _, args := range [][]string{
		{"--profile", "wb", "instance", "extend", "legacy"},
		{"--profile", "wb", "instance", "start", "legacy"},
		{"--profile", "wb", "instance", "stop", "legacy"},
		{"--profile", "wb", "instance", "info", "legacy"},
		{"--env", "prod", "instance", "extend", "c1"},
		{"--profile", "wb", "--env", "prod", "instance", "info", "c1"},
	} {
		if _, _, err := runWithConfig(t, args...); err == nil {
			t.Errorf("%v: no conflict reported", args)
		}
	}
	// without a name the current entry is still validated
	if _, _, err := runWithConfig(t, "--profile", "wb", "instance", "extend"); err == nil {
		t.Error("current entry not validated")
	}
	checkIsolation(t, f)
}
