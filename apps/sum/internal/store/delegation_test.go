package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func openDelegationTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(seedMigratedDatabase(t, t.TempDir()+"/state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	})
	return store
}

func countDelegationBoardTasks(t *testing.T, store *Store, title string) int {
	t.Helper()
	board, err := store.Board(context.Background(), "work", 0)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, group := range [][]WorkTask{board.Waiting, board.Backlog, board.Queued, board.Working, board.Done, board.History} {
		for _, task := range group {
			if task.Title == title {
				count++
			}
		}
	}
	return count
}

func TestCreateTaskWithThreadDelegationIsAtomicOnBindConflict(t *testing.T) {
	store := openDelegationTestStore(t)
	ctx := context.Background()
	other, err := store.CreateTask(ctx, "work", "other-create", "other task", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	key := DelegationKeyPrefix + strings.Repeat("ab", 32)
	bind := key + ":bind"
	fingerprint := strings.Repeat("cd", 32)
	if _, err = store.ClaimThreadDelegation(ctx, "work", bind, other.ID, fingerprint); err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateTaskWithThreadDelegation(ctx, "work", key, "delegated task", "on-request", bind, fingerprint, 1000); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting bind did not fail closed: %v", err)
	}
	if count := countDelegationBoardTasks(t, store, "delegated task"); count != 0 {
		t.Fatalf("conflicting delegation create left %d orphan tasks", count)
	}
}

func TestCreateTaskWithThreadDelegationReplaysAndRejectsDivergence(t *testing.T) {
	store := openDelegationTestStore(t)
	ctx := context.Background()
	key := DelegationKeyPrefix + strings.Repeat("01", 32)
	fingerprint := strings.Repeat("ef", 32)
	first, err := store.CreateTaskWithThreadDelegation(ctx, "work", key, "delegated task", "on-request", key+":bind", fingerprint, 1000)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := store.CreateTaskWithThreadDelegation(ctx, "work", key, "delegated task", "on-request", key+":bind", fingerprint, 1001)
	if err != nil || replayed.ID != first.ID {
		t.Fatalf("exact replay did not return the original task: %+v %v", replayed, err)
	}
	if count := countDelegationBoardTasks(t, store, "delegated task"); count != 1 {
		t.Fatalf("replay manufactured %d tasks", count)
	}
	if _, err = store.CreateTaskWithThreadDelegation(ctx, "work", key, "delegated task", "on-request", key+":bind", strings.Repeat("99", 32), 1002); !errors.Is(err, ErrConflict) {
		t.Fatalf("divergent bind fingerprint was not rejected: %v", err)
	}
	if count := countDelegationBoardTasks(t, store, "delegated task"); count != 1 {
		t.Fatalf("divergent retry manufactured %d tasks", count)
	}
}
