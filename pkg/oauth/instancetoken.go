package oauth

import (
	"net"
	"net/url"
	"strings"
	"sync"
)

// InstanceTokenEnvVar holds an access token for the targeted instance. Instances that
// don't accept the portal login (e.g. a customer's NOVA Cloud with its own identity
// provider) are reached with it instead.
const InstanceTokenEnvVar = "NOVA_INSTANCE_TOKEN"

var (
	instanceTokenMu   sync.RWMutex
	instanceTokenHost string
	instanceToken     string
)

// SetInstanceToken makes SetAuthForRequest send token to host, instead of the portal
// login, and lets RefreshTokenOrLogin skip the portal login for it. Only host gets the
// token, never the portal. An empty token or host clears it.
func SetInstanceToken(host, token string) {
	instanceTokenMu.Lock()
	defer instanceTokenMu.Unlock()
	if host == "" || token == "" {
		instanceTokenHost, instanceToken = "", ""
		return
	}
	instanceTokenHost, instanceToken = hostname(host), token
}

// InstanceToken returns the instance token for host, if one is set for it.
func InstanceToken(host string) (string, bool) {
	instanceTokenMu.RLock()
	defer instanceTokenMu.RUnlock()
	if instanceToken == "" || hostname(host) != instanceTokenHost {
		return "", false
	}
	return instanceToken, true
}

// hostname returns the lower-case host name of a URL, host:port or bare host.
func hostname(host string) string {
	if u, err := url.Parse(host); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}
