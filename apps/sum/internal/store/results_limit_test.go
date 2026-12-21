package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovedViewBoundsResultContent(t *testing.T) {
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	content := strings.Repeat("Build step completed successfully.\n", 25000)
	for i := 0; i < 3; i++ {
		if _, err = s.AddResult(ctx, "work", fmt.Sprintf("result-%d", i), "text", content, "thread:1", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.SaveView(ctx, "work", "view-1", "all-results", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.OpenView(ctx, "work", "all-results"); err == nil {
		t.Fatal("oversized view was returned without a bound")
	}
}
