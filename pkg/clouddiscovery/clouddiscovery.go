// Package clouddiscovery discovers a customer-hosted NOVA deployment from the
// NOVA Cloud web address the user knows (https://novacloud.<cluster-domain>).
//
// It reads the deployment's public metadata (GET /api/v0/config/cloud, no
// credentials) and derives the Portal API from the supplied host by the
// deployment naming convention (https://api.portal.<cluster-domain>). The
// destination is never taken from the returned metadata, redirects are never
// followed and there is no fallback to the Wandelbots production portal.
//
// The result describes the web login only: a web client ID says nothing about
// which flows a CLI may use, and a reachable Portal API is not proof that it
// accepts the user's credentials.
package clouddiscovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/ingress"
	"github.com/wandelbotsgmbh/nova-cli/pkg/version"
)

const (
	// ConfigPath is the public metadata endpoint of NOVA Cloud.
	ConfigPath = "/api/v0/config/cloud"
	// AuthMethodEntra is the auth_method of deployments that log in with Microsoft Entra ID.
	AuthMethodEntra = "entra"

	cloudLabel   = "novacloud"
	portalPrefix = "api.portal"

	// DefaultTimeout bounds each of the two requests.
	DefaultTimeout = 15 * time.Second
	// maxBody bounds how much of an answer is read.
	maxBody = 64 << 10
)

// Errors callers can tell apart with errors.Is.
var (
	ErrInvalidURL        = errors.New("invalid NOVA Cloud address")
	ErrRedirect          = errors.New("unexpected redirect")
	ErrUnusableMetadata  = errors.New("unusable NOVA Cloud metadata")
	ErrCloudUnreachable  = errors.New("NOVA Cloud not reachable")
	ErrPortalUnreachable = errors.New("portal API not reachable")
)

// Entra is the Microsoft Entra ID configuration of the deployment's web login.
type Entra struct {
	TenantID string
	ClientID string
	// CLI is the optional, unvalidated data.entra.cli block; nil if the
	// deployment publishes none. Use Result.CLIPolicy to validate it.
	CLI *CLIBlock
}

// CLIBlock is data.entra.cli as published: the native public client the CLI
// may use, its permitted flows and the delegated API scopes to request.
type CLIBlock struct {
	ClientID string   `json:"client_id"`
	Flows    []string `json:"flows"`
	Scopes   []string `json:"scopes"`
}

// Result is what discovery found. Entra is set only for AuthMethodEntra.
type Result struct {
	CloudURL     string // https://novacloud.<cluster-domain>
	PortalAPIURL string // https://api.portal.<cluster-domain>
	AuthMethod   string
	Entra        *Entra
}

// Endpoints validates the NOVA Cloud web address and returns its origin and
// the Portal API origin derived from it. It makes no request.
func Endpoints(raw string) (cloud, portal string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", fmt.Errorf("%w: cannot parse it", ErrInvalidURL)
	}
	switch {
	case u.Scheme != "https":
		return "", "", fmt.Errorf("%w: it must start with https://", ErrInvalidURL)
	case u.Opaque != "" || u.Host == "":
		return "", "", fmt.Errorf("%w: it has no host", ErrInvalidURL)
	case u.User != nil:
		return "", "", fmt.Errorf("%w: it must not contain credentials", ErrInvalidURL)
	case u.Port() != "":
		return "", "", fmt.Errorf("%w: it must not contain a port", ErrInvalidURL)
	case u.Path != "" && u.Path != "/", u.RawQuery != "", u.ForceQuery, u.Fragment != "":
		return "", "", fmt.Errorf("%w: give only the address, without path, query or fragment", ErrInvalidURL)
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil {
		return "", "", fmt.Errorf("%w: expected a host name like novacloud.<cluster-domain>, not an IP address", ErrInvalidURL)
	}
	labels := strings.Split(host, ".")
	if labels[0] != cloudLabel || len(labels) < 3 {
		return "", "", fmt.Errorf("%w: expected https://novacloud.<cluster-domain>, got host %q", ErrInvalidURL, host)
	}
	for _, l := range labels[1:] {
		if !validLabel(l) {
			return "", "", fmt.Errorf("%w: host %q is not a valid DNS name", ErrInvalidURL, host)
		}
	}
	domain := strings.Join(labels[1:], ".")
	return "https://" + host, "https://" + portalPrefix + "." + domain, nil
}

func validLabel(l string) bool {
	if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for _, c := range l {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// Discoverer runs discovery. The zero value uses http.DefaultTransport, which
// carries the CLI's TLS setting (httpx.SetInsecureSkipTLSVerify). It doesn't
// use httpx.Transport on purpose: its debug output logs raw transport errors,
// response headers (Location) and bodies, which here are untrusted.
type Discoverer struct {
	// Transport sends the requests; nil uses http.DefaultTransport. Tests inject one.
	Transport http.RoundTripper
	// Timeout bounds each request; zero uses DefaultTimeout.
	Timeout time.Duration
}

// Discover validates cloudURL, reads its public metadata and checks that the
// derived Portal API answers. Both requests are anonymous and don't follow
// redirects.
func (d Discoverer) Discover(ctx context.Context, cloudURL string) (*Result, error) {
	cloud, portal, err := Endpoints(cloudURL)
	if err != nil {
		return nil, err
	}
	c := d.client()
	res, err := fetchConfig(ctx, c, cloud)
	if err != nil {
		return nil, err
	}
	if err := probe(ctx, c, portal); err != nil {
		return nil, err
	}
	res.CloudURL, res.PortalAPIURL = cloud, portal
	return res, nil
}

// Discover runs discovery with the default Discoverer.
func Discover(ctx context.Context, cloudURL string) (*Result, error) {
	return Discoverer{}.Discover(ctx, cloudURL)
}

func (d Discoverer) client() *http.Client {
	rt := d.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	// no cookie jar: nothing is stored or sent between the two requests
	return &http.Client{
		Transport:     dropLocation{rt},
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func get(ctx context.Context, c *http.Client, target string, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", version.UserAgent())
	return c.Do(req)
}

type configBody struct {
	Data struct {
		NovaCloud struct {
			AuthMethod string `json:"auth_method"`
		} `json:"novacloud"`
		Entra struct {
			TenantID string    `json:"tenant_id"`
			ClientID string    `json:"client_id"`
			CLI      *CLIBlock `json:"cli"`
		} `json:"entra"`
	} `json:"data"`
}

func fetchConfig(ctx context.Context, c *http.Client, cloud string) (*Result, error) {
	endpoint := cloud + ConfigPath
	resp, err := get(ctx, c, endpoint, "application/json")
	if err != nil {
		return nil, fmt.Errorf("%w: GET %s: %s", ErrCloudUnreachable, endpoint, cause(err))
	}
	defer resp.Body.Close()
	if isRedirect(resp.StatusCode) {
		return nil, fmt.Errorf("%w: GET %s answered %d; check the NOVA Cloud address", ErrRedirect, endpoint, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: GET %s answered %d", ErrUnusableMetadata, endpoint, resp.StatusCode)
	}
	if !ingress.IsJSON(resp.Header) {
		return nil, fmt.Errorf("%w: GET %s did not answer with JSON", ErrUnusableMetadata, endpoint)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("%w: GET %s: reading the answer: %s", ErrCloudUnreachable, endpoint, cause(err))
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("%w: GET %s answered more than %d bytes", ErrUnusableMetadata, endpoint, maxBody)
	}
	var cfg configBody
	if err := json.Unmarshal(body, &cfg); err != nil {
		return nil, fmt.Errorf("%w: GET %s: the answer is not the expected JSON", ErrUnusableMetadata, endpoint)
	}
	res := &Result{AuthMethod: strings.TrimSpace(cfg.Data.NovaCloud.AuthMethod)}
	if res.AuthMethod == "" {
		return nil, fmt.Errorf("%w: GET %s has no data.novacloud.auth_method", ErrUnusableMetadata, endpoint)
	}
	if res.AuthMethod == AuthMethodEntra {
		e := &Entra{TenantID: strings.TrimSpace(cfg.Data.Entra.TenantID), ClientID: strings.TrimSpace(cfg.Data.Entra.ClientID), CLI: cfg.Data.Entra.CLI}
		if e.TenantID == "" || e.ClientID == "" {
			return nil, fmt.Errorf("%w: GET %s: auth_method is entra but data.entra.tenant_id or client_id is missing", ErrUnusableMetadata, endpoint)
		}
		res.Entra = e
	}
	return res, nil
}

// probe checks that the Portal API answers at all. Any answer below 500 that
// isn't a redirect counts (an anonymous request is typically refused with 401
// or 404); it says nothing about authorization.
func probe(ctx context.Context, c *http.Client, portal string) error {
	endpoint := portal + "/"
	resp, err := get(ctx, c, endpoint, "*/*")
	if err != nil {
		return fmt.Errorf("%w: GET %s: %s", ErrPortalUnreachable, endpoint, cause(err))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	resp.Body.Close()
	switch {
	case isRedirect(resp.StatusCode):
		return fmt.Errorf("%w: GET %s answered %d", ErrRedirect, endpoint, resp.StatusCode)
	case resp.StatusCode >= 500:
		return fmt.Errorf("%w: GET %s answered %d", ErrPortalUnreachable, endpoint, resp.StatusCode)
	}
	return nil
}

func isRedirect(code int) bool { return code >= 300 && code < 400 }

// dropLocation removes Location from redirect answers before net/http parses
// it, so a malformed Location still reaches the caller as a 3xx (ErrRedirect)
// and its untrusted content never appears in an error. Redirects aren't
// followed either way.
type dropLocation struct{ rt http.RoundTripper }

func (d dropLocation) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := d.rt.RoundTrip(req)
	if err == nil && resp != nil && isRedirect(resp.StatusCode) {
		resp.Header.Del("Location")
	}
	return resp, err
}

// cause classifies a request error without repeating its text, which may
// carry untrusted transport or server data.
func cause(err error) string {
	var (
		ne  net.Error
		dns *net.DNSError
		op  *net.OpError
	)
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timed out"
	case errors.As(err, &dns):
		return "host not found"
	case errors.As(err, &op):
		return "connection failed"
	}
	return "request failed"
}
