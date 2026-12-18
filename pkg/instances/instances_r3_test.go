package instances

import (
	"errors"
	"os"
	"testing"
)

const r3Base = `instances:
  - name: legacy
    kind: cloud
    env: prod
    id: L1
    host: l1.instance.wandelbots.io
  - name: wb-l1
    kind: cloud
    profile: wb
    id: L1
    host: l1.wb.wandelbots.io
`

// IC-1551 R3 finding 2: a stale writer must not overwrite, under the lock, an
// entry another process meanwhile bound to another deployment, nor add an id
// another deployment's entry now has; the file stays unchanged.
func TestSaveRefusesStaleProfileConflicts(t *testing.T) {
	tests := []struct {
		name    string
		other   Instance // written by the other process
		mine    Instance // added by the stale process
		wantErr error
	}{
		{"same name, other deployment",
			Instance{Name: "c2", Kind: KindCloud, Profile: "wb", ID: "c2", Host: "c2.wb.wandelbots.io"},
			Instance{Name: "c2", Kind: KindCloud, Env: "prod", ID: "c2", Host: "c2.instance.wandelbots.io"},
			ErrConcurrentRetarget},
		{"same name, other instance of the profile",
			Instance{Name: "c2", Kind: KindCloud, Profile: "wb", ID: "c2", Host: "c2.wb.wandelbots.io"},
			Instance{Name: "c2", Kind: KindCloud, Profile: "wb", ID: "c3", Host: "c3.wb.wandelbots.io"},
			ErrConcurrentRetarget},
		{"id of another deployment",
			Instance{Name: "x", Kind: KindCloud, Profile: "wb", ID: "L9", Host: "l9.wb.wandelbots.io"},
			Instance{Name: "y", Kind: KindCloud, Env: "prod", ID: "L9", Host: "l9.instance.wandelbots.io"},
			ErrAmbiguousID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, path := newViper(t, r3Base)
			stale, err := Load(v)
			if err != nil {
				t.Fatal(err)
			}
			other, err := Load(reload(t, path))
			if err != nil {
				t.Fatal(err)
			}
			if err := other.Put(tt.other); err != nil {
				t.Fatal(err)
			}
			if err := other.Save(reload(t, path)); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			if err := stale.Put(tt.mine); err != nil {
				t.Fatal(err)
			}
			if err := stale.Save(v); !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("file changed:\n%s", after)
			}
		})
	}
}

// Negative controls: legacy-only collisions (IC-1546), collisions that
// already existed at Load and unrelated concurrent changes still save.
func TestSaveKeepsLegacyAndPreexistingCollisions(t *testing.T) {
	v, path := newViper(t, r3Base)
	stale, _ := Load(v)
	other, _ := Load(reload(t, path))
	_ = other.Put(Instance{Name: "dev-l2", Kind: KindCloud, Env: "dev", ID: "L2", Host: "l2.dev.wandelbots.io"})
	_ = other.Put(Instance{Name: "z", Kind: KindHost, Host: "10.0.0.1"})
	if err := other.Save(reload(t, path)); err != nil {
		t.Fatal(err)
	}
	_ = stale.Put(Instance{Name: "prod-l2", Kind: KindCloud, Env: "prod", ID: "L2", Host: "l2.instance.wandelbots.io"})
	_ = stale.Put(Instance{Name: "wb-l1", Kind: KindCloud, Profile: "wb", ID: "L1", Host: "l1b.wb.wandelbots.io"})
	if err := stale.Save(v); err != nil {
		t.Fatal(err)
	}
	got, err := Load(reload(t, path))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"legacy", "wb-l1", "dev-l2", "prod-l2", "z"} {
		if _, ok := got.Get(n); !ok {
			t.Errorf("%s missing", n)
		}
	}
}
