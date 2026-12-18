// Package entratest is a local test identity provider standing in for
// Microsoft Entra ID: a RoundTripper that answers the fixed tenant endpoints
// and a fake browser for the Authorization Code flow. Tests only.
package entratest

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// IdP is the fake identity provider of one tenant and client.
type IdP struct {
	Tenant, ClientID string
	// CompleteURI makes the device code answer carry verification_uri_complete.
	CompleteURI bool
	// Deny makes the sign-in fail with access_denied.
	Deny bool
	// Status, when set, answers token requests with this HTTP status (and
	// error code ErrorCode, if any) instead of a token.
	Status    int
	ErrorCode string
	// KeepRefreshToken makes a refresh answer without a new refresh token.
	KeepRefreshToken bool

	refresh   map[string]bool // refresh tokens that may be redeemed (once)
	Refreshes int             // successful refresh_token grants

	mu         sync.Mutex
	challenges map[string]authRequest // code -> request
	Requests   []string               // "METHOD host/path" of every request
	Scopes     []string               // scope parameters seen
	Issued     []string               // access tokens issued
	n          int
}

type authRequest struct{ challenge, redirect string }

// Base is the tenant's endpoint prefix the CLI must use.
func (i *IdP) Base() string { return "login.microsoftonline.com/" + i.Tenant + "/oauth2/v2.0" }

// RoundTrip answers the token and device code endpoints; any other
// destination fails (no request may leave for another host).
func (i *IdP) RoundTrip(r *http.Request) (*http.Response, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Requests = append(i.Requests, r.Method+" "+r.URL.Host+r.URL.Path)
	if r.URL.Scheme != "https" || r.URL.Host+r.URL.Path != i.Base()+"/token" && r.URL.Host+r.URL.Path != i.Base()+"/devicecode" {
		return nil, fmt.Errorf("entratest: unexpected destination %s", r.URL)
	}
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	if form.Get("client_secret") != "" || r.Header.Get("Authorization") != "" {
		return answer(400, map[string]any{"error": "invalid_request"}), nil
	}
	if form.Get("client_id") != i.ClientID {
		return answer(400, map[string]any{"error": "unauthorized_client"}), nil
	}
	if s := form.Get("scope"); s != "" {
		i.Scopes = append(i.Scopes, s)
	}
	if strings.HasSuffix(r.URL.Path, "/devicecode") {
		a := map[string]any{"device_code": "dc", "user_code": "ABCD-EFGH", "verification_uri": "https://microsoft.com/devicelogin", "expires_in": 60, "interval": 1}
		if i.CompleteURI {
			a["verification_uri_complete"] = "https://microsoft.com/devicelogin?otc=ABCD-EFGH"
		}
		return answer(200, a), nil
	}
	if i.Status != 0 {
		a := map[string]any{"error_description": "secret-description"}
		if i.ErrorCode != "" {
			a["error"] = i.ErrorCode
		}
		r := answer(i.Status, a)
		if i.Status/100 == 3 {
			r.Header.Set("Location", "https://evil.example/steal")
		}
		return r, nil
	}
	if i.Deny {
		return answer(400, map[string]any{"error": "access_denied", "error_description": "secret-description"}), nil
	}
	switch form.Get("grant_type") {
	case "urn:ietf:params:oauth:grant-type:device_code":
		if form.Get("device_code") != "dc" {
			return answer(400, map[string]any{"error": "invalid_grant"}), nil
		}
	case "authorization_code":
		req, ok := i.challenges[form.Get("code")]
		delete(i.challenges, form.Get("code"))
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != req.challenge || form.Get("redirect_uri") != req.redirect {
			return answer(400, map[string]any{"error": "invalid_grant"}), nil
		}
	case "refresh_token":
		// rotation: a refresh token works once, like a revoked one afterwards
		if !i.refresh[form.Get("refresh_token")] {
			return answer(400, map[string]any{"error": "invalid_grant", "error_description": "secret-description"}), nil
		}
		delete(i.refresh, form.Get("refresh_token"))
		i.Refreshes++
	default:
		return answer(400, map[string]any{"error": "unsupported_grant_type"}), nil
	}
	i.n++
	at := fmt.Sprintf("test-access-token-%d", i.n)
	i.Issued = append(i.Issued, at)
	a := map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": 3600}
	if form.Get("grant_type") != "refresh_token" || !i.KeepRefreshToken {
		rt := fmt.Sprintf("test-refresh-token-%d", i.n)
		i.allowRefresh(rt)
		a["refresh_token"] = rt
	} else {
		i.allowRefresh(form.Get("refresh_token")) // not rotated: stays valid
	}
	return answer(200, a), nil
}

// AllowRefresh registers a refresh token the IdP accepts once.
func (i *IdP) AllowRefresh(rt string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.allowRefresh(rt)
}

func (i *IdP) allowRefresh(rt string) {
	if i.refresh == nil {
		i.refresh = map[string]bool{}
	}
	i.refresh[rt] = true
}

// Authorize plays the user signing in at authURL and returns the callback
// URL the browser would be sent to. It checks the request like Entra would.
func (i *IdP) Authorize(authURL string) (string, error) {
	u, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	if u.Scheme != "https" || u.Host+u.Path != i.Base()+"/authorize" {
		return "", fmt.Errorf("entratest: unexpected authorize endpoint %s", u.Host+u.Path)
	}
	q := u.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	switch {
	case err != nil || redirect.Scheme != "http" || redirect.Hostname() != "localhost" || redirect.Port() == "":
		return "", fmt.Errorf("entratest: unsafe redirect_uri %q", q.Get("redirect_uri"))
	case q.Get("client_id") != i.ClientID, q.Get("response_type") != "code":
		return "", fmt.Errorf("entratest: bad client or response type")
	case q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "":
		return "", fmt.Errorf("entratest: PKCE S256 and state are required")
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Scopes = append(i.Scopes, q.Get("scope"))
	cb := url.Values{"state": {q.Get("state")}}
	if i.Deny {
		cb.Set("error", "access_denied")
	} else {
		if i.challenges == nil {
			i.challenges = map[string]authRequest{}
		}
		code := fmt.Sprintf("code-%d", len(i.challenges)+1)
		i.challenges[code] = authRequest{q.Get("code_challenge"), q.Get("redirect_uri")}
		cb.Set("code", code)
	}
	// the browser resolves localhost; the CLI listens on 127.0.0.1
	return "http://127.0.0.1:" + redirect.Port() + "/?" + cb.Encode(), nil
}

func answer(code int, v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{
		StatusCode: code,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}
