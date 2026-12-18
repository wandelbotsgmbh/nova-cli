package portal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/httpx"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
	"github.com/wandelbotsgmbh/nova-cli/pkg/version"
)

const (
	portalProd = "https://api.portal.wandelbots.io/"
	portalStg  = "https://api.portal.stg.wandelbots.io/"
	portalDev  = "https://api.portal.dev.wandelbots.io/"
)

type Portal struct {
	client *ClientWithResponses
}

// The portal handles one creation per account at a time and answers a second one with
// 409 ("already in progress"); its lock only lasts while the first request is processed
// (about a second). The 409 creates nothing, so the request is sent again.
var (
	createRetryInterval = 5 * time.Second
	createRetryTimeout  = 3 * time.Minute
	// createRetryLog receives the retry notes (stderr; tests replace it)
	createRetryLog io.Writer = os.Stderr
)

// retryWhileCreationInProgress sends a create request again while the portal answers
// 409, up to createRetryTimeout.
func retryWhileCreationInProgress(create func() (int, error)) error {
	deadline := time.Now().Add(createRetryTimeout)
	for {
		status, err := create()
		if status != http.StatusConflict || time.Now().After(deadline) {
			return err
		}
		// jitter, so callers that got their 409 together don't retry in lockstep
		wait := createRetryInterval/2 + rand.N(createRetryInterval)
		fmt.Fprintf(createRetryLog, "another instance creation of this account is in progress (another terminal, agent, CI job or the portal); retrying in %s\n", wait.Round(time.Second))
		time.Sleep(wait)
	}
}

type Instance struct {
	InstanceId string
	Host       string
}

func NewPortal(environment oauth.AuthEnvironment) (*Portal, error) {
	host := getPortalHost(environment)

	if err := oauth.RefreshTokenOrLogin(host); err != nil {
		return nil, err
	}
	return newPortal(host)
}

// NewPortalNonInteractive is like NewPortal but never starts the interactive device
// login: it fails if the stored login of the environment can't be refreshed. For
// best-effort lookups (listings, completion) that must not wait for a browser.
func NewPortalNonInteractive(environment oauth.AuthEnvironment) (*Portal, error) {
	if err := oauth.RefreshToken(context.Background(), environment); err != nil {
		return nil, err
	}
	return newPortal(getPortalHost(environment))
}

// NewProfilePortal is the Portal API of a customer-hosted NOVA Cloud profile
// (its derived https://api.portal.<cluster-domain>), authorized only by that
// profile's session. Redirects are never followed, so the token never leaves
// for another host, and there is no fallback to portal.wandelbots.io.
func NewProfilePortal(s *oauth.ProfileSession) (*Portal, error) {
	if s == nil || s.PortalAPIURL() == "" {
		return nil, errors.New("no Portal API for this profile")
	}
	hc := *httpx.Client()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client, err := NewClientWithResponses(strings.TrimSuffix(s.PortalAPIURL(), "/")+"/",
		WithHTTPClient(&hc), WithRequestEditorFn(s.EditRequest), WithRequestEditorFn(version.SetUserAgent))
	if err != nil {
		return nil, err
	}
	return &Portal{client: client}, nil
}

func newPortal(host string) (*Portal, error) {
	// the legacy login never follows a redirect into a profile's destination
	hc := httpx.Client()
	hc.CheckRedirect = oauth.NoRedirectIntoProfile
	client, error := NewClientWithResponses(host, WithHTTPClient(hc), WithRequestEditorFn(oauth.SetAuthForClient), WithRequestEditorFn(version.SetUserAgent))
	if error != nil {
		return nil, error
	}
	return &Portal{
		client: client,
	}, nil
}

// ListRegistryCredentials retrieves the image-registry credentials for the
// authenticated user from the developer portal.
func (p *Portal) ListRegistryCredentials() (RegistryCredentialsList, error) {
	resp, err := p.client.ListMyRegistryCredentialsWithResponse(context.Background())
	if err != nil {
		return nil, err
	}

	if resp.JSON200 == nil {
		return nil, fmt.Errorf("failed to list registry credentials: %d %s", resp.StatusCode(), string(resp.Body))
	}

	return *resp.JSON200, nil
}

// GetLatestVersion returns the latest Wandelbots NOVA version for the given
// release channel. The endpoint responds with the version as a plain-text
// string. currentVersion may be empty for a fresh install.
func (p *Portal) GetLatestVersion(channel ReleaseChannel, currentVersion string) (string, error) {
	resp, err := p.client.GetLatestVersionWithResponse(
		context.Background(), channel, &GetLatestVersionParams{CurrentVersion: currentVersion},
	)
	if err != nil {
		return "", err
	}

	if resp.StatusCode() != 200 {
		return "", fmt.Errorf("failed to get latest version: %d %s", resp.StatusCode(), string(resp.Body))
	}

	// Body is text/plain; trim whitespace and any surrounding quotes.
	version := strings.TrimSpace(string(resp.Body))
	version = strings.Trim(version, `"`)
	return version, nil
}

func (p *Portal) DeleteInstance(instanceId string) error {
	resp, err := p.client.DeleteInstanceWithResponse(context.Background(), instanceId)
	if err != nil {
		return err
	}

	if resp.JSON200 != nil {
		return nil
	}

	return fmt.Errorf("failed to delete instance: %d %s", resp.StatusCode(), string(resp.Body))
}

func (p *Portal) CreateInstance(name string) (Instance, error) {
	body := CreateInstanceJSONRequestBody{
		SandboxName: name,
	}
	var resp *CreateInstanceResponse
	err := retryWhileCreationInProgress(func() (int, error) {
		var err error
		resp, err = p.client.CreateInstanceWithResponse(context.Background(), body)
		if err != nil {
			return 0, err
		}
		return resp.StatusCode(), nil
	})
	if err != nil {
		return Instance{}, err
	}

	if resp.JSON200 == nil {
		return Instance{}, fmt.Errorf("failed to create instance: %d %s", resp.StatusCode(), string(resp.Body))
	}

	return Instance{
		InstanceId: resp.JSON200.InstanceId,
		Host:       resp.JSON200.Host,
	}, nil
}

func (p *Portal) CreateInstanceDev(name string, chart, version *string, ttlMinutes *int) (Instance, error) {
	body := CreateCustomInstanceJSONRequestBody{
		SandboxName: name,
		TtlMinutes:  ttlMinutes,
		Version:     version,
	}

	if chart != nil {
		c := CustomInstanceRequestChart(*chart)
		body.Chart = &c
	}

	var resp *CreateCustomInstanceResponse
	err := retryWhileCreationInProgress(func() (int, error) {
		var err error
		resp, err = p.client.CreateCustomInstanceWithResponse(context.Background(), body)
		if err != nil {
			return 0, err
		}
		return resp.StatusCode(), nil
	})
	if err != nil {
		return Instance{}, err
	}

	if resp.JSON200 == nil {
		return Instance{}, fmt.Errorf("failed to create instance: %d %s", resp.StatusCode(), string(resp.Body))
	}

	return Instance{
		InstanceId: resp.JSON200.InstanceId,
		Host:       resp.JSON200.Host,
	}, nil
}

func (p *Portal) ListInstances() ([]UserInstance, error) {
	resp, err := p.client.GetUserInstancesWithResponse(context.Background())
	if err != nil {
		return nil, err
	}

	if resp.JSON200 == nil {
		return nil, fmt.Errorf("failed to list instances: %d %s", resp.StatusCode(), string(resp.Body))
	}
	return resp.JSON200.Instances, nil
}

func (p *Portal) GetInstance(instanceId string) (UserInstance, error) {
	instances, err := p.ListInstances()
	if err != nil {
		return UserInstance{}, err
	}

	for _, instance := range instances {
		if instance.InstanceId == strings.TrimSpace(instanceId) {
			return instance, nil
		}
	}

	return UserInstance{}, ErrInstanceNotFound
}

var ErrInstanceNotFound = errors.New("the given instance was not found")

func (p *Portal) UpdateInstanceState(instanceId string, state StateUpdateState) error {
	body := UpdateInstanceStateJSONRequestBody{
		State: state,
	}

	resp, err := p.client.UpdateInstanceStateWithResponse(context.Background(), instanceId, body)
	if err != nil {
		return err
	}

	if resp.JSON200 == nil {
		return fmt.Errorf("failed to update instance state: %d %s", resp.StatusCode(), string(resp.Body))
	}

	return nil
}

// ExtendInstance pushes the expiry of a cloud instance out by the portal's extension
// step; read the new expiry with GetInstance.
func (p *Portal) ExtendInstance(instanceId string) error {
	resp, err := p.client.ExtendInstanceWithResponse(context.Background(), instanceId)
	if err != nil {
		return err
	}
	// the spec declares 201, accept any success
	if resp.StatusCode() < 200 || resp.StatusCode() > 299 {
		return fmt.Errorf("failed to extend instance: %d %s", resp.StatusCode(), string(resp.Body))
	}
	return nil
}

// Default to production if unknown environment
func getPortalHost(env oauth.AuthEnvironment) string {
	switch env {
	case oauth.AuthProd:
		return portalProd
	case oauth.AuthStg:
		return portalStg
	case oauth.AuthDev:
		return portalDev
	default:
		return portalProd
	}
}
