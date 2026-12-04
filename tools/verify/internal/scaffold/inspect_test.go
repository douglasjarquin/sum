package scaffold

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeProjectFile(t *testing.T, root, name, text string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeExecutable(t *testing.T, root, name string) {
	t.Helper()
	writeProjectFile(t, root, name, "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(root, name), 0o755); err != nil {
		t.Fatal(err)
	}
}

func isolatedGitPath(t *testing.T, executables ...string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is unavailable")
	}
	bin := t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	for _, name := range executables {
		writeExecutable(t, bin, name)
	}
	t.Setenv("PATH", bin)
}

func gitProject(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is unavailable")
	}
	if out, err := exec.Command(git, "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	for name, text := range files {
		writeProjectFile(t, root, name, text)
	}
	return root
}

func scaffoldJSON(t *testing.T, start string) map[string]any {
	t.Helper()
	old := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	output := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(reader)
		output <- data
	}()
	code := Main([]string{"--root", start, "--json"})
	_ = writer.Close()
	os.Stdout = old
	data := <-output
	_ = reader.Close()
	if code != 0 && code != 1 {
		t.Fatalf("scaffold exit = %d, output:\n%s", code, data)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("scaffold did not write JSON: %v\n%s", err, data)
	}
	return record
}

func nestedObject(t *testing.T, value map[string]any, path ...string) map[string]any {
	t.Helper()
	current := value
	for _, key := range path {
		next, ok := current[key].(map[string]any)
		if !ok {
			t.Fatalf("missing object at %v in %#v", append(path, key), value)
		}
		current = next
	}
	return current
}

func capability(t *testing.T, record map[string]any, name string) bool {
	t.Helper()
	value, ok := nestedObject(t, record, "inspection", "capabilities")[name].(bool)
	if !ok {
		t.Fatalf("capability %s is not boolean", name)
	}
	return value
}

func tooling(t *testing.T, record map[string]any, name string) map[string]any {
	t.Helper()
	return nestedObject(t, record, "inspection", "browser_tooling", name)
}

func TestScaffoldCLIBrowserTooling(t *testing.T) {
	tests := []struct {
		name         string
		files        map[string]string
		executables  []string
		start        string
		localE2E     string
		wantE2E      bool
		wantPw       bool
		wantPwDecl   bool
		wantDeclared bool
		wantEngine   bool
		wantLocal    bool
		wantLocation string
	}{
		{
			name: "root e2e installed",
			files: map[string]string{
				"package.json":  `{"devDependencies":{"e2e":"0.26.1","@e2e-dev/web":"0.17.2"}}`,
				"e2e.config.ts": "export default {}\n",
			},
			executables: []string{"node"},
			localE2E:    "node_modules/.bin/e2e",
			wantE2E:     true, wantDeclared: true, wantEngine: true, wantLocal: true, wantLocation: ".",
		},
		{
			name: "nested web e2e installed",
			files: map[string]string{
				"web/package.json":  `{"devDependencies":{"e2e":"0.26.1","@e2e-dev/web":"0.17.2"}}`,
				"web/e2e.config.ts": "export default {}\n",
			},
			start:       "web",
			executables: []string{"node"},
			localE2E:    "web/node_modules/.bin/e2e",
			wantE2E:     true, wantDeclared: true, wantEngine: true, wantLocal: true, wantLocation: "web",
		},
		{
			name: "engine only declaration is not a driver",
			files: map[string]string{
				"web/package.json": `{"devDependencies":{"@e2e-dev/web":"0.17.2"}}`,
			},
			start:   "web",
			wantE2E: false, wantDeclared: false, wantEngine: true, wantLocal: false, wantLocation: "web",
		},
		{
			name: "uninstalled e2e config is declared but unavailable",
			files: map[string]string{
				"e2e.config.ts": "export default {}\n",
			},
			wantE2E: false, wantDeclared: true, wantEngine: false, wantLocal: false, wantLocation: ".",
		},
		{
			name: "uninstalled external playwright config is declared but unavailable",
			files: map[string]string{
				"playwright.config.mjs": "export default {}\n",
				"package.json":          `{"devDependencies":{"@playwright/test":"1.62.1"}}`,
			},
			wantE2E: false, wantPw: false, wantPwDecl: true,
		},
		{
			name: "external playwright executable stays a PATH capability",
			files: map[string]string{
				"playwright.config.mjs": "export default {}\n",
				"package.json":          `{"devDependencies":{"@playwright/test":"1.62.1"}}`,
			},
			executables: []string{"playwright"},
			wantE2E:     false, wantPw: true, wantPwDecl: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolatedGitPath(t, tt.executables...)
			root := gitProject(t, tt.files)
			if tt.localE2E != "" {
				writeExecutable(t, root, tt.localE2E)
			}
			start := root
			if tt.start != "" {
				start = filepath.Join(root, tt.start)
			}
			record := scaffoldJSON(t, start)
			if got := capability(t, record, "e2e"); got != tt.wantE2E {
				t.Errorf("capabilities.e2e = %v, want %v", got, tt.wantE2E)
			}
			if got := capability(t, record, "playwright"); got != tt.wantPw {
				t.Errorf("capabilities.playwright = %v, want %v", got, tt.wantPw)
			}
			if tt.wantPwDecl || tt.wantLocation != "" {
				playwright := tooling(t, record, "playwright")
				if got := playwright["declared"]; got != tt.wantPwDecl {
					t.Errorf("browser_tooling.playwright.declared = %v, want %v", got, tt.wantPwDecl)
				}
			}
			if tt.wantLocation == "" {
				return
			}
			e2e := tooling(t, record, "e2e")
			if got := e2e["declared"]; got != tt.wantDeclared {
				t.Errorf("browser_tooling.e2e.declared = %v, want %v", got, tt.wantDeclared)
			}
			if got := e2e["engine_declared"]; got != tt.wantEngine {
				t.Errorf("browser_tooling.e2e.engine_declared = %v, want %v", got, tt.wantEngine)
			}
			if got := e2e["installed_executable"]; got != tt.wantLocal {
				t.Errorf("browser_tooling.e2e.installed_executable = %v, want %v", got, tt.wantLocal)
			}
			locations, ok := e2e["locations"].([]any)
			if !ok || len(locations) != 1 || locations[0] != tt.wantLocation {
				t.Errorf("browser_tooling.e2e.locations = %#v, want [%s]", e2e["locations"], tt.wantLocation)
			}
		})
	}
}
