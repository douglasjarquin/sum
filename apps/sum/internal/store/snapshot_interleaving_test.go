package store

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestApprovedSnapshotWatermarkAndRowsShareOneReadTransaction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err = reader.db.ExecContext(ctx, `PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	first, err := writer.Send(ctx, "work", "send-1", "Inspect the build")
	if err != nil {
		t.Fatal(err)
	}
	watermarkRead := make(chan struct{})
	resume := make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(resume) })
	type result struct {
		snapshot Snapshot
		err      error
	}
	resultCh := make(chan result, 1)
	go func() {
		snapshot, e := reader.snapshot(ctx, "work", func() {
			close(watermarkRead)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
		resultCh <- result{snapshot, e}
	}()
	select {
	case <-watermarkRead:
	case <-ctx.Done():
		t.Fatal("snapshot did not read its watermark")
	}
	second, err := writer.Send(ctx, "work", "send-2", "Review the tests")
	if err != nil {
		t.Fatal(err)
	}
	release.Do(func() { close(resume) })
	var got result
	select {
	case got = <-resultCh:
	case <-ctx.Done():
		t.Fatal("snapshot did not complete")
	}
	if got.err != nil || got.snapshot.Sequence != first.Sequence || len(got.snapshot.Messages) != 1 || got.snapshot.Messages[0].Text != "Inspect the build" {
		t.Fatalf("inconsistent snapshot: %+v %v", got.snapshot, got.err)
	}
	updates, err := reader.Updates(ctx, "work", got.snapshot.Sequence)
	if err != nil || updates.Resnapshot || len(updates.Items) != 1 || updates.Items[0].Sequence != second.Sequence {
		t.Fatalf("updates after snapshot: %+v %v", updates, err)
	}
}
