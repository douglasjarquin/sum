package store

import (
	"context"
	"fmt"
)

func testTaskMutationGuard(task WorkTask, mutation string) TaskMutationGuard {
	return TaskMutationGuard{RequestID: fmt.Sprintf("test-%s-%d-revision-%d", mutation, task.ID, task.Revision), ExpectedRevision: task.Revision}
}

func inspectTaskMutationTarget(s *Store, ctx context.Context, space string, id, now int64) (WorkTask, error) {
	return s.InspectTask(ctx, space, id, now)
}

func queueStoreTaskForTest(s *Store, ctx context.Context, space string, id, now int64) (WorkTask, error) {
	task, err := inspectTaskMutationTarget(s, ctx, space, id, now)
	if err != nil {
		return WorkTask{}, err
	}
	return s.QueueTaskGuarded(ctx, space, id, now, testTaskMutationGuard(task, "queue-task"))
}

func startStoreTaskForTest(s *Store, ctx context.Context, space string, id, now int64) (WorkTask, error) {
	task, err := inspectTaskMutationTarget(s, ctx, space, id, now)
	if err != nil {
		return WorkTask{}, err
	}
	return s.StartTaskGuarded(ctx, space, id, now, testTaskMutationGuard(task, "start-task"))
}

func parkStoreTaskForTest(s *Store, ctx context.Context, space string, id, now int64) (WorkTask, error) {
	task, err := inspectTaskMutationTarget(s, ctx, space, id, now)
	if err != nil {
		return WorkTask{}, err
	}
	return s.ParkTaskGuarded(ctx, space, id, now, testTaskMutationGuard(task, "park-task"))
}

func resumeStoreTaskForTest(s *Store, ctx context.Context, space string, id, now int64) (WorkTask, error) {
	task, err := inspectTaskMutationTarget(s, ctx, space, id, now)
	if err != nil {
		return WorkTask{}, err
	}
	return s.ResumeTaskGuarded(ctx, space, id, now, testTaskMutationGuard(task, "resume-task"))
}

func closeStoreTaskForTest(s *Store, ctx context.Context, space string, id, now int64, evidence, authority string) (WorkTask, error) {
	task, err := inspectTaskMutationTarget(s, ctx, space, id, now)
	if err != nil {
		return WorkTask{}, err
	}
	return s.CloseTaskGuarded(ctx, space, id, now, evidence, authority, testTaskMutationGuard(task, "close-task"))
}

func dropStoreTaskForTest(s *Store, ctx context.Context, space string, id, now int64) (WorkTask, error) {
	task, err := inspectTaskMutationTarget(s, ctx, space, id, now)
	if err != nil {
		return WorkTask{}, err
	}
	return s.DropTaskGuarded(ctx, space, id, now, testTaskMutationGuard(task, "cancel-task"))
}
