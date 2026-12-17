package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/wandelbotsgmbh/nova-cli/pkg/clouddiscovery"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
)

// Replaced in tests: discovery, the Entra token transport and the browser.
var (
	discoverCloud = func(ctx context.Context, cloudURL string) (*clouddiscovery.Result, error) {
		return clouddiscovery.Discover(ctx, cloudURL)
	}
	entraInteraction = func(cmd *cobra.Command) oauth.Interaction {
		return oauth.Interaction{
			Out:         cmd.ErrOrStderr(),
			Browser:     oauth.HasLocalBrowser(),
			SSH:         oauth.InSSHSession(),
			OpenBrowser: oauth.LaunchBrowser,
			Client:      oauth.EntraClient(nil),
		}
	}
)

// profileLogin signs in to a customer-hosted NOVA Cloud and stores the login in
// a profile (ADR-0021). It never uses or changes the portal.wandelbots.io logins.
func profileLogin(cmd *cobra.Command, ctx context.Context) error {
	if authEnvironment != "" || authRefreshToken != "" || os.Getenv(envVarName) != "" {
		return errors.New("--cloud-url and profiles (--profile, NOVA_PROFILE) can't be combined with --env, --token or NOVA_ENV")
	}
	name, source, _ := oauth.ResolveProfile(loginProfile)
	if err := oauth.ValidateProfileName(name); err != nil {
		return err
	}
	existing, err := oauth.LoadProfile(name)
	exists := err == nil
	if err != nil && !errors.Is(err, oauth.ErrNoProfile) {
		return err
	}

	cloudURL := existing.CloudURL
	if loginCloudURL != "" {
		cloud, _, err := clouddiscovery.Endpoints(loginCloudURL)
		if err != nil {
			return err
		}
		if exists && cloud != existing.CloudURL {
			return fmt.Errorf("%w: profile %q (from %s) is bound to %s, not %s; use another --profile", oauth.ErrProfileRetarget, name, source, existing.CloudURL, cloud)
		}
		cloudURL = cloud
	} else if !exists {
		return fmt.Errorf("%w %q (from %s); create it with 'nova login --cloud-url https://novacloud.<cluster-domain> --profile %s'", oauth.ErrNoProfile, name, source, name)
	}

	res, err := discoverCloud(ctx, cloudURL)
	if err != nil {
		return err
	}
	policy, err := res.CLIPolicy()
	if err != nil {
		return fmt.Errorf("%s can't be logged in to from the CLI: %w; ask its operator to publish data.entra.cli", cloudURL, err)
	}
	tok, err := oauth.EntraLogin(ctx, policy, entraInteraction(cmd))
	if err != nil {
		return err
	}
	if err := oauth.SaveProfile(oauth.Profile{
		Name:         name,
		CloudURL:     res.CloudURL,
		PortalAPIURL: res.PortalAPIURL,
		TenantID:     policy.TenantID,
		ClientID:     policy.ClientID,
		Scopes:       policy.Scopes,
		Token:        *tok,
	}); err != nil {
		return err
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Login successful (profile %s, %s)\n", name, res.CloudURL)
	return nil
}
