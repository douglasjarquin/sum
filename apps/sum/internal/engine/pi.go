package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
)

type Pi struct {
	Node, Script, Profile, Model string
	Provider, Account            string
	Route, Template              string
	// CredentialSHA256 is the non-secret binding digest of the one provider
	// credential this backend may use for admitted synthesis, derived from the
	// stable account claim in auth.json. It is never credential material.
	CredentialSHA256 string
	mu               sync.Mutex
	running          map[int64]*piProcess
}

func (p *Pi) BackendExecutionIdentity() ExecutionIdentity {
	return ExecutionIdentity{Provider: p.Provider, Account: p.Account, Model: p.Model, Route: p.Route, Template: p.Template}
}

type piProcess struct {
	mu    sync.Mutex
	input io.WriteCloser
}

func (p *piProcess) send(value any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return json.NewEncoder(p.input).Encode(value)
}

type piEvent struct {
	Type      string          `json:"type"`
	Tools     []string        `json:"tools"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	CallID    string          `json:"callId"`
	Params    json.RawMessage `json:"params"`
	Status    string          `json:"status"`
	SessionID string          `json:"sessionId"`
}

func (p *Pi) Dispatch(ctx context.Context, attempt Attempt, emit func(Event) (string, error)) (Outcome, error) {
	var outcome Outcome
	if err := ctx.Err(); err != nil {
		return Outcome{Status: "canceled"}, nil
	}
	if !filepath.IsAbs(p.Node) || !filepath.IsAbs(p.Script) || !filepath.IsAbs(p.Profile) || p.Model == "" || attempt.ID <= 0 || attempt.Message == "" {
		return outcome, errors.New("invalid Pi sidecar configuration")
	}
	if attempt.Execution.Complete() && attempt.Execution != p.BackendExecutionIdentity() {
		return outcome, errors.New("Pi backend execution identity does not match the admitted attempt")
	}
	info, err := os.Lstat(p.Profile)
	if err != nil {
		return outcome, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0700 || owner.Uid != uint32(os.Getuid()) {
		return outcome, errors.New("Pi profile must be owned by the current user and private")
	}
	if attempt.Execution.Complete() {
		// An admitted synthesis attempt must prove the exact credential it was
		// bound to before any inference: the account evidence alone is a static
		// declaration, while auth.json is reloaded by the sidecar at dispatch.
		// Signing into another account replaces the stable account claim, so the
		// digest comparison fails closed here and inside the sidecar. Ordinary
		// thread turns carry no execution identity and are never bound.
		if !validCredentialSHA256(p.CredentialSHA256) {
			return outcome, errors.New("Pi backend has no resolvable execution credential binding")
		}
		digest, digestErr := CredentialBindingSHA256ForFile(filepath.Join(p.Profile, "auth.json"), attempt.Execution.Provider)
		if digestErr != nil {
			return outcome, errors.New("Pi execution credential binding is not resolvable")
		}
		if digest != p.CredentialSHA256 {
			return outcome, errors.New("Pi execution credential does not match the admitted binding")
		}
	}
	executable, err := os.Executable()
	if err != nil {
		return outcome, err
	}
	cmd := exec.Command(p.Node, p.Script)
	cmd.Dir = p.Profile
	cmd.Env = []string{"HOME=" + p.Profile, "PATH=/usr/bin:/bin", "SUM_PI_PROFILE=" + p.Profile, "SUM_PI_CWD=" + p.Profile, "SUM_PI_MODEL=" + p.Model, "SUM_AUTH_LOCK_BIN=" + executable}
	input, err := cmd.StdinPipe()
	if err != nil {
		return outcome, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return outcome, err
	}
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return Outcome{Status: "canceled"}, nil
		}
		return outcome, err
	}
	process := &piProcess{input: input}
	p.mu.Lock()
	if p.running == nil {
		p.running = make(map[int64]*piProcess)
	}
	if _, ok := p.running[attempt.ID]; ok {
		p.mu.Unlock()
		cmd.Process.Kill()
		cmd.Wait()
		return outcome, errors.New("attempt already running")
	}
	p.running[attempt.ID] = process
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.running, attempt.ID)
		p.mu.Unlock()
		input.Close()
		cmd.Process.Kill()
		cmd.Wait()
	}()
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	ready := false
	finished := false
	var sessionID string
	started := false
	for scanner.Scan() {
		var event piEvent
		if err = json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return outcome, ErrUncertain
		}
		switch event.Type {
		case "ready":
			if ready || event.SessionID == "" || len(event.SessionID) > 128 || !slices.Equal(event.Tools, []string{"lookup_memory", "propose_memory", "list_routine_connections", "save_routine_draft", "preview_routine", "inspect_routine", "enable_routine", "resume_routine", "pause_routine", "list_views", "save_custom_view", "inspect_view", "delegate_task"}) {
				return outcome, ErrUncertain
			}
			if ctx.Err() != nil {
				return Outcome{Status: "canceled"}, nil
			}
			if _, err = emit(Event{Kind: "session", Text: event.SessionID}); err != nil {
				if ctx.Err() != nil {
					return Outcome{Status: "canceled"}, nil
				}
				return outcome, ErrUncertain
			}
			sessionID = event.SessionID
			ready = true
			if ctx.Err() != nil {
				return Outcome{BackendSession: sessionID, Status: "canceled"}, nil
			}
			started = true
			start := map[string]any{"type": "start", "text": attempt.Message, "history": attempt.History}
			if attempt.Execution.Complete() {
				start["execution"] = map[string]any{"provider": attempt.Execution.Provider, "account": attempt.Execution.Account, "model": attempt.Execution.Model, "credential_sha256": p.CredentialSHA256}
			}
			if err = process.send(start); err != nil {
				return outcome, ErrUncertain
			}
		case "delta":
			if !ready || finished || event.Text == "" {
				return outcome, ErrUncertain
			}
			if _, err = emit(Event{Kind: "delta", Text: event.Text}); err != nil {
				return outcome, ErrUncertain
			}
		case "tool_call":
			if !ready || finished || event.CallID == "" || event.Name == "" || !json.Valid(event.Params) {
				return outcome, ErrUncertain
			}
			text, e := emit(Event{Kind: "tool_call", ToolCallID: event.CallID, ToolName: event.Name, ToolInput: event.Params})
			if e != nil {
				return outcome, ErrUncertain
			}
			if err = process.send(map[string]string{"type": "tool_result", "callId": event.CallID, "text": text}); err != nil {
				return outcome, ErrUncertain
			}
		case "refused":
			if !ready || finished {
				return outcome, ErrUncertain
			}
			return outcome, errors.New("Pi sidecar refused the admitted execution binding")
		case "finished":
			if !ready || finished || (event.Status != "completed" && event.Status != "canceled" && event.Status != "uncertain") {
				return outcome, ErrUncertain
			}
			finished = true
			outcome = Outcome{BackendSession: sessionID, Status: event.Status}
			if event.Status == "uncertain" {
				return outcome, ErrUncertain
			}
			return outcome, nil
		default:
			return outcome, fmt.Errorf("%w: invalid sidecar response", ErrUncertain)
		}
	}
	if !started && ctx.Err() != nil {
		return Outcome{Status: "canceled"}, nil
	}
	return outcome, ErrUncertain
}
func (p *Pi) Cancel(_ context.Context, attempt Attempt) error {
	p.mu.Lock()
	process := p.running[attempt.ID]
	p.mu.Unlock()
	if process == nil {
		return ErrUncertain
	}
	return process.send(map[string]string{"type": "cancel"})
}
func (p *Pi) Reconcile(context.Context, Attempt) (Outcome, error) { return Outcome{}, ErrUncertain }
