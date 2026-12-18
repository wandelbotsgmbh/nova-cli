package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/spf13/viper"
	"github.com/wandelbotsgmbh/nova-cli/pkg/clouddiscovery"
	"github.com/wandelbotsgmbh/nova-cli/pkg/configfile"
	"golang.org/x/oauth2"
)

// Errors of a profile renewal, distinguishable with errors.Is.
var (
	// ErrSignInRequired: the session can't be renewed without the user (expired,
	// revoked, missing or malformed); the message says how to sign in again.
	ErrSignInRequired = errors.New("sign-in required")
	// ErrRenewalUnavailable: the identity provider couldn't be reached or failed
	// temporarily; the stored session is kept and a later try may succeed.
	ErrRenewalUnavailable = errors.New("session renewal temporarily unavailable")
)

const (
	// profileRenewMargin renews a token this long before it expires, so a
	// request doesn't leave with a token that expires on the way.
	profileRenewMargin = 2 * time.Minute
	// maxTokenResponse bounds the token endpoint's answer.
	maxTokenResponse = 1 << 20
)

// profileRenewMu serializes renewals within this process; the config lock
// serializes them across processes (flock is per open file, not per process,
// but this process's viper copy is also reloaded by every Update).
var profileRenewMu sync.Mutex

var guidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// RenewProfile returns a usable login of profile p, renewing it with its
// refresh token when the access token expires within profileRenewMargin. It
// never interacts with the user and never opens a browser.
//
// The profile is read again from the config file under the config lock, so a
// session another process renewed meanwhile is used instead of renewing it
// again with an already rotated refresh token. The stored profile must still be
// bound to p's NOVA Cloud, tenant and client. Only the profile's token is
// written; everything else in the file stays as it is. rt carries the token
// request (nil: the default transport); redirects are never followed.
func RenewProfile(ctx context.Context, p Profile, rt http.RoundTripper) (Profile, error) {
	if err := ValidateProfileName(p.Name); err != nil {
		return Profile{}, err
	}
	profileRenewMu.Lock()
	defer profileRenewMu.Unlock()
	var out Profile
	err := configfile.Update(viper.GetViper(), func(disk *viper.Viper) error {
		cur, err := loadProfile(disk, p.Name)
		if err != nil {
			return signInRequired(p.Name, "is missing")
		}
		if cur.CloudURL != p.CloudURL || cur.PortalAPIURL != p.PortalAPIURL || cur.TenantID != p.TenantID || cur.ClientID != p.ClientID {
			return fmt.Errorf("%w: profile %q changed its binding meanwhile; run the command again", ErrProfileRetarget, p.Name)
		}
		if err := cur.validateBinding(); err != nil {
			return signInRequired(p.Name, "is malformed ("+err.Error()+")")
		}
		if fresh(&cur.Token) {
			out = cur
			return configfile.ErrUnchanged
		}
		if cur.Token.RefreshToken == "" {
			return signInRequired(p.Name, "has expired")
		}
		tok, err := renewEntra(ctx, cur, rt)
		if err != nil {
			return err
		}
		if tok.RefreshToken == "" {
			tok.RefreshToken = cur.Token.RefreshToken // no rotation: keep the old one
		}
		k := profilesKey + "." + cur.Name + ".token."
		disk.Set(k+"access-token", tok.AccessToken)
		disk.Set(k+"refresh-token", tok.RefreshToken)
		disk.Set(k+"token-type", "Bearer")
		disk.Set(k+"expiry", tok.Expiry.UTC().Format(time.RFC3339))
		cur.Token = *tok
		out = cur
		return nil
	})
	if err != nil {
		return Profile{}, err
	}
	return out, nil
}

// fresh: an access token with a known expiry beyond the margin. A missing or
// unreadable expiry counts as expired.
func fresh(t *oauth2.Token) bool {
	return t.AccessToken != "" && !t.Expiry.IsZero() && time.Until(t.Expiry) > profileRenewMargin
}

func signInRequired(name, why string) error {
	return fmt.Errorf("%w: the login of profile %q %s; run 'nova login --profile %s'", ErrSignInRequired, name, why, name)
}

// validateBinding checks the stored values the renewal relies on: the tenant
// becomes part of the fixed Entra URL, and the hosts decide where the token goes.
func (p Profile) validateBinding() error {
	if !guidRE.MatchString(p.TenantID) {
		return errors.New("tenant ID")
	}
	if !guidRE.MatchString(p.ClientID) {
		return errors.New("client ID")
	}
	// both origins exactly as discovery derives them: a stored Portal API of
	// another deployment never gets this profile's token
	cloud, portal, err := clouddiscovery.Endpoints(p.CloudURL)
	if err != nil || cloud != p.CloudURL || portal != p.PortalAPIURL {
		return errors.New("origin")
	}
	for _, s := range p.Scopes {
		if s == "" || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return errors.New("scopes")
		}
	}
	// the same rule as the discovered CLI policy: one explicit API resource
	if clouddiscovery.ValidateAPIScopes(p.Scopes) != nil {
		return errors.New("scopes")
	}
	return nil
}

// renewEntra redeems the refresh token at the tenant's fixed token endpoint
// (public client, no secret). Errors carry only a sanitized OAuth error code.
func renewEntra(ctx context.Context, p Profile, rt http.RoundTripper) (*oauth2.Token, error) {
	// other nova processes wait for the lock meanwhile
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	form := url.Values{
		"client_id":     {p.ClientID},
		"grant_type":    {"refresh_token"},
		"refresh_token": {p.Token.RefreshToken},
		"scope":         {strings.Join(append(append([]string{}, p.Scopes...), "offline_access"), " ")},
	}
	endpoint := EntraAuthority + "/" + p.TenantID + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: profile %q", ErrRenewalUnavailable, p.Name)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := EntraClient(rt).Do(req)
	if err != nil {
		// never wrap err: it can quote the request URL; the form isn't in it,
		// but keep the message fixed anyway
		return nil, fmt.Errorf("%w: profile %q: the identity provider is unreachable, try again", ErrRenewalUnavailable, p.Name)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse))
	if err != nil {
		return nil, fmt.Errorf("%w: profile %q: incomplete answer, try again", ErrRenewalUnavailable, p.Name)
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		// strict: every known field must have its type (a numeric refresh_token
		// must not be dropped silently and the old one kept)
		var r struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			TokenType    string `json:"token_type"`
			ExpiresIn    int64  `json:"expires_in"`
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(body, &raw) != nil || json.Unmarshal(body, &r) != nil ||
			!present(raw, "access_token", "token_type", "expires_in") ||
			r.AccessToken == "" || !strings.EqualFold(r.TokenType, "bearer") || r.ExpiresIn <= 0 ||
			r.ExpiresIn > int64(math.MaxInt64/time.Second) {
			return nil, fmt.Errorf("%w: profile %q: the identity provider returned no usable token, try again", ErrRenewalUnavailable, p.Name)
		}
		if v, ok := raw["refresh_token"]; ok && (string(v) == "null" || r.RefreshToken == "") {
			return nil, fmt.Errorf("%w: profile %q: the identity provider returned no usable token, try again", ErrRenewalUnavailable, p.Name)
		}
		return &oauth2.Token{
			AccessToken:  r.AccessToken,
			RefreshToken: r.RefreshToken,
			TokenType:    "Bearer",
			Expiry:       time.Now().Add(time.Duration(r.ExpiresIn) * time.Second),
		}, nil
	}
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e) // a non-string code stays unknown
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || transientCodes[e.Error]:
		return nil, fmt.Errorf("%w: profile %q: HTTP %d, try again", ErrRenewalUnavailable, p.Name, resp.StatusCode)
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized:
		// invalid_grant (expired, revoked), interaction_required, consent_required,
		// invalid_client/invalid_scope (policy changed): a new sign-in resolves them.
		// Only known codes are named; the IdP's text is never echoed.
		why, ok := signInCodes[e.Error]
		if !ok {
			why = "rejected by the identity provider"
		}
		return nil, signInRequired(p.Name, "can't be renewed ("+why+")")
	default: // redirects (not followed), 403, ...
		return nil, fmt.Errorf("profile %q: session renewal failed: unexpected HTTP %d from the identity provider", p.Name, resp.StatusCode)
	}
}

// present: all keys are in the JSON object.
func present(m map[string]json.RawMessage, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

// transientCodes are OAuth error codes a later try may resolve, whatever the
// HTTP status.
var transientCodes = map[string]bool{"temporarily_unavailable": true, "server_error": true}

// signInCodes maps known OAuth error codes to fixed descriptions.
var signInCodes = map[string]string{
	"invalid_grant":        "invalid_grant",
	"interaction_required": "interaction_required",
	"consent_required":     "consent_required",
	"login_required":       "login_required",
	"invalid_client":       "invalid_client",
	"unauthorized_client":  "unauthorized_client",
	"invalid_scope":        "invalid_scope",
	"invalid_request":      "invalid_request",
}
