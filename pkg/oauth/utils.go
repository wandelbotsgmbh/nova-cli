package oauth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/wandelbotsgmbh/nova-cli/pkg/credentials"
)

const (
	WABO_CLOUD_HOST = "wandelbots.io"
)

func SetAuthForClient(ctx context.Context, req *http.Request) error {
	return SetAuthForRequest(req)
}

// SendsTokenTo reports whether the portal login is attached to requests to host: only
// the portal and cloud instances (*.wandelbots.io), never on-prem hosts or other clusters.
func SendsTokenTo(host string) bool {
	host = hostname(host)
	if host != WABO_CLOUD_HOST && !strings.HasSuffix(host, "."+WABO_CLOUD_HOST) {
		return false
	}
	// a customer-hosted NOVA Cloud may live below wandelbots.io as well: its hosts
	// belong to its profile, never to the portal login
	return !profileOwnsHost(host)
}

// Adds the auth header information for the request. The portal login of the active
// environment is only attached to wandelbots.io hosts (see SendsTokenTo).
func SetAuthForRequest(req *http.Request) error {
	if s := ActiveSession(); s != nil {
		// a profile session: its own hosts get its token, nothing else gets any
		// credentials (never the portal.wandelbots.io login, never basic auth,
		// which is not even read: a renewal may reload the config meanwhile)
		if s.Owns(req.URL.Host) {
			return s.Authorize(req)
		}
		return nil
	}

	// a configured profile's destination (its NOVA Cloud, Portal API or cluster
	// domain) never gets the legacy logins: neither basic auth nor the portal token
	if profileOwnsHost(hostname(req.URL.Host)) {
		return fmt.Errorf("%w: %s belongs to a NOVA Cloud profile; select it with --profile or an instance bound to it", ErrForeignHost, req.URL.Hostname())
	}

	tokenSet, basicSet := false, false
	if auth, err := credentials.GetBasicAuth(); err == nil {
		req.SetBasicAuth(auth.Username, auth.Password)
		basicSet = true
	}

	cloud := SendsTokenTo(req.URL.Host)

	// Adding both does not work in prod where basic auth is still in place.
	// So if someone once logged in with the token, we use that.
	if cloud {
		if token, err := LoadToken(); err == nil && token.OAuth2Token.AccessToken != "" {
			req.Header.Set("Authorization", "Bearer "+token.OAuth2Token.AccessToken)
			tokenSet = true
		}
	}

	if cloud && !tokenSet && !basicSet {
		return errors.New("no auth available for wabo cloud instance. please login first or set basic auth")
	}
	return nil
}

// NoProfileRedirect is an http.Client CheckRedirect for clients that may carry
// a profile's login: while a profile session is active no redirect is followed
// (net/http keeps the Authorization header on redirects to subdomains), nor
// one into a configured profile's destination (RedirectIntoProfile); else up
// to 10 as by default.
func NoProfileRedirect(req *http.Request, via []*http.Request) error {
	if ActiveSession() != nil || RedirectIntoProfile(req) {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// RedirectIntoProfile reports whether a redirect leads to a configured
// profile's destination (its NOVA Cloud, Portal API or cluster domain).
// net/http carries the legacy Authorization header there when the destination
// is a subdomain of the original host, so legacy clients must not follow it.
func RedirectIntoProfile(req *http.Request) bool {
	return req != nil && req.URL != nil && profileOwnsHost(hostname(req.URL.Host))
}

// NoRedirectIntoProfile is the CheckRedirect of legacy clients: the default
// policy (up to 10 redirects) except into a profile's destination.
func NoRedirectIntoProfile(req *http.Request, via []*http.Request) error {
	if RedirectIntoProfile(req) {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// With a profile session active (SetActiveSession), the profile's login is
// renewed for its own hosts and the portal login is never used.
// For wandelbots.io hosts (portal and cloud instances), it will try to refresh the token of the active environment automatically.
// The refreshed valid token will be stored. If an error is returned, the user might need to login again (following the device auth flow).
func RefreshTokenOrLogin(host string) error {
	if s := ActiveSession(); s != nil {
		// a profile session renews silently (never interactively) for its own
		// hosts; other hosts get no login at all
		if u, err := url.Parse(host); err == nil && u.Host != "" && s.Owns(u.Host) {
			_, err := s.AccessToken(context.Background())
			return err
		}
		return nil
	}
	if SendsTokenTo(host) {
		ctx := context.Background()
		env := ActiveEnvironment()
		if token, err := LoadTokenFor(env); err == nil && token.OAuth2Token.AccessToken != "" {
			return LoginWithRefreshToken(ctx, env, false)
		}
		return fmt.Errorf("not logged in to the %s environment. please login with 'nova login --env %s'", env, env)
	}
	return nil
}

// hostname is the lower-case host name of a URL or host[:port].
func hostname(host string) string {
	if u, err := url.Parse(host); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}
