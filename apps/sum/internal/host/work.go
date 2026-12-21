package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type terminalReadback struct {
	Socket         string
	Live           bool
	Finished       bool
	State          string
	Status         string
	Workspace      string
	Host           string
	CoreID         string
	CoreGeneration int
	Account        string
	Model          string
	Template       string
	Address        string
	Name           string
	TaskID         int64
	Attempt        int64
	Argv           []string
}

func (observed terminalReadback) listedTerminal() store.ListedTerminal {
	return store.ListedTerminal{Address: observed.Address, Name: observed.Name, Host: observed.Host, CoreID: observed.CoreID, CoreGeneration: observed.CoreGeneration, TaskID: observed.TaskID, Attempt: observed.Attempt, Live: observed.Live, Terminal: observed.Finished}
}

// WorkerLauncher is the qualified HC boundary. A nil launcher uses the installed hc binary.
type WorkerLauncher interface {
	Launch(ctx context.Context, args []string) (store.LaunchRecord, error)
	List(ctx context.Context, name string) (bool, []store.ListedTerminal, error)
	Get(ctx context.Context, address string) (live bool, status string, finished bool, err error)
	ObservedArgv(ctx context.Context, address string) ([]string, error)
	ObservedSession(ctx context.Context, address string) (workspace, host, account string, err error)
	Readback(ctx context.Context, address string) (terminalReadback, error)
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

func (h *Host) SetRoutes(invoker route.Invoker) { h.routes = invoker }

func (h *Host) SetHelper(checkout, pin, hooks string) {
	h.helperCheckout = checkout
	h.judgePin = pin
	h.judgeHooks = splitHooks(hooks)
}

func (h *Host) SetAccountEvidence(raw string) {
	h.accountEvidence = nil
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			h.accountEvidence = append(h.accountEvidence, item)
		}
	}
}

func (h *Host) SetJudgmentGrants(path string) {
	h.judgmentGrants = path
}

// SetRemainder configures the Remainder executable that host selection asks
// sum-route to run for bounded live usage evidence. Empty disables collection.
func (h *Host) SetRemainder(executable string) {
	h.remainderBin = strings.TrimSpace(executable)
}

func splitHooks(value string) []string {
	if value == "" {
		return nil
	}
	return strings.Split(value, ",")
}

func (h *Host) SetClock(now func() time.Time) {
	h.nowMu.Lock()
	h.now = now
	h.nowMu.Unlock()
}

func (h *Host) currentTime() time.Time {
	h.nowMu.RLock()
	now := h.now
	h.nowMu.RUnlock()
	if now == nil {
		return time.Now()
	}
	return now()
}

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
			found = append(found, store.ListedTerminal{Address: item.Address, Name: item.Name, Host: item.Host, Live: item.Live, Terminal: item.Terminal, TaskID: item.TaskID, Attempt: item.Attempt})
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

func (r realLauncher) ObservedSession(ctx context.Context, address string) (string, string, string, error) {
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"get", "--json", "--", address})
	if err != nil {
		return "", "", "", err
	}
	if exit != 0 {
		return "", "", "", hcclient.Failure(stdout, stderr, "hc get failed")
	}
	workspace, host, account := hcclient.SessionFields(stdout)
	if workspace == "" || host == "" {
		return "", "", "", errors.New("hc readback does not match the verified launch")
	}
	return workspace, host, account, nil
}

func (r realLauncher) Readback(ctx context.Context, address string) (terminalReadback, error) {
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"get", "--json", "--", address})
	if err != nil {
		return terminalReadback{}, err
	}
	if exit != 0 {
		return terminalReadback{}, hcclient.Failure(stdout, stderr, "hc get failed")
	}
	return parseTerminalReadback(stdout, address)
}

func parseTerminalReadback(stdout, address string) (terminalReadback, error) {
	identity, identityErr := hcclient.ParseTerminalObservation(stdout)
	if identityErr != nil {
		return terminalReadback{}, errors.New("hc readback does not match the verified launch")
	}
	_, status, _ := hcclient.TerminalStatus(stdout)
	var payload struct {
		Cwd      string   `json:"cwd"`
		Address  string   `json:"address"`
		State    string   `json:"state"`
		Argv     []string `json:"argv"`
		Template string   `json:"template"`
		Model    string   `json:"model"`
	}
	if json.Unmarshal([]byte(stdout), &payload) != nil {
		return terminalReadback{}, errors.New("hc readback does not match the verified launch")
	}
	if payload.Address != "" && payload.Address != address {
		return terminalReadback{}, errors.New("hc readback does not match the verified launch")
	}
	return terminalReadback{Live: identity.Live, Finished: identity.Terminal, State: payload.State, Status: status, Workspace: payload.Cwd, Model: payload.Model, Template: payload.Template, Address: payload.Address, Name: identity.Name, TaskID: identity.TaskID, Attempt: identity.Attempt, Argv: payload.Argv}, nil
}

func (r realLauncher) ObservedArgv(ctx context.Context, address string) ([]string, error) {
	stdout, stderr, exit, err := hcclient.Exec(ctx, r.bin, []string{"get", "--json", "--", address})
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, hcclient.Failure(stdout, stderr, "hc get failed")
	}
	var payload struct {
		Argv []string `json:"argv"`
	}
	if json.Unmarshal([]byte(stdout), &payload) != nil {
		return nil, errors.New("hc readback has no argv")
	}
	return payload.Argv, nil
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
		return hcclient.ReadScreenText(stdout)
	}
	return "", errors.New("hc read response has no terminal text")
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
	return hcclient.ParseInterrupt(stdout)
}

func (h *Host) taskNow() int64 {
	if h != nil {
		return h.currentTime().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func taskMutationGuard(req protocol.Request) store.TaskMutationGuard {
	return store.TaskMutationGuard{RequestID: req.RequestID, ExpectedRevision: req.ExpectedRevision}
}

func (h *Host) handleTask(req protocol.Request) protocol.Response {
	response := emptyProtocolResponse(false)
	now := h.taskNow()
	ctx := h.requestContext()
	var task store.WorkTask
	var err error
	switch req.Command {
	case "create-task":
		task, err = h.store.CreateTask(ctx, req.Space, req.RequestID, req.Text, req.Policy, now)
	case "queue-task":
		task, err = h.store.QueueTaskGuarded(ctx, req.Space, req.TaskID, now, taskMutationGuard(req))
	case "start-task":
		task, err = h.store.StartTaskGuarded(ctx, req.Space, req.TaskID, now, taskMutationGuard(req))
	case "park-task":
		task, err = h.store.ParkTaskGuarded(ctx, req.Space, req.TaskID, now, taskMutationGuard(req))
	case "resume-task":
		task, err = h.store.ResumeTaskGuarded(ctx, req.Space, req.TaskID, now, taskMutationGuard(req))
	case "close-task":
		h.scopeMu.Lock()
		task, err = h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		if err == nil && h.reservationUnsettled(ctx, task) {
			err = errors.New("close refused: settle the live or uncertain reservation first")
		} else if err == nil {
			task, err = h.store.CloseTaskGuarded(ctx, req.Space, req.TaskID, now, req.Text, req.Authority, taskMutationGuard(req))
		}
		h.scopeMu.Unlock()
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
		task, attach, socket, attachErr := h.attachWorker(ctx, req, now)
		if attachErr != nil {
			response.Error = attachErr.Error()
			return response
		}
		response.Task = &task
		response.Attach = attach
		response.AttachSocket = socket
		return response
	case "select-worker":
		task, err = h.selectWorker(ctx, req, now)
	case "admit-worker":
		task, err = h.admitWorker(ctx, req, now)
	case "judge-advice":
		var advice json.RawMessage
		task, advice, err = h.judgeAdvice(ctx, req, now)
		response.Advice = advice
	case "launch-worker":
		task, err = h.launchWorker(ctx, req, now, "")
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
		response.Screen = &screen
		return response
	case "cancel-task":
		task, err = h.cancelWorker(ctx, req, now)
	default:
		response.Error = "unknown command"
		return response
	}
	if err != nil {
		response.Error = err.Error()
		if errors.Is(err, store.ErrStaleTaskRevision) {
			response.ErrorKind = "stale_task_revision"
		}
		if errors.Is(err, errSelectionTimedOut) {
			response.ErrorKind = "selection_timed_out"
		}
		if errors.Is(err, errSelectionUnread) {
			response.ErrorKind = "selection_readback_failed"
		}
		return response
	}
	response.Task = &task
	return response
}

// launchWorker executes one worker launch. The delegation binding is accepted
// only through the internal delegationID parameter from the in-process
// delegation path; client-supplied protocol values are rejected at socket
// ingress and are never read here.
func (h *Host) launchWorker(ctx context.Context, req protocol.Request, now int64, delegationID string) (store.WorkTask, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if req.Profile == "auto" {
		if task.Selection == nil || task.Selection.State != "completed" {
			return task, errors.New("automatic launch needs a completed selection")
		}
		switch {
		case task.Selection.Template != "":
			req.Profile = task.Selection.Template
		case launchExecutable(task.Selection) != "":
			req.Profile = filepath.Base(launchExecutable(task.Selection))
		default:
			return task, errors.New("automatic launch needs a completed selection")
		}
		if task.Selection.Harness != "" {
			req.Harness = task.Selection.Harness
		}
	}
	cwd, err := canonicalPath(req.Cwd)
	if err != nil {
		return task, err
	}
	servingRoot := cwd
	req.Cwd = cwd
	req, err = frozenLaunchRequest(req, task.Selection)
	if err != nil {
		return task, err
	}
	if task.Selection != nil && task.Selection.RequestedPin != "" && req.Profile != task.Selection.RequestedPin {
		return task, errors.New("launch refused: pin " + task.Selection.RequestedPin + " was not kept")
	}
	if task.Selection != nil && qualifiedRefusal(task.Selection) {
		return task, errors.New("launch refused: a qualified refusal does not authorize fallback")
	}
	approvedAccount, err := currentGrantAllows(task, req, now)
	if err != nil {
		return task, err
	}
	if approvedAccount != "" && !hostAccountAllows(h.accountEvidence, &approvedAccount) {
		return task, errors.New("launch refused: the current grant is not usable")
	}
	if err = h.bindPrivateCommand(ctx, &req, task.Selection); err != nil {
		gap, gapErr := h.confirmedHelperGap(task.Selection)
		if gapErr != nil || !gap {
			return task, err
		}
	}
	if err = verifiedLaunch(&req, task.Selection); err != nil {
		return task, err
	}
	h.scopeMu.Lock()
	namespace, err := h.boundNamespace(ctx, req, task.Selection, cwd)
	if err != nil {
		h.scopeMu.Unlock()
		return task, err
	}
	fresh, freshErr := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if freshErr != nil {
		h.scopeMu.Unlock()
		return task, freshErr
	}
	task = fresh
	if task.Selection != nil && task.Selection.RequestedPin != "" && req.Profile != task.Selection.RequestedPin {
		h.scopeMu.Unlock()
		return task, errors.New("launch refused: pin " + task.Selection.RequestedPin + " was not kept")
	}
	if task.Selection != nil && qualifiedRefusal(task.Selection) {
		h.scopeMu.Unlock()
		return task, errors.New("launch refused: a qualified refusal does not authorize fallback")
	}
	namespace, err = h.boundNamespace(ctx, req, task.Selection, cwd)
	if err != nil {
		h.scopeMu.Unlock()
		return task, err
	}
	if namespace == "" {
		hadSelection := task.Selection != nil
		h.scopeMu.Unlock()
		h.worktreeMu.Lock()
		prepared, prepErr := h.prepareTaskWorktree(ctx, cwd, req.Space, task.ID)
		h.worktreeMu.Unlock()
		h.scopeMu.Lock()
		if prepErr != nil {
			h.scopeMu.Unlock()
			return task, prepErr
		}
		cwd = prepared
		req.Cwd = prepared
		fresh, freshErr = h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		if freshErr != nil {
			h.scopeMu.Unlock()
			return task, freshErr
		}
		task = fresh
		if !hadSelection && task.Selection != nil {
			h.scopeMu.Unlock()
			return task, errors.New("fallback needs the shared admission namespace")
		}
		namespace, err = h.boundNamespace(ctx, req, task.Selection, cwd)
		if err != nil {
			h.scopeMu.Unlock()
			return task, err
		}
	}
	if err = h.bindPrivateCommand(ctx, &req, task.Selection); err != nil {
		gap, gapErr := h.confirmedHelperGap(task.Selection)
		if gapErr != nil || !gap {
			h.scopeMu.Unlock()
			return task, err
		}
	}
	approvedAccount, err = currentGrantAllows(task, req, now)
	if err != nil {
		h.scopeMu.Unlock()
		return task, err
	}
	if approvedAccount != "" && !hostAccountAllows(h.accountEvidence, &approvedAccount) {
		h.scopeMu.Unlock()
		return task, errors.New("launch refused: the current grant is not usable")
	}
	if task.Selection != nil && (task.Selection.Spend == "pending" || task.Selection.Spend == "denied") {
		h.scopeMu.Unlock()
		return task, errors.New("launch refused: the current grant is not usable")
	}
	if err = verifiedLaunch(&req, task.Selection); err != nil {
		h.scopeMu.Unlock()
		return task, err
	}
	if err = h.guardCustody(ctx, cwd, namespace, false); err != nil {
		h.scopeMu.Unlock()
		return task, err
	}
	if task.Writer != nil && task.Writer.Claimed {
		h.scopeMu.Unlock()
		return task, errors.New("launch refused: settle the claimed writer first")
	}
	if task.Selection != nil && task.Selection.ReservationState == admission.Uncertain {
		h.scopeMu.Unlock()
		return task, errors.New("launch refused: settle the uncertain reservation first")
	}
	spec := store.LaunchSpec{Profile: req.Profile, Harness: req.Harness, Argv: req.Argv, Parentage: req.Parentage, ParentAddress: req.ParentAddress, Cwd: cwd, DelegationID: delegationID}
	namedScalar := ""
	namedExpected := []string(nil)
	if task.Selection != nil && task.Selection.Template != "" {
		if err = h.bindPrivateCommand(ctx, &req, task.Selection); err != nil || len(req.InspectedArgv) == 0 {
			h.scopeMu.Unlock()
			if err == nil {
				err = errors.New("launch refused: argv does not match the verified launch")
			}
			return task, err
		}
		namedExpected = append([]string(nil), req.InspectedArgv...)
		namedScalar = req.InspectedCommand
		if namedScalar == "" {
			namedScalar = namedTemplateScalar(task.Selection.Template)
		}
		if !namedCommandAgrees(task.Selection.Harness, req.InspectedHarness, req.InspectedExecutable, req.InspectedNoDaemon) {
			h.scopeMu.Unlock()
			return task, errors.New("launch refused: argv does not match the verified launch")
		}
		spec.TemplateVerified = true
		spec.VerifiedHarness = req.InspectedHarness
		spec.VerifiedCommand = req.InspectedExecutable
		spec.Profile = task.Selection.Template
		spec.Argv = []string{task.Selection.Template}
		if req.Text != "" {
			spec.Argv = append(spec.Argv, req.Text)
		}
	}
	if _, err = hcclient.Command(spec, "pending", req.TaskID, 1); err != nil {
		h.scopeMu.Unlock()
		return store.WorkTask{}, err
	}
	if launcher, ok := h.useLauncher().(realLauncher); ok {
		coreCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		conn, coreErr := launcher.core(coreCtx, hcclient.CoreIdentity{})
		if coreErr != nil {
			cancel()
			h.scopeMu.Unlock()
			return task, coreErr
		}
		identity := conn.Identity()
		_ = conn.Close()
		cancel()
		if h.launchAuthority == nil {
			h.scopeMu.Unlock()
			return task, errors.New("launch refused: machine and account authority cannot be verified")
		}
		authority, authErr := h.verifyLaunchAuthority(ctx, task, identity)
		if authErr != nil || authority.Core != identity || authority.Host == "" || authority.Account == "" || (approvedAccount != "" && authority.Account != approvedAccount) {
			h.scopeMu.Unlock()
			return task, errors.New("launch refused: machine and account authority cannot be verified")
		}
		if task.Selection != nil {
			selected := attemptField(task.Selection.AdmissionAttempt, "host")
			if selected == "" || selected != authority.Host {
				h.scopeMu.Unlock()
				return task, errors.New("launch refused: selected machine is not bound to the destination core")
			}
		}
		spec.OriginalHost = authority.Host
		spec.OriginalAccount = authority.Account
		spec.OriginalCoreID = identity.ID
		spec.OriginalCoreGeneration = identity.Generation
	} else if qualified, ok := h.useLauncher().(interface {
		launchBinding(context.Context) (launchAuthority, error)
	}); ok {
		authority, authErr := qualified.launchBinding(ctx)
		if authErr != nil || authority.Core.ID == "" || authority.Core.Generation != 1 || authority.Host == "" || authority.Account == "" {
			h.scopeMu.Unlock()
			return task, errors.New("launch refused: machine and account authority cannot be verified")
		}
		spec.OriginalHost = authority.Host
		spec.OriginalAccount = authority.Account
		spec.OriginalCoreID = authority.Core.ID
		spec.OriginalCoreGeneration = authority.Core.Generation
	}
	closed, closedErr := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if closedErr != nil {
		h.scopeMu.Unlock()
		return task, closedErr
	}
	if closed.Lifecycle == "done" || closed.Lifecycle == "dropped" {
		h.scopeMu.Unlock()
		return task, errors.New("launch refused: the task is closed")
	}
	if task.Selection != nil && (attemptField(task.Selection.AdmissionAttempt, "pending_effect") != "" || hasAdmissionEffects(task.Selection.AdmissionAttempt)) {
		h.scopeMu.Unlock()
		return task, errors.New("admission effect is uncertain and must be reconciled")
	}
	if task.Selection == nil || task.Selection.ReservationState != admission.Reserved || task.Selection.ReservationID == "" {
		err = h.fallbackAllowed(ctx, req, task, cwd)
		if err == nil {
			err = h.reserveCheckout(ctx, req, &task, cwd)
		}
	}
	if err != nil {
		h.scopeMu.Unlock()
		return task, err
	}
	fresh, readErr := h.store.InspectTask(ctx, req.Space, task.ID, now)
	if readErr != nil {
		h.scopeMu.Unlock()
		return task, readErr
	}
	if (task.Selection == nil) != (fresh.Selection == nil) || (task.Selection != nil && fresh.Selection.ID != task.Selection.ID) {
		h.scopeMu.Unlock()
		return fresh, errors.New("launch refused: the selection changed")
	}
	if fresh.Selection != nil && (attemptField(fresh.Selection.AdmissionAttempt, "pending_effect") != "" || hasAdmissionEffects(fresh.Selection.AdmissionAttempt)) {
		h.scopeMu.Unlock()
		return fresh, errors.New("admission effect is uncertain and must be reconciled")
	}
	if task.Selection != nil && (task.Selection.ReservationID != fresh.Selection.ReservationID || task.Selection.ReservationState != fresh.Selection.ReservationState) {
		h.scopeMu.Unlock()
		return fresh, errors.New("launch refused: the reservation changed")
	}
	if task.Selection != nil && task.Selection.ReservationID != "" && admissionHolding(task.Selection.ReservationState) {
		spec.ReservationID = task.Selection.ReservationID
		spec.Limits = task.Selection.Limits
	}
	if task.Selection != nil && spec.OriginalHost == "" {
		spec.OriginalHost = attemptField(task.Selection.AdmissionAttempt, "host")
	}
	identity := spec.Argv
	if len(namedExpected) > 0 {
		identity = namedExpected
	}
	spec.CommandIdentity = store.CommandDigest(identity)
	intent, err := h.store.BeginLaunch(ctx, req.Space, req.TaskID, spec)
	if err != nil {
		h.scopeMu.Unlock()
		if task.Selection != nil && task.Selection.ReservationID != "" {
			_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
		}
		return store.WorkTask{}, err
	}
	knowledgeHandoff, knowledgeErr := h.prepareWorkerServedSources(ctx, req.Space, servingRoot, req.TaskID, intent.ID)
	if knowledgeErr != nil {
		h.scopeMu.Unlock()
		return store.WorkTask{}, h.recordLaunchFailure(ctx, req, task, &intent, "nonstart", knowledgeErr)
	}
	// The ephemeral handoff artifact is evidence of a handoff that may have
	// crossed HC. Until the spawn resolves, assume it never crossed: every
	// pre-spawn refusal and every definitive nonstart removes the file, while
	// started, rejected, and ambiguous outcomes retain it as honest evidence.
	// The immutable snapshot in SQLite is the authoritative record either way.
	handoffCleanup := knowledgeHandoff.Path != ""
	defer func() {
		if handoffCleanup {
			removeKnowledgeHandoffArtifact(h.runtimeDir, knowledgeHandoff.Path)
		}
	}()
	h.markInFlight(intent.ID, true)
	h.scopeMu.Unlock()
	task.Intents = append(task.Intents, intent)
	if err != nil {
		h.markInFlight(intent.ID, false)
		return store.WorkTask{}, h.recordLaunchFailure(ctx, req, task, &intent, "nonstart", err)
	}
	spec.KnowledgeHandoff = knowledgeHandoff.Ref
	args, err := hcclient.Command(spec, intent.Name, req.TaskID, intent.Ordinal)
	if err != nil {
		h.markInFlight(intent.ID, false)
		return store.WorkTask{}, h.recordLaunchFailure(ctx, req, task, &intent, "nonstart", err)
	}
	launchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	defer h.markInFlight(intent.ID, false)
	scopeReq, scopeErr := frozenLaunchRequest(req, task.Selection)
	if scopeErr != nil {
		return store.WorkTask{}, h.recordLaunchFailure(ctx, req, task, &intent, "nonstart", scopeErr)
	}
	if accountNow, scopeErr := h.currentScopeAllows(ctx, scopeReq); scopeErr != nil || accountNow != approvedAccount {
		if scopeErr == nil {
			scopeErr = errors.New("launch refused: the current grant is not usable")
		}
		return store.WorkTask{}, h.recordLaunchFailure(ctx, req, task, &intent, "nonstart", scopeErr)
	}
	if intent.ReservationID != "" {
		if err = h.store.MarkLaunchBoundary(ctx, intent.ID, "holding"); err != nil {
			return store.WorkTask{}, err
		}
	}
	if err = h.holdDispatchReceipt(ctx, req, task, cwd, strconv.FormatInt(intent.ID, 10)); err != nil {
		return store.WorkTask{}, err
	}
	if intent.ReservationID != "" {
		if err = h.store.MarkLaunchBoundary(ctx, intent.ID, "claimed"); err != nil {
			return store.WorkTask{}, err
		}
	}
	if _, real := h.useLauncher().(realLauncher); real {
		expected := hcclient.CoreIdentity{ID: intent.OriginalCoreID, Generation: intent.OriginalCoreGeneration}
		current, readErr := h.store.InspectTask(ctx, req.Space, req.TaskID, time.Now().UnixMilli())
		if readErr != nil {
			return store.WorkTask{}, h.recordLaunchFailure(ctx, req, task, &intent, "nonstart", errors.New("launch refused: current machine or account authority is unavailable"))
		}
		authority, authErr := h.verifyLaunchAuthority(ctx, current, expected)
		accountNow, scopeErr := h.currentScopeAllows(ctx, scopeReq)
		if authErr != nil || authority.Core != expected || authority.Host != intent.OriginalHost || authority.Account != intent.OriginalAccount || scopeErr != nil || accountNow != approvedAccount {
			return store.WorkTask{}, h.recordLaunchFailure(ctx, req, task, &intent, "nonstart", errors.New("launch refused: current machine or account authority is unavailable"))
		}
	}
	if err = h.store.MarkLaunchBoundary(ctx, intent.ID, "dispatched"); err != nil {
		return store.WorkTask{}, err
	}
	if task.Selection != nil && task.Selection.ReservationState == admission.Reserved && task.Selection.ReservationID != "" {
		task.Selection.ReservationState = admission.Uncertain
	}
	var record store.LaunchRecord
	if launcher, ok := h.useLauncher().(realLauncher); ok {
		record, err = launcher.boundLaunch(launchCtx, spec, intent, task.ID)
	} else {
		record, err = h.useLauncher().Launch(launchCtx, args)
	}
	handoffCrossed := true
	if err != nil && (errors.Is(err, exec.ErrNotFound) || errors.Is(err, hcclient.ErrNotSubmitted)) {
		handoffCrossed = false
	}
	if err == nil && record.Kind == "nonstart" {
		handoffCrossed = false
	}
	if handoffCrossed {
		handoffCleanup = false
	}
	if err != nil {
		kind := "ambiguous"
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, hcclient.ErrNotSubmitted) {
			kind = "nonstart"
		}
		return store.WorkTask{}, h.recordLaunchFailure(ctx, req, task, &intent, kind, err)
	}
	if record.Kind == "started" {
		unlockPublication := h.lockPublication(intent.ID)
		defer unlockPublication()
		lockedIntent, ownership, loadErr := h.lockedPublicationState(ctx, req, intent.ID, now)
		if loadErr != nil {
			return store.WorkTask{}, fmt.Errorf("verified containment was unavailable: writer ownership is uncertain: %w", loadErr)
		}
		switch classifyWriterPublication(ownership, lockedIntent, record.Address) {
		case writerPublicationWinner:
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		case writerPublicationUncertain:
			return store.WorkTask{}, writerOwnershipUncertainty()
		}
		intent = lockedIntent
		scopeReq, scopeErr = frozenLaunchRequest(req, task.Selection)
		if scopeErr != nil {
			record.Kind = "ambiguous"
			cause := h.withStartedContainment(ctx, task, intent, record.Address, scopeErr)
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "ambiguous", cause)
		}
		if accountNow, scopeErr := h.currentScopeAllows(ctx, scopeReq); scopeErr != nil || accountNow != approvedAccount {
			record.Kind = "ambiguous"
			if scopeErr == nil {
				scopeErr = errors.New("launch refused: the current grant is not usable")
			}
			cause := h.withStartedContainment(ctx, task, intent, record.Address, scopeErr)
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "ambiguous", cause)
		}
		verifyCtx, cancelVerify := h.boundedVerifiedControl(ctx)
		observed, obsErr := h.readbackForIntent(verifyCtx, intent, record.Address)
		if obsErr != nil {
			cancelVerify()
			record.Kind = "ambiguous"
			cause := h.withStartedContainment(ctx, task, intent, record.Address, errors.New("hc readback is not readable"))
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "ambiguous", cause)
		}
		named := task.Selection != nil && task.Selection.Template != ""
		expectedArgv := namedExpected
		if len(expectedArgv) == 0 {
			expectedArgv = req.Argv
		}
		observed, obsErr = h.qualifyLiveAuthority(verifyCtx, task, intent, observed)
		cancelVerify()
		if obsErr != nil {
			record.Kind = "ambiguous"
			cause := h.withStartedContainment(ctx, task, intent, record.Address, obsErr)
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "ambiguous", cause)
		}
		if !qualifiedLiveWorker(intent, task.ID, record.Address, observed) || record.Address == "" || observed.Workspace != cwd || observed.Host == "" || !approvedHostMatches(task, observed.Host) || (len(expectedArgv) > 0 && !argvReadbackMatches(expectedArgv, observed.Argv, named, namedScalar)) || (named && !templateReadbackMatches(task.Selection.Template, observed.Template)) || (approvedAccount != "" && observed.Account != approvedAccount) {
			record.Kind = "rejected"
			cause := h.withStartedContainment(ctx, task, intent, record.Address, errors.New("launch refused: HC readback does not match the verified launch"))
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "ambiguous", cause)
		}
		record.Workspace = observed.Workspace
		record.Host = observed.Host
		record.Model = observed.Model
		if observed.Account != "" {
			record.Account = observed.Account
		}
		freshAccount, grantErr := currentGrantAllows(task, scopeReq, time.Now().UnixMilli())
		if grantErr != nil || freshAccount != approvedAccount || (freshAccount != "" && !hostAccountAllows(h.accountEvidence, &freshAccount)) {
			record.Kind = "ambiguous"
			cause := h.withStartedContainment(ctx, task, intent, record.Address, errors.New("launch refused: the current grant is not usable"))
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "ambiguous", cause)
		}
	}
	if record.Kind == "started" && approvedAccount != "" && record.Account != approvedAccount {
		record.Kind = "rejected"
		cause := h.withStartedContainment(ctx, task, intent, record.Address, errors.New("launch refused: HC readback does not match the approved account"))
		return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "ambiguous", cause)
	}
	if record.Kind == "started" && task.Selection != nil && (task.Selection.ReservationState == admission.Reserved || task.Selection.ReservationState == admission.Uncertain) && task.Selection.ReservationID != "" {
		if err = h.bindPrivateCommand(ctx, &req, task.Selection); err != nil {
			record.Kind = "ambiguous"
			cause := h.withStartedContainment(ctx, task, intent, record.Address, err)
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "", cause)
		}
		if err = h.claimReserved(ctx, req.Space, task, cwd, req.CurrentRevision, strconv.FormatInt(intent.ID, 10)); err != nil {
			record.Kind = "ambiguous"
			cause := h.withStartedContainment(ctx, task, intent, record.Address, err)
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "", cause)
		}
		task.Selection.ReservationState = admission.Active
	}
	if record.Kind == "started" && intent.ReservationID != "" {
		if err = h.requireHeldActive(ctx, req, task, &intent, now); err != nil {
			record.Kind = "rejected"
			cause := h.withStartedContainment(ctx, task, intent, record.Address, err)
			return store.WorkTask{}, h.recordLaunchResultFailure(ctx, req, task, &intent, record, "", cause)
		}
	}
	if record.Kind == "started" {
		record.Pending = true
	}
	recordCtx, recordCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	recordErr := h.store.RecordLaunch(recordCtx, intent.ID, record)
	recordCancel()
	if recordErr != nil {
		if record.Kind == "started" {
			if errors.Is(recordErr, store.ErrUnresolvedLaunch) {
				return store.WorkTask{}, h.withPublicationConflictContainment(ctx, task, intent, record.Address, recordErr)
			}
			return store.WorkTask{}, h.withStartedContainment(ctx, task, intent, record.Address, recordErr)
		}
		return store.WorkTask{}, recordErr
	}
	if h.afterLaunchRecordForTest != nil {
		h.afterLaunchRecordForTest()
	}
	if err := ctx.Err(); err != nil {
		if record.Kind == "started" {
			return store.WorkTask{}, h.withStartedContainment(ctx, task, intent, record.Address, err)
		}
		return store.WorkTask{}, err
	}
	if record.Kind == "started" && intent.ReservationID != "" {
		if err = h.requireHeldActive(ctx, req, task, &intent, now); err != nil {
			_ = h.store.UnresolvePublication(ctx, intent.ID)
			return store.WorkTask{}, h.withStartedContainment(ctx, task, intent, record.Address, err)
		}
	}
	if record.Kind == "started" {
		if intent.ReservationID != "" {
			if err = h.writerStillHeld(ctx, req, task, intent); err != nil {
				_ = h.store.UnresolvePublication(ctx, intent.ID)
				return store.WorkTask{}, h.withStartedContainment(ctx, task, intent, record.Address, err)
			}
		}
		if err = h.store.PublishWriter(ctx, intent.ID); err != nil {
			_ = h.store.UnresolvePublication(ctx, intent.ID)
			return store.WorkTask{}, h.withPublicationConflictContainment(ctx, task, intent, record.Address, err)
		}
	}
	if record.Kind != "started" {
		h.settleLaunchReservation(ctx, req, task, &intent, record.Kind)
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
	observedID := launchingIntentID(task)
	var intent store.WorkIntent
	for _, item := range task.Intents {
		if item.ID == observedID {
			intent = item
			break
		}
	}
	h.scopeMu.Lock()
	inFlight := intent.State == "dispatching" && intent.Address == "" && h.launchInFlight(intent.ID)
	h.scopeMu.Unlock()
	if inFlight {
		return task, errors.New("launch is still in flight")
	}
	if intent.State == "dispatching" && intent.Address == "" && intent.Outcome == "opened" {
		if openErr := h.recoverOpenedPhase(ctx, req, task, &intent); openErr != nil {
			return task, openErr
		}
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if intent.State == "dispatching" && intent.Address == "" && intent.Outcome == "holding" {
		if _, holdErr := h.recoverHoldingPhase(ctx, req, task, &intent); holdErr != nil {
			return task, holdErr
		}
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if confirmedSettlement(intent.State, intent.Outcome) {
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if intent.State == "dispatching" && intent.Address == "" && intent.Outcome == "claimed" {
		if intent.ReservationID == "" {
			return task, nil
		}
		h.settleLaunchReservation(ctx, req, task, &intent, "nonstart")
		terminal, termErr := h.sharedStateOwned(ctx, req, task, &intent, admission.Failed, true)
		if termErr != nil {
			return task, termErr
		}
		if !terminal {
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		}
		if err = h.store.SettleUnstarted(ctx, intent.ID); err != nil {
			return task, err
		}
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	readCtx, cancelRead := context.WithTimeout(ctx, 5*time.Second)
	defer cancelRead()
	ok, found, listErr := h.useLauncher().List(readCtx, "")
	if listErr != nil {
		ok = false
	}
	leads := append([]store.ListedTerminal(nil), found...)
	var qualified []store.ListedTerminal
	unqualifiedOriginalLead := false
	if ok {
		for i := range found {
			if !found[i].Terminal || found[i].Address == "" {
				continue
			}
			if intent.Address != "" && found[i].Address != intent.Address {
				continue
			}
			if intent.Address == "" && (found[i].Name != intent.Name || (found[i].TaskID != 0 && found[i].TaskID != task.ID) || (found[i].Attempt != 0 && found[i].Attempt != intent.Ordinal)) {
				continue
			}
			if readCtx.Err() != nil {
				return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
			}
			if verified, matches := h.qualifiedTerminalExit(readCtx, intent, task.ID, found[i].Address); matches && store.TerminalLeadConsistent(found[i], verified) {
				qualified = append(qualified, verified)
				found[i] = verified
			} else {
				if found[i].Address == intent.Address || (intent.Address == "" && found[i].Name == intent.Name) {
					unqualifiedOriginalLead = true
				}
				found[i].Terminal = false
			}
		}
	}
	savedTerminal := intent.Outcome == "hc-terminal" || intent.Outcome == "hc-terminal-rejected"
	if savedTerminal && listContradictsSavedTerminal(intent, task.ID, ok, leads) {
		if err = h.noteTerminalConflict(ctx, req, task, intent); err != nil {
			return task, err
		}
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if unqualifiedOriginalLead {
		if store.LegacyLaunchIdentity(intent, task.ID) {
			return task, errors.New("legacy launch identity cannot qualify terminal evidence; writer and reservation remain unresolved")
		}
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	terminalAddress, listedTerminal := listedTerminalAddress(intent, task.ID, ok, found)
	if savedTerminal && !listedTerminal {
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if intent.ReservationID != "" && (listedTerminal || savedTerminal) {
		rejected := intent.Outcome == "rejected" || intent.Outcome == "hc-terminal-rejected"
		if terminalAddress == "" {
			terminalAddress = intent.Address
		}
		if terminalAddress == "" {
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		}
		if err = h.store.NoteHCTerminal(ctx, intent.ID, terminalAddress, rejected); err != nil {
			return task, err
		}
		kind := "finished"
		if rejected {
			kind = "failed"
		}
		h.settleLaunchReservation(ctx, req, task, &intent, kind)
		if err = h.requireSharedCleanup(ctx, req, task, &intent, kind); err != nil {
			return task, err
		}
		if rejected {
			if err = h.store.FinishRejectedAttempt(ctx, intent.ID); err != nil {
				return task, err
			}
		} else if err = h.store.FinishReconciledLost(ctx, intent.ID); err != nil {
			return task, err
		}
		_ = h.clearTerminalConflict(ctx, req, task, intent)
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	var listed []store.ListedTerminal
	for _, item := range found {
		listed = append(listed, store.ListedTerminal{Address: item.Address, Name: item.Name, Host: item.Host, Live: item.Live, Terminal: item.Terminal, TaskID: item.TaskID, Attempt: item.Attempt})
	}
	if err = h.store.ReconcileLaunch(ctx, intent.ID, ok, leads, qualified...); err != nil {
		return task, err
	}
	task, err = h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if len(task.Intents) == 0 {
		return task, errors.New("task has no launch intent")
	}
	var settled store.WorkIntent
	for _, item := range task.Intents {
		if item.ID == observedID {
			settled = item
			break
		}
	}
	if settled.ID != observedID {
		return task, errors.New("launch refused: HC readback does not match the verified launch")
	}
	if settled.Outcome == "rejected" {
		if !uniqueTerminalListed(ok, listed, settled.Address) {
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		}
		if settled.ReservationID == "" {
			_ = h.store.FinishRejectedAttempt(ctx, settled.ID)
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		}
		h.settleLaunchReservation(ctx, req, task, &settled, "failed")
		if err = h.requireSharedCleanup(ctx, req, task, &settled, "failed"); err != nil {
			return task, err
		}
		_ = h.store.FinishRejectedAttempt(ctx, settled.ID)
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if settled.Outcome == "list-empty" && settled.Address == "" {
		h.noteUncertainReservation(ctx, req, task, settled)
	}
	if settled.Outcome == "pending" || settled.Outcome == "pending-live" {
		if settled.Outcome != "pending-live" || settled.Address == "" {
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		}
		if err = h.publishPending(ctx, req, task, settled, now); err != nil {
			return task, err
		}
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if settled.Outcome == "matched-live" {
		unlockPublication := h.lockPublication(settled.ID)
		defer unlockPublication()
		lockedSettled, ownership, loadErr := h.lockedPublicationState(ctx, req, settled.ID, now)
		if loadErr != nil {
			return task, fmt.Errorf("verified containment was unavailable: writer ownership is uncertain: %w", loadErr)
		}
		switch classifyWriterPublication(ownership, lockedSettled, lockedSettled.Address) {
		case writerPublicationWinner:
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		case writerPublicationUncertain:
			return task, writerOwnershipUncertainty()
		}
		if lockedSettled.Outcome != "matched-live" {
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		}
		settled = lockedSettled
		intent = lockedSettled
		checked, owner, expected, scalar, template, inspErr := h.originalInspection(ctx, req, task, settled)
		if inspErr != nil {
			h.noteUncertainReservation(ctx, req, task, settled)
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, inspErr)
		}
		task = withOwner(task, owner)
		scopeReq, scopeErr := frozenLaunchRequest(checked, owner)
		if scopeErr != nil {
			h.noteUncertainReservation(ctx, req, task, settled)
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, scopeErr)
		}
		if settled.Address == "" || settled.Cwd == "" {
			h.noteUncertainReservation(ctx, req, task, settled)
			return task, errors.New("launch refused: HC readback does not match the verified launch")
		}
		observed, obsErr := h.readbackForIntent(ctx, settled, settled.Address)
		named := template != ""
		if obsErr != nil {
			h.noteUncertainReservation(ctx, req, task, settled)
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, errors.New("hc readback is not readable"))
		}
		bound := attemptTask(task, owner, settled.ReservationID)
		observed, obsErr = h.qualifyLiveAuthority(ctx, bound, settled, observed)
		if obsErr != nil {
			h.noteUncertainReservation(ctx, req, task, settled)
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, obsErr)
		}
		if !originalCommandAgrees(expected, observed.Argv, named, scalar, settled.CommandDigest) || !qualifiedLiveWorker(settled, task.ID, settled.Address, observed) || observed.Workspace != settled.Cwd || observed.Host == "" || !attemptHostAgrees(bound, settled, observed.Host) || (named && !templateReadbackMatches(template, observed.Template)) {
			h.noteUncertainReservation(ctx, req, task, settled)
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, errors.New("launch refused: HC readback does not match the verified launch"))
		}
		grantAccount, err := h.currentScopeAllows(ctx, scopeReq)
		if err != nil || (grantAccount != "" && observed.Account != grantAccount) {
			h.noteUncertainReservation(ctx, req, task, settled)
			if err == nil {
				err = errors.New("launch refused: HC readback does not match the verified launch")
			}
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, err)
		}
		observedHost := observed.Host
		observedWorkspace := observed.Workspace
		observedAccount := observed.Account
		if settled.State != "dispatching" && settled.State != "ambiguous" {
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, errors.New("launch refused: HC readback does not match the verified launch"))
		}
		if intent.ReservationID != "" {
			if err = h.requireHeldActive(ctx, req, bound, &settled, now); err != nil {
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, err)
			}
		} else if err = h.isolatedCustody(ctx, req, bound, settled.Cwd, settled.ID, settled.ReservationID); err != nil {
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, err)
		}
		if err = h.store.RecordLaunch(ctx, settled.ID, store.LaunchRecord{Kind: "started", Address: settled.Address, Host: observedHost, Workspace: observedWorkspace, Account: observedAccount, Pending: true}); err != nil {
			if errors.Is(err, store.ErrUnresolvedLaunch) {
				return task, h.withPublicationConflictContainment(ctx, task, settled, settled.Address, err)
			}
			return task, h.withStartedContainment(ctx, task, settled, settled.Address, err)
		}
		if intent.ReservationID != "" {
			if err = h.requireHeldActive(ctx, req, bound, &settled, now); err != nil {
				_ = h.store.UnresolvePublication(ctx, settled.ID)
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, err)
			}
		}
		if settled.ReservationID != "" {
			if err = h.writerStillHeld(ctx, req, bound, settled); err != nil {
				_ = h.store.UnresolvePublication(ctx, settled.ID)
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, err)
			}
		}
		if err = h.store.PublishWriter(ctx, settled.ID); err != nil {
			_ = h.store.UnresolvePublication(ctx, settled.ID)
			return task, h.withPublicationConflictContainment(ctx, task, settled, settled.Address, err)
		}
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if confirmedSettlement(settled.State, settled.Outcome) {
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if settled.Outcome != "list-empty" && settled.Outcome != "list-failed" && settled.Outcome != "multiple-matches" {
		kind := admissionOutcome(settled.State, settled.Outcome)
		if kind == "started" {
			checked, owner, expected, scalar, template, inspErr := h.originalInspection(ctx, req, task, settled)
			if inspErr != nil {
				h.noteUncertainReservation(ctx, req, task, settled)
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, inspErr)
			}
			task = withOwner(task, owner)
			if settled.Address == "" || settled.Cwd == "" {
				h.noteUncertainReservation(ctx, req, task, settled)
				return task, errors.New("launch refused: HC readback does not match the verified launch")
			}
			observed, obsErr := h.readbackForIntent(ctx, settled, settled.Address)
			named := template != ""
			if obsErr != nil {
				h.noteUncertainReservation(ctx, req, task, settled)
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, errors.New("hc readback is not readable"))
			}
			bound := attemptTask(task, owner, settled.ReservationID)
			observed, obsErr = h.qualifyLiveAuthority(ctx, bound, settled, observed)
			if obsErr != nil {
				h.noteUncertainReservation(ctx, req, task, settled)
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, obsErr)
			}
			if !originalCommandAgrees(expected, observed.Argv, named, scalar, settled.CommandDigest) || !qualifiedLiveWorker(settled, task.ID, settled.Address, observed) || observed.Workspace == "" || observed.Workspace != settled.Cwd || observed.Host == "" || !attemptHostAgrees(bound, settled, observed.Host) || (named && !templateReadbackMatches(template, observed.Template)) {
				h.noteUncertainReservation(ctx, req, task, settled)
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, errors.New("launch refused: HC readback does not match the verified launch"))
			}
			scopeReq, scopeErr := frozenLaunchRequest(checked, owner)
			if scopeErr != nil {
				h.noteUncertainReservation(ctx, req, task, settled)
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, scopeErr)
			}
			accountNow, scopeErr := h.currentScopeAllows(ctx, scopeReq)
			if scopeErr != nil || (accountNow != "" && observed.Account != accountNow) {
				h.noteUncertainReservation(ctx, req, task, settled)
				if scopeErr == nil {
					scopeErr = errors.New("launch refused: HC readback does not match the verified launch")
				}
				return task, h.withStartedContainment(ctx, task, settled, settled.Address, scopeErr)
			}
		}
		h.settleLaunchReservation(ctx, req, task, &settled, kind)
		if err = h.requireSharedCleanup(ctx, req, task, &settled, kind); err != nil {
			return task, err
		}
	}
	return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
}

func frozenLaunchRequest(req protocol.Request, selection *store.Selection) (protocol.Request, error) {
	if selection == nil {
		return req, nil
	}
	saved := attemptField(selection.AdmissionAttempt, "project")
	if saved != "" && req.Repo != "" && req.Repo != saved {
		return req, errors.New("launch refused: the current grant does not match the project")
	}
	if req.Repo == "" {
		req.Repo = saved
	}
	if req.Profile == "" && selection.Template != "" {
		req.Profile = selection.Template
	}
	return req, nil
}

func approvedHostMatches(task store.WorkTask, observed string) bool {
	if observed == "" {
		return false
	}
	if task.Selection == nil {
		return true
	}
	wanted := attemptField(task.Selection.AdmissionAttempt, "host")
	if wanted == "" {
		return false
	}
	return observed == wanted
}

func attemptTask(task store.WorkTask, owner *store.Selection, reservationID string) store.WorkTask {
	if owner != nil {
		task.Selection = owner
		return task
	}
	if reservationID == "" {
		task.Selection = nil
	}
	return task
}

func attemptHostAgrees(task store.WorkTask, intent store.WorkIntent, observed string) bool {
	if intent.Host != "" && observed != intent.Host {
		return false
	}
	return approvedHostMatches(task, observed)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (h *Host) lockedPublicationState(ctx context.Context, req protocol.Request, intentID int64, now int64) (store.WorkIntent, store.WriterOwnership, error) {
	inspectCtx, inspectCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	task, err := h.store.InspectTask(inspectCtx, req.Space, req.TaskID, now)
	inspectCancel()
	if err != nil {
		return store.WorkIntent{}, store.WriterOwnership{}, err
	}
	var intent store.WorkIntent
	for _, item := range task.Intents {
		if item.ID == intentID {
			intent = item
			break
		}
	}
	if intent.ID != intentID {
		return store.WorkIntent{}, store.WriterOwnership{}, errors.New("launch intent is no longer present")
	}
	ownershipCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	ownership, err := h.store.WriterOwnership(ownershipCtx, intentID)
	cancel()
	if err != nil {
		return store.WorkIntent{}, store.WriterOwnership{}, err
	}
	return intent, ownership, nil
}

func writerOwnershipUncertainty() error {
	return errors.New("verified containment was unavailable: writer ownership is uncertain")
}

func alreadyPublishedWriter(ownership store.WriterOwnership, intent store.WorkIntent, address string) bool {
	return ownership.State == "started" && ownership.Outcome == "started" && ownership.WriterPresent && ownership.WriterClaimed && ownership.WriterIntentID == intent.ID &&
		address != "" && ownership.Address != "" && ownership.WriterAddress != "" && ownership.Address == ownership.WriterAddress && ownership.WriterAddress == address
}

type writerPublication int

const (
	writerPublicationNotWinner writerPublication = iota
	writerPublicationWinner
	writerPublicationUncertain
)

func classifyWriterPublication(ownership store.WriterOwnership, intent store.WorkIntent, address string) writerPublication {
	if alreadyPublishedWriter(ownership, intent, address) {
		return writerPublicationWinner
	}
	claimedOverlap := ownership.WriterPresent && ownership.WriterClaimed && (ownership.WriterIntentID == intent.ID || ownership.WriterAddress == address)
	if ownership.Outcome == "started" || claimedOverlap {
		return writerPublicationUncertain
	}
	return writerPublicationNotWinner
}

func (h *Host) withPublicationConflictContainment(ctx context.Context, task store.WorkTask, intent store.WorkIntent, address string, cause error) error {
	if _, verified := h.controlLauncher(task, intent).(verifiedControlLauncher); !verified {
		return cause
	}
	if h.store == nil {
		return errors.Join(cause, errors.New("verified containment was unavailable: writer ownership is uncertain"))
	}
	ownershipCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	ownership, err := h.store.WriterOwnership(ownershipCtx, intent.ID)
	cancel()
	if err != nil {
		return errors.Join(cause, fmt.Errorf("verified containment was unavailable: writer ownership is uncertain: %w", err))
	}
	switch classifyWriterPublication(ownership, intent, address) {
	case writerPublicationWinner:
		return cause
	case writerPublicationUncertain:
		return errors.Join(cause, errors.New("verified containment was unavailable: writer ownership is uncertain"))
	}
	return h.withStartedContainment(ctx, task, intent, address, cause)
}

func (h *Host) withStartedContainment(ctx context.Context, task store.WorkTask, intent store.WorkIntent, address string, cause error) error {
	launcher, verified := h.controlLauncher(task, intent).(verifiedControlLauncher)
	if !verified {
		return cause
	}
	containCtx, cancel := h.boundedVerifiedControl(context.WithoutCancel(ctx))
	attempted, err := launcher.killIfBound(containCtx, address)
	cancel()
	if err == nil {
		return cause
	}
	if attempted {
		return errors.Join(cause, fmt.Errorf("verified containment failed: %w", err))
	}
	if errors.Is(err, errVerifiedContainmentUnavailable) {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, fmt.Errorf("verified containment was unavailable: %w", err))
}

func (h *Host) recordLaunchFailure(ctx context.Context, req protocol.Request, task store.WorkTask, intent *store.WorkIntent, kind string, cause error) error {
	return h.recordLaunchResultFailure(ctx, req, task, intent, store.LaunchRecord{Kind: kind}, kind, cause)
}

func (h *Host) recordLaunchResultFailure(ctx context.Context, req protocol.Request, task store.WorkTask, intent *store.WorkIntent, record store.LaunchRecord, settlement string, cause error) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := h.store.RecordLaunch(recordCtx, intent.ID, record); err != nil {
		return errors.Join(cause, err)
	}
	if settlement != "" {
		h.settleLaunchReservation(recordCtx, req, task, intent, settlement)
	}
	return cause
}

func (h *Host) requireHeldActive(ctx context.Context, req protocol.Request, task store.WorkTask, observed *store.WorkIntent, now int64) error {
	if observed == nil || observed.ReservationID == "" {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	owner, err := h.store.SelectionByReservation(ctx, task.ID, observed.ReservationID)
	if err != nil || owner == nil {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	task.Selection = owner
	reservationID := observed.ReservationID
	frozen := frozenAttempt(task.Selection.AdmissionAttempt)
	policy := task.Selection.PolicyPath
	if frozen.PolicyPath != "" {
		policy = frozen.PolicyPath
	}
	namespace := task.Selection.Coordination
	if frozen.Namespace != "" {
		namespace = frozen.Namespace
	}
	checkout := frozen.Checkout
	if checkout == "" {
		checkout = observed.Cwd
	}
	if checkout == "" {
		checkout = req.Cwd
	}
	receipts, _, err := h.reservationView(ctx, policy, namespace, checkout, reservationID, "")
	if err != nil {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	holding := false
	for _, receipt := range receipts {
		if receipt.ID == reservationID && dispatchReceiptAgrees(receipt, task, checkout, namespace) && claimOwned(receipt, observed.ID) && (receipt.State == admission.Reserved || receipt.State == admission.Active || receipt.State == admission.Uncertain) {
			holding = true
		}
		if receipt.ID == reservationID && receipt.State == admission.Active && dispatchReceiptAgrees(receipt, task, checkout, namespace) && claimOwned(receipt, observed.ID) {
			if err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, owner.ID, receipt.ID, receipt.State, receipt); err != nil {
				return err
			}
			return heldSelectionAgrees(ctx, h, req, reservationID, now)
		}
	}
	if !holding {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	h.settleLaunchReservation(ctx, req, task, observed, "started")
	receipts, _, err = h.reservationView(ctx, policy, namespace, checkout, reservationID, "")
	if err != nil {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	for _, receipt := range receipts {
		if receipt.ID == reservationID && receipt.State == admission.Active && dispatchReceiptAgrees(receipt, task, checkout, namespace) && claimOwned(receipt, observed.ID) {
			if err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, owner.ID, receipt.ID, receipt.State, receipt); err != nil {
				return err
			}
			return heldSelectionAgrees(ctx, h, req, reservationID, now)
		}
	}
	return errors.New("launch refused: HC readback does not match the verified launch")
}

func claimOwned(receipt admission.Receipt, intentID int64) bool {
	if intentID <= 0 {
		return receipt.DispatchClaim == ""
	}
	return receipt.DispatchClaim != "" && receipt.DispatchClaim == strconv.FormatInt(intentID, 10)
}

func terminalReservation(state string) bool {
	return state == admission.Failed || state == admission.Released || state == admission.Settled
}

func observedIntentID(task store.WorkTask) int64 {
	observed := intentForReservation(task)
	if observed == nil {
		return 0
	}
	return observed.ID
}

func claimMatchesIntent(receipt admission.Receipt, intentID int64) bool {
	if receipt.DispatchClaim == "" {
		return intentID <= 0 || receipt.State == admission.Released
	}
	if intentID <= 0 {
		return false
	}
	return receipt.DispatchClaim == strconv.FormatInt(intentID, 10)
}

func heldSelectionAgrees(ctx context.Context, h *Host, req protocol.Request, reservationID string, now int64) error {
	fenced, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	owner, err := h.store.SelectionByReservation(ctx, fenced.ID, reservationID)
	if err != nil || owner == nil || owner.ReservationState != admission.Active || attemptField(owner.AdmissionAttempt, "pending_effect") != "" || hasAdmissionEffects(owner.AdmissionAttempt) {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	return nil
}

func (h *Host) currentScopeAllows(ctx context.Context, req protocol.Request) (string, error) {
	checkedAt := time.Now().UnixMilli()
	fresh, err := h.store.InspectTask(ctx, req.Space, req.TaskID, checkedAt)
	if err != nil {
		return "", err
	}
	if fresh.Selection != nil && fresh.Selection.RequestedPin != "" && req.Profile != "" && req.Profile != fresh.Selection.RequestedPin {
		return "", errors.New("launch refused: pin " + fresh.Selection.RequestedPin + " was not kept")
	}
	if err = attemptScopeAgrees(fresh.Selection, req); err != nil {
		return "", err
	}
	if fresh.Selection != nil && (fresh.Selection.Spend == "pending" || fresh.Selection.Spend == "denied") {
		return "", errors.New("launch refused: the current grant is not usable")
	}
	account, err := currentGrantAllows(fresh, req, checkedAt)
	if err != nil {
		return "", err
	}
	if account != "" && !hostAccountAllows(h.accountEvidence, &account) {
		return "", errors.New("launch refused: the current grant is not usable")
	}
	return account, nil
}

func (h *Host) noteUncertainReservation(ctx context.Context, req protocol.Request, task store.WorkTask, intent store.WorkIntent) {
	if intent.ReservationID == "" {
		return
	}
	owner, err := h.store.SelectionByReservation(ctx, task.ID, intent.ReservationID)
	if err != nil || owner == nil {
		return
	}
	_ = h.store.NoteUncertainIfOpen(ctx, req.Space, task.ID, owner.ID, owner.ReservationID)
}

func confirmedSettlement(state, outcome string) bool {
	return (state == "reconciled_lost" && outcome == "finished") || (state == "rejected" && outcome == "rejected") || (state == "started" && outcome == "finished")
}

func (h *Host) terminalConflicted(ctx context.Context, task store.WorkTask, intent store.WorkIntent) bool {
	if intent.ReservationID == "" {
		return false
	}
	owner := task.Selection
	if owner == nil || owner.ReservationID != intent.ReservationID {
		loaded, err := h.store.SelectionByReservation(ctx, task.ID, intent.ReservationID)
		if err != nil || loaded == nil {
			return false
		}
		owner = loaded
	}
	return attemptField(owner.AdmissionAttempt, "terminal_conflict") == strconv.FormatInt(intent.ID, 10)
}

func (h *Host) noteTerminalConflict(ctx context.Context, req protocol.Request, task store.WorkTask, intent store.WorkIntent) error {
	if intent.ReservationID == "" {
		return errors.New("terminal conflict was not written")
	}
	owner, err := h.store.SelectionByReservation(ctx, task.ID, intent.ReservationID)
	if err != nil {
		return err
	}
	if owner == nil {
		return errors.New("terminal conflict was not written")
	}
	return h.store.NoteTerminalConflict(ctx, req.Space, task.ID, owner.ID, owner.ReservationID, intent.ID)
}

func (h *Host) clearTerminalConflict(ctx context.Context, req protocol.Request, task store.WorkTask, intent store.WorkIntent) error {
	if intent.ReservationID == "" {
		return nil
	}
	owner, err := h.store.SelectionByReservation(ctx, task.ID, intent.ReservationID)
	if err != nil || owner == nil {
		return err
	}
	return h.store.ClearTerminalConflict(ctx, req.Space, task.ID, owner.ID, owner.ReservationID)
}

func listContradictsSavedTerminal(intent store.WorkIntent, taskID int64, listOK bool, listed []store.ListedTerminal) bool {
	if !listOK {
		return false
	}
	if listedLive(intent.Address, true, listed) {
		return true
	}
	for _, item := range listed {
		labeled := intent.Address == "" && item.Name == intent.Name && item.TaskID == taskID && item.Attempt == intent.Ordinal
		addressed := intent.Address != "" && item.Address == intent.Address
		if (labeled || addressed) && (item.Live || !item.Terminal) {
			return true
		}
	}
	if intent.Address != "" {
		return false
	}
	candidate := ""
	seen := 0
	for _, item := range listed {
		if item.Name != intent.Name || item.TaskID != taskID || item.Attempt != intent.Ordinal || item.Address == "" || item.Live || !item.Terminal {
			continue
		}
		if candidate == "" {
			candidate = item.Address
		}
		if item.Address == candidate {
			seen++
		}
	}
	if candidate == "" || seen != 1 {
		return false
	}
	for _, item := range listed {
		if item.Address == candidate && (item.Live || !item.Terminal) {
			return true
		}
	}
	return false
}

func listedLive(address string, listOK bool, listed []store.ListedTerminal) bool {
	if !listOK || address == "" {
		return false
	}
	for _, item := range listed {
		if item.Address == address && item.Live {
			return true
		}
	}
	return false
}

func qualifiedLiveWorker(intent store.WorkIntent, taskID int64, address string, observed terminalReadback) bool {
	row := observed.listedTerminal()
	return row.Address == address && row.Live && !row.Terminal && store.TerminalIdentityMatches(intent, taskID, row)
}

func (h *Host) qualifiedTerminalExit(ctx context.Context, intent store.WorkIntent, taskID int64, address string) (store.ListedTerminal, bool) {
	observed, err := h.readbackForIntent(ctx, intent, address)
	if err != nil {
		return store.ListedTerminal{}, false
	}
	row := observed.listedTerminal()
	return row, row.Address == address && row.Terminal && !row.Live && store.TerminalIdentityMatches(intent, taskID, row)
}

func listedTerminalAddress(intent store.WorkIntent, taskID int64, listOK bool, listed []store.ListedTerminal) (string, bool) {
	if !listOK {
		return "", false
	}
	if intent.Address != "" {
		if !uniqueTerminalListed(listOK, listed, intent.Address) {
			return "", false
		}
		return intent.Address, true
	}
	address, ok := store.UncontradictedTerminalAddress(intent.Name, taskID, intent.Ordinal, listed)
	if !ok || address == "" {
		return "", false
	}
	return address, true
}

func hcListedTerminal(intent store.WorkIntent, taskID int64, listOK bool, listed []store.ListedTerminal) bool {
	if !listOK {
		return false
	}
	if intent.Address != "" {
		return uniqueTerminalListed(listOK, listed, intent.Address)
	}
	matched := 0
	for _, item := range listed {
		if item.Name != intent.Name || item.TaskID != taskID || item.Attempt != intent.Ordinal {
			continue
		}
		if item.Live || !item.Terminal {
			return false
		}
		matched++
	}
	return matched == 1
}

func uniqueTerminalListed(listOK bool, listed []store.ListedTerminal, address string) bool {
	if !listOK || address == "" {
		return false
	}
	terminal := 0
	for _, item := range listed {
		if item.Address != address {
			continue
		}
		if item.Live || !item.Terminal {
			return false
		}
		terminal++
	}
	return terminal == 1
}

func launchingIntentID(task store.WorkTask) int64 {
	var unresolved, current int64
	for _, item := range task.Intents {
		if item.State == "rejected" && item.Outcome == "rejected" {
			continue
		}
		if item.Outcome == "hc-terminal" || item.Outcome == "hc-terminal-rejected" || item.State == "dispatching" || item.State == "ambiguous" || item.Outcome == "matched-live" || item.Outcome == "pending" || item.Outcome == "pending-live" {
			if unresolved == 0 || item.ID < unresolved {
				unresolved = item.ID
			}
			continue
		}
		if current == 0 || item.ID > current {
			current = item.ID
		}
	}
	if unresolved != 0 {
		return unresolved
	}
	return current
}

func (h *Host) isolatedCustody(ctx context.Context, req protocol.Request, task store.WorkTask, checkout string, exceptIntent int64, exceptReservation string) error {
	if task.Selection == nil {
		return h.manualCustody(ctx, req, task, checkout, exceptIntent)
	}
	isolated, err := h.confirmedIsolated(ctx, checkout, task.Selection.PolicyPath, task.Selection.Role, approvedHelpers(task.Selection), exceptIntent, exceptReservation)
	if err != nil {
		return err
	}
	if !isolated {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	return nil
}

func (h *Host) manualCustody(ctx context.Context, req protocol.Request, task store.WorkTask, checkout string, exceptIntent int64) error {
	root, err := comparableCheckout(checkout)
	if err != nil {
		return err
	}
	enrolled, err := h.store.EnrolledCoordination(ctx, root)
	if err != nil {
		return err
	}
	if enrolled != "" {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	holding, err := h.store.ForeignHold(ctx, root, "", exceptIntent)
	if err != nil {
		return err
	}
	if holding {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	_, inGit, gitErr := gitToplevel(checkout)
	if gitErr != nil {
		return errors.New("task worktree path is not usable")
	}
	if inGit {
		expected, pathErr := h.taskWorktreePath(req.Space, task.ID)
		if pathErr != nil {
			return pathErr
		}
		actual, pathErr := canonicalPath(checkout)
		if pathErr != nil {
			return pathErr
		}
		want, pathErr := canonicalPath(expected)
		if pathErr != nil || actual != want {
			return errors.New("launch refused: HC readback does not match the verified launch")
		}
	}
	if h.helperCheckout == "" {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	absent, err := routeArtifactAbsent(h.helperCheckout)
	if err != nil {
		return err
	}
	if !absent {
		return errors.New("launch refused: HC readback does not match the verified launch")
	}
	return nil
}

func (h *Host) recoverOpenedPhase(ctx context.Context, req protocol.Request, task store.WorkTask, intent *store.WorkIntent) error {
	if intent == nil {
		return nil
	}
	if intent.ReservationID == "" {
		return h.store.SettleOpened(ctx, intent.ID)
	}
	matched, owner, checkout, err := h.ownedReceipt(ctx, task, intent)
	if err != nil || matched == nil || owner == nil || !dispatchReceiptAgrees(*matched, selectionTask(task, owner), checkout, matched.Namespace) {
		return err
	}
	if matched.DispatchClaim != "" {
		return nil
	}
	if matched.State == admission.Released {
		if err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, owner.ID, matched.ID, matched.State, *matched); err != nil {
			return err
		}
		return h.store.SettleOpened(ctx, intent.ID)
	}
	if matched.State != admission.Reserved {
		return nil
	}
	owned := selectionTask(task, owner)
	h.settleLaunchReservation(ctx, req, owned, intent, "nonstart")
	ok, err := h.sharedStateOwned(ctx, req, task, intent, admission.Released, false)
	if err != nil || !ok {
		return err
	}
	return h.store.SettleOpened(ctx, intent.ID)
}

func (h *Host) ownedReceipt(ctx context.Context, task store.WorkTask, intent *store.WorkIntent) (*admission.Receipt, *store.Selection, string, error) {
	if intent == nil || intent.ReservationID == "" {
		return nil, nil, "", nil
	}
	owner, err := h.store.SelectionByReservation(ctx, task.ID, intent.ReservationID)
	if err != nil || owner == nil {
		return nil, nil, "", err
	}
	frozen := frozenAttempt(owner.AdmissionAttempt)
	namespace := owner.Coordination
	if frozen.Namespace != "" {
		namespace = frozen.Namespace
	}
	checkout := intent.Cwd
	if frozen.Checkout != "" {
		checkout = frozen.Checkout
	}
	if namespace == "" {
		return nil, owner, checkout, nil
	}
	policy := owner.PolicyPath
	if frozen.PolicyPath != "" {
		policy = frozen.PolicyPath
	}
	receipts, _, viewErr := h.reservationView(ctx, policy, namespace, checkout, intent.ReservationID, "")
	if viewErr != nil {
		return nil, owner, checkout, nil
	}
	owned := selectionTask(task, owner)
	matched := savedReceipt(receipts, owned, checkout)
	if matched == nil {
		return nil, owner, checkout, nil
	}
	if matched.Namespace == "" {
		matched.Namespace = namespace
	}
	return matched, owner, checkout, nil
}

func selectionTask(task store.WorkTask, owner *store.Selection) store.WorkTask {
	if owner != nil {
		task.Selection = owner
	}
	return task
}

func (h *Host) recoverHoldingPhase(ctx context.Context, req protocol.Request, task store.WorkTask, intent *store.WorkIntent) (bool, error) {
	if intent == nil || intent.ReservationID == "" {
		return false, nil
	}
	owner, err := h.store.SelectionByReservation(ctx, task.ID, intent.ReservationID)
	if err != nil || owner == nil {
		return false, nil
	}
	frozen := frozenAttempt(owner.AdmissionAttempt)
	namespace := owner.Coordination
	if frozen.Namespace != "" {
		namespace = frozen.Namespace
	}
	if namespace == "" {
		return false, nil
	}
	policy := owner.PolicyPath
	if frozen.PolicyPath != "" {
		policy = frozen.PolicyPath
	}
	checkout := intent.Cwd
	if frozen.Checkout != "" {
		checkout = frozen.Checkout
	}
	receipts, _, viewErr := h.reservationView(ctx, policy, namespace, checkout, intent.ReservationID, "")
	if viewErr != nil {
		return false, nil
	}
	owned := task
	owned.Selection = owner
	matched := savedReceipt(receipts, owned, checkout)
	if matched == nil || !dispatchReceiptAgrees(*matched, owned, checkout, namespace) {
		return false, nil
	}
	attemptID := strconv.FormatInt(intent.ID, 10)
	if matched.DispatchClaim != "" && matched.DispatchClaim != attemptID {
		return false, nil
	}
	if matched.State == admission.Released && matched.DispatchClaim == "" {
		if err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, owner.ID, matched.ID, matched.State, *matched); err != nil {
			return false, err
		}
		if err = h.store.SettleHoldingMiss(ctx, intent.ID); err != nil {
			return false, err
		}
		return false, nil
	}
	if matched.State == admission.Released || matched.State == admission.Settled || matched.State == admission.Failed {
		if matched.DispatchClaim != attemptID {
			return false, nil
		}
		if err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, owner.ID, matched.ID, matched.State, *matched); err != nil {
			return false, err
		}
		if err = h.store.SettleHoldingMiss(ctx, intent.ID); err != nil {
			return false, err
		}
		return false, nil
	}
	if matched.State == admission.Uncertain && matched.DispatchClaim == attemptID {
		h.settleLaunchReservation(ctx, req, owned, intent, "nonstart")
		return false, h.finishSharedHolding(ctx, req, owned, intent, admission.Failed)
	}
	if matched.State == admission.Reserved && matched.DispatchClaim == "" {
		h.settleLaunchReservation(ctx, req, owned, intent, "nonstart")
		return false, h.finishSharedHolding(ctx, req, owned, intent, admission.Released)
	}
	return false, nil
}

func (h *Host) finishSharedHolding(ctx context.Context, req protocol.Request, task store.WorkTask, intent *store.WorkIntent, want string) error {
	ok, err := h.sharedStateOwned(ctx, req, task, intent, want, false)
	if err != nil || !ok {
		return err
	}
	return h.store.SettleHoldingMiss(ctx, intent.ID)
}

func (h *Host) sharedStateOwned(ctx context.Context, req protocol.Request, task store.WorkTask, intent *store.WorkIntent, want string, afterClaim bool) (bool, error) {
	matched, owner, checkout, err := h.ownedReceipt(ctx, task, intent)
	if err != nil || matched == nil || owner == nil {
		return false, err
	}
	if !dispatchReceiptAgrees(*matched, selectionTask(task, owner), checkout, matched.Namespace) || matched.State != want {
		return false, nil
	}
	if afterClaim {
		if !claimOwned(*matched, intent.ID) {
			return false, nil
		}
	} else if matched.DispatchClaim != "" && matched.DispatchClaim != strconv.FormatInt(intent.ID, 10) {
		return false, nil
	} else if matched.DispatchClaim == "" && want != admission.Released {
		return false, nil
	}
	if terminalReservation(matched.State) {
		err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, owner.ID, matched.ID, matched.State, *matched)
	} else {
		err = h.store.NoteReservation(ctx, req.Space, task.ID, owner.ID, matched.ID, matched.State)
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (h *Host) originalInspection(ctx context.Context, req protocol.Request, task store.WorkTask, settled store.WorkIntent) (protocol.Request, *store.Selection, []string, string, string, error) {
	owner, err := h.attemptSelection(ctx, task, settled)
	if err != nil {
		return req, nil, nil, "", "", err
	}
	checked := req
	if settled.Cwd != "" {
		checked.Cwd = settled.Cwd
	}
	if owner != nil {
		if bindErr := h.bindPrivateCommand(ctx, &checked, owner); inspectionBindFailed(owner, bindErr) {
			return req, nil, nil, "", "", bindErr
		}
	}
	expected := savedArgv(owner)
	if len(expected) == 0 {
		expected = checked.InspectedArgv
	}
	if len(expected) == 0 {
		expected = legacyArgv(settled)
	}
	scalar := checked.InspectedCommand
	template := attemptTemplate(owner)
	if scalar == "" {
		scalar = namedTemplateScalar(template)
	}
	return checked, owner, expected, scalar, template, nil
}

func (h *Host) attemptSelection(ctx context.Context, task store.WorkTask, settled store.WorkIntent) (*store.Selection, error) {
	if settled.ReservationID != "" {
		loaded, err := h.store.SelectionByReservation(ctx, task.ID, settled.ReservationID)
		if err != nil || loaded == nil {
			return nil, errors.New("launch refused: the reserved receipt is not still reserved")
		}
		return loaded, nil
	}
	if task.Selection != nil && task.Selection.ReservationID == "" && receiptLessSelectionAgrees(task.Selection, settled) {
		return task.Selection, nil
	}
	return nil, nil
}

func receiptLessSelectionAgrees(selection *store.Selection, intent store.WorkIntent) bool {
	if selection == nil || intent.Cwd == "" {
		return false
	}
	frozen := frozenAttempt(selection.AdmissionAttempt)
	if frozen.Checkout == "" || frozen.Checkout != intent.Cwd {
		return false
	}
	if intent.Profile != "" && selection.Template != "" && selection.Template != intent.Profile {
		return false
	}
	return true
}

func inspectionBindFailed(selection *store.Selection, bindErr error) bool {
	if bindErr == nil {
		return false
	}
	return launchDigest(selection) != "" || templateRevisionBound(selection) || len(savedArgv(selection)) == 0
}

func templateRevisionBound(selection *store.Selection) bool {
	return selection != nil && attemptField(selection.AdmissionAttempt, "template_revision") != ""
}

func legacyArgv(intent store.WorkIntent) []string {
	if len(intent.Argv) == 0 {
		return nil
	}
	if intent.CommandDigest != "" && !store.CommandDigestMatches(intent.CommandDigest, intent.Argv) {
		return nil
	}
	return append([]string(nil), intent.Argv...)
}

func launchDigest(selection *store.Selection) string {
	if selection == nil {
		return ""
	}
	var stored struct {
		Digest string `json:"launch_digest"`
	}
	if json.Unmarshal(selection.Launch, &stored) != nil {
		return ""
	}
	return stored.Digest
}

func savedArgv(selection *store.Selection) []string {
	if selection == nil {
		return nil
	}
	var saved struct {
		Command []string `json:"command_argv"`
	}
	if json.Unmarshal(selection.Launch, &saved) != nil {
		return nil
	}
	return append([]string(nil), saved.Command...)
}

func withOwner(task store.WorkTask, owner *store.Selection) store.WorkTask {
	task.Selection = owner
	return task
}

func attemptTemplate(selection *store.Selection) string {
	if selection == nil {
		return ""
	}
	template := attemptField(selection.AdmissionAttempt, "template")
	if template == "" {
		template = selection.Template
	}
	return template
}

func inspectedExpectation(checked protocol.Request, frozen []string) ([]string, string) {
	expected := checked.InspectedArgv
	if len(expected) == 0 {
		expected = frozen
	}
	return expected, checked.InspectedCommand
}

func originalCommandAgrees(expected, observed []string, named bool, scalar, digest string) bool {
	if digest != "" && !store.CommandDigestMatches(digest, commandForDigest(observed, named, scalar, expected)) {
		return false
	}
	if len(expected) > 0 {
		if digest != "" && !store.CommandDigestMatches(digest, expected) {
			return false
		}
		return argvReadbackMatches(expected, observed, named, scalar)
	}
	return digest != ""
}

func (h *Host) publishPending(ctx context.Context, req protocol.Request, task store.WorkTask, settled store.WorkIntent, now int64) error {
	unlockPublication := h.lockPublication(settled.ID)
	defer unlockPublication()
	lockedSettled, ownership, loadErr := h.lockedPublicationState(ctx, req, settled.ID, now)
	if loadErr != nil {
		return fmt.Errorf("verified containment was unavailable: writer ownership is uncertain: %w", loadErr)
	}
	switch classifyWriterPublication(ownership, lockedSettled, lockedSettled.Address) {
	case writerPublicationWinner:
		return nil
	case writerPublicationUncertain:
		return writerOwnershipUncertainty()
	}
	if (lockedSettled.Outcome != "pending" && lockedSettled.Outcome != "pending-live") || lockedSettled.Address == "" {
		return nil
	}
	settled = lockedSettled
	checked, owner, expected, scalar, template, inspErr := h.originalInspection(ctx, req, task, settled)
	if inspErr != nil {
		h.noteUncertainReservation(ctx, req, task, settled)
		return h.withStartedContainment(ctx, task, settled, settled.Address, inspErr)
	}
	task = withOwner(task, owner)
	observed, obsErr := h.readbackForIntent(ctx, settled, settled.Address)
	if obsErr != nil {
		h.noteUncertainReservation(ctx, req, task, settled)
		return h.withStartedContainment(ctx, task, settled, settled.Address, errors.New("hc readback is not readable"))
	}
	named := template != ""
	bound := attemptTask(task, owner, settled.ReservationID)
	observed, obsErr = h.qualifyLiveAuthority(ctx, bound, settled, observed)
	if obsErr != nil {
		h.noteUncertainReservation(ctx, req, task, settled)
		return h.withStartedContainment(ctx, task, settled, settled.Address, obsErr)
	}
	if !originalCommandAgrees(expected, observed.Argv, named, scalar, settled.CommandDigest) || !qualifiedLiveWorker(settled, task.ID, settled.Address, observed) || observed.Workspace != settled.Cwd || observed.Host == "" || !attemptHostAgrees(bound, settled, observed.Host) || (named && !templateReadbackMatches(template, observed.Template)) {
		h.noteUncertainReservation(ctx, req, task, settled)
		return h.withStartedContainment(ctx, task, settled, settled.Address, errors.New("launch refused: HC readback does not match the verified launch"))
	}
	scopeReq, scopeErr := frozenLaunchRequest(checked, owner)
	if scopeErr != nil {
		h.noteUncertainReservation(ctx, req, task, settled)
		return h.withStartedContainment(ctx, task, settled, settled.Address, scopeErr)
	}
	if scopeErr = attemptScopeAgrees(owner, scopeReq); scopeErr != nil {
		h.noteUncertainReservation(ctx, req, task, settled)
		return h.withStartedContainment(ctx, task, settled, settled.Address, scopeErr)
	}
	accountNow, scopeErr := h.currentScopeAllows(ctx, scopeReq)
	if scopeErr != nil || (accountNow != "" && observed.Account != accountNow) {
		h.noteUncertainReservation(ctx, req, task, settled)
		if scopeErr == nil {
			scopeErr = errors.New("launch refused: HC readback does not match the verified launch")
		}
		return h.withStartedContainment(ctx, task, settled, settled.Address, scopeErr)
	}
	if settled.ReservationID != "" {
		if err := h.requireHeldActive(ctx, req, task, &settled, now); err != nil {
			return h.withStartedContainment(ctx, task, settled, settled.Address, err)
		}
	} else if err := h.isolatedCustody(ctx, req, task, settled.Cwd, settled.ID, settled.ReservationID); err != nil {
		return h.withStartedContainment(ctx, task, settled, settled.Address, err)
	}
	if settled.ReservationID != "" {
		if err := h.writerStillHeld(ctx, req, task, settled); err != nil {
			_ = h.store.UnresolvePublication(ctx, settled.ID)
			return h.withStartedContainment(ctx, task, settled, settled.Address, err)
		}
	}
	if err := h.store.PublishWriter(ctx, settled.ID); err != nil {
		_ = h.store.UnresolvePublication(ctx, settled.ID)
		return h.withPublicationConflictContainment(ctx, task, settled, settled.Address, err)
	}
	return nil
}

func verifiedReadbackArgv(fallback []string, scalar string) []string {
	if scalar == "" {
		return fallback
	}
	fields, err := store.CommandFields(scalar)
	if err != nil || len(fields) == 0 {
		return fallback
	}
	return fields
}

func namedLaunchScalar(task store.WorkTask) string {
	if task.Selection == nil {
		return ""
	}
	return namedTemplateScalar(task.Selection.Template)
}

func attemptScopeAgrees(selection *store.Selection, req protocol.Request) error {
	if selection == nil {
		return nil
	}
	if saved := attemptField(selection.AdmissionAttempt, "project"); saved != "" && req.Repo != saved {
		return errors.New("launch refused: the current grant does not match the project")
	}
	if saved := attemptField(selection.AdmissionAttempt, "role"); saved != "" && saved != selection.Role {
		return errors.New("launch refused: the current grant does not match the role")
	}
	if saved := attemptField(selection.AdmissionAttempt, "template"); saved != "" && saved != selection.Template {
		return errors.New("launch refused: the current grant does not match the template")
	}
	if saved := attemptField(selection.AdmissionAttempt, "grant"); saved != selection.Grant {
		return errors.New("launch refused: the current grant is not usable")
	}
	if saved := attemptField(selection.AdmissionAttempt, "source"); saved != "" && saved != selection.Source {
		return errors.New("launch refused: the current grant is not usable")
	}
	if saved := attemptField(selection.AdmissionAttempt, "technical_boundary"); saved != "" && req.TechnicalBoundary != saved {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	if saved := attemptField(selection.AdmissionAttempt, "account"); saved != "" && strings.Join(req.AccountEvidence, ",") != saved {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	return nil
}

func argvEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func commandForDigest(observed []string, named bool, scalar string, expected []string) []string {
	if len(observed) != 3 || observed[0] != "sh" || observed[1] != "-c" {
		return observed
	}
	if scalar == "" || observed[2] != scalar {
		return observed
	}
	if !named && len(expected) == 0 {
		return observed
	}
	split, err := splitShellCommand(observed[2])
	if err != nil {
		return observed
	}
	if len(expected) > 0 && !argvEqual(split, expected) {
		return observed
	}
	return split
}

func argvReadbackMatches(expected, observed []string, named bool, scalar string) bool {
	if argvEqual(observed, expected) {
		return true
	}
	if !named || scalar == "" || len(observed) != 3 || observed[0] != "sh" || observed[1] != "-c" || observed[2] != scalar {
		return false
	}
	split, err := splitShellCommand(observed[2])
	return err == nil && argvEqual(split, expected)
}

func splitShellCommand(command string) ([]string, error) {
	var argv []string
	var word strings.Builder
	inWord := false
	quote := byte(0)
	for i := 0; i < len(command); i++ {
		c := command[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
				continue
			}
			word.WriteByte(c)
			inWord = true
			continue
		}
		if quote == '"' {
			if c == '\\' && i+1 < len(command) {
				next := command[i+1]
				if next == '\n' {
					i++
					continue
				}
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					word.WriteByte(next)
					i++
					inWord = true
					continue
				}
			}
			if c == '$' || c == '`' {
				return nil, errors.New("unsupported expansion")
			}
			if c == '"' {
				quote = 0
				continue
			}
			word.WriteByte(c)
			inWord = true
			continue
		}
		switch c {
		case '\'':
			quote = '\''
			inWord = true
		case '"':
			quote = '"'
			inWord = true
		case '\\':
			if i+1 >= len(command) {
				return nil, errors.New("trailing backslash")
			}
			if command[i+1] != '\n' {
				word.WriteByte(command[i+1])
				inWord = true
			}
			i++
		case ' ', '\t':
			if inWord {
				argv = append(argv, word.String())
				word.Reset()
				inWord = false
			}
		default:
			if !inWord && c == '#' {
				return nil, errors.New("unsupported shell comment")
			}
			if strings.ContainsRune("$`;|&<>()*?[~{}", rune(c)) {
				return nil, errors.New("unsupported shell syntax")
			}
			word.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote")
	}
	if inWord {
		argv = append(argv, word.String())
	}
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	return argv, nil
}

func fixedArgvLaunch(selection *store.Selection) bool {
	if selection == nil || selection.Template != "" {
		return false
	}
	var facts struct {
		Command []string `json:"command_argv"`
		Digest  string   `json:"launch_digest"`
	}
	return json.Unmarshal(selection.Launch, &facts) == nil && len(facts.Command) == 0 && facts.Digest != ""
}

func templateReadbackMatches(expected, observed string) bool {
	return expected != "" && observed == expected
}

func namedTemplateScalar(template string) string {
	command, ok := store.TemplateCommand(template)
	if !ok {
		return ""
	}
	return command
}

func namedCommandAgrees(expectedHarness, harness, executable string, noDaemon bool) bool {
	if harness == "" || executable == "" || (expectedHarness != "" && harness != expectedHarness) || (harness == "codex" && !noDaemon) {
		return false
	}
	return true
}

func admissionOutcome(state, outcome string) string {
	switch {
	case (state == "started" && outcome == "finished") || (state == "reconciled_lost" && outcome == "finished"):
		return "finished"
	case outcome == "hc-terminal" || outcome == "hc-terminal-rejected":
		return "ambiguous"
	case state == "started":
		return "started"
	case (state == "reconciled_nonstart" || state == "nonstart") && outcome == "nonstart":
		return "nonstart"
	default:
		return "ambiguous"
	}
}

func (h *Host) observeWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if task.Writer == nil || task.Writer.Address == "" {
		return task, errors.New("task has no writer address")
	}
	queriedID := task.Writer.IntentID
	var original store.WorkIntent
	for _, item := range task.Intents {
		if item.ID == queriedID {
			original = item
			break
		}
	}
	readCtx, cancelRead := h.boundedVerifiedControl(ctx)
	readback, err := h.readbackForIntent(readCtx, original, task.Writer.Address)
	cancelRead()
	if err != nil {
		return task, err
	}
	live, status, finished := readback.Live, readback.Status, readback.Finished
	known := recognizedWorkerStatus(status)
	if !known {
		status = ""
	}
	hcFinished := finished
	task, err = h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	kind := "ambiguous"
	var observed *store.WorkIntent
	for i := range task.Intents {
		if task.Intents[i].ID == queriedID {
			kind = admissionOutcome(task.Intents[i].State, task.Intents[i].Outcome)
			observed = &task.Intents[i]
			break
		}
	}
	if observed != nil && confirmedSettlement(observed.State, observed.Outcome) {
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if finished {
		if observed == nil {
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		}
		if store.LegacyLaunchIdentity(*observed, task.ID) {
			return task, errors.New("legacy launch identity cannot qualify terminal evidence; writer and reservation remain unresolved")
		}
		row := readback.listedTerminal()
		if row.Address != task.Writer.Address || row.Live || !row.Terminal || !store.TerminalIdentityMatches(*observed, task.ID, row) {
			return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
		}
	}
	if observed != nil && (observed.Outcome == "hc-terminal" || observed.Outcome == "hc-terminal-rejected") && (live || h.terminalConflicted(ctx, task, *observed) || !finished) {
		if live {
			if err = h.noteTerminalConflict(ctx, req, task, *observed); err != nil {
				return task, err
			}
		}
		return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	}
	if err = h.store.ApplyStatus(ctx, task.Writer.IntentID, known, status, false); err != nil {
		return task, err
	}
	if observed != nil && observed.Outcome == "hc-terminal" && finished {
		hcFinished = true
		kind = "finished"
	}
	if observed != nil && observed.Outcome == "hc-terminal-rejected" && finished {
		kind = "failed"
		hcFinished = false
		if observed.ReservationID != "" {
			if err = h.store.NoteHCTerminal(ctx, queriedID, observed.Address, true); err != nil {
				return task, err
			}
		}
	} else if hcFinished && observed != nil && observed.ReservationID != "" {
		kind = "finished"
		if err = h.store.NoteHCTerminal(ctx, queriedID, observed.Address, false); err != nil {
			return task, err
		}
	}
	h.settleLaunchReservation(ctx, req, task, observed, kind)
	if err = h.requireSharedCleanup(ctx, req, task, observed, kind); err != nil {
		return task, err
	}
	if hcFinished {
		if err = h.store.ApplyStatus(ctx, queriedID, known, status, true); err != nil {
			return task, err
		}
	}
	return h.store.InspectTask(ctx, req.Space, req.TaskID, now)
}

func (h *Host) requireSharedCleanup(ctx context.Context, req protocol.Request, task store.WorkTask, intent *store.WorkIntent, kind string) error {
	if intent == nil || intent.ReservationID == "" || (kind != "finished" && kind != "failed" && kind != "rejected" && kind != "nonstart") {
		return nil
	}
	if kind == "nonstart" {
		unused, err := h.unusedReleaseOwned(ctx, req, task, intent)
		if err != nil {
			return err
		}
		if unused {
			return nil
		}
	}
	want := admission.Failed
	if kind == "finished" {
		want = admission.Settled
	}
	terminal, err := h.sharedStateOwned(ctx, req, task, intent, want, true)
	if err != nil {
		return err
	}
	if !terminal {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	return nil
}

func (h *Host) unusedReleaseOwned(ctx context.Context, req protocol.Request, task store.WorkTask, intent *store.WorkIntent) (bool, error) {
	matched, owner, checkout, err := h.ownedReceipt(ctx, task, intent)
	if err != nil || matched == nil || owner == nil {
		return false, err
	}
	if matched.State != admission.Released || matched.DispatchClaim != "" || !dispatchReceiptAgrees(*matched, selectionTask(task, owner), checkout, matched.Namespace) {
		return false, nil
	}
	if err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, owner.ID, matched.ID, matched.State, *matched); err != nil {
		return false, err
	}
	return true, nil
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
	if err = h.writerStillHeld(ctx, req, task, intent); err != nil {
		return task, err
	}
	launcher := h.controlLauncher(task, intent)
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
			confirmed, confirmErr := h.confirmDirectoryTrust(ctx, launcher, task.Writer.Address, intent.Cwd, text, true, func() error {
				return h.writerStillHeld(ctx, req, task, intent)
			})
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
	if err = h.writerStillHeld(ctx, req, task, intent); err != nil {
		return task, err
	}
	if err = launcher.Send(ctx, task.Writer.Address, req.Text, guard); err != nil && guard == "idle" && strings.Contains(err.Error(), "output has not settled") {
		err = h.retrySettledSend(ctx, launcher, task.Writer.Address, req.Text, guard, err, func() error {
			return h.writerStillHeld(ctx, req, task, intent)
		})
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

func (h *Host) confirmDirectoryTrust(ctx context.Context, launcher WorkerLauncher, address, cwd, primed string, primedOK bool, recheck func() error) (bool, error) {
	text := primed
	var err error
	if !primedOK {
		var screen string
		screen, err = launcher.Read(ctx, address)
		if err != nil {
			return false, err
		}
		text = screen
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
	if recheck != nil {
		if err = recheck(); err != nil {
			return false, err
		}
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

func (h *Host) retrySettledSend(ctx context.Context, launcher WorkerLauncher, address, text, guard string, sendErr error, recheck func() error) error {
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
			if recheck != nil {
				if err = recheck(); err != nil {
					return err
				}
			}
			return launcher.Send(ctx, address, text, nextGuard)
		}
		if recheck != nil {
			if err = recheck(); err != nil {
				return err
			}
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
		status, text = next, screen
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
	intent, ok := intentOf(task)
	if !ok {
		return task, "", errors.New("task has no launch intent")
	}
	screen, err := h.controlLauncher(task, intent).Read(ctx, task.Writer.Address)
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
	intent, ok := intentOf(task)
	if !ok {
		return task, errors.New("task has no launch intent")
	}
	if err = h.writerStillHeld(ctx, req, task, intent); err != nil {
		return task, err
	}
	confirmed, interruptErr := h.controlLauncher(task, intent).Interrupt(ctx, task.Writer.Address)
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

func (h *Host) requestContext() context.Context {
	if h != nil && h.shutdownCtx != nil {
		return h.shutdownCtx
	}
	return context.Background()
}

func (h *Host) attachTimeout() time.Duration {
	if h != nil && h.attachReadbackTimeout > 0 {
		return h.attachReadbackTimeout
	}
	return 5 * time.Second
}

func (h *Host) verifiedControlTimeout() time.Duration {
	if h != nil && h.controlTimeout > 0 {
		return h.controlTimeout
	}
	return 10 * time.Second
}

func (h *Host) boundedVerifiedControl(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, h.verifiedControlTimeout())
}

func (h *Host) attachWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, string, string, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, "", "", err
	}
	if task.Writer == nil || !task.Writer.Claimed || task.Writer.Address == "" {
		return task, "", "", errors.New("task has no claimed writer")
	}
	intent, ok := intentOf(task)
	if !ok {
		return task, "", "", errors.New("task has no launch intent")
	}
	if err = h.writerStillHeld(ctx, req, task, intent); err != nil {
		return task, "", "", err
	}
	launcher := h.controlLauncher(task, intent)
	readCtx, cancel := context.WithTimeout(ctx, h.attachTimeout())
	defer cancel()
	observed, err := launcher.Readback(readCtx, task.Writer.Address)
	if err != nil {
		return task, "", "", err
	}
	socket := ""
	if _, verified := launcher.(verifiedControlLauncher); verified {
		socket = observed.Socket
		if socket == "" || !filepath.IsAbs(socket) {
			return task, "", "", errors.New("HC control target has no verified absolute socket")
		}
	}
	selector, err := verifiedAttachSelector(intent, observed)
	if err != nil {
		return task, "", "", err
	}
	return task, selector, socket, nil
}

func verifiedAttachSelector(intent store.WorkIntent, observed terminalReadback) (string, error) {
	if intent.Name == "" || observed.Name != intent.Name {
		return "", errors.New("HC control target does not match the verified launch")
	}
	return intent.Name, nil
}

func (h *Host) writerStillHeld(ctx context.Context, req protocol.Request, task store.WorkTask, intent store.WorkIntent) error {
	if intent.ReservationID == "" {
		return nil
	}
	matched, owner, checkout, err := h.ownedReceipt(ctx, task, &intent)
	if err != nil || matched == nil || owner == nil || matched.State != admission.Active || !claimOwned(*matched, intent.ID) || !dispatchReceiptAgrees(*matched, selectionTask(task, owner), checkout, matched.Namespace) {
		if err != nil {
			return err
		}
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	return nil
}

func (h *Host) reservationUnsettled(ctx context.Context, task store.WorkTask) bool {
	confirmed := map[string]struct{}{}
	for _, item := range task.Intents {
		if item.ReservationID != "" && confirmedSettlement(item.State, item.Outcome) {
			confirmed[item.ReservationID] = struct{}{}
		}
	}
	if task.Selection != nil && (attemptField(task.Selection.AdmissionAttempt, "pending_effect") == "uncertain" || hasAdmissionEffects(task.Selection.AdmissionAttempt)) {
		return true
	}
	for _, item := range task.Intents {
		if item.Outcome == "hc-terminal" || item.Outcome == "hc-terminal-rejected" || item.Outcome == "holding" || item.Outcome == "claimed" || item.Outcome == "opened" || item.State == "dispatching" || item.State == "ambiguous" {
			if _, ok := confirmed[item.ReservationID]; !ok {
				return true
			}
		}
	}
	if task.Selection != nil && admissionHolding(task.Selection.ReservationState) {
		if _, ok := confirmed[task.Selection.ReservationID]; !ok {
			return true
		}
	}
	seen := map[string]struct{}{}
	var checks []store.WorkIntent
	if task.Selection != nil && task.Selection.ReservationID != "" {
		if _, ok := confirmed[task.Selection.ReservationID]; !ok {
			checks = append(checks, store.WorkIntent{ReservationID: task.Selection.ReservationID})
			seen[task.Selection.ReservationID] = struct{}{}
		}
	}
	for _, item := range task.Intents {
		if item.ReservationID == "" {
			continue
		}
		if _, ok := confirmed[item.ReservationID]; ok {
			continue
		}
		if _, ok := seen[item.ReservationID]; ok {
			continue
		}
		seen[item.ReservationID] = struct{}{}
		checks = append(checks, item)
	}
	for i := range checks {
		matched, _, _, err := h.ownedReceipt(ctx, task, &checks[i])
		if err != nil || matched == nil || !terminalReservation(matched.State) {
			return true
		}
	}
	return false
}

func (h *Host) cancelWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	h.scopeMu.Lock()
	defer h.scopeMu.Unlock()
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if h.reservationUnsettled(ctx, task) {
		return task, errors.New("cancel refused: settle the live or uncertain reservation first")
	}
	return h.store.DropTaskGuarded(ctx, req.Space, req.TaskID, now, taskMutationGuard(req))
}

func taskCommand(command string) bool {
	switch command {
	case "create-task", "queue-task", "start-task", "park-task", "resume-task", "close-task", "inspect-task", "board", "add-dependency", "add-hold", "release-hold", "open-decision", "settle-decision", "link-factory", "record-turn", "launch-worker", "reconcile-worker", "observe-worker", "send-worker", "read-worker", "interrupt-worker", "attach-worker", "cancel-task", "select-worker", "admit-worker", "judge-advice":
		return true
	default:
		return false
	}
}
