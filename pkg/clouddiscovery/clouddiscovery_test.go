package clouddiscovery

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/debug"
	"github.com/wandelbotsgmbh/nova-cli/pkg/version"
)

// Synthetic fixtures only (public repository): no real tenant or client IDs.
const (
	fakeTenant = "00000000-0000-0000-0000-00000000aaaa"
	fakeClient = "00000000-0000-0000-0000-00000000bbbb"
	entraBody  = `{"data":{"novacloud":{"hostname":"x","auth_method":"entra"},"entra":{"tenant_id":"` + fakeTenant + `","client_id":"` + fakeClient + `"}}}`
)

type answer struct {
	status int
	ctype  string
	body   string
	header map[string]string
	err    error
}

// fakeNet answers by URL and records every request; unknown URLs fail like a
// missing host, so nothing can reach a real network.
type fakeNet struct {
	mu       sync.Mutex
	answers  map[string]answer
	requests []*http.Request
}

func (f *fakeNet) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	a, ok := f.answers[req.URL.String()]
	f.mu.Unlock()
	if !ok {
		return nil, errors.New("dial tcp: lookup " + req.URL.Host + ": no such host")
	}
	if a.err != nil {
		return nil, a.err
	}
	h := http.Header{}
	if a.ctype != "" {
		h.Set("Content-Type", a.ctype)
	}
	for k, v := range a.header {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(strings.NewReader(a.body)), Request: req}, nil
}

func (f *fakeNet) urls() []string {
	var u []string
	for _, r := range f.requests {
		u = append(u, r.Method+" "+r.URL.String())
	}
	return u
}

const (
	cloudCfg  = "https://novacloud.cluster.example.com/api/v0/config/cloud"
	portalURL = "https://api.portal.cluster.example.com/"
)

func okNet() *fakeNet {
	return &fakeNet{answers: map[string]answer{
		cloudCfg:  {status: 200, ctype: "application/json; charset=utf-8", body: entraBody},
		portalURL: {status: 404, ctype: "application/json", body: `{}`},
	}}
}

func TestEndpointsMapping(t *testing.T) {
	for in, want := range map[string][2]string{
		"https://novacloud.customer.example.net/":     {"https://novacloud.customer.example.net", "https://api.portal.customer.example.net"},
		"  https://NovaCloud.Cluster.Example.COM  ":   {"https://novacloud.cluster.example.com", "https://api.portal.cluster.example.com"},
		"https://novacloud.robots.customer-a.example": {"https://novacloud.robots.customer-a.example", "https://api.portal.robots.customer-a.example"},
	} {
		cloud, portal, err := Endpoints(in)
		if err != nil || cloud != want[0] || portal != want[1] {
			t.Errorf("Endpoints(%q) = %q, %q, %v; want %q, %q", in, cloud, portal, err, want[0], want[1])
		}
	}
}

func TestEndpointsRejectsInvalidInput(t *testing.T) {
	for _, in := range []string{
		"",
		"novacloud.cluster.example.com",
		"http://novacloud.cluster.example.com",
		"ftp://novacloud.cluster.example.com",
		"https://",
		"https://user:pw@novacloud.cluster.example.com",
		"https://novacloud.cluster.example.com:8443",
		"https://novacloud.cluster.example.com/api",
		"https://novacloud.cluster.example.com?x=1",
		"https://novacloud.cluster.example.com#frag",
		"https://portal.cluster.example.com",
		"https://api.portal.cluster.example.com",
		"https://www.novacloud.cluster.example.com",
		"https://novacloudx.cluster.example.com",
		"https://novacloud.example",
		"https://novacloud",
		"https://127.0.0.1",
		"https://[::1]",
		"https://novacloud..example.com",
		"https://novacloud.-bad.example.com",
		"https://novacloud.exa_mple.com",
		"https://novacloud.example.com.",
	} {
		if c, p, err := Endpoints(in); !errors.Is(err, ErrInvalidURL) {
			t.Errorf("Endpoints(%q) = %q, %q, %v; want ErrInvalidURL", in, c, p, err)
		}
	}
}

func TestInvalidInputMakesNoRequest(t *testing.T) {
	f := okNet()
	_, err := Discoverer{Transport: f}.Discover(context.Background(), "https://cluster.example.com")
	if !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("err = %v", err)
	}
	if len(f.requests) != 0 {
		t.Fatalf("requests = %v, want none", f.urls())
	}
}

func TestDiscoverEntra(t *testing.T) {
	f := okNet()
	res, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
	if err != nil {
		t.Fatal(err)
	}
	want := Result{CloudURL: "https://novacloud.cluster.example.com", PortalAPIURL: "https://api.portal.cluster.example.com", AuthMethod: "entra"}
	if res.CloudURL != want.CloudURL || res.PortalAPIURL != want.PortalAPIURL || res.AuthMethod != want.AuthMethod {
		t.Fatalf("res = %+v", res)
	}
	if res.Entra == nil || res.Entra.TenantID != fakeTenant || res.Entra.ClientID != fakeClient {
		t.Fatalf("entra = %+v", res.Entra)
	}
	// exactly these two anonymous GETs, in this order
	got := f.urls()
	if len(got) != 2 || got[0] != "GET "+cloudCfg || got[1] != "GET "+portalURL {
		t.Fatalf("requests = %v", got)
	}
	for _, r := range f.requests {
		for _, h := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
			if r.Header.Get(h) != "" {
				t.Errorf("%s carries %s", r.URL, h)
			}
		}
		if r.Body != nil && r.Body != http.NoBody {
			t.Errorf("%s has a body", r.URL)
		}
		if r.URL.User != nil {
			t.Errorf("%s has user info", r.URL)
		}
	}
}

// The Portal API comes from the supplied host only, never from metadata.
func TestPortalIgnoresReturnedHosts(t *testing.T) {
	f := okNet()
	f.answers[cloudCfg] = answer{status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"hostname":"novacloud.evil.example.net","auth_method":"entra","portal_api_url":"https://api.portal.evil.example.net"},"entra":{"tenant_id":"t","client_id":"c"},"openfga":{"api_url":"https://evil.example.net"}}}`}
	res, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if res.PortalAPIURL != "https://api.portal.cluster.example.com" {
		t.Fatalf("portal = %q", res.PortalAPIURL)
	}
	for _, u := range f.urls() {
		if strings.Contains(u, "evil") {
			t.Fatalf("contacted %s", u)
		}
	}
}

func TestNonEntraHasNoEntraConfig(t *testing.T) {
	f := okNet()
	f.answers[cloudCfg] = answer{status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"auth_method":"auth0"},"entra":{"tenant_id":"t","client_id":"c"}}}`}
	res, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if res.AuthMethod != "auth0" || res.Entra != nil {
		t.Fatalf("res = %+v", res)
	}
}

func TestBadMetadata(t *testing.T) {
	for name, a := range map[string]answer{
		"status 404":        {status: 404, ctype: "application/json", body: `{}`},
		"status 500":        {status: 500, ctype: "application/json", body: `{}`},
		"html page":         {status: 200, ctype: "text/html", body: `<html>login</html>`},
		"ingress 401 page":  {status: 200, ctype: "text/plain", body: `Error 401: Unauthorized`},
		"no content type":   {status: 200, body: entraBody},
		"malformed":         {status: 200, ctype: "application/json", body: `{"data":`},
		"wrong shape":       {status: 200, ctype: "application/json", body: `{"data":{"novacloud":"entra"}}`},
		"no auth_method":    {status: 200, ctype: "application/json", body: `{"data":{"entra":{"tenant_id":"t","client_id":"c"}}}`},
		"entra no tenant":   {status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"auth_method":"entra"},"entra":{"client_id":"c"}}}`},
		"entra no client":   {status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"auth_method":"entra"},"entra":{"tenant_id":"t"}}}`},
		"entra blank ids":   {status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"auth_method":"entra"},"entra":{"tenant_id":" ","client_id":""}}}`},
		"too large":         {status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"auth_method":"entra"}},"pad":"` + strings.Repeat("x", maxBody) + `"}`},
		"empty body":        {status: 200, ctype: "application/json", body: ``},
		"top-level not obj": {status: 200, ctype: "application/json", body: `[]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := okNet()
			f.answers[cloudCfg] = a
			_, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
			if !errors.Is(err, ErrUnusableMetadata) {
				t.Fatalf("err = %v, want ErrUnusableMetadata", err)
			}
			if len(f.requests) != 1 {
				t.Fatalf("requests = %v, want only the metadata request", f.urls())
			}
		})
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	for _, code := range []int{301, 302, 307, 308} {
		// metadata redirect
		f := okNet()
		f.answers[cloudCfg] = answer{status: code, header: map[string]string{"Location": "https://portal.wandelbots.io/"}}
		_, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
		if !errors.Is(err, ErrRedirect) {
			t.Errorf("metadata %d: err = %v", code, err)
		}
		if got := f.urls(); len(got) != 1 {
			t.Errorf("metadata %d: requests = %v", code, got)
		}

		// portal redirect
		f = okNet()
		f.answers[portalURL] = answer{status: code, header: map[string]string{"Location": "https://api.portal.wandelbots.io/"}}
		_, err = Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
		if !errors.Is(err, ErrRedirect) {
			t.Errorf("portal %d: err = %v", code, err)
		}
		if got := f.urls(); len(got) != 2 {
			t.Errorf("portal %d: requests = %v", code, got)
		}
	}
}

func TestPortalUnreachable(t *testing.T) {
	for name, a := range map[string]*answer{
		"no such host": nil,
		"502":          {status: 502, ctype: "text/html", body: "bad gateway"},
		"503":          {status: 503},
	} {
		t.Run(name, func(t *testing.T) {
			f := okNet()
			if a == nil {
				delete(f.answers, portalURL)
			} else {
				f.answers[portalURL] = *a
			}
			res, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
			if !errors.Is(err, ErrPortalUnreachable) || res != nil {
				t.Fatalf("res, err = %+v, %v", res, err)
			}
			if !strings.Contains(err.Error(), "api.portal.cluster.example.com") {
				t.Errorf("error doesn't name the portal: %v", err)
			}
			// no fallback to another portal
			for _, u := range f.urls() {
				if strings.Contains(u, "wandelbots.io") {
					t.Errorf("fell back to %s", u)
				}
			}
			if len(f.requests) != 2 {
				t.Errorf("requests = %v", f.urls())
			}
		})
	}
}

func TestPortalAnswersBelow500CountAsReachable(t *testing.T) {
	for _, code := range []int{200, 401, 403, 404} {
		f := okNet()
		f.answers[portalURL] = answer{status: code}
		if _, err := (Discoverer{Transport: f}).Discover(context.Background(), "https://novacloud.cluster.example.com"); err != nil {
			t.Errorf("%d: %v", code, err)
		}
	}
}

func TestCloudUnreachable(t *testing.T) {
	f := okNet()
	delete(f.answers, cloudCfg)
	_, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
	if !errors.Is(err, ErrCloudUnreachable) {
		t.Fatalf("err = %v", err)
	}
	if len(f.requests) != 1 {
		t.Fatalf("requests = %v, portal must not be probed", f.urls())
	}
}

// Distinct cluster domains reach only their own hosts.
func TestDistinctDomains(t *testing.T) {
	f := &fakeNet{answers: map[string]answer{
		"https://novacloud.a.example.com/api/v0/config/cloud": {status: 200, ctype: "application/json", body: entraBody},
		"https://api.portal.a.example.com/":                   {status: 404},
		"https://novacloud.b.example.org/api/v0/config/cloud": {status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"auth_method":"entra"},"entra":{"tenant_id":"tb","client_id":"cb"}}}`},
		"https://api.portal.b.example.org/":                   {status: 401},
	}}
	d := Discoverer{Transport: f}
	a, err := d.Discover(context.Background(), "https://novacloud.a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.Discover(context.Background(), "https://novacloud.b.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if a.PortalAPIURL != "https://api.portal.a.example.com" || b.PortalAPIURL != "https://api.portal.b.example.org" || b.Entra.TenantID != "tb" || a.Entra.TenantID != fakeTenant {
		t.Fatalf("a = %+v, b = %+v", a, b)
	}
	want := []string{
		"GET https://novacloud.a.example.com/api/v0/config/cloud",
		"GET https://api.portal.a.example.com/",
		"GET https://novacloud.b.example.org/api/v0/config/cloud",
		"GET https://api.portal.b.example.org/",
	}
	if got := f.urls(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests = %v", got)
	}
}

func TestErrorsCarryNoSecrets(t *testing.T) {
	f := okNet()
	f.answers[cloudCfg] = answer{status: 200, ctype: "application/json", body: `{"data":{"novacloud":{"auth_method":"entra"},"entra":{"tenant_id":"` + fakeTenant + `"}},"secret":"s3cr3t"}`}
	_, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
	if err == nil || strings.Contains(err.Error(), fakeTenant) || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("err = %v", err)
	}
}

type slowNet struct{}

func (slowNet) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestRequestsAreBounded(t *testing.T) {
	start := time.Now()
	_, err := Discoverer{Transport: slowNet{}, Timeout: 50 * time.Millisecond}.Discover(context.Background(), "https://novacloud.cluster.example.com")
	if !errors.Is(err, ErrCloudUnreachable) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("timeout not applied")
	}
}

// A redirect whose Location doesn't parse is still a redirect, and neither its
// Location nor raw transport errors end up in the error.
func TestMalformedRedirectAndRawErrorsStayOut(t *testing.T) {
	const bad = "https://evil.example.com/%zz?token=s3cr3t"
	for _, stage := range []string{cloudCfg, portalURL} {
		f := okNet()
		f.answers[stage] = answer{status: 302, header: map[string]string{"Location": bad}}
		_, err := Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
		if !errors.Is(err, ErrRedirect) || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "evil") {
			t.Errorf("%s: err = %v", stage, err)
		}
		if want := map[string]int{cloudCfg: 1, portalURL: 2}[stage]; len(f.requests) != want {
			t.Errorf("%s: requests = %v", stage, f.urls())
		}

		f = okNet()
		f.answers[stage] = answer{err: errors.New("proxy said: token=s3cr3t")}
		_, err = Discoverer{Transport: f}.Discover(context.Background(), "https://novacloud.cluster.example.com")
		if err == nil || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%s transport: err = %v", stage, err)
		}
	}
}

// With debug output on, the default transport path must not log untrusted
// answers: no Location (also with an encoded query key), body or raw error.
func TestDefaultTransportDebugLogsNoUntrustedData(t *testing.T) {
	const leak = "s3cr3t"
	bad := "https://evil.example.com/%zz?%74oken=" + leak
	cases := map[string]func(*fakeNet, string){
		"redirect": func(f *fakeNet, s string) {
			f.answers[s] = answer{status: 302, header: map[string]string{"Location": bad}}
		},
		"transport": func(f *fakeNet, s string) { f.answers[s] = answer{err: errors.New("proxy said: %74oken=" + leak)} },
		"body": func(f *fakeNet, s string) {
			f.answers[s] = answer{status: 500, ctype: "text/plain", body: "oops " + leak}
		},
	}
	for name, mutate := range cases {
		for _, stage := range []string{cloudCfg, portalURL} {
			f := okNet()
			mutate(f, stage)
			var buf strings.Builder
			orig := http.DefaultTransport
			http.DefaultTransport = f
			debug.Enable(true)
			debug.SetOutput(&buf)
			_, err := Discover(context.Background(), "https://novacloud.cluster.example.com")
			debug.Enable(false)
			debug.SetOutput(nil)
			http.DefaultTransport = orig
			if err == nil || strings.Contains(err.Error(), leak) || strings.Contains(err.Error(), "evil") {
				t.Errorf("%s %s: err = %v", name, stage, err)
			}
			if out := buf.String(); strings.Contains(out, leak) || strings.Contains(out, "evil") {
				t.Errorf("%s %s: debug output leaks:\n%s", name, stage, out)
			}
			for _, r := range f.requests {
				if r.Header.Get("User-Agent") != version.UserAgent() {
					t.Errorf("%s %s: User-Agent = %q", name, stage, r.Header.Get("User-Agent"))
				}
			}
		}
	}
}
