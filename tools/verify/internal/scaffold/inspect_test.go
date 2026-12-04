package scaffold

import (
	"os"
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

func TestBrowserDriverDetection(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		wantE2E bool
		wantPw  bool
	}{
		{name: "empty", files: nil, wantE2E: false, wantPw: false},
		{name: "e2e config", files: map[string]string{"e2e.config.ts": "export default {}\n"}, wantE2E: true},
		{name: "e2e package", files: map[string]string{"package.json": `{"devDependencies":{"e2e":"0.26.1","@e2e-dev/web":"0.17.2"}}`}, wantE2E: true},
		{name: "playwright config", files: map[string]string{"playwright.config.mjs": "export default {}\n"}, wantPw: true},
		{name: "playwright package", files: map[string]string{"package.json": `{"devDependencies":{"@playwright/test":"1.62.1"}}`}, wantPw: true},
		{name: "both packages", files: map[string]string{"package.json": `{"devDependencies":{"e2e":"0.26.1","@playwright/test":"1.62.1"}}`}, wantE2E: true, wantPw: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for name, text := range tt.files {
				writeProjectFile(t, root, name, text)
			}
			if got := usesE2E(root); got != tt.wantE2E {
				t.Errorf("usesE2E() = %v, want %v", got, tt.wantE2E)
			}
			if got := usesPlaywright(root); got != tt.wantPw {
				t.Errorf("usesPlaywright() = %v, want %v", got, tt.wantPw)
			}
		})
	}
}
