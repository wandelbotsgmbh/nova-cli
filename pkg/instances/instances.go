// Package instances keeps the local registry of named NOVA instances in the CLI config
// and resolves which one a command targets (see docs/decisions/0016-named-instances.md).
package instances

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/viper"
	"github.com/wandelbotsgmbh/nova-cli/pkg/configfile"
)

// Kind says where an instance runs. It never says whether its robots are real.
type Kind string

const (
	// KindCloud is an instance on portal.wandelbots.io.
	KindCloud Kind = "cloud"
	// KindHost is any reachable NOVA host, e.g. an on-prem IPC.
	KindHost Kind = "host"
	// KindK8sRun is a Wandelbots-internal Kubernetes cluster with NOVA (k8srun), with a kubeconfig.
	KindK8sRun Kind = "k8srun"
)

// Kinds lists all kinds in display order.
var Kinds = []Kind{KindCloud, KindHost, KindK8sRun}

const (
	// EnvVar overrides the target instance for one invocation.
	EnvVar = "NOVA_INSTANCE"
	// DefaultName is the entry created when migrating a config with a bare host.
	DefaultName = "default"
	// DefaultCell is used when an entry has no cell configured.
	DefaultCell = "cell"

	keyInstances = "instances"
	keyCurrent   = "current-instance"

	// legacy single-instance keys, mirrored for older CLI versions
	legacyHost      = "host"
	legacyCell      = "cellname"
	legacyID        = "virtualid"
	legacyNucHost   = "nucleus-host"
	legacyNucToken  = "nucleus-token"
	legacyLoginEnv  = "token.authenvironment"
	cloudHostSuffix = "wandelbots.io"
)

// Instance is one registry entry.
type Instance struct {
	Name         string `mapstructure:"name" yaml:"name"`
	Kind         Kind   `mapstructure:"kind" yaml:"kind"`
	Host         string `mapstructure:"host" yaml:"host,omitempty"`
	CellName     string `mapstructure:"cellname" yaml:"cellname,omitempty"`
	ID           string `mapstructure:"id" yaml:"id,omitempty"`
	NucleusHost  string `mapstructure:"nucleus-host" yaml:"nucleus-host,omitempty"`
	NucleusToken string `mapstructure:"nucleus-token" yaml:"nucleus-token,omitempty"`
	Kubeconfig   string `mapstructure:"kubeconfig" yaml:"kubeconfig,omitempty"`
	SSHUser      string `mapstructure:"ssh-user" yaml:"ssh-user,omitempty"`
	// Env is the portal environment (prod, stg, dev) of a cloud instance.
	Env string `mapstructure:"env" yaml:"env,omitempty"`
	// Profile binds a cloud instance of a customer-hosted NOVA Cloud to the login
	// profile it was listed or created with (instead of Env).
	Profile string `mapstructure:"profile" yaml:"profile,omitempty"`
}

// Cell returns the configured cell or DefaultCell.
func (i Instance) Cell() string {
	if i.CellName == "" {
		return DefaultCell
	}
	return i.CellName
}

// Redacted returns a copy with secrets replaced, safe to print.
func (i Instance) Redacted() Instance {
	if i.NucleusToken != "" {
		i.NucleusToken = Redact
	}
	return i
}

// Redact is printed in place of a secret value.
const Redact = "<redacted>"

// Source says where the target instance was chosen.
type Source string

const (
	SourceFlag   Source = "flag"
	SourceEnv    Source = "env"
	SourceConfig Source = "config"
	SourceNone   Source = "none"
)

var (
	ErrNotFound = errors.New("instance not found")
	ErrExists   = errors.New("instance already exists")
	ErrNoTarget = errors.New("no instance selected")

	nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// ValidateName checks that name is usable on the command line and in env vars.
func ValidateName(name string) error {
	if !nameRe.MatchString(name) || len(name) > 128 {
		return fmt.Errorf("invalid instance name %q: use letters, digits, '.', '_' or '-', starting with a letter or digit", name)
	}
	return nil
}

// ValidateKind checks that k is a known kind.
func ValidateKind(k Kind) error {
	for _, known := range Kinds {
		if k == known {
			return nil
		}
	}
	return fmt.Errorf("invalid instance kind %q", k)
}

// GuessKind derives a kind for a host without further information.
func GuessKind(host, id string) Kind {
	switch {
	case strings.Contains(host, cloudHostSuffix):
		return KindCloud
	case id != "":
		return KindK8sRun
	default:
		return KindHost
	}
}

// Registry is the list of instances plus the selected one.
type Registry struct {
	Current   string
	Instances []Instance
	// Migrated is true when the entries were derived from a legacy single-host config
	// and haven't been saved yet.
	Migrated bool

	// what Load read, to tell this process's changes from those of others in Save
	base        []Instance
	baseCurrent string
	// selected: Select was called since Load/Save; transient, never persisted
	selected bool
}

// Load reads the registry from v. A config without an instances list but with a
// top-level host is migrated in memory into an entry named DefaultName; it is
// persisted on the next Save.
func Load(v *viper.Viper) (*Registry, error) {
	r, err := load(v)
	if err != nil {
		return nil, err
	}
	r.base, r.baseCurrent = slices.Clone(r.Instances), r.Current
	return r, nil
}

func load(v *viper.Viper) (*Registry, error) {
	r := &Registry{Current: v.GetString(keyCurrent)}
	if v.IsSet(keyInstances) {
		if err := v.UnmarshalKey(keyInstances, &r.Instances); err != nil {
			return nil, fmt.Errorf("can't read %q from config: %w", keyInstances, err)
		}
		return r, nil
	}

	host := v.GetString(legacyHost)
	if host == "" {
		return r, nil
	}
	id := v.GetString(legacyID)
	kind := GuessKind(host, id)
	env := ""
	if kind == KindCloud {
		// the environment of the legacy login, which older CLI versions used for it
		env = v.GetString(legacyLoginEnv)
		if env == "" {
			env = "prod"
		}
	}
	r.Instances = []Instance{{
		Name:         DefaultName,
		Kind:         kind,
		Env:          env,
		Host:         host,
		CellName:     v.GetString(legacyCell),
		ID:           id,
		NucleusHost:  v.GetString(legacyNucHost),
		NucleusToken: v.GetString(legacyNucToken),
	}}
	r.Current = DefaultName
	r.Migrated = true
	return r, nil
}

// Save persists the registry in v's config file. Other processes may have changed the
// file since Load: only what this registry added, changed or removed is applied to the
// file's current list, and the selection is only written if it was changed here
// (configfile.Merge3). The registry holds the merged result afterwards.
//
// The legacy single-instance keys are set from the selected entry, so older CLI
// versions keep working against the same file; nothing else is removed.
func (r *Registry) Save(v *viper.Viper) error {
	err := configfile.Update(v, func(disk *viper.Viper) error {
		onDisk, err := load(disk)
		if err != nil {
			return err
		}
		if err := r.checkProfileConflicts(onDisk.Instances); err != nil {
			return err
		}
		r.Instances = configfile.Merge3(r.base, r.Instances, onDisk.Instances,
			func(i Instance) string { return i.Name }, func(a, b Instance) bool { return a == b })
		if r.Current == r.baseCurrent {
			r.Current = onDisk.Current
		}
		if _, ok := r.Get(r.Current); !ok {
			r.Current = "" // selected elsewhere, removed here (or the other way round)
		}

		list := make([]map[string]any, 0, len(r.Instances))
		for _, i := range r.Instances {
			list = append(list, toMap(i))
		}
		disk.Set(keyInstances, list)
		disk.Set(keyCurrent, r.Current)
		if cur, ok := r.Get(r.Current); ok {
			disk.Set(legacyHost, cur.Host)
			disk.Set(legacyCell, cur.Cell()) // older versions have no default for an empty cell
			disk.Set(legacyID, cur.ID)
		} else {
			disk.Set(legacyHost, "")
			disk.Set(legacyID, "")
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.Migrated = false
	r.base, r.baseCurrent, r.selected = slices.Clone(r.Instances), r.Current, false
	return nil
}

// ErrConcurrentRetarget: another process bound the same entry name to another
// deployment or instance meanwhile.
var ErrConcurrentRetarget = errors.New("instance entry was changed by another process")

// checkProfileConflicts runs under the config lock before merging: an entry
// of any kind this registry added or changed must neither overwrite an entry of the
// same name that another process meanwhile bound to another deployment or
// instance id, nor share its id with an entry of another deployment that the
// file now holds. Only conflicts involving a profile (customer-hosted NOVA
// Cloud) are checked; collisions between portal.wandelbots.io environments
// stay as they were (IC-1546), as do collisions that already existed at Load.
func (r *Registry) checkProfileConflicts(disk []Instance) error {
	byName := func(list []Instance) map[string]Instance {
		m := make(map[string]Instance, len(list))
		for _, i := range list {
			m[i.Name] = i
		}
		return m
	}
	base, onDisk := byName(r.base), byName(disk)
	collide := func(a, b Instance) bool {
		return a.Kind == KindCloud && b.Kind == KindCloud && a.ID != "" && a.ID == b.ID &&
			(a.Profile != "" || b.Profile != "") && a.Profile != b.Profile
	}
	// an entry removed here that another process meanwhile rebound (same name,
	// maybe the same id, another deployment) is the other process's: not removed
	mineBy := byName(r.Instances)
	for name, b := range base {
		d, onFile := onDisk[name]
		if _, kept := mineBy[name]; kept || !onFile || SameBinding(d, b) {
			continue
		}
		if d.Profile != "" || b.Profile != "" {
			return fmt.Errorf("%w: %q now belongs to another NOVA Cloud or instance; not removed, run the command again", ErrConcurrentRetarget, name)
		}
	}
	for _, mine := range r.Instances {
		if b, ok := base[mine.Name]; ok && b == mine {
			// not touched here; but a selection made here was validated
			// against b: it must not select what another process meanwhile
			// bound to another deployment or instance
			if mine.Name == r.Current && (r.Current != r.baseCurrent || r.selected) {
				if d, ok := onDisk[mine.Name]; ok && !SameBinding(d, b) && (d.Profile != "" || b.Profile != "") {
					return fmt.Errorf("%w: %q now belongs to another NOVA Cloud or instance; not selected, run the command again", ErrConcurrentRetarget, mine.Name)
				}
			}
			continue
		}
		// any kind: a stale host or k8srun save must not overwrite an entry
		// another process meanwhile bound to a profile
		if d, ok := onDisk[mine.Name]; ok {
			b, inBase := base[mine.Name]
			changedElsewhere := !inBase || d != b
			retarget := d.Kind != mine.Kind || d.ID != mine.ID || d.Profile != mine.Profile || d.Env != mine.Env
			if changedElsewhere && retarget && (d.Profile != "" || mine.Profile != "") {
				return fmt.Errorf("%w: %q now belongs to another NOVA Cloud or instance; not overwritten, run the command again", ErrConcurrentRetarget, mine.Name)
			}
		}
		if mine.Kind != KindCloud {
			continue
		}
		for _, d := range disk {
			if d.Name == mine.Name || !collide(mine, d) {
				continue
			}
			// a collision both sides already had at Load is not new here
			if bm, ok := base[mine.Name]; ok && collide(bm, d) && base[d.Name] == d {
				continue
			}
			return fmt.Errorf("%w: %q is already the instance %q of another NOVA Cloud; not saved (see IC-1546)", ErrAmbiguousID, mine.ID, d.Name)
		}
	}
	return nil
}

// SameBinding reports whether a and b are the same instance of the same
// deployment: kind, remote id, portal environment and profile.
func SameBinding(a, b Instance) bool {
	return a.Kind == b.Kind && a.ID == b.ID && a.Env == b.Env && a.Profile == b.Profile
}

func toMap(i Instance) map[string]any {
	m := map[string]any{"name": i.Name, "kind": string(i.Kind)}
	for k, val := range map[string]string{
		"host":          i.Host,
		"cellname":      i.CellName,
		"id":            i.ID,
		"nucleus-host":  i.NucleusHost,
		"nucleus-token": i.NucleusToken,
		"kubeconfig":    i.Kubeconfig,
		"ssh-user":      i.SSHUser,
		"env":           i.Env,
		"profile":       i.Profile,
	} {
		if val != "" {
			m[k] = val
		}
	}
	return m
}

// Get returns the entry with the given name.
func (r *Registry) Get(name string) (Instance, bool) {
	for _, i := range r.Instances {
		if i.Name == name {
			return i, true
		}
	}
	return Instance{}, false
}

// Add appends a new entry; it fails if the name is taken.
func (r *Registry) Add(i Instance) error {
	if err := ValidateName(i.Name); err != nil {
		return err
	}
	if err := ValidateKind(i.Kind); err != nil {
		return err
	}
	if _, ok := r.Get(i.Name); ok {
		return fmt.Errorf("%w: %q", ErrExists, i.Name)
	}
	r.Instances = append(r.Instances, i)
	return nil
}

// Put adds or replaces the entry with i's name.
func (r *Registry) Put(i Instance) error {
	if err := ValidateName(i.Name); err != nil {
		return err
	}
	if err := ValidateKind(i.Kind); err != nil {
		return err
	}
	for idx := range r.Instances {
		if r.Instances[idx].Name == i.Name {
			r.Instances[idx] = i
			return nil
		}
	}
	r.Instances = append(r.Instances, i)
	return nil
}

// Remove deletes the entry; if it was selected, nothing is selected afterwards.
func (r *Registry) Remove(name string) error {
	for idx, i := range r.Instances {
		if i.Name == name {
			r.Instances = append(r.Instances[:idx], r.Instances[idx+1:]...)
			if r.Current == name {
				r.Current = ""
			}
			return nil
		}
	}
	return notFound(name)
}

// Select makes name the default target.
func (r *Registry) Select(name string) error {
	if _, ok := r.Get(name); !ok {
		return notFound(name)
	}
	r.Current, r.selected = name, true
	return nil
}

// FreeName returns base if no entry has that name, otherwise the first free name of
// base-2, base-3, …
func (r *Registry) FreeName(base string) string {
	name := base
	for n := 2; ; n++ {
		if _, taken := r.Get(name); !taken {
			return name
		}
		name = fmt.Sprintf("%s-%d", base, n)
	}
}

// FindByID returns the entry of the given kind with the given remote ID.
func (r *Registry) FindByID(kind Kind, id string) (Instance, bool) {
	for _, i := range r.Instances {
		if i.Kind == kind && i.ID == id && id != "" {
			return i, true
		}
	}
	return Instance{}, false
}

// ErrAmbiguousID: several cloud entries of different deployments have the ID.
var ErrAmbiguousID = errors.New("instance id is used by several NOVA Clouds")

// FindCloudByID returns the cloud entry with the remote ID. Entries of a
// customer-hosted NOVA Cloud (Profile) never match one of another deployment:
// if a profile entry shares the ID with an entry of another deployment, the ID
// alone is ambiguous and an error is returned (select the entry by name).
// Collisions between portal.wandelbots.io environments keep the previous
// behaviour (first match).
func (r *Registry) FindCloudByID(id string) (Instance, bool, error) {
	var found []Instance
	for _, i := range r.Instances {
		if i.Kind == KindCloud && i.ID == id && id != "" {
			found = append(found, i)
		}
	}
	if len(found) == 0 {
		return Instance{}, false, nil
	}
	for _, i := range found[1:] {
		if (i.Profile != "" || found[0].Profile != "") && i.Profile != found[0].Profile {
			return Instance{}, false, fmt.Errorf("%w: %q; use the entry's name (see 'nova instance list')", ErrAmbiguousID, id)
		}
	}
	return found[0], true, nil
}

// FindProfileID returns the cloud entry with the remote ID bound to profile;
// with profile "", the first entry without a profile (portal.wandelbots.io
// environments are not told apart here, see IC-1546).
func (r *Registry) FindProfileID(id, profile string) (Instance, bool) {
	for _, i := range r.Instances {
		if i.Kind == KindCloud && i.ID == id && id != "" && i.Profile == profile {
			return i, true
		}
	}
	return Instance{}, false
}

// FindCloudByIDAnyDeployment returns a cloud entry with the remote ID that
// belongs to another deployment than profile, if one is involved: a profile
// entry when profile is "", or an entry of another (or no) profile.
func (r *Registry) FindCloudByIDAnyDeployment(id, profile string) (Instance, bool) {
	for _, i := range r.Instances {
		if i.Kind == KindCloud && i.ID == id && id != "" && i.Profile != profile {
			return i, true
		}
	}
	return Instance{}, false
}

func notFound(name string) error {
	return fmt.Errorf("%w: %q (see 'nova instance list')", ErrNotFound, name)
}

// Resolve picks the target: flag, then env, then the selected entry. An unknown
// name from flag or env is an error and never falls back to another entry.
func (r *Registry) Resolve(flag, env string) (Instance, Source, error) {
	name, src := flag, SourceFlag
	if name == "" {
		name, src = env, SourceEnv
	}
	if name == "" {
		name, src = r.Current, SourceConfig
	}
	if name == "" {
		return Instance{}, SourceNone, nil
	}
	i, ok := r.Get(name)
	if !ok {
		switch src {
		case SourceFlag:
			return Instance{}, src, fmt.Errorf("--instance: %w", notFound(name))
		case SourceEnv:
			return Instance{}, src, fmt.Errorf("%s: %w", EnvVar, notFound(name))
		default:
			return Instance{}, src, fmt.Errorf("selected instance: %w", notFound(name))
		}
	}
	return i, src, nil
}
