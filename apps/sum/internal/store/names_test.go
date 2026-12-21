package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedSpaceSelectorRejectsTerminalControls(t *testing.T) {
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if _, err = s.Send(ctx, "work\x1b[2J", "send-1", "Inspect the build"); err == nil {
		t.Fatal("accepted a terminal control in the space name")
	}
	if _, err = s.Send(ctx, "work planning", "send-1", "Inspect the build"); err != nil {
		t.Fatal(err)
	}
	spaces, err := s.Spaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(spaces) != 1 || spaces[0] != "work planning" {
		t.Fatalf("spaces: %+v", spaces)
	}
}
