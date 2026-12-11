package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"github.com/pelletier/go-toml/v2"
)

type launchAuthority struct {
	Core    hcclient.CoreIdentity
	Host    string
	Account string
}

type launchAuthorityVerifier interface {
	VerifyLaunch(context.Context, store.WorkTask, hcclient.CoreIdentity) (launchAuthority, error)
}

func (r realLauncher) core(ctx context.Context, expected hcclient.CoreIdentity) (*hcclient.VerifiedConn, error) {
	socket, err := localHCSocket()
	if err != nil {
		return nil, err
	}
	return hcclient.DialVerified(ctx, socket, expected)
}

func localHCSocket() (string, error) {
	if path := os.Getenv("HC_SOCKET"); path != "" {
		return path, nil
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = "/"
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	config, err := os.ReadFile(filepath.Join(configHome, "herdr-core", "config.toml"))
	if err == nil {
		var values struct {
			Socket         *string  `toml:"socket"`
			Shell          []string `toml:"shell"`
			DetachKey      *string  `toml:"detach_key"`
			WaitTimeout    *float64 `toml:"wait_timeout"`
			Notes          *bool    `toml:"notes"`
			NotesQuiet     *float64 `toml:"notes_quiet"`
			Headless       *string  `toml:"headless"`
			HistoryMB      *float64 `toml:"history_mb"`
			MachineTimeout *float64 `toml:"machine_timeout"`
		}
		if err = toml.Unmarshal(config, &values); err != nil {
			return "", errors.New("HC configuration is invalid")
		}
		if values.Socket != nil {
			return *values.Socket, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	session := strings.TrimSpace(os.Getenv("HC_SESSION"))
	if session == "" {
		session = "default"
	}
	if session == "." || session == ".." || strings.ContainsAny(session, `/\:*?"<>|`) || strings.IndexFunc(session, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return "", errors.New("invalid HC session")
	}
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		stateHome = filepath.Join(home, ".local", "state")
	}
	state := filepath.Join(stateHome, "herdr-core", session)
	run := os.Getenv("XDG_RUNTIME_DIR")
	if run == "" {
		candidate := filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
		if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
			run = candidate
		}
	}
	if run != "" {
		return filepath.Join(run, "herdr-core", session+".sock"), nil
	}
	return filepath.Join(state, session+".sock"), nil
}

func (h *Host) qualifyLiveAuthority(ctx context.Context, task store.WorkTask, intent store.WorkIntent, observed terminalReadback) (terminalReadback, error) {
	if _, real := h.useLauncher().(realLauncher); !real {
		return observed, nil
	}
	if h.launchAuthority == nil || intent.OriginalHost == "" || intent.OriginalAccount == "" {
		return terminalReadback{}, errors.New("launch refused: current machine or account authority is unavailable")
	}
	identity := hcclient.CoreIdentity{ID: observed.CoreID, Generation: observed.CoreGeneration}
	authority, err := h.launchAuthority.VerifyLaunch(ctx, task, identity)
	if err != nil || authority.Core != identity || identity.ID != intent.OriginalCoreID || identity.Generation != intent.OriginalCoreGeneration || authority.Host != intent.OriginalHost || authority.Account != intent.OriginalAccount {
		return terminalReadback{}, errors.New("launch refused: current machine or account authority is unavailable")
	}
	observed.Host = authority.Host
	observed.Account = authority.Account
	return observed, nil
}

func (h *Host) readbackForIntent(ctx context.Context, intent store.WorkIntent, address string) (terminalReadback, error) {
	launcher := h.useLauncher()
	if real, ok := launcher.(realLauncher); ok {
		return real.boundReadback(ctx, intent, address)
	}
	return launcher.Readback(ctx, address)
}

func (r realLauncher) boundReadback(ctx context.Context, intent store.WorkIntent, address string) (terminalReadback, error) {
	identity := hcclient.CoreIdentity{ID: intent.OriginalCoreID, Generation: intent.OriginalCoreGeneration}
	if identity.ID == "" || identity.Generation != 1 {
		return terminalReadback{}, errors.New("readback has no original core binding")
	}
	conn, err := r.core(ctx, identity)
	if err != nil {
		return terminalReadback{}, err
	}
	defer conn.Close()
	var result json.RawMessage
	if err = conn.Call(identity, "terminal.get", map[string]any{"terminal": address}, &result); err != nil {
		return terminalReadback{}, err
	}
	observed, err := parseTerminalReadback(string(result), address)
	if err != nil {
		return terminalReadback{}, err
	}
	observed.CoreID = identity.ID
	observed.CoreGeneration = identity.Generation
	return observed, nil
}

func (r realLauncher) boundLaunch(ctx context.Context, spec store.LaunchSpec, intent store.WorkIntent, taskID int64) (store.LaunchRecord, error) {
	identity := hcclient.CoreIdentity{ID: intent.OriginalCoreID, Generation: intent.OriginalCoreGeneration}
	if identity.ID == "" || identity.Generation != 1 {
		return store.LaunchRecord{}, fmt.Errorf("%w: launch has no original core binding", hcclient.ErrNotSubmitted)
	}
	conn, err := r.core(ctx, identity)
	if err != nil {
		return store.LaunchRecord{}, fmt.Errorf("%w: %v", hcclient.ErrNotSubmitted, err)
	}
	defer conn.Close()
	params := map[string]any{"argv": spec.Argv, "cwd": spec.Cwd, "name": intent.Name, "no_notify": true, "labels": map[string]string{"sum_task": strconv.FormatInt(taskID, 10), "sum_attempt": strconv.FormatInt(intent.Ordinal, 10)}}
	switch spec.Parentage {
	case "no_parent":
		params["no_parent"] = true
	case "qualified_parent", "outlive_parent":
		if spec.ParentAddress == "" || strings.Contains(spec.ParentAddress, "/") {
			return store.LaunchRecord{}, fmt.Errorf("%w: remote or missing parent is not bound", hcclient.ErrNotSubmitted)
		}
		params["parent"] = spec.ParentAddress
		params["outlive_parent"] = spec.Parentage == "outlive_parent"
	default:
		return store.LaunchRecord{}, fmt.Errorf("%w: %v", hcclient.ErrNotSubmitted, store.ErrLaunchRefused)
	}
	var result json.RawMessage
	if err = conn.Call(identity, "terminal.run", params, &result); err != nil {
		return store.LaunchRecord{}, err
	}
	parsed := hcclient.ClassifyRun(0, string(result), "")
	if strings.Contains(parsed.Address, "/") {
		return store.LaunchRecord{}, errors.New("remote launch address is not bound")
	}
	return store.LaunchRecord{Kind: parsed.Kind, Address: parsed.Address, FirstSent: parsed.FirstSent}, nil
}
