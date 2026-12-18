package clouddiscovery

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Flows a CLI login policy can permit.
const (
	FlowPKCE       = "pkce"
	FlowDeviceCode = "device_code"
)

// Errors of CLIPolicy, distinguishable with errors.Is.
var (
	ErrNoCLIPolicy      = errors.New("no CLI login policy")
	ErrInvalidCLIPolicy = errors.New("invalid CLI login policy")
)

// CLIPolicy is a validated data.entra.cli block: the deployment's Entra tenant,
// a native public client without secret, the permitted flows and the delegated
// scopes of exactly one API resource.
type CLIPolicy struct {
	TenantID string
	ClientID string
	// Flows holds FlowPKCE and/or FlowDeviceCode, without duplicates.
	Flows []string
	// Scopes are the delegated API scopes (no identity scopes, no .default).
	Scopes []string
}

// Allows reports whether the policy permits flow.
func (p *CLIPolicy) Allows(flow string) bool {
	for _, f := range p.Flows {
		if f == flow {
			return true
		}
	}
	return false
}

var guidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// identityScopes are OpenID Connect scopes: allowed in the policy, but they
// grant no API access, so they don't count and aren't requested from it.
var identityScopes = map[string]bool{"openid": true, "profile": true, "email": true, "offline_access": true}

// graphResources are Microsoft Graph (and the retired Azure AD Graph): a
// Graph token is never the deployment's API token.
var graphResources = map[string]bool{
	"https://graph.microsoft.com":          true,
	"https://graph.windows.net":            true,
	"00000003-0000-0000-c000-000000000000": true,
	"00000002-0000-0000-c000-000000000000": true,
}

const maxPolicyEntries = 16

// CLIPolicy validates the deployment's CLI login policy. It fails closed: a
// deployment without Entra or without data.entra.cli has no CLI policy (the
// web client says nothing about native flows), and any invalid value rejects
// the whole policy.
func (r *Result) CLIPolicy() (*CLIPolicy, error) {
	if r == nil || r.AuthMethod != AuthMethodEntra || r.Entra == nil {
		method := ""
		if r != nil {
			method = r.AuthMethod
		}
		return nil, fmt.Errorf("%w: the deployment's auth_method is %q, CLI login supports only %q", ErrNoCLIPolicy, method, AuthMethodEntra)
	}
	if r.Entra.CLI == nil {
		return nil, fmt.Errorf("%w: the deployment publishes no data.entra.cli block", ErrNoCLIPolicy)
	}
	if !guidRE.MatchString(r.Entra.TenantID) {
		return nil, fmt.Errorf("%w: data.entra.tenant_id is not a tenant ID (GUID)", ErrInvalidCLIPolicy)
	}
	cli := r.Entra.CLI
	p := &CLIPolicy{TenantID: strings.ToLower(r.Entra.TenantID), ClientID: strings.ToLower(strings.TrimSpace(cli.ClientID))}
	if !guidRE.MatchString(p.ClientID) {
		return nil, fmt.Errorf("%w: data.entra.cli.client_id is not a client ID (GUID)", ErrInvalidCLIPolicy)
	}
	if len(cli.Flows) == 0 || len(cli.Flows) > maxPolicyEntries {
		return nil, fmt.Errorf("%w: data.entra.cli.flows must list %q and/or %q", ErrInvalidCLIPolicy, FlowPKCE, FlowDeviceCode)
	}
	for _, f := range cli.Flows {
		switch f {
		case FlowPKCE, FlowDeviceCode:
			if !p.Allows(f) {
				p.Flows = append(p.Flows, f)
			}
		default:
			return nil, fmt.Errorf("%w: data.entra.cli.flows has an unknown flow", ErrInvalidCLIPolicy)
		}
	}
	if len(cli.Scopes) > maxPolicyEntries {
		return nil, fmt.Errorf("%w: data.entra.cli.scopes has too many entries", ErrInvalidCLIPolicy)
	}
	resource := ""
	for _, raw := range cli.Scopes {
		s := strings.TrimSpace(raw)
		if identityScopes[strings.ToLower(s)] {
			continue
		}
		res, err := scopeResource(s)
		if err != nil {
			return nil, err
		}
		if resource != "" && !strings.EqualFold(resource, res) {
			return nil, fmt.Errorf("%w: data.entra.cli.scopes must all belong to one API resource", ErrInvalidCLIPolicy)
		}
		resource = res
		p.Scopes = append(p.Scopes, s)
	}
	if len(p.Scopes) == 0 {
		return nil, fmt.Errorf("%w: data.entra.cli.scopes has no delegated API scope", ErrInvalidCLIPolicy)
	}
	return p, nil
}

// ValidateAPIScopes checks scopes as the CLI policy does: OpenID Connect scopes
// are skipped, the others must be fully qualified delegated scopes of one API
// resource (no bare names, .default or Graph), and at least one must remain.
func ValidateAPIScopes(scopes []string) error {
	if len(scopes) > maxPolicyEntries {
		return fmt.Errorf("%w: too many scopes", ErrInvalidCLIPolicy)
	}
	resource, n := "", 0
	for _, s := range scopes {
		if s != strings.TrimSpace(s) {
			return fmt.Errorf("%w: scope with surrounding space", ErrInvalidCLIPolicy)
		}
		if identityScopes[strings.ToLower(s)] {
			continue
		}
		res, err := scopeResource(s)
		if err != nil {
			return err
		}
		if resource != "" && !strings.EqualFold(resource, res) {
			return fmt.Errorf("%w: scopes of more than one API resource", ErrInvalidCLIPolicy)
		}
		resource, n = res, n+1
	}
	if n == 0 {
		return fmt.Errorf("%w: no delegated API scope", ErrInvalidCLIPolicy)
	}
	return nil
}

// scopeResource returns the resource of a fully qualified delegated scope
// (<resource>/<permission>). Bare names (Graph by default), .default, Graph
// and anything that isn't an api://, https:// or GUID resource are rejected.
func scopeResource(s string) (string, error) {
	i := strings.LastIndex(s, "/")
	if i <= 0 || i == len(s)-1 || strings.ContainsAny(s, " \t\r\n") {
		return "", fmt.Errorf("%w: data.entra.cli.scopes needs fully qualified API scopes (<resource>/<permission>)", ErrInvalidCLIPolicy)
	}
	res, perm := s[:i], s[i+1:]
	if strings.EqualFold(perm, ".default") {
		return "", fmt.Errorf("%w: data.entra.cli.scopes must not use .default", ErrInvalidCLIPolicy)
	}
	if graphResources[strings.ToLower(strings.TrimSuffix(res, "/"))] {
		return "", fmt.Errorf("%w: data.entra.cli.scopes must not name Microsoft Graph", ErrInvalidCLIPolicy)
	}
	if guidRE.MatchString(res) {
		return strings.ToLower(res), nil
	}
	u, err := url.Parse(res)
	if err != nil || (u.Scheme != "api" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: data.entra.cli.scopes has a scope of an unsupported resource", ErrInvalidCLIPolicy)
	}
	if h := strings.ToLower(u.Hostname()); h == "graph.microsoft.com" || h == "graph.windows.net" {
		return "", fmt.Errorf("%w: data.entra.cli.scopes must not name Microsoft Graph", ErrInvalidCLIPolicy)
	}
	return res, nil
}
