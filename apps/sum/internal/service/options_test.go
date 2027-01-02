package service

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

func TestApprovedDisposableServiceUsesIsolatedState(t *testing.T) {
	t.Setenv("SUM_HELPER_CHECKOUT", "")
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

func TestSetupRecordsTheQualifiedRouteInterpreter(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SUM_STATE_DIR", root)
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.route-interpreter-test")
	t.Setenv("SUM_HELPER_CHECKOUT", "")
	t.Setenv(route.PythonEnv, "")
	t.Setenv("PATH", t.TempDir())
	content, err := definition(filepath.Join(root, "sum"))
	if err != nil {
		t.Fatalf("a service without route selection needs no interpreter: %v", err)
	}
	if strings.Contains(string(content), "python3") {
		t.Fatalf("an interpreter was recorded without a helper checkout: %s", content)
	}

	t.Setenv("SUM_HELPER_CHECKOUT", filepath.Join(root, "helper"))
	shim := filepath.Join(t.TempDir(), "python3")
	if err = exectest.WriteFile(shim, []byte("#!/bin/sh\necho /opt/python/3.13.5/bin/python3.13\necho 3.13.5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(route.PythonEnv, shim)
	if content, err = definition(filepath.Join(root, "sum")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "/opt/python/3.13.5/bin/python3.13") || strings.Contains(string(content), shim) {
		t.Fatalf("service did not record the interpreter's own executable: %s", content)
	}

	bin := t.TempDir()
	if err = exectest.WriteFile(filepath.Join(bin, "python3"), []byte("#!/bin/sh\necho /usr/bin/python3\necho 3.9.6\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(route.PythonEnv, "")
	t.Setenv("PATH", bin)
	_, err = definition(filepath.Join(root, "sum"))
	if err == nil {
		t.Fatal("setup recorded a Python older than 3.11")
	}
	for _, want := range []string{"requires Python 3.11 or newer", "/usr/bin/python3 is Python 3.9.6", "set SUM_ROUTE_PYTHON", "rerun sum host setup"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("setup refusal is missing %q: %v", want, err)
		}
	}
	if err = exectest.WriteFile(filepath.Join(bin, "python3"), []byte("#!/bin/sh\necho /opt/python/bin/python3\necho 3.11.garbage\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err = definition(filepath.Join(root, "sum")); err == nil || !strings.Contains(err.Error(), `unreadable version "3.11.garbage"`) {
		t.Fatalf("setup recorded an interpreter with a malformed version: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err = definition(filepath.Join(root, "sum")); err == nil || !strings.Contains(err.Error(), "python3 is not on PATH") {
		t.Fatalf("setup without an interpreter: %v", err)
	}
}
