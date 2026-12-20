package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type delegateTaskToolInput struct {
	TaskID       int64    `json:"task_id,omitempty"`
	Title        string   `json:"title,omitempty"`
	Prompt       string   `json:"prompt"`
	Role         string   `json:"role"`
	Cwd          string   `json:"cwd"`
	PolicyPath   string   `json:"policy_path"`
	Coordination string   `json:"coordination,omitempty"`
	Preference   string   `json:"preference,omitempty"`
	Repo         string   `json:"repo,omitempty"`
	Operation    string   `json:"operation,omitempty"`
	Require      []string `json:"require,omitempty"`
}

type delegateTaskToolOutcome struct {
	State         string `json:"state"`
	TaskID        int64  `json:"task_id"`
	TaskRevision  int64  `json:"task_revision"`
	WorkIntentID  int64  `json:"work_intent_id,omitempty"`
	WriterAddress string `json:"writer_address,omitempty"`
	Template      string `json:"template,omitempty"`
	ReservationID string `json:"reservation_id,omitempty"`
}

func validDelegationToolInput(input delegateTaskToolInput) bool {
	if input.TaskID < 0 || len(input.Title) > 512 || input.Prompt == "" || len(input.Prompt) > 64*1024 || input.Role == "" || len(input.Role) > 128 || input.Cwd == "" || len(input.Cwd) > 4096 || !filepath.IsAbs(input.Cwd) || input.PolicyPath == "" || len(input.PolicyPath) > 4096 || !filepath.IsAbs(input.PolicyPath) || len(input.Coordination) > 4096 || (input.Coordination != "" && !filepath.IsAbs(input.Coordination)) || len(input.Preference) > 128 || len(input.Repo) > 1024 || len(input.Operation) > 256 || len(input.Require) > 32 {
		return false
	}
	if input.TaskID == 0 && strings.TrimSpace(input.Title) == "" {
		return false
	}
	for _, capability := range input.Require {
		if capability == "" || len(capability) > 128 {
			return false
		}
	}
	return true
}

func delegationTaskRequestID(input delegateTaskToolInput) string {
	normalized := input
	normalized.Cwd = filepath.Clean(input.Cwd)
	normalized.PolicyPath = ""
	normalized.Coordination = ""
	normalized.Preference = ""
	normalized.Require = nil
	normalized.Title = strings.TrimSpace(input.Title)
	payload, err := json.Marshal(normalized)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(payload)
	return "thread-delegate-task:" + hex.EncodeToString(digest[:])
}

func delegationIntent(task store.WorkTask, delegationID string) *store.WorkIntent {
	if delegationID == "" {
		return nil
	}
	for index := len(task.Intents) - 1; index >= 0; index-- {
		if task.Intents[index].DelegationID == delegationID {
			return &task.Intents[index]
		}
	}
	return nil
}

func delegationOutcome(state string, task store.WorkTask, intent *store.WorkIntent) delegateTaskToolOutcome {
	outcome := delegateTaskToolOutcome{State: state, TaskID: task.ID, TaskRevision: task.Revision}
	if intent != nil {
		outcome.WorkIntentID = intent.ID
		outcome.WriterAddress = intent.Address
		outcome.ReservationID = intent.ReservationID
	}
	if task.Selection != nil {
		outcome.Template = task.Selection.Template
		if outcome.ReservationID == "" {
			outcome.ReservationID = task.Selection.ReservationID
		}
	}
	return outcome
}

func (h *Host) delegationLaunchRecovery(task store.WorkTask, delegationID string) (delegateTaskToolOutcome, bool, error) {
	intent := delegationIntent(task, delegationID)
	if intent == nil {
		if len(task.Intents) != 0 {
			return delegateTaskToolOutcome{}, false, errors.New("delegation refused: the task already has a worker attempt for different instructions")
		}
		return delegateTaskToolOutcome{}, false, nil
	}
	// Definitive failure states are retryable and must never adopt writer
	// evidence: a nonstart, rejected, or reconciled-lost delegation leaves no
	// worker behind, so a claimed writer belongs to some other launch.
	if intent.State == "nonstart" || intent.State == "rejected" || intent.State == "reconciled_lost" {
		return delegateTaskToolOutcome{}, false, nil
	}
	if intent.State == "started" || (task.Writer != nil && task.Writer.Claimed && task.Writer.IntentID == intent.ID) {
		outcome := delegationOutcome("already_delegated", task, intent)
		return outcome, true, nil
	}
	if intent.State == "dispatching" || intent.State == "ambiguous" || intent.Outcome == "holding" || intent.Outcome == "claimed" || intent.Outcome == "opened" || intent.Outcome == "hc-terminal" || intent.Outcome == "hc-terminal-rejected" {
		return delegateTaskToolOutcome{}, false, errors.New("delegation outcome is uncertain: reconcile the existing worker before retrying")
	}
	return delegateTaskToolOutcome{}, false, nil
}

func (h *Host) ensureDelegationTaskActive(ctx context.Context, space string, task store.WorkTask, key string, now int64) (store.WorkTask, error) {
	if task.Lifecycle == "done" || task.Lifecycle == "dropped" {
		return task, errors.New("delegation refused: the task is closed")
	}
	if task.Lifecycle == "active" && task.BacklogSince == 0 {
		return task, nil
	}
	revision := strconv.FormatInt(task.Revision, 10)
	var err error
	if task.Lifecycle == "active" {
		task, err = h.store.ResumeTaskGuarded(ctx, space, task.ID, now, store.TaskMutationGuard{RequestID: key + ":resume:" + revision, ExpectedRevision: task.Revision})
	} else {
		task, err = h.store.StartTaskGuarded(ctx, space, task.ID, now, store.TaskMutationGuard{RequestID: key + ":start:" + revision, ExpectedRevision: task.Revision})
	}
	if err != nil {
		return task, err
	}
	return task, nil
}

func (h *Host) delegateTask(ctx context.Context, attempt engine.Attempt, event engine.Event, input delegateTaskToolInput) (delegateTaskToolOutcome, error) {
	now := h.currentTime().UnixMilli()
	key := delegationTaskRequestID(input)
	if key == "" {
		return delegateTaskToolOutcome{}, errors.New("delegation identity could not be constructed")
	}
	root, rootErr := comparableCheckout(input.Cwd)
	if rootErr != nil {
		return delegateTaskToolOutcome{}, rootErr
	}
	enrolled, enrolledErr := h.store.EnrolledCoordination(ctx, root)
	if enrolledErr != nil {
		return delegateTaskToolOutcome{}, enrolledErr
	}
	if input.Coordination == "" && enrolled == "" {
		return delegateTaskToolOutcome{}, errors.New("delegation requires an explicit shared admission coordination directory")
	}
	fingerprintDigest := sha256.Sum256([]byte("thread-delegate-task\x00" + key))
	fingerprint := hex.EncodeToString(fingerprintDigest[:])
	var task store.WorkTask
	var err error
	if input.TaskID != 0 {
		task, err = h.store.InspectTask(ctx, attempt.Space, input.TaskID, now)
		if err != nil {
			return delegateTaskToolOutcome{}, err
		}
		// A successful claim either newly binds a task with no worker history or
		// proves that this exact delegation was already bound to it. That durable
		// binding is what makes retries safe without persisting private launch argv.
		if _, err = h.store.ClaimThreadDelegation(ctx, attempt.Space, key+":bind", task.ID, fingerprint); err != nil {
			return delegateTaskToolOutcome{}, err
		}
	} else {
		// Creation and binding commit in one SQLite transaction, so a conflicting
		// bind can never leave an orphan task behind.
		task, err = h.store.CreateTaskWithThreadDelegation(ctx, attempt.Space, key, strings.TrimSpace(input.Title), "on-request", key+":bind", fingerprint, now)
		if err != nil {
			return delegateTaskToolOutcome{}, err
		}
	}
	if outcome, found, recoveryErr := h.delegationLaunchRecovery(task, key); found || recoveryErr != nil {
		return outcome, recoveryErr
	}
	task, err = h.ensureDelegationTaskActive(ctx, attempt.Space, task, key, now)
	if err != nil {
		return delegateTaskToolOutcome{}, err
	}
	selectRequest := protocol.Request{Command: "select-worker", Space: attempt.Space, TaskID: task.ID, Role: input.Role, Cwd: input.Cwd, PolicyPath: input.PolicyPath, Coordination: input.Coordination, Preference: input.Preference, Repo: input.Repo, Operation: input.Operation, Require: append([]string(nil), input.Require...)}
	task, err = h.selectWorker(ctx, selectRequest, now)
	if err != nil {
		return delegateTaskToolOutcome{}, fmt.Errorf("delegation selection failed: %w", err)
	}
	if task.Selection == nil || task.Selection.State != "completed" {
		return delegateTaskToolOutcome{}, errors.New("delegation selection did not complete")
	}
	if task.Selection.Coordination == "" {
		return delegateTaskToolOutcome{}, errors.New("delegation requires shared admission coordination")
	}
	if task.Selection.ReservationState == admission.Uncertain {
		return delegateTaskToolOutcome{}, errors.New("delegation admission is uncertain and must be reconciled")
	}
	launchRequest := protocol.Request{Command: "launch-worker", Space: attempt.Space, TaskID: task.ID, Profile: "auto", Parentage: "no_parent", Cwd: input.Cwd, Text: input.Prompt, PolicyPath: input.PolicyPath, Coordination: input.Coordination, Repo: input.Repo}
	task, err = h.launchWorker(ctx, launchRequest, now, key)
	if err != nil {
		return delegateTaskToolOutcome{}, fmt.Errorf("delegation launch failed: %w", err)
	}
	intent := delegationIntent(task, key)
	if intent == nil || task.Writer == nil || !task.Writer.Claimed {
		return delegateTaskToolOutcome{}, errors.New("delegation launch did not publish a claimed writer")
	}
	return delegationOutcome("delegated", task, intent), nil
}

func (h *Host) handleDelegationTool(ctx context.Context, attempt engine.Attempt, event engine.Event) (string, error) {
	var input delegateTaskToolInput
	if err := decodeTool(event.ToolInput, &input); err != nil || !validDelegationToolInput(input) {
		return h.refuseTool(ctx, attempt, event)
	}
	h.delegationMu.Lock()
	defer h.delegationMu.Unlock()
	return h.invokeRoutineTool(ctx, attempt, event, func(ctx context.Context) (any, error) {
		return h.delegateTask(ctx, attempt, event, input)
	})
}
