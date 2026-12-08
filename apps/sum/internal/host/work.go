package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
	Get(ctx context.Context, address string) (live bool, status string, finished bool, err error)
	Send(ctx context.Context, address, text, guard string) error
	Read(ctx context.Context, address string) (string, error)
	Keys(ctx context.Context, address string, keys []string) error
	Interrupt(ctx context.Context, address string) (confirmed bool, err error)
}

// A harness can take several seconds to draw a prompt, reach idle after trust, or clear a quiet gate.
const defaultScreenPause = 250 * time.Millisecond

const defaultScreenBudget = 12 * time.Second

func (h *Host) SetScreenTiming(pause, budget time.Duration) {
	h.mu.Lock()
	h.screenPause = pause
	h.screenBudget = budget
	h.mu.Unlock()
}

func (h *Host) screenTiming() (time.Duration, time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pause, budget := h.screenPause, h.screenBudget
	if pause <= 0 {
		pause = defaultScreenPause
	}
	if budget <= 0 {
		budget = defaultScreenBudget
	}
	return pause, budget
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
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"ls", "--all", "--json"})
	if err != nil {
		return false, nil, err
	}
	if exit != 0 {
		return false, nil, hcclient.Failure(stdout, stderr, "hc ls failed")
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
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"get", "--json", "--", address})
	if err != nil {
		return false, "", false, err
	}
	if exit != 0 {
		return false, "", false, hcclient.Failure(stdout, stderr, "hc get failed")
	}
	live, status, finished := hcclient.TerminalStatus(stdout)
	return live, status, finished, nil
}

func (r realLauncher) Send(ctx context.Context, address, text, guard string) error {
	args := []string{"send", "--json"}
	switch guard {
	case "":
	case "idle":
		args = append(args, "--if", "idle")
	default:
		return errors.New("send refused: unknown guard")
	}
	args = append(args, "--", address, text)
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, args)
	if err != nil {
		return err
	}
	if exit != 0 {
		return hcclient.Failure(stdout, stderr, "send was not accepted")
	}
	return nil
}

func (r realLauncher) Read(ctx context.Context, address string) (string, error) {
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"read", "--json", "--", address})
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", hcclient.Failure(stdout, stderr, "read was not accepted")
	}
	if stdout != "" {
		return stdout, nil
	}
	return stderr, nil
}

func (r realLauncher) Keys(ctx context.Context, address string, keys []string) error {
	args := []string{"keys", "--json", "--", address}
	args = append(args, keys...)
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, args)
	if err != nil {
		return err
	}
	if exit != 0 {
		return hcclient.Failure(stdout, stderr, "keys were not accepted")
	}
	return nil
}

func (r realLauncher) Interrupt(ctx context.Context, address string) (bool, error) {
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"interrupt", "--json", "--", address})
	if err != nil {
		return false, err
	}
	if exit != 0 {
		return false, hcclient.Failure(stdout, stderr, "interrupt was not accepted")
	}
	return true, nil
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
	_, status, finished, err := h.useLauncher().Get(ctx, task.Writer.Address)
	if err != nil {
		return task, err
	}
	known := recognizedWorkerStatus(status)
	if !known {
		status = ""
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
	intent, ok := intentOf(task)
	if !ok {
		return task, errors.New("task has no launch intent")
	}
	launcher := h.useLauncher()
	present, status, finished, err := launcher.Get(ctx, task.Writer.Address)
	if err != nil {
		return task, err
	}
	if !present || finished {
		return task, errors.New("send refused: writer is not live")
	}
	if !intent.FirstSent {
		var text string
		status, text, err = h.pollScreen(ctx, launcher, task.Writer.Address, screenReady)
		if err != nil {
			return task, err
		}
		if unrecognizedDialog(text) && !directoryTrustPrompt(text) {
			return task, errors.New("send refused: unrecognized dialog")
		}
		if directoryTrustPrompt(text) {
			confirmed, confirmErr := h.confirmDirectoryTrust(ctx, launcher, task.Writer.Address, intent.Cwd, text, true)
			if confirmErr != nil {
				return task, confirmErr
			}
			if confirmed {
				status = "idle"
			}
		}
	}
	guard, err := sendGuard(true, status, false)
	if err != nil {
		return task, err
	}
	if err = launcher.Send(ctx, task.Writer.Address, req.Text, guard); err != nil && guard == "idle" && strings.Contains(err.Error(), "output has not settled") {
		err = h.retrySettledSend(ctx, launcher, task.Writer.Address, req.Text, guard, err)
	}
	if err != nil {
		return task, err
	}
	if !intent.FirstSent {
		if err = h.store.MarkFirstSent(ctx, intent.ID); err != nil {
			return task, err
		}
	}
	return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
}

func intentOf(task store.WorkTask) (store.WorkIntent, bool) {
	if task.Writer == nil {
		return store.WorkIntent{}, false
	}
	for _, intent := range task.Intents {
		if intent.ID == task.Writer.IntentID {
			return intent, true
		}
	}
	return store.WorkIntent{}, false
}

func sendGuard(known bool, status string, finished bool) (string, error) {
	if !known || finished {
		return "", errors.New("send refused: writer is not live")
	}
	switch status {
	case "idle":
		return "idle", nil
	case "done":
		return "", nil
	default:
		if status == "" {
			status = "unknown"
		}
		return "", errors.New("send refused: status " + status)
	}
}

func (h *Host) confirmDirectoryTrust(ctx context.Context, launcher WorkerLauncher, address, cwd, primed string, primedOK bool) (bool, error) {
	text := primed
	var err error
	if !primedOK {
		var screen string
		screen, err = launcher.Read(ctx, address)
		if err != nil {
			return false, err
		}
		text = hcclient.ScreenText(screen)
	}
	if !directoryTrustPrompt(text) {
		if unrecognizedDialog(text) {
			return false, errors.New("send refused: unrecognized dialog")
		}
		return false, nil
	}
	present, _, finished, err := launcher.Get(ctx, address)
	if err != nil {
		return false, err
	}
	if !present || finished || !trustMatchesDirectory(text, cwd) {
		return false, errors.New("send refused: workspace trust did not match the launch directory")
	}
	key, ok := trustKey(text)
	if !ok {
		return false, errors.New("send refused: unrecognized dialog")
	}
	if err = launcher.Keys(ctx, address, []string{key}); err != nil {
		return false, err
	}
	status, cleared, err := h.pollScreen(ctx, launcher, address, func(status, text string) bool {
		return !directoryTrustPrompt(text) && (status == "idle" || status == "error" || unrecognizedDialog(text))
	})
	if err != nil {
		return false, err
	}
	if unrecognizedDialog(cleared) {
		return false, errors.New("send refused: unrecognized dialog")
	}
	if directoryTrustPrompt(cleared) {
		return false, errors.New("send refused: workspace trust prompt remained")
	}
	if status != "idle" {
		if status == "" {
			status = "unknown"
		}
		return false, errors.New("send refused: status " + status)
	}
	return true, nil
}

func (h *Host) retrySettledSend(ctx context.Context, launcher WorkerLauncher, address, text, guard string, sendErr error) error {
	pauseFor, budget := h.screenTiming()
	deadline := time.Now().Add(budget)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !time.Now().Before(deadline) {
			return sendErr
		}
		if err := pause(ctx, pauseFor); err != nil {
			return sendErr
		}
		if !time.Now().Before(deadline) {
			return sendErr
		}
		live, again, done, err := launcher.Get(ctx, address)
		if err != nil {
			return err
		}
		if !live || done || again != "idle" {
			nextGuard, refused := sendGuard(live && !done, again, done)
			if refused != nil {
				return refused
			}
			return launcher.Send(ctx, address, text, nextGuard)
		}
		sendErr = launcher.Send(ctx, address, text, guard)
		if sendErr == nil || !strings.Contains(sendErr.Error(), "output has not settled") {
			return sendErr
		}
	}
}

func screenReady(status, text string) bool {
	if directoryTrustPrompt(text) || unrecognizedDialog(text) {
		return true
	}
	switch status {
	case "idle", "done", "error":
		return true
	default:
		return false
	}
}

func recognizedWorkerStatus(status string) bool {
	switch status {
	case "idle", "working", "done", "blocked", "error":
		return true
	default:
		return false
	}
}

func (h *Host) pollScreen(ctx context.Context, launcher WorkerLauncher, address string, done func(status, text string) bool) (string, string, error) {
	pauseFor, budget := h.screenTiming()
	deadline := time.Now().Add(budget)
	var status, text string
	first := true
	for {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if !first {
			if !time.Now().Before(deadline) {
				return status, text, nil
			}
			if err := pause(ctx, pauseFor); err != nil {
				return "", "", err
			}
		}
		first = false
		if !time.Now().Before(deadline) {
			return status, text, nil
		}
		live, next, finished, err := launcher.Get(ctx, address)
		if err != nil {
			return "", "", err
		}
		if !live || finished {
			return "", "", errors.New("send refused: writer is not live")
		}
		screen, err := launcher.Read(ctx, address)
		if err != nil {
			return "", "", err
		}
		status, text = next, hcclient.ScreenText(screen)
		if done(status, text) {
			return status, text, nil
		}
	}
}

func pause(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func directoryTrustPrompt(text string) bool {
	return trustShape(text) && !trustExcluded(strings.ToLower(text))
}

func excludedTrustPrompt(text string) bool {
	return trustShape(text) && trustExcluded(strings.ToLower(text))
}

func trustShape(text string) bool {
	lower := strings.ToLower(text)
	_, ok := trustKey(text)
	return strings.Contains(lower, "trust") && (strings.Contains(lower, "directory") || strings.Contains(lower, "workspace") || strings.Contains(lower, "folder")) && ok
}

func trustExcluded(lower string) bool {
	for _, phrase := range []string{"sign in", "log in", "password", "billing", "payment", "account", "api key", "token", "update", "setup", "bypass", "all workspaces", "all directories", "trust all", "parent directory"} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func trustKey(text string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "yes, trust") || strings.Contains(lower, "yes, proceed") || strings.Contains(lower, "yes, continue") {
			return confirmationKey(line), true
		}
	}
	return "", false
}

func confirmationKey(line string) string {
	fields := strings.Fields(line)
	if len(fields) > 0 && len(fields[len(fields)-1]) == 1 {
		return strings.ToLower(fields[len(fields)-1])
	}
	return "enter"
}

func unrecognizedDialog(text string) bool {
	if excludedTrustPrompt(text) {
		return true
	}
	lower := strings.ToLower(text)
	for _, phrase := range []string{"sign in", "log in", "password", "billing", "payment", "api key", "paste a token"} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return strings.Contains(lower, "yes,") && strings.Contains(lower, "no,") && !directoryTrustPrompt(text)
}

func trustMatchesDirectory(text, cwd string) bool {
	want, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		want = filepath.Clean(cwd)
	}
	paths := absolutePaths(text)
	if len(paths) == 0 {
		return false
	}
	matched := false
	for _, path := range paths {
		got, err := filepath.EvalSymlinks(path)
		if err != nil {
			if _, statErr := os.Stat(path); statErr != nil {
				continue
			}
			got = filepath.Clean(path)
		}
		if got != want {
			return false
		}
		matched = true
	}
	return matched
}

func absolutePaths(text string) []string {
	var paths []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		slash := strings.Index(trimmed, "/")
		if slash < 0 {
			continue
		}
		if slash > 0 && !strings.ContainsRune(" \t", rune(trimmed[slash-1])) && trimmed[0] != '/' {
			continue
		}
		path := strings.TrimRight(trimmed[slash:], ".,:);")
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths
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
	if interruptErr != nil {
		return task, errors.New("interrupt is uncertain: " + interruptErr.Error())
	}
	if !confirmed {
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
