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
	"time"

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

type productionLaunchAuthority struct {
	host *Host
}

func (v productionLaunchAuthority) VerifyLaunch(ctx context.Context, task store.WorkTask, core hcclient.CoreIdentity) (launchAuthority, error) {
	return v.verifyLaunchOn(ctx, task, core, "")
}

func (v productionLaunchAuthority) verifyLaunchOn(ctx context.Context, task store.WorkTask, core hcclient.CoreIdentity, boundSocket string) (launchAuthority, error) {
	if core.ID == "" || core.Generation != 1 {
		return launchAuthority{}, errors.New("launch authority has no verified HC core identity")
	}
	socket := boundSocket
	if socket == "" {
		var err error
		socket, err = canonicalHCSocket()
		if err != nil {
			return launchAuthority{}, err
		}
	}
	verifyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, err := hcclient.DialVerified(verifyCtx, socket, core)
	cancel()
	if err != nil {
		return launchAuthority{}, err
	}
	identity := conn.Identity()
	_ = conn.Close()
	if identity != core {
		return launchAuthority{}, errors.New("launch authority HC core identity changed")
	}
	machine, err := localMachineIdentity()
	if err != nil {
		return launchAuthority{}, err
	}
	selected, err := selectedMachineIdentity(task.Selection)
	if err != nil {
		return launchAuthority{}, err
	}
	if selected != "" && selected != machine {
		return launchAuthority{}, errors.New("selected machine does not match the local launch machine")
	}
	account, err := v.accountAuthority(task)
	if err != nil {
		return launchAuthority{}, err
	}
	if err = ctx.Err(); err != nil {
		return launchAuthority{}, err
	}
	return launchAuthority{Core: core, Host: machine, Account: account}, nil
}

func localMachineIdentity() (string, error) {
	name, err := os.Hostname()
	if err != nil {
		return "", err
	}
	if !validMachineIdentity(name) {
		return "", errors.New("local machine identity is unavailable")
	}
	return name, nil
}

func validMachineIdentity(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && !strings.ContainsAny(name, "/\x00\r\n") && strings.IndexFunc(name, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

func selectedMachineIdentity(selection *store.Selection) (string, error) {
	if selection == nil {
		return "", nil
	}
	var values []string
	add := func(value string) error {
		if value == "" {
			return errors.New("selected machine identity is empty")
		}
		if !validMachineIdentity(value) {
			return errors.New("selected machine is not a local machine identity")
		}
		for _, existing := range values {
			if existing == value {
				return nil
			}
		}
		values = append(values, value)
		return nil
	}
	if len(selection.Launch) > 0 && string(selection.Launch) != "{}" && string(selection.Launch) != "null" {
		var launch map[string]json.RawMessage
		if json.Unmarshal(selection.Launch, &launch) != nil {
			return "", errors.New("selected machine evidence is unreadable")
		}
		if raw, ok := launch["host"]; ok {
			var host string
			if json.Unmarshal(raw, &host) != nil {
				return "", errors.New("selected machine evidence is unreadable")
			}
			if err := add(host); err != nil {
				return "", err
			}
		}
	}
	if selection.AdmissionAttempt != "" {
		var attempt map[string]string
		if json.Unmarshal([]byte(selection.AdmissionAttempt), &attempt) != nil {
			return "", errors.New("selected machine evidence is unreadable")
		}
		for _, key := range []string{"host", "machine"} {
			if value, ok := attempt[key]; ok {
				if err := add(value); err != nil {
					return "", err
				}
			}
		}
	}
	if len(values) > 1 {
		return "", errors.New("selected machine evidence is inconsistent")
	}
	if len(values) == 0 {
		return "", nil
	}
	return values[0], nil
}

func (v productionLaunchAuthority) accountAuthority(task store.WorkTask) (string, error) {
	configured := uniqueStrings(v.host.accountEvidence)
	if len(configured) == 0 {
		return "", errors.New("account authority evidence is unavailable")
	}
	grantAccount, err := grantAccountAuthority(task)
	if err != nil {
		return "", err
	}
	selected, err := selectedAccountEvidence(task.Selection)
	if err != nil {
		return "", err
	}
	if len(selected) > 1 {
		return "", errors.New("task account evidence is ambiguous")
	}
	if grantAccount != "" {
		if !stringAllowed(configured, grantAccount) {
			return "", errors.New("task account is not configured as launch authority")
		}
		if len(selected) == 1 && selected[0] != grantAccount {
			return "", errors.New("task account evidence is inconsistent")
		}
		return grantAccount, nil
	}
	if len(selected) == 1 {
		if stringAllowed(configured, selected[0]) {
			return selected[0], nil
		}
		return "", errors.New("task account is not configured as launch authority")
	}
	if len(configured) == 1 {
		return configured[0], nil
	}
	return "", errors.New("task account evidence is ambiguous")
}

func uniqueStrings(values []string) []string {
	var result []string
	for _, value := range values {
		if value == "" || stringAllowed(result, value) {
			continue
		}
		result = append(result, value)
	}
	return result
}

func stringAllowed(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func selectedAccountEvidence(selection *store.Selection) ([]string, error) {
	if selection == nil || selection.AdmissionAttempt == "" {
		return nil, nil
	}
	var attempt map[string]json.RawMessage
	if json.Unmarshal([]byte(selection.AdmissionAttempt), &attempt) != nil {
		return nil, errors.New("selected account evidence is unreadable")
	}
	raw, ok := attempt["account"]
	if !ok {
		return nil, nil
	}
	var encoded string
	if json.Unmarshal(raw, &encoded) != nil {
		return nil, errors.New("selected account evidence is unreadable")
	}
	var values []string
	for _, item := range strings.Split(encoded, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, errors.New("selected account evidence is empty")
		}
		if !stringAllowed(values, item) {
			values = append(values, item)
		}
	}
	return values, nil
}

func grantAccountAuthority(task store.WorkTask) (string, error) {
	selection := task.Selection
	if selection == nil || !namedGrant(selection.Grant) {
		return "", nil
	}
	if selection.PolicyPath == "" {
		return "", errors.New("selected account authority is unreadable")
	}
	body, err := readBoundedPolicy(selection.PolicyPath)
	if err != nil {
		return "", errors.New("selected account authority is unreadable")
	}
	var policy struct {
		Grants map[string]struct {
			TaskID  string `json:"task_id"`
			Account string `json:"account_context"`
		} `json:"task_grants"`
	}
	if json.Unmarshal(body, &policy) != nil {
		return "", errors.New("selected account authority is unreadable")
	}
	grant, ok := policy.Grants[selection.Grant]
	if !ok || grant.TaskID != taskKey(task) {
		return "", errors.New("selected account authority does not match the task")
	}
	return grant.Account, nil
}

func (r realLauncher) core(ctx context.Context, expected hcclient.CoreIdentity) (*hcclient.VerifiedConn, error) {
	socket, err := canonicalHCSocket()
	if err != nil {
		return nil, err
	}
	return hcclient.DialVerified(ctx, socket, expected)
}

func canonicalHCSocket() (string, error) {
	socket, err := localHCSocket()
	if err != nil {
		return "", err
	}
	return canonicalSocketPath(socket)
}

func canonicalSocketPath(socket string) (string, error) {
	if socket == "" {
		return "", errors.New("HC socket is not bound")
	}
	absolute, err := filepath.Abs(socket)
	if err != nil {
		return "", err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(absolute); resolveErr == nil {
		return resolved, nil
	}
	if parent, parentErr := filepath.EvalSymlinks(filepath.Dir(absolute)); parentErr == nil {
		return filepath.Join(parent, filepath.Base(absolute)), nil
	}
	return absolute, nil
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

func (h *Host) verifyLaunchAuthority(ctx context.Context, task store.WorkTask, identity hcclient.CoreIdentity) (launchAuthority, error) {
	opCtx, cancel := h.boundedVerifiedControl(ctx)
	defer cancel()
	return h.launchAuthority.VerifyLaunch(opCtx, task, identity)
}

func (h *Host) qualifyLiveAuthority(ctx context.Context, task store.WorkTask, intent store.WorkIntent, observed terminalReadback) (terminalReadback, error) {
	if _, real := h.useLauncher().(realLauncher); !real {
		return observed, nil
	}
	if h.launchAuthority == nil || intent.OriginalHost == "" || intent.OriginalAccount == "" {
		return terminalReadback{}, errors.New("launch refused: current machine or account authority is unavailable")
	}
	opCtx, cancel := h.boundedVerifiedControl(ctx)
	defer cancel()
	identity := hcclient.CoreIdentity{ID: observed.CoreID, Generation: observed.CoreGeneration}
	var authority launchAuthority
	var err error
	if verifier, ok := h.launchAuthority.(productionLaunchAuthority); ok && observed.Socket != "" {
		authority, err = verifier.verifyLaunchOn(opCtx, task, identity, observed.Socket)
	} else {
		authority, err = h.launchAuthority.VerifyLaunch(opCtx, task, identity)
	}
	if err != nil || authority.Core != identity || identity.ID != intent.OriginalCoreID || identity.Generation != intent.OriginalCoreGeneration || authority.Host != intent.OriginalHost || authority.Account != intent.OriginalAccount {
		return terminalReadback{}, errors.New("launch refused: current machine or account authority is unavailable")
	}
	observed.Host = authority.Host
	observed.Account = authority.Account
	return observed, nil
}

func (h *Host) readbackForIntent(ctx context.Context, intent store.WorkIntent, address string) (terminalReadback, error) {
	opCtx, cancel := h.boundedVerifiedControl(ctx)
	defer cancel()
	launcher := h.useLauncher()
	if real, ok := launcher.(realLauncher); ok {
		return real.boundReadback(opCtx, intent, address)
	}
	return launcher.Readback(opCtx, address)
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
	return r.boundReadbackOn(conn, intent, address)
}

func (r realLauncher) boundReadbackOn(conn *hcclient.VerifiedConn, intent store.WorkIntent, address string) (terminalReadback, error) {
	identity := hcclient.CoreIdentity{ID: intent.OriginalCoreID, Generation: intent.OriginalCoreGeneration}
	if conn == nil || identity.ID == "" || identity.Generation != 1 || conn.Identity() != identity {
		return terminalReadback{}, errors.New("readback has no original core binding")
	}
	var result json.RawMessage
	if err := conn.Call(identity, "terminal.get", map[string]any{"terminal": address}, &result); err != nil {
		return terminalReadback{}, err
	}
	observed, err := parseTerminalReadback(string(result), address)
	if err != nil {
		return terminalReadback{}, err
	}
	observed.CoreID = identity.ID
	observed.CoreGeneration = identity.Generation
	observed.Socket = conn.Socket()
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
	labels := map[string]string{"sum_task": strconv.FormatInt(taskID, 10), "sum_attempt": strconv.FormatInt(intent.Ordinal, 10)}
	if spec.KnowledgeHandoff != "" {
		labels["sum_knowledge"] = spec.KnowledgeHandoff
	}
	params := map[string]any{"argv": spec.Argv, "cwd": spec.Cwd, "name": intent.Name, "no_notify": true, "labels": labels}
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
