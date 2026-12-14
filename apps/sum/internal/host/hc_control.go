package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

var errVerifiedContainmentUnavailable = errors.New("verified containment was unavailable")

type verifiedControlLauncher struct {
	host   *Host
	real   realLauncher
	task   store.WorkTask
	intent store.WorkIntent
}

func (h *Host) controlLauncher(task store.WorkTask, intent store.WorkIntent) WorkerLauncher {
	launcher := h.useLauncher()
	if real, ok := launcher.(realLauncher); ok {
		return verifiedControlLauncher{host: h, real: real, task: task, intent: intent}
	}
	return launcher
}

func (l verifiedControlLauncher) identity() hcclient.CoreIdentity {
	return hcclient.CoreIdentity{ID: l.intent.OriginalCoreID, Generation: l.intent.OriginalCoreGeneration}
}

func boundTerminalIdentity(intent store.WorkIntent, taskID int64, address string, observed terminalReadback) bool {
	row := observed.listedTerminal()
	return row.Address == address && store.TerminalIdentityMatches(intent, taskID, row)
}

func qualifiedBoundWorker(intent store.WorkIntent, taskID int64, address string, observed terminalReadback) bool {
	row := observed.listedTerminal()
	return (row.Live || row.Terminal) && boundTerminalIdentity(intent, taskID, address, observed)
}

func (l verifiedControlLauncher) controlTarget(ctx context.Context, address string) (*hcclient.VerifiedConn, terminalReadback, context.CancelFunc, error) {
	if address == "" || (l.intent.Address != "" && address != l.intent.Address) {
		return nil, terminalReadback{}, nil, errors.New("HC control target does not match the verified launch")
	}
	identity := l.identity()
	if identity.ID == "" || identity.Generation != 1 {
		return nil, terminalReadback{}, nil, errors.New("HC control target has no original core binding")
	}
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	conn, err := l.real.core(opCtx, identity)
	if err != nil {
		cancel()
		return nil, terminalReadback{}, nil, err
	}
	observed, err := l.real.boundReadbackOn(conn, l.intent, address)
	if err != nil {
		_ = conn.Close()
		cancel()
		return nil, terminalReadback{}, nil, err
	}
	return conn, observed, cancel, nil
}

func (l verifiedControlLauncher) target(ctx context.Context, address string) (*hcclient.VerifiedConn, terminalReadback, context.CancelFunc, error) {
	conn, observed, release, err := l.controlTarget(ctx, address)
	if err == nil {
		observed, err = l.host.qualifyLiveAuthority(ctx, l.task, l.intent, observed)
	}
	if err == nil && !qualifiedLiveWorker(l.intent, l.task.ID, address, observed) {
		err = errors.New("HC control target does not match the verified launch")
	}
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		if release != nil {
			release()
		}
		return nil, terminalReadback{}, nil, err
	}
	return conn, observed, release, nil
}

func (l verifiedControlLauncher) killIfBound(ctx context.Context, address string) (bool, error) {
	if address == "" || l.intent.Name == "" {
		return false, fmt.Errorf("%w: containment identity is missing", errVerifiedContainmentUnavailable)
	}
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, observed, release, err := l.controlTarget(opCtx, address)
	if err != nil {
		return false, err
	}
	defer release()
	defer conn.Close()
	if !boundTerminalIdentity(l.intent, l.task.ID, address, observed) {
		return false, errors.New("HC containment target does not match the verified launch")
	}
	if observed.Finished {
		return false, nil
	}
	if !observed.Live {
		if observed.State == "" {
			return true, errors.New("terminal state is missing")
		}
		return true, fmt.Errorf("terminal state %q is neither live nor terminal", observed.State)
	}
	var result json.RawMessage
	if err = conn.Call(l.identity(), "terminal.kill", map[string]any{"terminal": address}, &result); err != nil {
		return true, err
	}
	killed, err := parseTerminalReadback(string(result), address)
	if err != nil {
		return true, errors.New("terminal.kill did not return the verified terminal")
	}
	killed.CoreID = l.identity().ID
	killed.CoreGeneration = l.identity().Generation
	if killed.State != "finished" || killed.Live || !killed.Finished || !qualifiedBoundWorker(l.intent, l.task.ID, address, killed) {
		return true, errors.New("terminal.kill did not finish the verified terminal")
	}
	return true, nil
}

func (l verifiedControlLauncher) Launch(ctx context.Context, args []string) (store.LaunchRecord, error) {
	return l.real.Launch(ctx, args)
}

func (l verifiedControlLauncher) List(ctx context.Context, name string) (bool, []store.ListedTerminal, error) {
	return l.real.List(ctx, name)
}

func (l verifiedControlLauncher) Get(ctx context.Context, address string) (bool, string, bool, error) {
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, observed, release, err := l.target(opCtx, address)
	if err != nil {
		return false, "", false, err
	}
	_ = conn.Close()
	release()
	return observed.Live, observed.Status, observed.Finished, nil
}

func (l verifiedControlLauncher) ObservedArgv(ctx context.Context, address string) ([]string, error) {
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, observed, release, err := l.target(opCtx, address)
	if err != nil {
		return nil, err
	}
	_ = conn.Close()
	release()
	return append([]string(nil), observed.Argv...), nil
}

func (l verifiedControlLauncher) ObservedSession(ctx context.Context, address string) (string, string, string, error) {
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, observed, release, err := l.target(opCtx, address)
	if err != nil {
		return "", "", "", err
	}
	_ = conn.Close()
	release()
	if observed.Workspace == "" || observed.Host == "" {
		return "", "", "", errors.New("hc readback does not match the verified launch")
	}
	return observed.Workspace, observed.Host, observed.Account, nil
}

func (l verifiedControlLauncher) Readback(ctx context.Context, address string) (terminalReadback, error) {
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, observed, release, err := l.target(opCtx, address)
	if err != nil {
		return terminalReadback{}, err
	}
	_ = conn.Close()
	release()
	return observed, nil
}

func (l verifiedControlLauncher) Send(ctx context.Context, address, text, guard string) error {
	params := map[string]any{"terminal": address, "text": text}
	switch guard {
	case "":
	case "idle":
		params["if"] = "idle"
	default:
		return errors.New("send refused: unknown guard")
	}
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, _, release, err := l.target(opCtx, address)
	if err != nil {
		return err
	}
	defer release()
	defer conn.Close()
	var result json.RawMessage
	return conn.Call(l.identity(), "terminal.send", params, &result)
}

func (l verifiedControlLauncher) Read(ctx context.Context, address string) (string, error) {
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, observed, release, err := l.controlTarget(opCtx, address)
	if err == nil && !qualifiedBoundWorker(l.intent, l.task.ID, address, observed) {
		err = errors.New("HC control target does not match the verified launch")
	}
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		if release != nil {
			release()
		}
		return "", err
	}
	defer release()
	defer conn.Close()
	var result json.RawMessage
	if err = conn.Call(l.identity(), "terminal.read", map[string]any{"terminal": address}, &result); err != nil {
		return "", err
	}
	return hcclient.ReadScreenText(string(result))
}

func (l verifiedControlLauncher) Keys(ctx context.Context, address string, keys []string) error {
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, _, release, err := l.target(opCtx, address)
	if err != nil {
		return err
	}
	defer release()
	defer conn.Close()
	var result json.RawMessage
	return conn.Call(l.identity(), "terminal.keys", map[string]any{"terminal": address, "keys": keys}, &result)
}

func (l verifiedControlLauncher) Interrupt(ctx context.Context, address string) (bool, error) {
	opCtx, cancel := l.host.boundedVerifiedControl(ctx)
	defer cancel()
	conn, _, release, err := l.target(opCtx, address)
	if err != nil {
		return false, err
	}
	defer release()
	defer conn.Close()
	var result json.RawMessage
	if err = conn.Call(l.identity(), "terminal.interrupt", map[string]any{"terminal": address}, &result); err != nil {
		return false, err
	}
	return hcclient.ParseInterrupt(string(result))
}
