package instances

import (
	"errors"
	"os"
	"testing"
)

// IC-1551 R5 finding 1: a stale host or k8srun save must not overwrite, under
// the lock, an entry of the same name another process meanwhile bound to a
// profile; the file stays unchanged. Legacy-only retargets (no profile) still
// save as before.
func TestSaveRefusesStaleNonCloudOverProfileEntry(t *testing.T) {
	theirs := Instance{Name: "lab", Kind: KindCloud, Profile: "wb", ID: "C9", Host: "c9.wb.wandelbots.io"}
	for name, mine := range map[string]Instance{
		"host":   {Name: "lab", Kind: KindHost, Host: "10.0.0.7"},
		"k8srun": {Name: "lab", Kind: KindK8sRun, ID: "k1", Host: "k1.example", Kubeconfig: "/tmp/k1.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			v, path := newViper(t, r3Base)
			stale, _ := Load(v)
			other, _ := Load(reload(t, path))
			if err := other.Put(theirs); err != nil {
				t.Fatal(err)
			}
			if err := other.Save(reload(t, path)); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			if err := stale.Put(mine); err != nil {
				t.Fatal(err)
			}
			if err := stale.Save(v); !errors.Is(err, ErrConcurrentRetarget) {
				t.Fatalf("err = %v, want %v", err, ErrConcurrentRetarget)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("file changed:\n%s", after)
			}
		})
		t.Run(name+" over legacy", func(t *testing.T) {
			v, path := newViper(t, r3Base)
			stale, _ := Load(v)
			other, _ := Load(reload(t, path))
			legacy := theirs
			legacy.Profile, legacy.Env = "", "dev"
			_ = other.Put(legacy)
			if err := other.Save(reload(t, path)); err != nil {
				t.Fatal(err)
			}
			_ = stale.Put(mine)
			if err := stale.Save(v); err != nil {
				t.Fatalf("legacy behaviour changed: %v", err)
			}
			if got, _ := stale.Get("lab"); got.Kind != mine.Kind {
				t.Errorf("lab = %+v", got)
			}
		})
	}
}

// IC-1551 R6 finding 2: a stale select-only save (the entry itself unchanged
// here) must not select an entry another process meanwhile bound to another
// deployment; the file stays unchanged. A normal selection still works.
func TestSaveRefusesStaleSelectOfRetargetedEntry(t *testing.T) {
	for name, theirs := range map[string]Instance{
		"other profile":     {Name: "wb-l1", Kind: KindCloud, Profile: "acme", ID: "L1", Host: "l1.acme.example"},
		"profile to legacy": {Name: "wb-l1", Kind: KindCloud, Env: "dev", ID: "L1", Host: "l1.instance.wandelbots.io"},
	} {
		t.Run(name, func(t *testing.T) {
			v, path := newViper(t, r3Base)
			stale, _ := Load(v)
			other, _ := Load(reload(t, path))
			if err := other.Put(theirs); err != nil {
				t.Fatal(err)
			}
			if err := other.Save(reload(t, path)); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			if err := stale.Select("wb-l1"); err != nil {
				t.Fatal(err)
			}
			if err := stale.Save(v); !errors.Is(err, ErrConcurrentRetarget) {
				t.Fatalf("err = %v, want %v", err, ErrConcurrentRetarget)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("file changed:\n%s", after)
			}
		})
	}
	t.Run("normal", func(t *testing.T) {
		v, path := newViper(t, r3Base)
		r, _ := Load(v)
		if err := r.Select("wb-l1"); err != nil {
			t.Fatal(err)
		}
		if err := r.Save(v); err != nil {
			t.Fatal(err)
		}
		if got, _ := Load(reload(t, path)); got.Current != "wb-l1" {
			t.Errorf("current = %q", got.Current)
		}
	})
}
