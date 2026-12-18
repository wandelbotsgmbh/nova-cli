package cmd

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/wandelbotsgmbh/nova-cli/pkg/httpx"
	"github.com/wandelbotsgmbh/nova-cli/pkg/mcp/novaapi"
)

// IC-1551 R5 finding 2: a profile and an entry bound to it, both added by
// another terminal while nova mcp runs, are listed and can be switched to; the
// request then carries that profile's login, only to its host.
func TestMCPUseProfileAddedExternally(t *testing.T) {
	full := strings.Replace(sessionConfig(""), "profiles:\n", `  - name: c1
    kind: cloud
    profile: wb
    id: c1
    host: https://c1.wb.wandelbots.io
profiles:
`, 1)
	path := withConfig(t, full[:strings.Index(full, "  - name: c1")])
	idp := newRenewingIdP()
	f := withFakeNet(t, idp)
	mustRun(t, "config", "view") // loads the config like a command does

	m := &mcpSession{current: "legacy"}
	m.client = novaapi.NewClient("https://"+legacyHost+"/api/v2", httpx.Client(), m.auth, nil)
	m.client.SwitchTarget(novaapi.Target{BaseURL: "https://" + legacyHost + "/api/v2", Env: "prod"})
	if _, err := m.Use("c1"); err == nil {
		t.Fatal("c1 usable before it exists")
	}

	// another terminal: nova login --profile wb, instance select c1
	if err := os.WriteFile(path, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 4 { // concurrent tool calls on the legacy target meanwhile
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := m.List(); err != nil {
				t.Error(err)
			}
			req, _ := http.NewRequestWithContext(m.client.Pin(context.Background()), http.MethodGet, "https://"+legacyHost+"/api/v2/cells", nil)
			_ = m.auth(req.Context(), req)
		}()
	}
	list, listErr := m.List()
	_, useErr := m.Use("c1")
	wg.Wait() // before any Fatal: the calls use the config dir
	found := false
	for _, i := range list {
		found = found || i.Name == "c1"
	}
	if listErr != nil || !found {
		t.Fatalf("c1 not listed: %+v %v", list, listErr)
	}
	if useErr != nil {
		t.Fatalf("use c1: %v", useErr)
	}

	ctx := m.client.Pin(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://c1.wb.wandelbots.io/api/v2/cells", nil)
	if err := m.auth(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer test-access-token-1" {
		t.Errorf("Authorization = %q", got)
	}
	resp, err := httpx.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d", resp.StatusCode)
	}
	checkIsolation(t, f)
	if idp.Refreshes != 1 {
		t.Errorf("refreshes: %d", idp.Refreshes)
	}
}
