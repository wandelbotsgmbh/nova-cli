package oauth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/spf13/viper"
)

// ErrUntrustedHost: an instance host is not under its profile's cluster domain.
var ErrUntrustedHost = errors.New("instance host is not part of the profile's NOVA Cloud")

// ErrProfileSessionActive: the portal.wandelbots.io login was asked for while
// this invocation works with a customer-hosted NOVA Cloud profile.
var ErrProfileSessionActive = errors.New("this command works with a NOVA Cloud profile, not the portal.wandelbots.io login")

// ProfileSession authorizes the requests of one profile: to its NOVA Cloud,
// its Portal API and the instance hosts that Portal returned. The access token
// is renewed per request when it is about to expire, never interactively.
type ProfileSession struct {
	mu    sync.Mutex
	p     Profile
	hosts map[string]bool
	// rt carries the renewal request (nil: default); replaced in tests
	rt http.RoundTripper
}

// NewProfileSession starts a session of a stored profile. The stored binding
// is validated, so a malformed profile never authorizes anything.
func NewProfileSession(p Profile, rt http.RoundTripper) (*ProfileSession, error) {
	if err := p.validateBinding(); err != nil {
		return nil, signInRequired(p.Name, "is malformed ("+err.Error()+")")
	}
	s := &ProfileSession{p: p, hosts: map[string]bool{}, rt: rt}
	for _, o := range []string{p.CloudURL, p.PortalAPIURL} {
		s.hosts[strings.TrimPrefix(strings.ToLower(o), "https://")] = true
	}
	return s, nil
}

// Name is the profile name.
func (s *ProfileSession) Name() string { return s.p.Name }

// PortalAPIURL is the Portal API origin derived from the profile's NOVA Cloud.
func (s *ProfileSession) PortalAPIURL() string { return s.p.PortalAPIURL }

// ClusterDomain is the domain of the profile's NOVA Cloud
// (https://novacloud.<cluster-domain>).
func (p Profile) ClusterDomain() string {
	return clusterDomain(p.CloudURL)
}

func clusterDomain(cloudURL string) string {
	host := strings.TrimPrefix(strings.ToLower(cloudURL), "https://")
	if d, ok := strings.CutPrefix(host, "novacloud."); ok && strings.Contains(d, ".") {
		return d
	}
	return ""
}

// InstanceHostname validates an instance host the profile's Portal returned
// (a host name or https URL without path, credentials or port other than 443)
// and returns its host name. It must be below the profile's cluster domain: a
// matching suffix alone is not enough, the host must also come from the
// authenticated Portal of that profile (the caller's responsibility).
func (p Profile) InstanceHostname(host string) (string, error) {
	h := strings.TrimSpace(host)
	if !strings.Contains(h, "://") {
		h = "https://" + h
	}
	u, err := url.Parse(h)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" ||
		(u.Port() != "" && u.Port() != "443") || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: %q is not an https host name", ErrUntrustedHost, host)
	}
	name := strings.ToLower(u.Hostname())
	domain := p.ClusterDomain()
	if domain == "" || net.ParseIP(name) != nil || !strings.HasSuffix(name, "."+domain) {
		return "", fmt.Errorf("%w: %q is not below %s (profile %q)", ErrUntrustedHost, host, domain, p.Name)
	}
	return name, nil
}

// TrustInstanceHost lets the session authorize requests to an instance host of
// its profile (see InstanceHostname) and returns its host name.
func (s *ProfileSession) TrustInstanceHost(host string) (string, error) {
	name, err := s.p.InstanceHostname(host)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hosts[name] = true
	return name, nil
}

// Owns reports whether the session authorizes requests to host.
func (s *ProfileSession) Owns(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ":443")
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hosts[h]
}

// Authorize attaches the profile's access token to an HTTPS request to a host
// of the session, renewing the token first if it expires soon.
func (s *ProfileSession) Authorize(req *http.Request) error {
	if req.URL.Scheme != "https" || !s.Owns(req.URL.Host) {
		return fmt.Errorf("%w: %s", ErrForeignHost, req.URL.Host)
	}
	tok, err := s.AccessToken(req.Context())
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	return nil
}

// AccessToken returns a usable access token, renewing it if needed.
func (s *ProfileSession) AccessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !fresh(&s.p.Token) {
		p, err := RenewProfile(ctx, s.p, s.rt)
		if err != nil {
			return "", err
		}
		s.p = p
	}
	return s.p.Token.AccessToken, nil
}

// EditRequest is Authorize as a generated client's request editor.
func (s *ProfileSession) EditRequest(_ context.Context, req *http.Request) error {
	return s.Authorize(req)
}

var (
	activeMu      sync.RWMutex
	activeSession *ProfileSession
)

// SetActiveSession makes s the login of this invocation (nil: the
// portal.wandelbots.io login of the active environment). While a profile
// session is active, the portal.wandelbots.io login is never sent anywhere.
func SetActiveSession(s *ProfileSession) {
	activeMu.Lock()
	defer activeMu.Unlock()
	activeSession = s
}

// ActiveSession is the profile session of this invocation, nil if none.
func ActiveSession() *ProfileSession {
	activeMu.RLock()
	defer activeMu.RUnlock()
	return activeSession
}

// profileOwnsHost reports whether host belongs to any configured profile: its
// NOVA Cloud, Portal API or cluster domain. The portal.wandelbots.io login is
// never sent there.
func profileOwnsHost(host string) bool { return profileOwnsHostIn(viper.GetViper(), host) }

// ProfileOwnsHostIn is profileOwnsHost on the config v (e.g. a fresh read of
// the config file) instead of the global one; host may be a URL or host[:port].
func ProfileOwnsHostIn(v *viper.Viper, host string) bool {
	return profileOwnsHostIn(v, hostname(host))
}

func profileOwnsHostIn(v *viper.Viper, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	profiles, _ := v.Get(profilesKey).(map[string]any)
	for name := range profiles {
		p, err := loadProfile(v, name)
		if err != nil {
			continue
		}
		if p.ownsHost(host) {
			return true
		}
		if d := p.ClusterDomain(); d != "" && (host == d || strings.HasSuffix(host, "."+d)) {
			return true
		}
	}
	return false
}
