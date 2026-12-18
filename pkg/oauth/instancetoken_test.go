package oauth

import (
	"net/http"
	"testing"
)

func TestInstanceTokenOnlyForItsHost(t *testing.T) {
	// a portal login exists, so a missing instance token would fall back to it
	withConfig(t, "default-env: prod\nlogins:\n  prod:\n    authenvironment: prod\n    oauth2token:\n      accesstoken: portal-token\n")
	t.Cleanup(func() { SetInstanceToken("", "") })

	SetInstanceToken("https://abc.instance.customer.wandelbots.io/", "instance-token")

	tests := []struct {
		url  string
		want string
	}{
		{"https://abc.instance.customer.wandelbots.io/api/v2/system/version", "Bearer instance-token"},
		{"https://ABC.instance.customer.wandelbots.io:443/api/v1/cells", "Bearer instance-token"},
		// never to the portal or another instance
		{"https://api.portal.wandelbots.io/v1/instances", "Bearer portal-token"},
		{"https://other.instance.customer.wandelbots.io/api/v2/cells", "Bearer portal-token"},
	}
	for _, tt := range tests {
		req, _ := http.NewRequest(http.MethodGet, tt.url, nil)
		if err := SetAuthForRequest(req); err != nil {
			t.Fatalf("%s: %v", tt.url, err)
		}
		if got := req.Header.Get("Authorization"); got != tt.want {
			t.Errorf("%s: Authorization = %q, want %q", tt.url, got, tt.want)
		}
	}
}

func TestInstanceTokenSkipsPortalLogin(t *testing.T) {
	withConfig(t, "")
	t.Cleanup(func() { SetInstanceToken("", "") })

	// no portal login: without the instance token this is an error
	if err := RefreshTokenOrLogin("abc.instance.customer.wandelbots.io"); err == nil {
		t.Fatal("expected an error without any login")
	}
	SetInstanceToken("abc.instance.customer.wandelbots.io", "instance-token")
	if err := RefreshTokenOrLogin("https://abc.instance.customer.wandelbots.io"); err != nil {
		t.Fatalf("instance token should skip the portal login: %v", err)
	}
	if err := RefreshTokenOrLogin("api.portal.wandelbots.io"); err == nil {
		t.Fatal("the portal still needs the portal login")
	}
}

func TestInstanceTokenCleared(t *testing.T) {
	SetInstanceToken("a.example", "x")
	SetInstanceToken("", "")
	if _, ok := InstanceToken("a.example"); ok {
		t.Fatal("token should be cleared")
	}
}
