package cmd

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/wandelbotsgmbh/nova-cli/pkg/clouddiscovery"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth/entratest"
)

const (
	tTenant = "11111111-2222-3333-4444-555555555555"
	tClient = "66666666-7777-8888-9999-000000000000"
	tScope  = "api://nova-portal/Portal.Access"
)

type profileLoginFake struct {
	idp        *entratest.IdP
	discovered []string
}

// fakeCustomerCloud replaces discovery (any novacloud.<domain> publishes the
// given CLI block) and Entra (local test IdP, browser that signs in at once).
func fakeCustomerCloud(t *testing.T, cli *clouddiscovery.CLIBlock) *profileLoginFake {
	t.Helper()
	f := &profileLoginFake{idp: &entratest.IdP{Tenant: tTenant, ClientID: tClient}}
	origD, origI := discoverCloud, entraInteraction
	discoverCloud = func(_ context.Context, u string) (*clouddiscovery.Result, error) {
		cloud, portal, err := clouddiscovery.Endpoints(u)
		if err != nil {
			return nil, err
		}
		f.discovered = append(f.discovered, cloud)
		return &clouddiscovery.Result{CloudURL: cloud, PortalAPIURL: portal, AuthMethod: "entra",
			Entra: &clouddiscovery.Entra{TenantID: tTenant, ClientID: "web-client", CLI: cli}}, nil
	}
	entraInteraction = func(cmd *cobra.Command) oauth.Interaction {
		return oauth.Interaction{
			Out: cmd.ErrOrStderr(), Browser: true, Client: oauth.EntraClient(f.idp),
			OpenBrowser: func(authURL string) error {
				go func() {
					cb, err := f.idp.Authorize(authURL)
					if err != nil {
						t.Error(err)
						return
					}
					if resp, err := http.Get(cb); err == nil {
						resp.Body.Close()
					}
				}()
				return nil
			},
		}
	}
	t.Cleanup(func() { discoverCloud, entraInteraction = origD, origI })
	return f
}

func cliBlock() *clouddiscovery.CLIBlock {
	return &clouddiscovery.CLIBlock{ClientID: tClient, Flows: []string{"pkce", "device_code"}, Scopes: []string{tScope}}
}

const legacyLogin = "default-env: prod\ntoken:\n  token:\n    access_token: legacy-at\n  authEnvironment: prod\n"

func TestProfileLoginEndToEnd(t *testing.T) {
	path := withConfig(t, legacyLogin)
	f := fakeCustomerCloud(t, cliBlock())
	legacy := fakePortalLogin(t)

	_, stderr, err := runWithConfig(t, "login", "--cloud-url", "https://novacloud.customer.example")
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if len(*legacy) != 0 {
		t.Error("the portal.wandelbots.io login ran")
	}
	issued := f.idp.Issued[0]
	cfg := readConfig(t, path)
	if !strings.Contains(cfg, "legacy-at") || !strings.Contains(cfg, "cloud-url: https://novacloud.customer.example") {
		t.Errorf("config:\n%s", cfg)
	}
	if strings.Contains(stderr, issued) || !strings.Contains(stderr, "profile default") {
		t.Errorf("stderr:\n%s", stderr)
	}

	// config view names the profile but never its token
	for _, args := range [][]string{{"config", "view"}, {"config", "view", "-o", "json"}} {
		out, errOut, err := runWithConfig(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out+errOut, issued) || strings.Contains(out+errOut, "test-refresh") || !strings.Contains(out, "novacloud.customer.example") {
			t.Errorf("%v:\n%s\n%s", args, out, errOut)
		}
	}

	// the stored login authenticates requests to the simulated Portal API, and only there
	var seen []string
	portal := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Host+" "+r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer "+issued {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer portal.Close()
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // test server only
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, portal.Listener.Addr().String())
		},
	}}
	p, err := oauth.LoadProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", "https://api.portal.customer.example/v1/instances", nil)
	if err := p.AuthorizeRequest(req); err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("simulated portal answered %d", resp.StatusCode)
	}
	// negative controls: no token to other deployments or the Wandelbots portal
	for _, u := range []string{"https://api.portal.other.example/v1/instances", "https://portal.wandelbots.io/v1/instances"} {
		req, _ := http.NewRequest("GET", u, nil)
		if err := p.AuthorizeRequest(req); !errors.Is(err, oauth.ErrForeignHost) {
			t.Errorf("%s: %v", u, err)
		}
	}
	// and the legacy portal auth never sends the profile token
	req, _ = http.NewRequest("GET", "https://portal.wandelbots.io/v1/instances", nil)
	oauth.SetActiveEnvironment(oauth.AuthProd)
	_ = oauth.SetAuthForRequest(req)
	if strings.Contains(req.Header.Get("Authorization"), issued) {
		t.Error("legacy auth sent the profile token")
	}
	if len(seen) != 1 || seen[0] != "api.portal.customer.example Bearer "+issued {
		t.Errorf("portal saw %v", seen)
	}
}

func TestProfilePrecedence(t *testing.T) {
	path := withConfig(t, "")
	fakeCustomerCloud(t, cliBlock())
	t.Setenv(oauth.ProfileEnvVar, "fromenv")
	mustRun(t, "login", "--cloud-url", "https://novacloud.a.example")
	mustRun(t, "login", "--cloud-url", "https://novacloud.b.example", "--profile", "fromflag")
	cfg := readConfig(t, path)
	for _, want := range []string{"fromenv:", "fromflag:", "novacloud.a.example", "novacloud.b.example"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("missing %q:\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "\n    default:") {
		t.Errorf("default profile written:\n%s", cfg)
	}
	// re-login without --cloud-url uses the profile's own NOVA Cloud
	f := fakeCustomerCloud(t, cliBlock())
	mustRun(t, "login")
	if len(f.discovered) != 1 || f.discovered[0] != "https://novacloud.a.example" {
		t.Errorf("discovered %v", f.discovered)
	}
}

func TestProfileLoginFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		config, novaEnv, novaProfile string
		cli                          *clouddiscovery.CLIBlock
		args                         []string
		want                         string
	}{
		"retarget":          {"profiles:\n  default:\n    cloud-url: https://novacloud.a.example\n", "", "", cliBlock(), []string{"--cloud-url", "https://novacloud.b.example"}, "bound to"},
		"with --env":        {"", "", "", cliBlock(), []string{"--cloud-url", "https://novacloud.a.example", "--env", "dev"}, "can't be combined"},
		"with --token":      {"", "", "", cliBlock(), []string{"--profile", "x", "--token", "t"}, "can't be combined"},
		"with NOVA_ENV":     {"", "stg", "", cliBlock(), []string{"--cloud-url", "https://novacloud.a.example"}, "can't be combined"},
		"unknown --profile": {legacyLogin, "", "", cliBlock(), []string{"--profile", "x"}, "no such profile"},
		"unknown env prof":  {legacyLogin, "", "x", cliBlock(), nil, "no such profile"},
		"bad name":          {"", "", "", cliBlock(), []string{"--profile", "A.b", "--cloud-url", "https://novacloud.a.example"}, "invalid profile name"},
		"no cli block":      {"", "", "", nil, []string{"--cloud-url", "https://novacloud.a.example"}, "data.entra.cli"},
		"bad url":           {"", "", "", cliBlock(), []string{"--cloud-url", "https://portal.wandelbots.io"}, "invalid NOVA Cloud address"},
	} {
		t.Run(name, func(t *testing.T) {
			path := withConfig(t, tc.config)
			t.Setenv(envVarName, tc.novaEnv)
			t.Setenv(oauth.ProfileEnvVar, tc.novaProfile)
			f := fakeCustomerCloud(t, tc.cli)
			legacy := fakePortalLogin(t)
			_, _, err := runWithConfig(t, append([]string{"login"}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(*legacy) != 0 || len(f.idp.Requests) != 0 {
				t.Errorf("legacy logins %v, IdP requests %v", *legacy, f.idp.Requests)
			}
			if readConfig(t, path) != tc.config {
				t.Errorf("config changed:\n%s", readConfig(t, path))
			}
		})
	}
}

// Explicit empty selectors fail instead of falling back to the portal login.
func TestProfileLoginRejectsEmptySelectors(t *testing.T) {
	for _, args := range [][]string{{"--cloud-url", ""}, {"--profile", ""}, {"--profile", " "}, {"--cloud-url="}} {
		withConfig(t, legacyLogin)
		f := fakeCustomerCloud(t, cliBlock())
		legacy := fakePortalLogin(t)
		_, _, err := runWithConfig(t, append([]string{"login"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "must not be empty") {
			t.Errorf("%v: err = %v", args, err)
		}
		if len(*legacy) != 0 || len(f.idp.Requests) != 0 || len(f.discovered) != 0 {
			t.Errorf("%v: legacy logins %v, IdP requests %v", args, *legacy, f.idp.Requests)
		}
	}
}
