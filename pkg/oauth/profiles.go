package oauth

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/viper"
	"github.com/wandelbotsgmbh/nova-cli/pkg/configfile"
	"golang.org/x/oauth2"
)

const (
	profilesKey = "profiles"
	// ProfileEnvVar selects the profile when --profile isn't given.
	ProfileEnvVar = "NOVA_PROFILE"
	// DefaultProfile is used when neither --profile nor NOVA_PROFILE is set.
	DefaultProfile = "default"
)

// Errors of profile handling, distinguishable with errors.Is.
var (
	ErrInvalidProfileName = errors.New("invalid profile name")
	ErrNoProfile          = errors.New("no such profile")
	ErrProfileRetarget    = errors.New("profile is bound to another NOVA Cloud")
	ErrForeignHost        = errors.New("the profile's login is not sent to this host")
)

// Profile is the login to one customer-hosted NOVA Cloud (profiles.<name>).
// It is bound to its NOVA Cloud: a login never moves it to another.
type Profile struct {
	Name         string
	CloudURL     string
	PortalAPIURL string
	TenantID     string
	ClientID     string
	Scopes       []string
	Token        oauth2.Token
}

var profileNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ValidateProfileName accepts lower-case letters, digits, '-' and '_' (it is a
// config key: dots or upper case would change its meaning).
func ValidateProfileName(name string) error {
	if !profileNameRE.MatchString(name) {
		return fmt.Errorf("%w %q: use lower-case letters, digits, '-' and '_'", ErrInvalidProfileName, name)
	}
	return nil
}

// ResolveProfile picks the profile name: --profile, then NOVA_PROFILE, then
// "default". explicit is false only for the default.
func ResolveProfile(flag string) (name, source string, explicit bool) {
	if flag != "" {
		return flag, "flag", true
	}
	if env := os.Getenv(ProfileEnvVar); env != "" {
		return env, "env", true
	}
	return DefaultProfile, "default", false
}

// ProfileConfigured reports whether the config has an entry profiles.<name>,
// valid or not: also a null or non-map entry (viper.IsSet misses
// "default: null"), and any name when profiles itself is not a map.
func ProfileConfigured(name string) bool {
	return profileConfigured(viper.GetViper(), name)
}

// ProfileConfiguredIn is ProfileConfigured on the config snapshot v.
func ProfileConfiguredIn(v *viper.Viper, name string) bool { return profileConfigured(v, name) }

func profileConfigured(v *viper.Viper, name string) bool {
	if v.IsSet(profilesKey + "." + name) {
		return true
	}
	raw := v.Get(profilesKey)
	if raw == nil {
		return false
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return true
	}
	for k := range m {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// LoadProfile reads profiles.<name> from the config.

func LoadProfile(name string) (Profile, error) {
	return loadProfile(viper.GetViper(), name)
}

// LoadProfileFrom is LoadProfile on the config snapshot v, so a profile is
// read from the same state as the entries bound to it.
func LoadProfileFrom(v *viper.Viper, name string) (Profile, error) { return loadProfile(v, name) }

func loadProfile(v *viper.Viper, name string) (Profile, error) {
	if err := ValidateProfileName(name); err != nil {
		return Profile{}, err
	}
	k := profilesKey + "." + name + "."
	if v.GetString(k+"cloud-url") == "" {
		return Profile{}, fmt.Errorf("%w %q", ErrNoProfile, name)
	}
	p := Profile{
		Name:         name,
		CloudURL:     v.GetString(k + "cloud-url"),
		PortalAPIURL: v.GetString(k + "portal-api-url"),
		TenantID:     v.GetString(k + "tenant-id"),
		ClientID:     v.GetString(k + "client-id"),
		Scopes:       v.GetStringSlice(k + "scopes"),
	}
	p.Token.AccessToken = v.GetString(k + "token.access-token")
	p.Token.RefreshToken = v.GetString(k + "token.refresh-token")
	p.Token.TokenType = v.GetString(k + "token.token-type")
	// YAML reads an unquoted RFC 3339 expiry back as a timestamp, not a
	// string; an unreadable one stays zero (counts as expired when renewing)
	p.Token.Expiry = v.GetTime(k + "token.expiry")
	return p, nil
}

// SaveProfile stores p under the config lock. It refuses to rebind an
// existing profile to another NOVA Cloud, also when another process created
// or changed it meanwhile.
func SaveProfile(p Profile) error {
	if err := ValidateProfileName(p.Name); err != nil {
		return err
	}
	return configfile.Update(viper.GetViper(), func(disk *viper.Viper) error {
		k := profilesKey + "." + p.Name
		if bound := disk.GetString(k + ".cloud-url"); bound != "" && bound != p.CloudURL {
			return fmt.Errorf("%w: %q is bound to %s; use another --profile", ErrProfileRetarget, p.Name, bound)
		}
		token := map[string]any{
			"access-token":  p.Token.AccessToken,
			"refresh-token": p.Token.RefreshToken,
			"token-type":    p.Token.Type(),
		}
		if !p.Token.Expiry.IsZero() {
			token["expiry"] = p.Token.Expiry.UTC().Format(time.RFC3339)
		}
		disk.Set(k, map[string]any{
			"cloud-url":      p.CloudURL,
			"portal-api-url": p.PortalAPIURL,
			"tenant-id":      p.TenantID,
			"client-id":      p.ClientID,
			"scopes":         p.Scopes,
			"token":          token,
		})
		return nil
	})
}

// AuthorizeRequest attaches the profile's access token, but only to HTTPS
// requests to the profile's own NOVA Cloud or Portal API host.
func (p Profile) AuthorizeRequest(req *http.Request) error {
	if req.URL.Scheme != "https" || !p.ownsHost(req.URL.Host) {
		return fmt.Errorf("%w: %s", ErrForeignHost, req.URL.Host)
	}
	if p.Token.AccessToken == "" {
		return fmt.Errorf("profile %q is not logged in; run 'nova login --profile %s'", p.Name, p.Name)
	}
	req.Header.Set("Authorization", "Bearer "+p.Token.AccessToken)
	return nil
}

func (p Profile) ownsHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ":443")
	for _, origin := range []string{p.CloudURL, p.PortalAPIURL} {
		if origin != "" && host == strings.TrimPrefix(strings.ToLower(origin), "https://") {
			return true
		}
	}
	return false
}
