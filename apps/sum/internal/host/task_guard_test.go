package host

import (
	"context"
	"fmt"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func testTaskMutationGuard(task store.WorkTask, mutation string) store.TaskMutationGuard {
	return store.TaskMutationGuard{RequestID: fmt.Sprintf("test-%s-%d-revision-%d", mutation, task.ID, task.Revision), ExpectedRevision: task.Revision}
}

func startStoreTaskForTest(s *store.Store, ctx context.Context, space string, id, now int64) (store.WorkTask, error) {
	task, err := s.InspectTask(ctx, space, id, now)
	if err != nil {
		return store.WorkTask{}, err
	}
	return s.StartTaskGuarded(ctx, space, id, now, testTaskMutationGuard(task, "start-task"))
}

func closeStoreTaskForTest(s *store.Store, ctx context.Context, space string, id, now int64, evidence, authority string) (store.WorkTask, error) {
	task, err := s.InspectTask(ctx, space, id, now)
	if err != nil {
		return store.WorkTask{}, err
	}
	return s.CloseTaskGuarded(ctx, space, id, now, evidence, authority, testTaskMutationGuard(task, "close-task"))
}
