package cmd

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/httpx"
	"github.com/wandelbotsgmbh/nova-cli/pkg/mcp/novaapi"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
)

// IC-1551 R6 finding 1: a profile with a valid (unexpired) token, added by
// another terminal while nova mcp runs on a legacy instance, is consulted
// fresh: legacy bearer and basic auth never go to its domains, legacy
// redirects never follow into them, no renewal is triggered; switching to it
// works with its token as is. Not relying on an expired token.
func TestMCPLegacyExcludesProfileAddedExternally(t *testing.T) {
	full := boundConfig(t, "")
	full = strings.Replace(full, "access-token: expired-at", "access-token: test-access-token-fresh", 1)
	full = strings.Replace(full, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Hour).UTC().Format(time.RFC3339), 1)
	if !strings.Contains(full, "test-access-token-fresh") {
		t.Fatal("fixture")
	}
	path := withConfig(t, full[:strings.Index(full, "  - name: c1")])
	idp := newRenewingIdP()
	f := withFakeNet(t, idp)
	mustRun(t, "config", "view")

	m := &mcpSession{current: "legacy"}
	m.client = novaapi.NewClient("https://"+legacyHost+"/api/v2", httpx.Client(), m.auth, nil)
	m.client.SwitchTarget(novaapi.Target{BaseURL: "https://" + legacyHost + "/api/v2", Env: "prod"})

	// another terminal: nova login --profile wb, instance add c1
	if err := os.WriteFile(path, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}

	pinned := m.client.Pin(context.Background())
	legacyRedirectClient := &http.Client{Transport: http.DefaultTransport, CheckRedirect: m.checkRedirect}
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// legacy pinned request to its own host: still authorized
			req, _ := http.NewRequestWithContext(pinned, http.MethodGet, "https://"+legacyHost+"/api/v2/cells", nil)
			if err := m.auth(req.Context(), req); err != nil || req.Header.Get("Authorization") == "" {
				errs <- "legacy host lost auth"
			}
			// legacy pinned request into the new profile's domains: refused, bare
			for _, h := range []string{"c1.wb.wandelbots.io", wbPortal, "novacloud.wb.wandelbots.io"} {
				req, _ := http.NewRequestWithContext(pinned, http.MethodGet, "https://"+h+"/api/v2/cells", nil)
				if err := m.auth(req.Context(), req); !errors.Is(err, oauth.ErrForeignHost) {
					errs <- "not refused: " + h
				}
				if req.Header.Get("Authorization") != "" {
					errs <- "credentials set for " + h
				}
			}
			// a legacy redirect into the profile's domain is not followed
			r, _ := http.NewRequest(http.MethodGet, "https://c1.wb.wandelbots.io/x", nil)
			v, _ := http.NewRequest(http.MethodGet, "https://"+legacyHost+"/x", nil)
			if err := m.checkRedirect(r, []*http.Request{v}); !errors.Is(err, http.ErrUseLastResponse) {
				errs <- "redirect into profile followed"
			}
		}()
	}
	f.mu.Lock()
	f.legacyRedirect = "https://c1.wb.wandelbots.io/api/v2/cells"
	f.mu.Unlock()
	req, _ := http.NewRequestWithContext(pinned, http.MethodGet, "https://"+legacyPortal+"/v1/instances", nil)
	req.Header.Set("Authorization", "Bearer legacy-at")
	resp, err := legacyRedirectClient.Do(req)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("redirect status %d", resp.StatusCode)
	}

	// switching to the new profile's instance uses its valid token, no renewal
	if _, err := m.Use("c1"); err != nil {
		t.Fatalf("use c1: %v", err)
	}
	ctx := m.client.Pin(context.Background())
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "https://c1.wb.wandelbots.io/api/v2/cells", nil)
	if err := m.auth(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer test-access-token-fresh" {
		t.Errorf("Authorization is not the profile token")
	}
	checkIsolation(t, f)
	for _, r := range f.requests() {
		if strings.HasSuffix(r.host, ".wb.wandelbots.io") && r.auth != "" && !strings.HasPrefix(r.auth, "Bearer test-access-token-") {
			t.Errorf("legacy credentials sent to %s", r.host)
		}
	}
	if idp.Refreshes != 0 {
		t.Errorf("refreshes: %d", idp.Refreshes)
	}
}
