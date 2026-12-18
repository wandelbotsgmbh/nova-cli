package instances

import (
	"errors"
	"os"
	"testing"
)

// an explicit re-selection of the already-current entry was validated against
// its binding: a concurrent retarget must refuse it, not report success
func TestSaveRefusesStaleReselectOfCurrentRetargetedEntry(t *testing.T) {
	cfg := r3Base + "current-instance: wb-l1\n"
	v, path := newViper(t, cfg)
	stale, _ := Load(v)
	if stale.Current != "wb-l1" {
		t.Fatalf("precondition: current = %q", stale.Current)
	}
	other, _ := Load(reload(t, path))
	if err := other.Put(Instance{Name: "wb-l1", Kind: KindCloud, Profile: "acme", ID: "L1", Host: "l1.acme.example"}); err != nil {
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

	t.Run("normal reselect", func(t *testing.T) {
		v, path := newViper(t, cfg)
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
	t.Run("unrelated save not blocked", func(t *testing.T) {
		v, path := newViper(t, cfg)
		stale, _ := Load(v)
		other, _ := Load(reload(t, path))
		_ = other.Put(Instance{Name: "wb-l1", Kind: KindCloud, Profile: "acme", ID: "L1", Host: "l1.acme.example"})
		if err := other.Save(reload(t, path)); err != nil {
			t.Fatal(err)
		}
		if err := stale.Put(Instance{Name: "h", Kind: KindHost, Host: "h.local"}); err != nil {
			t.Fatal(err)
		}
		if err := stale.Save(v); err != nil {
			t.Fatalf("unrelated save: %v", err)
		}
	})
}
