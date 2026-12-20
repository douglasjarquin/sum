// Package diagnostics produces model-free local operational health reports.
package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/service"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type Status string

const (
	StatusOK             Status = "ok"
	StatusDegraded       Status = "degraded"
	StatusUnavailable    Status = "unavailable"
	StatusLocked         Status = "locked"
	StatusReauthRequired Status = "reauth_required"
	StatusUnknown        Status = "unknown"
	StatusIncompatible   Status = "incompatible"
)

type Check struct {
	Name           string         `json:"name"`
	Status         Status         `json:"status"`
	Summary        string         `json:"summary"`
	Action         string         `json:"action,omitempty"`
	Details        map[string]any `json:"details,omitempty"`
	CorrelationIDs map[string]any `json:"correlation_ids,omitempty"`
}

type Report struct {
	Schema           string    `json:"schema"`
	GeneratedAt      time.Time `json:"generated_at"`
	Version          string    `json:"version"`
	Commit           string    `json:"commit"`
	Platform         string    `json:"platform"`
	StateDir         string    `json:"state_dir"`
	RuntimeDir       string    `json:"runtime_dir"`
	Overall          Status    `json:"overall"`
	Checks           []Check   `json:"checks"`
	ModelInvocations int       `json:"model_invocations"`
	NetworkPolicy    string    `json:"network_policy"`
	Redaction        string    `json:"redaction"`
}

type CommandResult struct {
	Stdout  string
	Stderr  string
	Exit    int
	Err     error
	Timeout bool
}

type CommandRunner func(ctx context.Context, path string, args ...string) CommandResult

type Options struct {
	BaseDir        string
	RuntimeDir     string
	EngineDir      string
	NodePath       string
	SidecarDir     string
	HelperCheckout string
	RemainderBin   string
	Now            func() time.Time
	RunCommand     CommandRunner
}

type probeResponse struct {
	response  protocol.Response
	reachable bool
	err       error
}

func Run(ctx context.Context, options Options) (Report, error) {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.RunCommand == nil {
		options.RunCommand = runLocalCommand
	}
	if options.BaseDir == "" {
		base, err := service.StateDir()
		if err != nil {
			return Report{}, err
		}
		options.BaseDir = base
	}
	if options.RuntimeDir == "" {
		options.RuntimeDir = filepath.Join(options.BaseDir, "sum", "runtime")
	}
	if options.EngineDir == "" {
		options.EngineDir = filepath.Join(options.BaseDir, "sum", "engine")
	}
	if options.NodePath == "" || options.SidecarDir == "" {
		node, sidecar, err := installedRuntimeFiles()
		if err == nil {
			if options.NodePath == "" {
				options.NodePath = node
			}
			if options.SidecarDir == "" {
				options.SidecarDir = sidecar
			}
		}
	}
	if options.HelperCheckout == "" {
		options.HelperCheckout = os.Getenv("SUM_HELPER_CHECKOUT")
	}
	if options.RemainderBin == "" {
		options.RemainderBin = strings.TrimSpace(os.Getenv("SUM_REMAINDER_BIN"))
	}
	socket := filepath.Join(options.RuntimeDir, "host.sock")
	probe := probeHost(ctx, socket)
	storeInfo, storeErr := store.Inspect(ctx, filepath.Join(options.RuntimeDir, "state.sqlite"))
	report := Report{
		Schema:           "sum-doctor-v1",
		GeneratedAt:      options.Now().UTC(),
		Version:          buildinfo.Version,
		Commit:           buildinfo.Commit,
		Platform:         runtime.GOOS + "/" + runtime.GOARCH,
		StateDir:         options.BaseDir,
		RuntimeDir:       options.RuntimeDir,
		ModelInvocations: 0,
		NetworkPolicy:    "local unix sockets and local executable probes only; no model or external provider invocation",
		Redaction:        "credential values are never read into this report; token-like fields are pattern-redacted before output",
	}
	report.Checks = []Check{
		checkHostSupervisor(socket, probe),
		checkProtocol(socket, probe),
		checkStore(storeInfo, storeErr),
		checkHC(ctx, options),
		checkExecutables(ctx, options, storeInfo),
		checkRouteInterpreter(ctx, options.HelperCheckout, probe),
		checkEngine(ctx, options),
		checkConnections(options.RuntimeDir, storeInfo, storeErr),
		checkRemainder(ctx, options),
		checkRemainderSelection(options),
	}
	for index := range report.Checks {
		redactCheck(&report.Checks[index])
	}
	redactReport(&report)
	report.Overall = overallStatus(report.Checks)
	return report, nil
}

func overallStatus(checks []Check) Status {
	overall := StatusOK
	for _, check := range checks {
		if statusRank(check.Status) > statusRank(overall) {
			overall = check.Status
		}
	}
	return overall
}

func statusRank(status Status) int {
	switch status {
	case StatusIncompatible:
		return 7
	case StatusLocked:
		return 6
	case StatusReauthRequired:
		return 5
	case StatusUnavailable:
		return 4
	case StatusUnknown:
		return 3
	case StatusDegraded:
		return 2
	default:
		return 1
	}
}

func probeHost(ctx context.Context, socket string) probeResponse {
	probeCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	response, err := protocol.Call(probeCtx, socket, protocol.Request{Command: "status"})
	if err == nil {
		return probeResponse{response: response, reachable: true}
	}
	return probeResponse{response: response, err: err}
}

func checkHostSupervisor(socket string, probe probeResponse) Check {
	supervisor, supervisorErr := service.Status()
	details := map[string]any{"socket": socket, "host_reachable": probe.reachable}
	if supervisorErr == nil {
		details["supervisor"] = supervisor
	} else {
		details["supervisor_error"] = supervisorErr.Error()
	}
	if probe.reachable {
		details["host_pid"] = probe.response.HostPID
		details["host_started_at"] = probe.response.HostStartedAt
		if probe.response.HostStartedAt > 0 {
			details["host_uptime_seconds"] = time.Since(time.UnixMilli(probe.response.HostStartedAt)).Seconds()
		}
	}
	status := StatusUnavailable
	summary := "host socket is unreachable"
	action := "run sum host run for direct operation or sum host setup/start for supervised operation"
	if probe.reachable {
		status = StatusOK
		summary = "host socket is reachable"
		action = ""
	}
	if supervisorErr == nil && supervisor.Configured && !supervisor.Running && !probe.reachable {
		status = StatusDegraded
		summary = "supervisor is configured but neither it nor a foreground host is serving the socket"
	}
	return Check{Name: "host_supervisor", Status: status, Summary: summary, Action: action, Details: details}
}

func checkProtocol(socket string, probe probeResponse) Check {
	details := map[string]any{"client_version": protocol.Version, "socket": socket}
	if !probe.reachable {
		if probe.err != nil {
			details["error"] = probe.err.Error()
		}
		if probe.response.Version != 0 && probe.response.Version != protocol.Version {
			details["host_version"] = probe.response.Version
			return Check{Name: "protocol", Status: StatusIncompatible, Summary: fmt.Sprintf("host protocol version %d is incompatible with client version %d", probe.response.Version, protocol.Version), Action: "upgrade or rebuild the sum host and client together", Details: details}
		}
		return Check{Name: "protocol", Status: StatusUnavailable, Summary: "protocol compatibility cannot be checked because the host is unreachable", Action: "start the host, then rerun sum doctor", Details: details}
	}
	details["host_version"] = probe.response.Version
	if probe.response.Version != protocol.Version {
		return Check{Name: "protocol", Status: StatusIncompatible, Summary: fmt.Sprintf("host protocol version %d is incompatible with client version %d", probe.response.Version, protocol.Version), Action: "upgrade or rebuild the sum host and client together", Details: details}
	}
	return Check{Name: "protocol", Status: StatusOK, Summary: fmt.Sprintf("host and client protocol versions match at v%d", protocol.Version), Details: details}
}

func checkStore(info store.Info, inspectErr error) Check {
	details := map[string]any{"path": info.Path, "supported_version": store.SchemaVersion}
	if !info.Exists {
		return Check{Name: "store", Status: StatusUnavailable, Summary: "host database does not exist yet", Action: "start the host once to create state.sqlite or restore a validated backup", Details: details}
	}
	if inspectErr != nil {
		details["error"] = inspectErr.Error()
		if strings.Contains(inspectErr.Error(), "unsupported database version") {
			details["user_version"] = info.UserVersion
			return Check{Name: "store", Status: StatusIncompatible, Summary: inspectErr.Error(), Action: "upgrade sum before opening or restoring this database; do not copy or mutate it with this binary", Details: details}
		}
		return Check{Name: "store", Status: StatusUnknown, Summary: "store inspection failed without mutating the database", Details: details}
	}
	details["user_version"] = info.UserVersion
	details["integrity"] = info.Integrity
	if info.UserVersion == 0 {
		return Check{Name: "store", Status: StatusUnknown, Summary: "database file exists but has no recognized sum schema version", Action: "stop the host and restore a validated backup or move the unrecognized database aside before starting fresh", Details: details}
	}
	details["space_count"] = info.SpaceCount
	details["active_task_count"] = info.ActiveTaskCount
	details["active_routine_count"] = info.ActiveRoutineCount
	details["uncertain_attempt_count"] = info.UncertainAttemptCount
	details["uncertain_action_intent_count"] = info.UncertainIntentCount
	details["pending_provider_question_count"] = info.PendingQuestionCount
	details["waiting_recovery_run_count"] = info.RecoveryRunCount
	if info.UserVersion < store.SchemaVersion {
		return Check{Name: "store", Status: StatusDegraded, Summary: fmt.Sprintf("database schema v%d is older than supported v%d and requires migration", info.UserVersion, store.SchemaVersion), Action: "start the host with the current binary to migrate after making a backup", Details: details}
	}
	if info.Integrity != "ok" {
		return Check{Name: "store", Status: StatusDegraded, Summary: "database integrity check did not return ok", Action: "stop the host and restore a validated backup before continuing", Details: details}
	}
	if info.UncertainAttemptCount != 0 || info.UncertainIntentCount != 0 || info.PendingQuestionCount != 0 || info.RecoveryRunCount != 0 {
		return Check{Name: "store", Status: StatusDegraded, Summary: "store is readable but contains reconciliation or continuity work", Details: details, CorrelationIDs: storeCorrelations(info)}
	}
	return Check{Name: "store", Status: StatusOK, Summary: "database is readable, integral, and at the supported schema version", Details: details}
}

func storeCorrelations(info store.Info) map[string]any {
	return map[string]any{
		"spaces":             info.Spaces,
		"worker_intent_rows": info.ActiveWorkerIntentRows,
		"action_intent_ids":  info.UncertainActionIDs,
		"question_ids":       info.PendingQuestionIDs,
		"run_ids":            info.RecoveryRunIDs,
	}
}

func installedRuntimeFiles() (node, sidecar string, err error) {
	executable, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return "", "", err
	}
	root := filepath.Dir(executable)
	return filepath.Join(root, "node"), filepath.Join(root, "sidecar"), nil
}

func redactReport(report *Report) {
	report.Version = RedactString(report.Version)
	report.Commit = RedactString(report.Commit)
	report.Platform = RedactString(report.Platform)
	report.StateDir = RedactString(report.StateDir)
	report.RuntimeDir = RedactString(report.RuntimeDir)
	report.NetworkPolicy = RedactString(report.NetworkPolicy)
	report.Redaction = RedactString(report.Redaction)
}

func marshalReport(report Report) ([]byte, error) {
	body, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func JSON(report Report) ([]byte, error) { return marshalReport(report) }

func Text(report Report) string {
	var out strings.Builder
	fmt.Fprintf(&out, "sum doctor: overall=%s schema=%s version=%s commit=%s\n", report.Overall, report.Schema, report.Version, report.Commit)
	for _, check := range report.Checks {
		fmt.Fprintf(&out, "[%s] %s: %s\n", check.Status, check.Name, check.Summary)
		if check.Action != "" {
			fmt.Fprintf(&out, "  action: %s\n", check.Action)
		}
		if len(check.CorrelationIDs) != 0 {
			if encoded, err := json.Marshal(check.CorrelationIDs); err == nil {
				fmt.Fprintf(&out, "  correlation_ids: %s\n", encoded)
			}
		}
	}
	fmt.Fprintf(&out, "model invocations: %d; network policy: %s\n", report.ModelInvocations, report.NetworkPolicy)
	return out.String()
}

func WriteExport(report Report, path string) error {
	if path == "" || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return errors.New("diagnostic export path is required without control characters")
	}
	body, err := marshalReport(report)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("diagnostic export path must not be a symlink")
		}
		if !info.Mode().IsRegular() {
			return errors.New("diagnostic export path must be a regular file or must not exist")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".sum-doctor-")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if _, err = temp.Write(body); err != nil {
		temp.Close()
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tempName, 0600); err != nil {
		return err
	}
	return os.Rename(tempName, path)
}
