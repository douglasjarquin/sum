package service

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovedDisposableServiceUsesIsolatedState(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SUM_STATE_DIR", root)
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.review-test")
	content, err := definition(filepath.Join(root, "sum"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "SUM_STATE_DIR") || !strings.Contains(string(content), root) {
		t.Fatalf("service does not carry isolated state: %s", content)
	}
	name, err := serviceName("default")
	if err != nil || name != "org.sum.review-test" {
		t.Fatalf("label %q: %v", name, err)
	}
	t.Setenv("SUM_SERVICE_LABEL", "../unrelated")
	if _, err = serviceName("default"); err == nil {
		t.Fatal("unsafe service label accepted")
	}
	t.Setenv("SUM_STATE_DIR", "relative")
	if _, err = StateDir(); err == nil {
		t.Fatal("relative state path accepted")
	}
}
