package cmd

import (
	"context"
	"errors"
	"fmt"

	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
)

var authEnvironment string
var authRefreshToken string
var loginCloudURL string
var loginProfile string

var loginCmd = &cobra.Command{
	Use:   "login",
	Short: "Log in to portal.wandelbots.io or a customer-hosted NOVA Cloud",
	Long: `Log in to portal.wandelbots.io, or with --cloud-url to a customer-hosted NOVA Cloud.

You have the option to choose between an interactive login or directly provide a refresh token for non-interactive environments like CI/CD pipelines.
For wandelbots internal development purposes, you can also specify the environment to login into via --env (dev, stg, prod) flag.
Each environment keeps its own login; the last one you log in to becomes the default for
commands that don't target a cloud instance. Cloud instances remember their environment,
and --env / NOVA_ENV override it for a single command.

Without --env, 'nova login' logs in to the current environment: NOVA_ENV, else the one of
the targeted cloud instance, else the default (prod on a fresh configuration). So logging
in again never switches the default to another environment.

Customer-hosted NOVA Cloud (profiles)
--cloud-url https://novacloud.<cluster-domain> signs in with the deployment's Microsoft
Entra ID and stores the login in a profile (like AWS CLI profiles): --profile, else
NOVA_PROFILE, else "default". A profile stays bound to its NOVA Cloud; logging in to
another one needs another profile. 'nova login --profile NAME' (or NOVA_PROFILE) signs in
again to the profile's NOVA Cloud. Profiles never fall back to the portal.wandelbots.io
login, and --env, --token and NOVA_ENV can't be combined with them.

The deployment's public configuration decides which sign-in flows the CLI may use; a
deployment that doesn't publish a CLI policy can't be logged in to. With a browser on
this machine and the browser flow allowed, the CLI signs in with the browser
(Authorization Code with PKCE). Otherwise, if allowed, it shows a link and a code to
enter on any device (Device Code); a deployment that allows only Device Code always uses
it, even with a browser here, and the CLI then also tries to open the page. If the
browser can't be launched, the CLI switches to Device Code when allowed, else it prints
the link to open by hand. Over SSH with only the browser flow allowed, it prints the
link and the callback port P: open a second terminal on the machine with the browser,
run 'ssh -N -L 127.0.0.1:P:127.0.0.1:P <user>@<ssh-host>' there, then open the link and
keep the tunnel open until the login is confirmed. Profiles store the login in the
config's profiles section, not in the portal login.

Other commands use a profile with --profile or NOVA_PROFILE, or automatically for cloud
instances bound to it ('nova --profile NAME instance list/select/create'). The access
token is renewed silently while the identity provider allows it; when it requires a new
sign-in, commands (also 'nova mcp' and keep-alive) fail with
'run nova login --profile NAME' instead of opening a browser.
`,
	Example: `
# Login via interactive device auth flow
nova login

# Login via provided refresh token.
# To optain such a refresh token you can do "nova login" on your local machine
# and after successful login copy the token from "~/.nova/config.yaml" file.
nova login --token <your-refresh-token>

# Login into a specific environment (dev, stg, prod)
nova login --env dev

# Login to a customer-hosted NOVA Cloud (stored in the profile "default")
nova login --cloud-url https://novacloud.example.com

# Keep a second NOVA Cloud in a named profile and sign in to it again later
nova login --cloud-url https://novacloud.other.example.com --profile other
NOVA_PROFILE=other nova login
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := context.Background()

		// an explicit but empty selector must not fall through to the portal login
		for _, name := range []string{"cloud-url", "profile"} {
			if f := cmd.Flags().Lookup(name); f.Changed && strings.TrimSpace(f.Value.String()) == "" {
				return fmt.Errorf("--%s must not be empty", name)
			}
		}
		if loginCloudURL != "" || loginProfile != "" || os.Getenv(oauth.ProfileEnvVar) != "" {
			return profileLogin(cmd, ctx)
		}

		// the root's pre-run resolved the current environment (NOVA_ENV, the targeted
		// cloud instance's, the default); login's own --env isn't the global flag
		env := portalEnvironment
		if authEnvironment != "" {
			var err error
			if env, err = oauth.ParseEnvironment(authEnvironment); err != nil {
				return err
			}
		}
		oauth.SetActiveEnvironment(env)

		if err := portalLogin(ctx, env, authRefreshToken); err != nil {
			return err
		}

		// the last explicit login sets the default environment (as before, where the
		// single login decided it); logins of other environments are kept
		if err := oauth.SetDefaultEnvironment(env); err != nil {
			return err
		}
		cmd.Printf("Login successful (%s)\n", env)
		return nil
	},
}

// portalLogin logs in to env, with refreshToken if given, else with the stored login or
// the device flow. Replaced in tests.
var portalLogin = func(ctx context.Context, env oauth.AuthEnvironment, refreshToken string) error {
	if refreshToken != "" {
		return oauth.LoginWithProvidedRefreshToken(ctx, env, refreshToken)
	}
	return oauth.LoginWithRefreshToken(ctx, env, true)
}

var viewTokenCmd = &cobra.Command{
	Use:   "token",
	Short: "Prints the a valid login token.",
	Long: `This will print the valid login token, if you are logged in.
If the token is expired, it will be automatically refreshed and a valid token is returned.
If you were not logged in before, it will trigger the login process.
With a profile (--profile, NOVA_PROFILE, or a targeted cloud instance bound to one) it
prints that profile's token, renewed silently; it never signs in interactively then.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if s := oauth.ActiveSession(); s != nil {
			// the profile of the target (or --profile/NOVA_PROFILE): its own
			// token, renewed silently; never the portal login
			tok, err := s.AccessToken(context.Background())
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), tok)
			return nil
		}
		err := oauth.RefreshTokenOrLogin("https://" + oauth.WABO_CLOUD_HOST)
		if err != nil {
			return err
		}

		if token, err := oauth.LoadToken(); err == nil && token.OAuth2Token.AccessToken != "" {
			fmt.Fprintln(cmd.OutOrStdout(), token.OAuth2Token.AccessToken)
		} else {
			return errors.New("failed to optain access token")
		}
		return nil
	},
}

func init() {
	loginCmd.AddCommand(viewTokenCmd)
	rootCmd.AddCommand(loginCmd)

	loginCmd.Flags().StringVarP(&authEnvironment, "env", "e", "", "For wandelbots internal development purposes. Environment to login into: dev, stg, prod (default: NOVA_ENV, else the targeted cloud instance's, else the current default)")
	loginCmd.Flags().StringVar(&loginCloudURL, "cloud-url", "", "Address of a customer-hosted NOVA Cloud (https://novacloud.<cluster-domain>); the login is stored in a profile")
	loginCmd.Flags().StringVar(&loginProfile, "profile", "", "Profile of a customer-hosted NOVA Cloud login (default: NOVA_PROFILE, else \"default\")")
	loginCmd.Flags().StringVarP(&authRefreshToken, "token", "t", "", "Provide a refreshtoken to login with. This will skip the interactive login process and will optain a new access token using the provided refresh token. This is useful for CI/CD pipelines or other non-interactive environments.")
}
