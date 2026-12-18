package instances

import (
	"errors"
	"os"
	"testing"
)

// IC-1551 R4 finding 2: a stale remover (prune) must not delete, under the
// lock, an entry another process meanwhile replaced with the same name and id
// of another deployment; the file stays unchanged.
func TestSaveRefusesStaleRemovalOfRebound(t *testing.T) {
	v, path := newViper(t, r3Base)
	stale, err := Load(v)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Load(reload(t, path))
	if err != nil {
		t.Fatal(err)
	}
	for n := range other.Instances {
		if other.Instances[n].Name == "wb-l1" {
			other.Instances[n].Profile = "eu"
			other.Instances[n].Host = "l1.eu.wandelbots.io"
		}
	}
	if err := other.Save(reload(t, path)); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if err := stale.Remove("wb-l1"); err != nil {
		t.Fatal(err)
	}
	if err := stale.Save(v); !errors.Is(err, ErrConcurrentRetarget) {
		t.Fatalf("err = %v, want %v", err, ErrConcurrentRetarget)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("file changed:\n%s", after)
	}
}

// Negative controls: removing an unchanged entry, or one changed elsewhere
// without another binding (host only), or a legacy entry rebound between
// portal environments (IC-1546), still works.
func TestSaveStaleRemovalControls(t *testing.T) {
	for name, change := range map[string]func(*Instance){
		"unchanged":        func(*Instance) {},
		"same binding":     func(i *Instance) { i.Host = "moved.wb.wandelbots.io" },
		"legacy other env": func(i *Instance) { i.Env, i.Profile = "dev", "" },
	} {
		t.Run(name, func(t *testing.T) {
			target := "wb-l1"
			if name == "legacy other env" {
				target = "legacy"
			}
			v, path := newViper(t, r3Base)
			stale, _ := Load(v)
			other, _ := Load(reload(t, path))
			for n := range other.Instances {
				if other.Instances[n].Name == target {
					change(&other.Instances[n])
				}
			}
			if err := other.Save(reload(t, path)); err != nil {
				t.Fatal(err)
			}
			if err := stale.Remove(target); err != nil {
				t.Fatal(err)
			}
			if err := stale.Save(v); err != nil {
				t.Fatal(err)
			}
			if _, ok := stale.Get(target); ok {
				t.Errorf("%q not removed", target)
			}
		})
	}
}
