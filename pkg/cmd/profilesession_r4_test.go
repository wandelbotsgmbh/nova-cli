package cmd

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/wandelbotsgmbh/nova-cli/pkg/httpx"
	"github.com/wandelbotsgmbh/nova-cli/pkg/instances"
	"github.com/wandelbotsgmbh/nova-cli/pkg/mcp/novaapi"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
)

// IC-1551 R4 finding 1: nova mcp's redirect check reads the config while a
// concurrent call renews the profile login (which reloads it); run with -race.
func TestMCPRedirectCheckConcurrentWithRenewal(t *testing.T) {
	withConfig(t, boundConfig(t, ""))
	idp := newRenewingIdP()
	withFakeNet(t, idp)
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
	via := []*http.Request{{URL: mustURL(t, "https://"+legacyHost+"/x")}}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 33)
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://c1.wb.wandelbots.io/api/v2/cells", nil)
		if err := m.auth(ctx, req); err != nil {
			errs <- err
		}
	}()
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			err := m.checkRedirect(&http.Request{URL: mustURL(t, "https://c1.wb.wandelbots.io/x")}, via)
			if !errors.Is(err, http.ErrUseLastResponse) {
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if idp.Refreshes != 1 {
		t.Errorf("refreshes: %d, want the renewal to have run", idp.Refreshes)
	}
}

// IC-1551 R4 finding 2: prune keeps an entry another process replaced
// meanwhile with the same name and remote id of another deployment.
func TestPruneKeepsSameIDReplacementOfOtherProfile(t *testing.T) {
	withConfig(t, strings.Replace(sessionConfig(""), "profiles:\n", `  - name: g9
    kind: cloud
    profile: wb
    id: g9
    host: g9.wb.wandelbots.io
profiles:
`, 1))
	withFakeNet(t, newRenewingIdP()) // the wb Portal lists only c1: g9 is gone
	old := afterPruneConfirm
	t.Cleanup(func() { afterPruneConfirm = old })
	afterPruneConfirm = func() {
		// another session: same name, same id, another customer cloud
		r, err := loadRegistry()
		if err != nil {
			t.Fatal(err)
		}
		for n := range r.Instances {
			if r.Instances[n].Name == "g9" {
				r.Instances[n].Profile, r.Instances[n].Host = "eu", "g9.eu.wandelbots.io"
			}
		}
		if err := saveRegistry(r); err != nil {
			t.Fatal(err)
		}
	}
	_, errOut, err := runWithConfig(t, "instance", "prune")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if !strings.Contains(errOut, `keeping "g9": it was changed meanwhile`) {
		t.Errorf("stderr: %s", errOut)
	}
	r, err := loadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if i, ok := r.Get("g9"); !ok || i.Profile != "eu" {
		t.Errorf("replacement touched: %+v %v", i, ok)
	}
}

// IC-1551 R4 finding 3: an explicit empty or blank --profile fails before
// any target, default profile, NOVA_PROFILE or legacy login is used.
func TestBlankProfileFlagFailsEarly(t *testing.T) {
	for name, args := range map[string][]string{
		"instance list --cloud": {"--profile", "", "instance", "list", "--cloud"},
		"blank":                 {"--profile", "  ", "instance", "list", "--cloud"},
		"equals":                {"--profile=", "instance", "list"},
		"login token":           {"--profile", "", "login", "token"},
		"registry command":      {"--profile", "", "instance", "select", "legacy"},
	} {
		t.Run(name, func(t *testing.T) {
			path := withConfig(t, sessionConfig("  default:\n    cloud-url: "+wbCloud+"\n"))
			t.Setenv(oauth.ProfileEnvVar, "wb")
			t.Setenv(instances.EnvVar, "no-such-instance")
			f := withFakeNet(t, newRenewingIdP())
			before, _ := os.ReadFile(path)
			_, _, err := runWithConfig(t, args...)
			if err == nil || err.Error() != "--profile must not be empty" {
				t.Fatalf("err = %v", err)
			}
			if r := f.requests(); len(r) != 0 {
				t.Errorf("requests: %+v", r)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("config changed")
			}
		})
	}
}

// Control: an empty NOVA_PROFILE stays unset (legacy listing as before).
func TestEmptyProfileEnvIsUnset(t *testing.T) {
	withConfig(t, sessionConfig(""))
	t.Setenv(oauth.ProfileEnvVar, "")
	f := withFakeNet(t, newRenewingIdP())
	if _, errOut, err := runWithConfig(t, "instance", "list", "--cloud"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	legacy := false
	for _, r := range f.requests() {
		legacy = legacy || r.host == legacyPortal
	}
	if !legacy {
		t.Error("legacy Portal not asked")
	}
}
