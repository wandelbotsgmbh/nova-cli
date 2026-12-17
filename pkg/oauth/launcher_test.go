package oauth

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/wandelbotsgmbh/nova-cli/pkg/debug"
)

// TestFakeLauncherProcess is the fake browser launcher run by
// TestLaunchBrowserQuiet; it is a no-op in a normal test run.
func TestFakeLauncherProcess(t *testing.T) {
	mode := os.Getenv("NOVA_FAKE_LAUNCHER")
	if mode == "" {
		return
	}
	fmt.Fprintln(os.Stdout, "LAUNCHER-STDOUT")
	fmt.Fprintln(os.Stderr, "LAUNCHER-STDERR")
	switch mode {
	case "fail":
		os.Exit(3)
	case "hold":
		time.Sleep(2 * time.Second)
	}
	os.Exit(0)
}

// captureStd redirects os.Stdout and os.Stderr while f runs.
func captureStd(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	f()
	os.Stdout, os.Stderr = stdout, stderr
	w.Close()
	return <-done
}

func TestLaunchBrowserQuiet(t *testing.T) {
	orig := browserCommand
	t.Cleanup(func() { browserCommand = orig })
	debug.Enable(true)
	t.Cleanup(func() { debug.Enable(false) })
	const url = "https://login.microsoftonline.com/x/authorize?state=secret-state"

	for mode, wantErr := range map[string]bool{"ok": false, "fail": true} {
		var got string
		browserCommand = func(u string) *exec.Cmd {
			got = u
			cmd := exec.Command(os.Args[0], "-test.run=^TestFakeLauncherProcess$")
			cmd.Env = append(os.Environ(), "NOVA_FAKE_LAUNCHER="+mode)
			return cmd
		}
		var err error
		leaked := captureStd(t, func() { err = LaunchBrowser(url) })
		if (err != nil) != wantErr {
			t.Errorf("%s: err = %v", mode, err)
		}
		if got != url {
			t.Errorf("%s: launched %q", mode, got)
		}
		if strings.Contains(leaked, "LAUNCHER-") || strings.Contains(leaked, "secret-state") {
			t.Errorf("%s: launcher output or URL leaked:\n%s", mode, leaked)
		}
	}

	browserCommand = func(string) *exec.Cmd { return nil }
	if err := LaunchBrowser(url); err == nil {
		t.Error("no launcher: no error")
	}
}

// A launcher that stays open (e.g. the browser itself) counts as launched
// after launchGrace instead of blocking the login until it exits.
func TestLaunchBrowserHeldOpen(t *testing.T) {
	orig, origGrace := browserCommand, launchGrace
	t.Cleanup(func() { browserCommand, launchGrace = orig, origGrace })
	launchGrace = 100 * time.Millisecond
	browserCommand = func(string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestFakeLauncherProcess$")
		cmd.Env = append(os.Environ(), "NOVA_FAKE_LAUNCHER=hold")
		return cmd
	}
	start := time.Now()
	var err error
	leaked := captureStd(t, func() { err = LaunchBrowser("https://example.test/?state=secret-state") })
	if err != nil {
		t.Fatalf("held-open launcher: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("waited %v for a held-open launcher", d)
	}
	if strings.Contains(leaked, "LAUNCHER-") || strings.Contains(leaked, "secret-state") {
		t.Errorf("launcher output or URL leaked:\n%s", leaked)
	}
}
