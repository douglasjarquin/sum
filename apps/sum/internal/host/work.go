package host

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// WorkerLauncher is the qualified HC boundary. A nil launcher uses the installed hc binary.
type WorkerLauncher interface {
	Launch(ctx context.Context, args []string) (store.LaunchRecord, error)
	List(ctx context.Context, name string) (bool, []store.ListedTerminal, error)
	Get(ctx context.Context, address string) (known bool, status string, finished bool, err error)
	Send(ctx context.Context, address, text string) error
	Read(ctx context.Context, address string) (string, error)
	Interrupt(ctx context.Context, address string) (confirmed bool, err error)
}

func (h *Host) SetLauncher(launcher WorkerLauncher) { h.launcher = launcher }

func (h *Host) SetClock(now func() time.Time) { h.now = now }

func (h *Host) useLauncher() WorkerLauncher {
	if h.launcher != nil {
		return h.launcher
	}
	return realLauncher{bin: "hc"}
}

type realLauncher struct{ bin string }

func (r realLauncher) Launch(ctx context.Context, args []string) (store.LaunchRecord, error) {
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, args)
	if err != nil {
		return store.LaunchRecord{}, err
	}
	result := hcclient.ClassifyRun(exit, stdout, stderr)
	return store.LaunchRecord{Kind: result.Kind, Address: result.Address, Host: result.Host, Workspace: result.Workspace, Conversation: result.Conversation, Model: result.Model, Account: result.Account, FirstSent: result.FirstSent}, nil
}

func (r realLauncher) List(ctx context.Context, name string) (bool, []store.ListedTerminal, error) {
	stdout, _, exit, err := hcclient.Exec(ctx, r.bin, []string{"ls", "--all", "--json"})
	if err != nil || exit != 0 {
		return false, nil, err
	}
	listed, err := hcclient.ParseList(stdout)
	if err != nil {
		return false, nil, err
	}
	var found []store.ListedTerminal
	for _, item := range listed {
		if name == "" || item.Name == name {
			found = append(found, store.ListedTerminal{Address: item.Address, Name: item.Name, Live: item.Live, TaskID: item.TaskID, Attempt: item.Attempt})
		}
	}
	return true, found, nil
}

func (r realLauncher) Get(ctx context.Context, address string) (bool, string, bool, error) {
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"get", address, "--json"})
	if err != nil {
		return false, "", false, err
	}
	if exit != 0 {
		message := strings.TrimSpace(stderr)
		if message == "" {
			message = "hc get failed"
		}
		return false, "", false, errors.New(message)
	}
	known, status, finished := hcclient.ParseStatus(stdout)
	return known, status, finished, nil
}

func (r realLauncher) Send(ctx context.Context, address, text string) error {
	_, _, exit, err := hcclient.Exec(ctx, r.bin, []string{"send", "--if", "idle", "--json", address, text})
	if err != nil {
		return err
	}
	if exit != 0 {
		return errors.New("send was not accepted")
	}
	return nil
}

func (r realLauncher) Read(ctx context.Context, address string) (string, error) {
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"read", address, "--json"})
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", errors.New("read was not accepted")
	}
	if stdout != "" {
		return stdout, nil
	}
	return stderr, nil
}

func (r realLauncher) Interrupt(ctx context.Context, address string) (bool, error) {
	_, _, exit, err := hcclient.Exec(ctx, r.bin, []string{"interrupt", address, "--json"})
	if err != nil {
		return false, err
	}
	return exit == 0, nil
}

func (h *Host) taskNow() int64 {
	if h.now != nil {
		return h.now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (h *Host) handleTask(req protocol.Request) protocol.Response {
	response := protocol.Response{Version: protocol.Version}
	now := h.taskNow()
	ctx := context.Background()
	var task store.WorkTask
	var err error
	switch req.Command {
	case "create-task":
		task, err = h.store.CreateTask(ctx, req.Space, req.RequestID, req.Text, req.Policy, now)
	case "queue-task":
		task, err = h.store.QueueTask(ctx, req.Space, req.TaskID, now)
	case "start-task":
		task, err = h.store.StartTask(ctx, req.Space, req.TaskID, now)
	case "park-task":
		task, err = h.store.ParkTask(ctx, req.Space, req.TaskID, now)
	case "resume-task":
		task, err = h.store.ResumeTask(ctx, req.Space, req.TaskID, now)
	case "close-task":
		task, err = h.store.CloseTask(ctx, req.Space, req.TaskID, now, req.Text, req.Authority)
	case "inspect-task":
		task, err = h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	case "board":
		board, boardErr := h.store.Board(ctx, req.Space, now)
		if boardErr != nil {
			response.Error = boardErr.Error()
			return response
		}
		response.Board = &board
		return response
	case "add-dependency":
		task, err = h.store.AddDependency(ctx, req.Space, req.TaskID, req.WaitsOn, now)
	case "add-hold":
		task, err = h.store.AddHold(ctx, req.Space, req.TaskID, now, req.Text)
	case "release-hold":
		task, err = h.store.ReleaseHold(ctx, req.Space, req.TaskID, req.HoldID, now)
	case "open-decision":
		task, err = h.store.OpenDecision(ctx, req.Space, req.TaskID, now, req.Text)
	case "settle-decision":
		task, err = h.store.SettleDecision(ctx, req.Space, req.TaskID, req.DecisionID, req.DecisionRevision, now, req.Text)
	case "link-factory":
		task, err = h.store.LinkFactory(ctx, req.Space, req.TaskID, now, req.Repo, req.Issue)
	case "record-turn":
		task, err = h.store.RecordTurn(ctx, req.Space, req.TaskID, req.AttemptID, now, req.RequestID, req.Kind, req.Text, req.ArtifactHost, req.ArtifactPath)
	case "interrupt-worker":
		task, err = h.interruptWorker(ctx, req, now)
	case "attach-worker":
		task, attach, attachErr := h.attachWorker(ctx, req, now)
		if attachErr != nil {
			response.Error = attachErr.Error()
			return response
		}
		response.Task = &task
		response.Attach = attach
		return response
	case "launch-worker":
		task, err = h.launchWorker(ctx, req, now)
	case "reconcile-worker":
		task, err = h.reconcileWorker(ctx, req, now)
	case "observe-worker":
		task, err = h.observeWorker(ctx, req, now)
	case "send-worker":
		task, err = h.sendWorker(ctx, req, now)
	case "read-worker":
		task, screen, readErr := h.readWorker(ctx, req, now)
		if readErr != nil {
			response.Error = readErr.Error()
			return response
		}
		response.Task = &task
		response.Screen = screen
		return response
	case "cancel-task":
		task, err = h.cancelWorker(ctx, req, now)
	default:
		response.Error = "unknown command"
		return response
	}
	if err != nil {
		response.Error = err.Error()
		return response
	}
	response.Task = &task
	return response
}

func (h *Host) launchWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	spec := store.LaunchSpec{Profile: req.Profile, Harness: req.Harness, Argv: req.Argv, Parentage: req.Parentage, ParentAddress: req.ParentAddress, Cwd: req.Cwd}
	if _, err := hcclient.Command(spec, "pending", req.TaskID, 1); err != nil {
		return store.WorkTask{}, err
	}
	h.scopeMu.Lock()
	intent, err := h.store.BeginLaunch(ctx, req.Space, req.TaskID, spec)
	h.scopeMu.Unlock()
	if err != nil {
		return store.WorkTask{}, err
	}
	args, err := hcclient.Command(spec, intent.Name, req.TaskID, intent.Ordinal)
	if err != nil {
		_ = h.store.RecordLaunch(ctx, intent.ID, store.LaunchRecord{Kind: "nonstart"})
		return store.WorkTask{}, err
	}
	launchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	record, err := h.useLauncher().Launch(launchCtx, args)
	if err != nil {
		kind := "ambiguous"
		if errors.Is(err, exec.ErrNotFound) {
			kind = "nonstart"
		}
		_ = h.store.RecordLaunch(ctx, intent.ID, store.LaunchRecord{Kind: kind})
		return store.WorkTask{}, err
	}
	if recordErr := h.store.RecordLaunch(ctx, intent.ID, record); recordErr != nil {
		return store.WorkTask{}, recordErr
	}
	if record.Kind != "started" {
		return store.WorkTask{}, errors.New("launch is " + record.Kind)
	}
	return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
}

func (h *Host) reconcileWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if len(task.Intents) == 0 {
		return task, errors.New("task has no launch intent")
	}
	intent := task.Intents[len(task.Intents)-1]
	ok, found, listErr := h.useLauncher().List(ctx, "")
	if listErr != nil {
		ok = false
	}
	var listed []store.ListedTerminal
	for _, item := range found {
		listed = append(listed, store.ListedTerminal{Address: item.Address, Name: item.Name, Live: item.Live, TaskID: item.TaskID, Attempt: item.Attempt})
	}
	if err = h.store.ReconcileLaunch(ctx, intent.ID, ok, listed); err != nil {
		return task, err
	}
	return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
}

func (h *Host) observeWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if task.Writer == nil || task.Writer.Address == "" {
		return task, errors.New("task has no writer address")
	}
	known, status, finished, err := h.useLauncher().Get(ctx, task.Writer.Address)
	if err != nil {
		return task, err
	}
	if err = h.store.ApplyStatus(ctx, task.Writer.IntentID, known, status, finished); err != nil {
		return task, err
	}
	return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
}

func (h *Host) sendWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if task.Writer == nil || !task.Writer.Claimed {
		return task, errors.New("task has no claimed writer")
	}
	if err = h.useLauncher().Send(ctx, task.Writer.Address, req.Text); err != nil {
		return task, err
	}
	return task, nil
}

func (h *Host) readWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, string, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, "", err
	}
	if task.Writer == nil || task.Writer.Address == "" {
		return task, "", errors.New("task has no writer address")
	}
	screen, err := h.useLauncher().Read(ctx, task.Writer.Address)
	return task, screen, err
}

func (h *Host) interruptWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if task.Writer == nil || !task.Writer.Claimed {
		return task, errors.New("task has no claimed writer")
	}
	confirmed, interruptErr := h.useLauncher().Interrupt(ctx, task.Writer.Address)
	if interruptErr != nil || !confirmed {
		return task, errors.New("interrupt is uncertain")
	}
	if err = h.store.ApplyStatus(ctx, task.Writer.IntentID, true, "blocked", false); err != nil {
		return task, err
	}
	return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
}

func (h *Host) attachWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, string, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, "", err
	}
	if task.Writer == nil || !task.Writer.Claimed || task.Writer.Address == "" {
		return task, "", errors.New("task has no claimed writer")
	}
	return task, task.Writer.Address, nil
}

func (h *Host) cancelWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	return h.store.DropTask(ctx, req.Space, req.TaskID, now)
}

func taskCommand(command string) bool {
	switch command {
	case "create-task", "queue-task", "start-task", "park-task", "resume-task", "close-task", "inspect-task", "board", "add-dependency", "add-hold", "release-hold", "open-decision", "settle-decision", "link-factory", "record-turn", "launch-worker", "reconcile-worker", "observe-worker", "send-worker", "read-worker", "interrupt-worker", "attach-worker", "cancel-task":
		return true
	default:
		return false
	}
}
