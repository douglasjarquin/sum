package main

import (
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
)

func TestApprovedVersionReportsLinkedMetadata(t *testing.T) {
	oldVersion, oldCommit := buildinfo.Version, buildinfo.Commit
	buildinfo.Version, buildinfo.Commit = "9.8.7", "abc123"
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit = oldVersion, oldCommit })
	if got := buildinfo.String(); !strings.Contains(got, "9.8.7") || !strings.Contains(got, "abc123") {
		t.Fatalf("version metadata: %q", got)
	}
}
