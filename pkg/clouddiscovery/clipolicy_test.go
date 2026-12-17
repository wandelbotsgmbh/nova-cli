package clouddiscovery

import (
	"context"
	"errors"
	"testing"
)

const (
	tTenant = "11111111-2222-3333-4444-555555555555"
	tClient = "66666666-7777-8888-9999-000000000000"
)

func entraResult(cli *CLIBlock) *Result {
	return &Result{AuthMethod: AuthMethodEntra, Entra: &Entra{TenantID: tTenant, ClientID: "web-client", CLI: cli}}
}

func TestCLIPolicyValid(t *testing.T) {
	p, err := entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce", "device_code", "pkce"}, Scopes: []string{"openid", "api://nova/Portal.Access", "api://nova/Instances.Manage"}}).CLIPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if p.ClientID != tClient || len(p.Flows) != 2 || len(p.Scopes) != 2 || p.TenantID != tTenant {
		t.Errorf("%+v", p)
	}
	if _, err := entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"device_code"}, Scopes: []string{tClient + "/Portal.Access"}}).CLIPolicy(); err != nil {
		t.Errorf("GUID resource: %v", err)
	}
}

func TestCLIPolicyFailsClosed(t *testing.T) {
	ok := func() *CLIBlock {
		return &CLIBlock{ClientID: tClient, Flows: []string{"pkce"}, Scopes: []string{"api://nova/Portal.Access"}}
	}
	for name, tc := range map[string]struct {
		res  *Result
		want error
	}{
		"no entra":         {&Result{AuthMethod: "auth0"}, ErrNoCLIPolicy},
		"no cli block":     {entraResult(nil), ErrNoCLIPolicy},
		"tenant not guid":  {&Result{AuthMethod: AuthMethodEntra, Entra: &Entra{TenantID: "common", CLI: ok()}}, ErrInvalidCLIPolicy},
		"client not guid":  {entraResult(&CLIBlock{ClientID: "x", Flows: []string{"pkce"}, Scopes: ok().Scopes}), ErrInvalidCLIPolicy},
		"no flows":         {entraResult(&CLIBlock{ClientID: tClient, Scopes: ok().Scopes}), ErrInvalidCLIPolicy},
		"unknown flow":     {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"implicit"}, Scopes: ok().Scopes}), ErrInvalidCLIPolicy},
		"no scopes":        {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce"}}), ErrInvalidCLIPolicy},
		"identity only":    {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce"}, Scopes: []string{"openid", "offline_access"}}), ErrInvalidCLIPolicy},
		".default":         {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce"}, Scopes: []string{"api://nova/.default"}}), ErrInvalidCLIPolicy},
		"bare graph scope": {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce"}, Scopes: []string{"User.Read"}}), ErrInvalidCLIPolicy},
		"graph url":        {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce"}, Scopes: []string{"https://graph.microsoft.com/User.Read"}}), ErrInvalidCLIPolicy},
		"graph guid":       {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce"}, Scopes: []string{"00000003-0000-0000-c000-000000000000/User.Read"}}), ErrInvalidCLIPolicy},
		"two resources":    {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce"}, Scopes: []string{"api://a/x", "api://b/y"}}), ErrInvalidCLIPolicy},
		"http resource":    {entraResult(&CLIBlock{ClientID: tClient, Flows: []string{"pkce"}, Scopes: []string{"http://a/x"}}), ErrInvalidCLIPolicy},
	} {
		if _, err := tc.res.CLIPolicy(); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}

// The web client of a deployment without data.entra.cli never becomes a CLI
// policy; a published block is read as given.
func TestDiscoverCLIBlock(t *testing.T) {
	f := okNet()
	res, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.CLIPolicy(); !errors.Is(err, ErrNoCLIPolicy) {
		t.Fatalf("web-only metadata: err = %v", err)
	}
	f = okNet()
	f.answers[cloudCfg] = answer{status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"auth_method":"entra"},"entra":{"tenant_id":"` + tTenant + `","client_id":"web","cli":{"client_id":"` + tClient + `","flows":["device_code"],"scopes":["api://nova/Portal.Access"]}}}}`}
	if res, err = (Discoverer{Transport: f}).Discover(context.Background(), "https://novacloud.cluster.example.com"); err != nil {
		t.Fatal(err)
	}
	p, err := res.CLIPolicy()
	if err != nil || p.ClientID != tClient || !p.Allows(FlowDeviceCode) || p.Allows(FlowPKCE) {
		t.Fatalf("%+v %v", p, err)
	}
}
