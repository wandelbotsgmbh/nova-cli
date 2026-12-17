package oauth

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"golang.org/x/oauth2"
)

func withProfileConfig(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	viper.Reset()
	viper.SetConfigFile(file)
	if err := viper.ReadInConfig(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(viper.Reset)
	return file
}

func testProfile(name, cloud string) Profile {
	return Profile{
		Name: name, CloudURL: "https://novacloud." + cloud, PortalAPIURL: "https://api.portal." + cloud,
		TenantID: testTenant, ClientID: testClient, Scopes: []string{testScope},
		Token: oauth2.Token{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer"},
	}
}

func TestSaveProfileKeepsLegacyAndProtectsFile(t *testing.T) {
	file := withProfileConfig(t, "token:\n  token:\n    access_token: legacy\n")
	if err := SaveProfile(testProfile("default", "a.example")); err != nil {
		t.Fatal(err)
	}
	p, err := LoadProfile("default")
	if err != nil || p.Token.AccessToken != "at" || p.PortalAPIURL != "https://api.portal.a.example" || p.Scopes[0] != testScope {
		t.Fatalf("%+v %v", p, err)
	}
	b, _ := os.ReadFile(file)
	if !strings.Contains(string(b), "access_token: legacy") {
		t.Errorf("legacy login lost:\n%s", b)
	}
	if info, _ := os.Stat(file); runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		t.Errorf("config readable by others: %v", info.Mode().Perm())
	}
}

// Another process bound the profile meanwhile: the save is refused under the lock.
func TestSaveProfileRefusesRetarget(t *testing.T) {
	file := withProfileConfig(t, "")
	if err := SaveProfile(testProfile("x", "a.example")); err != nil {
		t.Fatal(err)
	}
	viper.Reset() // this process's stale copy has no profile
	viper.SetConfigFile(file)
	if err := SaveProfile(testProfile("x", "b.example")); !errors.Is(err, ErrProfileRetarget) {
		t.Fatalf("err = %v", err)
	}
	_ = viper.ReadInConfig()
	if p, _ := LoadProfile("x"); p.CloudURL != "https://novacloud.a.example" {
		t.Errorf("retargeted to %s", p.CloudURL)
	}
}

func TestProfileNames(t *testing.T) {
	for _, n := range []string{"default", "line-1", "a_b"} {
		if ValidateProfileName(n) != nil {
			t.Errorf("%q rejected", n)
		}
	}
	for _, n := range []string{"", "A", "a.b", "-a", "a b", strings.Repeat("a", 64)} {
		if ValidateProfileName(n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
}

func TestResolveProfile(t *testing.T) {
	t.Setenv(ProfileEnvVar, "")
	if n, s, e := ResolveProfile(""); n != "default" || s != "default" || e {
		t.Error(n, s, e)
	}
	t.Setenv(ProfileEnvVar, "env")
	if n, s, _ := ResolveProfile(""); n != "env" || s != "env" {
		t.Error(n, s)
	}
	if n, s, _ := ResolveProfile("flag"); n != "flag" || s != "flag" {
		t.Error(n, s)
	}
}

func TestAuthorizeRequestOnlyOwnHosts(t *testing.T) {
	p := testProfile("x", "a.example")
	for _, u := range []string{"https://api.portal.a.example/v1/instances", "https://novacloud.a.example:443/x"} {
		req, _ := http.NewRequest("GET", u, nil)
		if err := p.AuthorizeRequest(req); err != nil || req.Header.Get("Authorization") != "Bearer at" {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"http://api.portal.a.example/", "https://api.portal.b.example/", "https://api.portal.a.example.evil/", "https://portal.wandelbots.io/", "https://api.portal.a.example:8443/"} {
		req, _ := http.NewRequest("GET", u, nil)
		if err := p.AuthorizeRequest(req); !errors.Is(err, ErrForeignHost) || req.Header.Get("Authorization") != "" {
			t.Errorf("%s: token attached (%v)", u, err)
		}
	}
}
