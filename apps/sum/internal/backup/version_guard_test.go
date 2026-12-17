package backup

import (
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
)

func TestApprovedBackupAppVersionGuard(t *testing.T) {
	old := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = old })
	buildinfo.Version = "1.2.0"
	if err := validateAppVersion("1.3.0"); err == nil || !strings.Contains(err.Error(), "newer sum version") {
		t.Fatalf("newer backup version error: %v", err)
	}
	if err := validateAppVersion("dev"); err == nil || !strings.Contains(err.Error(), "unversioned") {
		t.Fatalf("unversioned backup into release error: %v", err)
	}
	if err := validateAppVersion("not-a-version"); err == nil {
		t.Fatal("non-semantic backup version accepted")
	}
	if err := validateAppVersion("1.1.0"); err != nil {
		t.Fatalf("older compatible backup version rejected: %v", err)
	}
	buildinfo.Version = "dev"
	if err := validateAppVersion("99.0.0"); err != nil {
		t.Fatalf("development build rejected a newer fixture version: %v", err)
	}
}
