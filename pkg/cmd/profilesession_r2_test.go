package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/httpx"
	"github.com/wandelbotsgmbh/nova-cli/pkg/mcp/novaapi"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
	"github.com/wandelbotsgmbh/nova-cli/pkg/portal"
)

// R2 finding 1 for nova mcp: a legacy-pinned call to a profile's destination
// carries neither basic auth nor the portal login; on-prem keeps basic auth.
func TestMCPLegacyPinnedNoCredentialsOnProfileHost(t *testing.T) {
	withConfig(t, boundConfig(t, ""))
	withFakeNet(t, newRenewingIdP())
	mustRun(t, "config", "view")
	oauth.SetActiveSession(nil)

	m := &mcpSession{current: "legacy"}
	m.client = novaapi.NewClient("https://c1.wb.wandelbots.io/api/v2", httpx.Client(), m.auth, nil)
	m.client.SwitchTarget(novaapi.Target{BaseURL: "https://c1.wb.wandelbots.io/api/v2", Env: "prod"})
	ctx := m.client.Pin(context.Background())
	for _, host := range []string{"c1.wb.wandelbots.io", wbPortal, "novacloud.wb.wandelbots.io"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/api/v2/cells", nil)
		if err := m.auth(ctx, req); !errors.Is(err, oauth.ErrForeignHost) {
			t.Errorf("%s: err = %v", host, err)
		}
		if a := req.Header.Get("Authorization"); a != "" {
			t.Errorf("%s: credential %q", host, a)
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://192.168.1.5/api/v2/cells", nil)
	if err := m.auth(ctx, req); err != nil {
		t.Fatal(err)
	}
	if u, _, ok := req.BasicAuth(); !ok || u != "basic-user" {
		t.Errorf("on-prem basic auth missing")
	}
}

// lifetimeAfterExtend extends fine but fails reading the new expiry.
type lifetimeAfterExtend struct {
	expires  time.Time
	extended bool
	err      error
}

func (f *lifetimeAfterExtend) lifetime() (lifetimeState, error) {
	if f.extended {
		return lifetimeState{}, f.err
	}
	return lifetimeState{running: true, status: string(portal.UserInstanceStatusRunning), expires: f.expires}, nil
}
func (f *lifetimeAfterExtend) extend() error { f.extended = true; return nil }

// R2 finding 3: sign-in required while reading the expiry back after an
// extension stops keep-alive before the child starts; transient failures retry.
func TestKeepAliveReadbackSignInRequiredIsTerminal(t *testing.T) {
	now := time.Now()
	marker := filepath.Join(t.TempDir(), "started")
	f := &lifetimeAfterExtend{expires: now.Add(time.Minute), err: fmt.Errorf("profile: %w", oauth.ErrSignInRequired)}
	k, _ := newTestKeeper(f, now)
	err := k.runWith(rootCmd, []string{"sh", "-c", "touch " + marker})
	if !errors.Is(err, oauth.ErrSignInRequired) || !f.extended {
		t.Fatalf("err = %v, extended %v", err, f.extended)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("child started")
	}

	tr := &lifetimeAfterExtend{expires: now.Add(time.Minute), err: fmt.Errorf("profile: %w", oauth.ErrRenewalUnavailable)}
	k, _ = newTestKeeper(tr, now)
	if d, err := k.check(); err != nil || d != keepAliveMinCheck {
		t.Errorf("transient: %v %v", d, err)
	}
}
