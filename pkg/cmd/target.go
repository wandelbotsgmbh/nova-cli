package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/wandelbotsgmbh/nova-cli/pkg/debug"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"github.com/wandelbotsgmbh/nova-cli/pkg/instances"
	"github.com/wandelbotsgmbh/nova-cli/pkg/oauth"
	"github.com/wandelbotsgmbh/nova-cli/pkg/portal"
)

// instanceFlag is bound to the global --instance flag.
var instanceFlag string

// envFlag is bound to the global --env flag (portal environment).
var envFlag string

// envVarName overrides the portal environment for one invocation.
const envVarName = "NOVA_ENV"

// envSource says where the portal environment of this invocation was chosen.
var envSource = "default"

// annotationNoTarget marks commands that manage the registry themselves and must
// run even if --instance or NOVA_INSTANCE name an entry that doesn't exist (yet).
const annotationNoTarget = "nova/no-target"

var (
	target         instances.Instance
	targetSource   = instances.SourceNone
	targetResolved bool
)

// resolveTarget picks the instance this invocation works against. It never writes
// the config, so concurrent sessions with different overrides don't interfere.
func resolveTarget(cmd *cobra.Command, args []string) error {
	// an explicit but empty --profile must not fall through to the default
	// profile, NOVA_PROFILE or the portal login (as in 'nova login'); commands
	// with their own --profile shadow the global one
	if f := cmd.Root().PersistentFlags().Lookup("profile"); f != nil && f.Changed && strings.TrimSpace(profileFlag) == "" {
		return errors.New("--profile must not be empty")
	}
	// 'config set nucleus-*' writes a Nucleus server, not the instance (ADR-0018): a
	// stale NOVA_INSTANCE must not block it
	if cmd == loginCmd {
		// login picks its own profile (it may not exist yet) and never uses one;
		// its subcommands ('login token') use the target's login like any command
		t, err := ensureTarget()
		if err != nil && !skipsTarget(cmd) {
			return err
		}
		oauth.SetActiveSession(nil)
		return applyEnv(t)
	}
	if skipsTarget(cmd) || (cmd == setCmd && len(args) > 0 && isNucleusKey(args[0])) {
		// registry commands still need the portal environment (and a profile)
		return applySession(instances.Instance{})
	}
	t, err := ensureTarget()
	if err != nil {
		return err
	}
	if namesInstance(cmd, args) {
		// the command validates the login against the entry it names
		// (useInstanceEnv/useUnboundCloud), never against the unrelated
		// current entry
		return applySession(instances.Instance{})
	}
	return applySession(t)
}

// namesInstance reports whether cmd is an instance operation given an
// explicit instance name (before any '--').
func namesInstance(cmd *cobra.Command, args []string) bool {
	switch cmd {
	case infoInstanceCmd, startInstanceCmd, stopInstanceCmd, extendInstanceCmd, keepAliveInstanceCmd:
		name, _ := splitAtDash(cmd, args)
		return len(name) > 0 && strings.TrimSpace(name[0]) != ""
	}
	return false
}

// applyEnv sets the portal environment for this invocation (see resolveEnv).
func applyEnv(t instances.Instance) error {
	env, src, err := resolveEnv(t)
	if err != nil {
		return err
	}
	oauth.SetActiveEnvironment(env)
	portalEnvironment, envSource = env, src
	debug.Logf("portal environment: %s (from %s)", env, src)
	return nil
}

// resolveEnv picks the portal environment: --env, then NOVA_ENV, then the environment
// of a cloud target, then the default (last 'nova login', else prod). An explicit
// environment that contradicts the cloud target's is an error, so a login is never
// sent to an instance of another environment.
func resolveEnv(t instances.Instance) (oauth.AuthEnvironment, string, error) {
	explicit, src := envFlag, "flag"
	if explicit == "" {
		explicit, src = os.Getenv(envVarName), "env"
	}
	if explicit != "" {
		env, err := oauth.ParseEnvironment(explicit)
		if err != nil {
			return "", "", err
		}
		if t.Kind == instances.KindCloud && t.Env != "" && t.Env != string(env) {
			return "", "", fmt.Errorf("environment %q (from %s) doesn't match instance %q, which is in %q", env, src, t.Name, t.Env)
		}
		return env, src, nil
	}
	if t.Kind == instances.KindCloud && t.Env != "" {
		env, err := oauth.ParseEnvironment(t.Env)
		if err != nil {
			return "", "", fmt.Errorf("instance %q: %w", t.Name, err)
		}
		return env, "instance", nil
	}
	return oauth.DefaultEnvironment(), "default", nil
}

// useInstanceEnv switches the portal environment to the one of a cloud entry that
// isn't the target (e.g. 'nova instance stop <name>'), unless --env / NOVA_ENV set
// another one.
func useInstanceEnv(inst instances.Instance) error {
	if inst.Kind != instances.KindCloud {
		return nil
	}
	return applySession(inst)
}

func skipsTarget(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if _, ok := c.Annotations[annotationNoTarget]; ok {
			return true
		}
		if c.Name() == "completion" || c.Name() == cobra.ShellCompRequestCmd || c.Name() == cobra.ShellCompNoDescRequestCmd {
			return true
		}
	}
	return false
}

func ensureTarget() (instances.Instance, error) {
	if targetResolved {
		return target, nil
	}
	r, err := instances.Load(viper.GetViper())
	if err != nil {
		return instances.Instance{}, err
	}
	t, src, err := r.Resolve(instanceFlag, os.Getenv(instances.EnvVar))
	if err != nil {
		return instances.Instance{}, err
	}
	target, targetSource, targetResolved = t, src, true
	if src == instances.SourceNone {
		debug.Logf("target: no instance selected")
	} else {
		debug.Logf("target: instance %q (from %s): kind %s, host %q, cell %q", t.Name, src, t.Kind, t.Host, t.Cell())
	}
	return target, nil
}

// currentTarget returns the resolved target, resolving it lazily for code paths
// that don't run the pre-run hook (shell completion). Errors yield an empty target.
func currentTarget() instances.Instance {
	t, _ := ensureTarget()
	return t
}

func currentHost() string { return currentTarget().Host }

func currentCell() string { return currentTarget().Cell() }

// resetTarget forgets the resolved target after the registry changed.
func resetTarget() {
	target, targetSource, targetResolved = instances.Instance{}, instances.SourceNone, false
}

// targetOverride is the --instance / NOVA_INSTANCE override, if any.
func targetOverride() string {
	if instanceFlag != "" {
		return instanceFlag
	}
	return os.Getenv(instances.EnvVar)
}

// profileFlag is bound to the global --profile flag (customer-hosted NOVA Cloud).
var profileFlag string

// profileTransport carries profile renewals (nil: the default); replaced in tests.
var profileTransport http.RoundTripper

// profileSource says where the profile of this invocation was chosen ("" if none).
var profileSource string

// explicitProfile is --profile, else NOVA_PROFILE, with its source.
func explicitProfile() (string, string) {
	if profileFlag != "" {
		return profileFlag, "--profile"
	}
	if v := os.Getenv(oauth.ProfileEnvVar); v != "" {
		return v, oauth.ProfileEnvVar
	}
	return "", ""
}

// explicitEnv is --env, else NOVA_ENV, with its source.
func explicitEnv() (string, string) {
	if envFlag != "" {
		return envFlag, "--env"
	}
	if v := os.Getenv(envVarName); v != "" {
		return v, envVarName
	}
	return "", ""
}

// applySession picks the login of this invocation for target t (ADR-0022):
//
//   - a cloud entry bound to a profile uses that profile; --profile/NOVA_PROFILE
//     naming another one, or --env/NOVA_ENV, is an error
//   - a cloud entry of a portal.wandelbots.io environment (legacy) keeps that
//     environment; --profile/NOVA_PROFILE is an error
//   - otherwise --profile, else NOVA_PROFILE, else the portal environment
//     (--env, NOVA_ENV, default); --profile with --env is an error
//
// It never rebinds an entry and never falls back to another login.
func applySession(t instances.Instance) error {
	name, src, err := sessionProfile(t)
	if err != nil {
		return err
	}
	if name == "" {
		oauth.SetActiveSession(nil)
		profileSource = ""
		return applyEnv(t)
	}
	s, err := startProfileSession(name, src)
	if err != nil {
		return err
	}
	if err := trustEntryHost(s, t); err != nil {
		return err
	}
	oauth.SetActiveSession(s)
	profileSource = src
	debug.Logf("login: profile %q (from %s)", name, src)
	return nil
}

// sessionProfile is the profile of target t per applySession, "" for the
// portal.wandelbots.io login. It changes nothing.
func sessionProfile(t instances.Instance) (name, src string, err error) {
	prof, psrc := explicitProfile()
	env, esrc := explicitEnv()
	if prof != "" && env != "" {
		return "", "", fmt.Errorf("%s %q and %s %q can't be combined: a profile is a customer-hosted NOVA Cloud, --env a portal.wandelbots.io environment", psrc, prof, esrc, env)
	}
	if t.Kind == instances.KindCloud {
		switch {
		case t.Profile != "" && env != "":
			return "", "", fmt.Errorf("instance %q belongs to profile %q; %s %q can't be applied to it", t.Name, t.Profile, esrc, env)
		case t.Profile != "" && prof != "" && prof != t.Profile:
			return "", "", fmt.Errorf("instance %q belongs to profile %q, not %q (from %s)", t.Name, t.Profile, prof, psrc)
		case t.Profile != "":
			return t.Profile, "instance " + t.Name, nil
		case prof != "":
			return "", "", fmt.Errorf("instance %q is a portal.wandelbots.io instance (environment %q); %s %q can't be applied to it", t.Name, t.Env, psrc, prof)
		}
	}
	return prof, psrc, nil
}

// trustEntryHost lets s authorize the host of a cloud entry bound to its
// profile; the host must be below the profile's cluster domain.
func trustEntryHost(s *oauth.ProfileSession, t instances.Instance) error {
	if t.Kind != instances.KindCloud || t.Profile != s.Name() || t.Host == "" {
		return nil
	}
	if _, err := s.TrustInstanceHost(t.Host); err != nil {
		return fmt.Errorf("instance %q: %w", t.Name, err)
	}
	return nil
}

// startProfileSession loads a stored profile; an unknown one is an error.
func startProfileSession(name, src string) (*oauth.ProfileSession, error) {
	return startProfileSessionFrom(viper.GetViper(), name, src)
}

// startProfileSessionFrom is startProfileSession on the config snapshot v.
func startProfileSessionFrom(v *viper.Viper, name, src string) (*oauth.ProfileSession, error) {
	p, err := oauth.LoadProfileFrom(v, name)
	if errors.Is(err, oauth.ErrNoProfile) && oauth.ProfileConfiguredIn(v, name) {
		return nil, fmt.Errorf("profile %q (from %s) is malformed; log in again with 'nova login --cloud-url https://novacloud.<cluster-domain> --profile %s'", name, src, name)
	}
	if errors.Is(err, oauth.ErrNoProfile) {
		return nil, fmt.Errorf("%w %q (from %s); log in with 'nova login --cloud-url https://novacloud.<cluster-domain> --profile %s'", oauth.ErrNoProfile, name, src, name)
	}
	if err != nil {
		return nil, err
	}
	return oauth.NewProfileSession(p, profileTransport)
}

// useUnboundCloud picks the login of a cloud operation that isn't bound to an
// entry (instance list/create, select by id): unless the invocation already
// chose one (a profile, --env or NOVA_ENV), the profile "default" if it is
// configured, else the portal environment.
func useUnboundCloud() error {
	if oauth.ActiveSession() != nil {
		return nil
	}
	if env, _ := explicitEnv(); env != "" {
		return nil
	}
	// only a truly absent "default" means the portal login: a configured but
	// malformed one fails (startProfileSession), never falls back
	if !oauth.ProfileConfigured(oauth.DefaultProfile) {
		return nil
	}
	s, err := startProfileSession(oauth.DefaultProfile, "default profile")
	if err != nil {
		return err
	}
	oauth.SetActiveSession(s)
	profileSource = "default profile"
	debug.Logf("login: profile %q (default for cloud operations)", oauth.DefaultProfile)
	return nil
}

// newCloudPortal returns the portal of this invocation's login: the profile's
// Portal API, else portal.wandelbots.io of the environment. interactive=false
// never starts a device login (profiles never do).
func newCloudPortal(interactive bool) (*portal.Portal, error) {
	if s := oauth.ActiveSession(); s != nil {
		return portal.NewProfilePortal(s)
	}
	if interactive {
		return portal.NewPortal(portalEnvironment)
	}
	return portal.NewPortalNonInteractive(portalEnvironment)
}

// cloudBinding is the deployment new cloud entries are bound to: the active
// profile, else the portal environment.
func cloudBinding() (profile, env string) {
	if s := oauth.ActiveSession(); s != nil {
		return s.Name(), ""
	}
	return "", string(portalEnvironment)
}

// trustPortalHost checks an instance host returned by the active profile's
// Portal and returns it as https://<host name>, so it is never contacted
// without TLS (unchanged for portal.wandelbots.io).
func trustPortalHost(host string) (string, error) {
	s := oauth.ActiveSession()
	if s == nil {
		return host, nil
	}
	name, err := s.TrustInstanceHost(host)
	if err != nil {
		return "", err
	}
	return "https://" + name, nil
}
