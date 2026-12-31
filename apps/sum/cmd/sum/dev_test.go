package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

// devRoot is a short temporary root, so host sockets beneath it fit the Unix
// socket path limit.
func devRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "sum-dev-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	return root
}

// ordinaryState plants a regular state root whose engine profile would make
// configureEngine fail if the development host read it.
func ordinaryState(t *testing.T, base string) {
	t.Helper()
	profile := filepath.Join(base, "sum", "engine")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func treeOf(t *testing.T, base string) string {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries = append(entries, path+" "+info.Mode().String()+" "+info.ModTime().String())
		return nil
	})
	if os.IsNotExist(err) {
		return "absent"
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(entries, "\n")
}

// openDev runs `sum dev SPACE` with a stand-in TUI that checks the private
// host answers, and returns the socket the TUI was given.
func openDev(t *testing.T, space string) string {
	t.Helper()
	newCLIHarness(t)
	var socket string
	previous := runDevelopmentTUI
	runDevelopmentTUI = func(path, got string) error {
		if got != space {
			t.Errorf("TUI space = %q, want %q", got, space)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := protocol.Call(ctx, path, protocol.Request{Command: "status"}); err != nil {
			t.Errorf("private host did not answer: %v", err)
		}
		socket = path
		return nil
	}
	t.Cleanup(func() { runDevelopmentTUI = previous })
	if err := run([]string{"dev", space}); err != nil {
		t.Fatalf("sum dev %s: %v", space, err)
	}
	return socket
}

func TestDevNeverOpensTheRegularState(t *testing.T) {
	for _, inherited := range []string{"unset", "absolute", "relative"} {
		t.Run(inherited+" SUM_STATE_DIR", func(t *testing.T) {
			root := devRoot(t)
			t.Chdir(root)
			home := filepath.Join(root, "home")
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("SUM_TUI_STATE_DIR", "")
			regular, err := os.UserConfigDir()
			if err != nil {
				t.Fatal(err)
			}
			ordinaryState(t, regular)
			switch inherited {
			case "unset":
				t.Setenv("SUM_STATE_DIR", "")
			case "absolute":
				t.Setenv("SUM_STATE_DIR", filepath.Join(root, "ordinary"))
				ordinaryState(t, filepath.Join(root, "ordinary"))
			case "relative":
				t.Setenv("SUM_STATE_DIR", "ordinary")
			}
			before := map[string]string{"config": treeOf(t, regular), "inherited": treeOf(t, filepath.Join(root, "ordinary"))}

			socket := openDev(t, "dev")

			want := filepath.Join(home, ".sum", "tui-dev", "sum", "runtime", "host.sock")
			if socket != want {
				t.Fatalf("socket = %q, want %q", socket, want)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(want), "state.sqlite")); err != nil {
				t.Fatalf("development store was not opened: %v", err)
			}
			after := map[string]string{"config": treeOf(t, regular), "inherited": treeOf(t, filepath.Join(root, "ordinary"))}
			for name := range before {
				if before[name] != after[name] {
					t.Fatalf("%s state changed:\nbefore:\n%s\nafter:\n%s", name, before[name], after[name])
				}
			}
			if _, err := os.Stat(filepath.Join(regular, "sum", "runtime")); !os.IsNotExist(err) {
				t.Fatalf("regular runtime exists: %v", err)
			}
		})
	}
}

func TestDevStateDirOverrideAndLauncherAgree(t *testing.T) {
	root := devRoot(t)
	home := filepath.Join(root, "home")
	custom := filepath.Join(root, "custom")
	t.Setenv("HOME", home)
	t.Setenv("SUM_STATE_DIR", filepath.Join(root, "ordinary"))
	t.Setenv("SUM_TUI_STATE_DIR", custom+"/")

	harness := newCLIHarness(t)
	if err := run([]string{"dev", "--state-dir"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(harness.out.String()); got != custom {
		t.Fatalf("--state-dir printed %q, want %q", got, custom)
	}

	socket := openDev(t, "dev")
	if want := filepath.Join(custom, "sum", "runtime", "host.sock"); socket != want {
		t.Fatalf("socket = %q, want %q", socket, want)
	}
	for _, untouched := range []string{filepath.Join(home, ".sum"), filepath.Join(root, "ordinary")} {
		if _, err := os.Stat(untouched); !os.IsNotExist(err) {
			t.Fatalf("%s exists: %v", untouched, err)
		}
	}
}

func TestDevStateDirDefault(t *testing.T) {
	home := filepath.Join(devRoot(t), "home")
	t.Setenv("HOME", home)
	t.Setenv("SUM_STATE_DIR", "/elsewhere")
	t.Setenv("SUM_TUI_STATE_DIR", "")
	harness := newCLIHarness(t)
	if err := run([]string{"dev", "--state-dir"}); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(harness.out.String()), filepath.Join(home, ".sum", "tui-dev"); got != want {
		t.Fatalf("--state-dir printed %q, want %q", got, want)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("--state-dir created %s: %v", home, err)
	}
}

func TestDevRejectsARelativeOverride(t *testing.T) {
	root := devRoot(t)
	t.Chdir(root)
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("SUM_TUI_STATE_DIR", "relative")
	for _, args := range [][]string{{"dev", "dev"}, {"dev", "--state-dir"}} {
		newCLIHarness(t)
		err := run(args)
		if err == nil || !strings.Contains(err.Error(), "SUM_TUI_STATE_DIR must be an absolute path") {
			t.Fatalf("sum %s error = %v", strings.Join(args, " "), err)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("rejected override created %v", entries)
	}
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	mkdirs(t, filepath.Dir(link))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// A development root that is, contains or lies inside the regular state
// root, through symlinks or not, is refused by both `sum dev SPACE` and the
// launcher's `sum dev --state-dir` query before anything is created or
// printed.
func TestDevRefusesARootThatOverlapsTheRegularState(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root, home, ordinary string)
	}{
		{"equal root", func(t *testing.T, root, home, ordinary string) {
			t.Setenv("SUM_TUI_STATE_DIR", ordinary)
		}},
		{"trailing slash", func(t *testing.T, root, home, ordinary string) {
			t.Setenv("SUM_TUI_STATE_DIR", ordinary+"/")
		}},
		{"symlinked default", func(t *testing.T, root, home, ordinary string) {
			symlink(t, ordinary, filepath.Join(home, ".sum", "tui-dev"))
		}},
		{"symlinked ancestor", func(t *testing.T, root, home, ordinary string) {
			symlink(t, filepath.Join(ordinary, "sum"), filepath.Join(home, ".sum"))
		}},
		{"symlinked regular root", func(t *testing.T, root, home, ordinary string) {
			mkdirs(t, filepath.Join(root, "real"))
			symlink(t, filepath.Join(root, "real"), filepath.Join(root, "link"))
			t.Setenv("SUM_STATE_DIR", filepath.Join(root, "link"))
			t.Setenv("SUM_TUI_STATE_DIR", filepath.Join(root, "real"))
		}},
		{"development inside regular", func(t *testing.T, root, home, ordinary string) {
			t.Setenv("SUM_TUI_STATE_DIR", filepath.Join(ordinary, "sum", "runtime", "dev"))
		}},
		{"regular inside development", func(t *testing.T, root, home, ordinary string) {
			t.Setenv("SUM_STATE_DIR", filepath.Join(root, "dev", "regular"))
			t.Setenv("SUM_TUI_STATE_DIR", filepath.Join(root, "dev"))
		}},
		{"default regular root", func(t *testing.T, root, home, ordinary string) {
			t.Setenv("SUM_STATE_DIR", "")
			config, err := os.UserConfigDir()
			if err != nil {
				t.Fatal(err)
			}
			mkdirs(t, config)
			t.Setenv("SUM_TUI_STATE_DIR", filepath.Join(config, "tui-dev"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := devRoot(t)
			home := filepath.Join(root, "home")
			ordinary := filepath.Join(root, "ordinary")
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("SUM_STATE_DIR", ordinary)
			t.Setenv("SUM_TUI_STATE_DIR", "")
			ordinaryState(t, ordinary)
			tc.setup(t, root, home, ordinary)
			before := treeOf(t, root)
			previous := runDevelopmentTUI
			runDevelopmentTUI = func(string, string) error {
				t.Error("the development TUI opened on an overlapping root")
				return nil
			}
			t.Cleanup(func() { runDevelopmentTUI = previous })
			for _, args := range [][]string{{"dev", "--state-dir"}, {"dev", "dev"}} {
				harness := newCLIHarness(t)
				err := run(args)
				if err == nil || !strings.Contains(err.Error(), "overlaps the regular state root") {
					t.Fatalf("sum %s error = %v", strings.Join(args, " "), err)
				}
				if out := harness.out.String(); out != "" {
					t.Fatalf("sum %s printed %q", strings.Join(args, " "), out)
				}
				if after := treeOf(t, root); after != before {
					t.Fatalf("sum %s changed files:\nbefore:\n%s\nafter:\n%s", strings.Join(args, " "), before, after)
				}
			}
		})
	}
}

// Without a usable regular root there is nothing to alias, and dev proceeds;
// a sibling that only shares a name prefix with the regular root is separate.
func TestDevStateDirWithoutAnOverlap(t *testing.T) {
	for _, tc := range []struct {
		name            string
		home, inherited string
	}{
		{"invalid inherited SUM_STATE_DIR", "home", "relative"},
		{"no home for the regular default", "", ""},
		{"sibling with a shared prefix", "home", "ordinary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := devRoot(t)
			t.Chdir(root)
			home := ""
			if tc.home != "" {
				home = filepath.Join(root, tc.home)
			}
			inherited := tc.inherited
			if inherited == "ordinary" {
				inherited = filepath.Join(root, "ordinary")
			}
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("SUM_STATE_DIR", inherited)
			custom := filepath.Join(root, "ordinary-dev")
			t.Setenv("SUM_TUI_STATE_DIR", custom)
			harness := newCLIHarness(t)
			if err := run([]string{"dev", "--state-dir"}); err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(harness.out.String()); got != custom {
				t.Fatalf("--state-dir printed %q, want %q", got, custom)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatalf("--state-dir created %v (%v)", entries, err)
			}
		})
	}
}
