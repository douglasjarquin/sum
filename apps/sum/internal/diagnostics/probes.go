package diagnostics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func runLocalCommand(ctx context.Context, path string, args ...string) CommandResult {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, path, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := CommandResult{Stdout: stdout.String(), Stderr: stderr.String(), Err: err, Timeout: probeCtx.Err() != nil}
	if err == nil {
		return result
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		result.Exit = exit.ExitCode()
		result.Err = nil
		return result
	}
	result.Exit = -1
	return result
}

func executableProbe(path string) (string, string) {
	if path == "" {
		return "unknown", "no executable configured"
	}
	resolved := path
	if !strings.ContainsRune(path, filepath.Separator) {
		found, err := exec.LookPath(path)
		if err != nil {
			return "unavailable", "executable is not on PATH"
		}
		resolved = found
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return "unavailable", err.Error()
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "unavailable", "path is not an executable regular file"
	}
	return "ok", resolved
}

func commandFailure(result CommandResult) (string, int) {
	exitCode := result.Exit
	if result.Timeout {
		if exitCode == 0 {
			exitCode = -1
		}
		return "timeout", exitCode
	}
	if result.Err != nil {
		if exitCode == 0 {
			exitCode = -1
		}
		return "exec_error", exitCode
	}
	if exitCode != 0 {
		evidence := strings.ToLower(result.Stdout + "\n" + result.Stderr)
		for _, marker := range []string{"unknown flag", "unsupported flag", "unrecognized option", "invalid option", "flag provided but not defined"} {
			if strings.Contains(evidence, marker) {
				return "unsupported_flag", exitCode
			}
		}
		return "exit_nonzero", exitCode
	}
	return "", exitCode
}

func checkHC(ctx context.Context, options Options) Check {
	details := map[string]any{}
	path, lookErr := exec.LookPath("hc")
	if lookErr != nil {
		return Check{Name: "hc", Status: StatusUnavailable, Summary: "hc executable is not on PATH", Action: "install hc or correct PATH; worker supervision cannot use HC without it", Details: details}
	}
	details["executable"] = path
	version := options.RunCommand(ctx, path, "--version")
	versionFailure, versionExit := commandFailure(version)
	details["exit_code"] = versionExit
	if versionFailure == "" {
		details["version_probe"] = "completed"
	} else {
		details["version_probe_error_kind"] = versionFailure
	}
	socket := os.Getenv("HC_SOCKET")
	if socket == "" {
		details["socket_probe"] = "not attempted"
		return Check{Name: "hc", Status: StatusUnknown, Summary: "hc exists, but HC_SOCKET is not configured for an isolated socket probe", Action: "set HC_SOCKET to the intended isolated HC socket when checking HC connectivity; sum doctor never probes the shared default session", Details: details}
	}
	details["socket"] = socket
	if info, err := os.Lstat(socket); err != nil || info.Mode()&os.ModeSocket == 0 {
		if err != nil {
			details["socket_error"] = err.Error()
		}
		return Check{Name: "hc", Status: StatusUnavailable, Summary: "configured HC socket is absent or is not a Unix socket", Details: details}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	conn, err := hcclient.DialVerified(probeCtx, socket, hcclient.CoreIdentity{})
	cancel()
	if err != nil {
		details["socket_error"] = err.Error()
		return Check{Name: "hc", Status: StatusUnavailable, Summary: "configured HC socket did not complete the read-only hello probe", Details: details}
	}
	identity := conn.Identity()
	_ = conn.Close()
	return Check{Name: "hc", Status: StatusOK, Summary: "hc executable and configured isolated socket are reachable", Details: details, CorrelationIDs: map[string]any{"hc_core_id": identity.ID, "hc_generation": identity.Generation}}
}

func checkExecutables(ctx context.Context, options Options, info store.Info) Check {
	entries := []map[string]any{}
	add := func(name, path, required string) {
		status, detail := executableProbe(path)
		entry := map[string]any{"name": name, "status": status, "required_for": required}
		if path != "" {
			entry["configured"] = path
		}
		if status == "ok" {
			entry["resolved"] = detail
		} else {
			entry["detail"] = detail
		}
		entries = append(entries, entry)
	}
	add("node", options.NodePath, "structured engine sidecar")
	helper := options.HelperCheckout
	if helper == "" {
		entries = append(entries, map[string]any{"name": "sum-route", "status": "unknown", "detail": "SUM_HELPER_CHECKOUT is not configured", "required_for": "worker route selection"})
		entries = append(entries, map[string]any{"name": "sum-judge", "status": "unknown", "detail": "SUM_HELPER_CHECKOUT is not configured", "required_for": "routine event screening and judgment"})
	} else {
		add("sum-route", filepath.Join(helper, "tools", "route", "target", "release", "sum-route"), "worker route selection")
		add("sum-judge", filepath.Join(helper, "tools", "judge", "target", "release", "sum-judge"), "routine event screening and judgment")
	}
	add("editor", os.Getenv("EDITOR"), "manual editing flows")
	if len(info.WorkerHarnesses) == 0 {
		entries = append(entries, map[string]any{"name": "worker-harness", "status": "unknown", "detail": "no worker harness is recorded in durable selections", "required_for": "worker launch"})
	}
	for _, harness := range info.WorkerHarnesses {
		add("worker-harness:"+harness.Harness, harness.Executable, "worker launch")
	}
	worst := StatusOK
	for _, entry := range entries {
		status := Status(entry["status"].(string))
		if statusRank(status) > statusRank(worst) {
			worst = status
		}
	}
	summary := "configured executables are present"
	action := ""
	if worst != StatusOK {
		summary = "one or more configured executables are missing or indeterminate"
		action = "install the missing executable or correct the recorded helper/worker configuration, then rerun sum doctor"
	}
	return Check{Name: "executables", Status: worst, Summary: summary, Action: action, Details: map[string]any{"entries": entries}}
}

// checkRouteInterpreter reports the interpreter the route resolver runs with and qualifies its version.
// A reachable host is authoritative because a supervised host does not share this shell's environment.
func checkRouteInterpreter(ctx context.Context, helper string, probe probeResponse) Check {
	details := map[string]any{"required_for": "worker route selection", "minimum_version": "3.11"}
	recordAction := "run sum host uninstall, then rerun sum host setup with " + route.PythonEnv + " set to an absolute Python 3.11+ interpreter; the setup shell's PATH is not inherited by the service"
	python := ""
	switch {
	case probe.reachable:
		details["source"] = "running host"
		report := probe.response.RouteInterpreter
		if report == nil {
			// Older hosts speak the same protocol version without this report, so its absence says nothing about the helper checkout.
			return Check{Name: "route_interpreter", Status: StatusUnknown, Summary: "the running host did not report its route resolver interpreter", Action: "restart the host so it runs this sum binary, then rerun sum doctor", Details: details}
		}
		if !report.HelperCheckout {
			return Check{Name: "route_interpreter", Status: StatusUnknown, Summary: "the running host has no SUM_HELPER_CHECKOUT, so it runs no route resolver", Details: details}
		}
		if report.Error != "" {
			details["detail"] = report.Error
			return Check{Name: "route_interpreter", Status: StatusUnavailable, Summary: "the running host cannot resolve a route resolver interpreter", Action: recordAction, Details: details}
		}
		python = report.Path
	case helper == "":
		details["source"] = "this environment"
		return Check{Name: "route_interpreter", Status: StatusUnknown, Summary: "SUM_HELPER_CHECKOUT is not configured, so no route resolver interpreter is used", Details: details}
	default:
		details["source"] = "this environment"
		recordAction = "set " + route.PythonEnv + " to an absolute Python 3.11+ interpreter or put one first on PATH; a supervised service uses the interpreter recorded by sum host setup"
		resolved, err := route.ResolvePython()
		if err != nil {
			details["detail"] = err.Error()
			return Check{Name: "route_interpreter", Status: StatusUnavailable, Summary: "no route resolver interpreter is available", Action: recordAction, Details: details}
		}
		python = resolved
	}
	details["configured"] = python
	found, err := route.QualifyPython(ctx, python)
	if found.Version != "" {
		details["executable"] = found.Path
		details["version"] = found.Version
	}
	if err != nil {
		details["detail"] = err.Error()
		if found.Version != "" {
			return Check{Name: "route_interpreter", Status: StatusIncompatible, Summary: fmt.Sprintf("route resolver interpreter %s is Python %s; 3.11 or newer is required", found.Path, found.Version), Action: recordAction, Details: details}
		}
		return Check{Name: "route_interpreter", Status: StatusUnavailable, Summary: fmt.Sprintf("route resolver interpreter %s did not report a usable version", python), Action: recordAction, Details: details}
	}
	return Check{Name: "route_interpreter", Status: StatusOK, Summary: fmt.Sprintf("route resolver interpreter %s is Python %s (%s)", found.Path, found.Version, details["source"]), Details: details}
}

func ownedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

func checkEngine(ctx context.Context, options Options) Check {
	_ = ctx
	details := map[string]any{"node": options.NodePath, "sidecar": options.SidecarDir, "profile": options.EngineDir, "credential_contents_read": false}
	missing := []string{}
	for _, name := range []string{"main.ts", "policy.ts", "history.ts", "outcome.ts", "events.ts", "login.ts", "login-io.ts", "package.json", "package-lock.json"} {
		if _, err := os.Lstat(filepath.Join(options.SidecarDir, name)); err != nil {
			missing = append(missing, name)
		}
	}
	for _, module := range []string{"@earendil-works/pi-agent-core", "@earendil-works/pi-ai", "@earendil-works/pi-coding-agent", "typebox"} {
		modulePath := filepath.Join(options.SidecarDir, "node_modules", filepath.FromSlash(module))
		if info, err := os.Lstat(modulePath); err != nil || !info.IsDir() {
			missing = append(missing, "node_modules/"+module)
		}
	}
	if len(missing) != 0 {
		details["missing_sidecar_files"] = missing
		return Check{Name: "structured_engine", Status: StatusUnavailable, Summary: "structured engine sidecar bundle is incomplete", Action: "rebuild or reinstall the sum release bundle; no model was invoked", Details: details}
	}
	if status, detail := executableProbe(options.NodePath); status != "ok" {
		details["node_error"] = detail
		return Check{Name: "structured_engine", Status: StatusUnavailable, Summary: "structured engine node runtime is unavailable", Action: "rebuild or reinstall the sum release bundle; no model was invoked", Details: details}
	}
	profileInfo, err := os.Lstat(options.EngineDir)
	if err != nil {
		return Check{Name: "structured_engine", Status: StatusReauthRequired, Summary: "structured engine is not signed in", Action: "run sum engine login when you intend to use the optional engine; diagnostics did not invoke a model", Details: details}
	}
	if !profileInfo.IsDir() || profileInfo.Mode().Perm() != 0700 || !ownedByCurrentUser(profileInfo) {
		return Check{Name: "structured_engine", Status: StatusLocked, Summary: "structured engine profile is not an owner-only private directory", Action: "repair ownership and mode 0700 before signing in again", Details: details}
	}
	authPath := filepath.Join(options.EngineDir, "auth.json")
	authInfo, err := os.Lstat(authPath)
	if err != nil {
		return Check{Name: "structured_engine", Status: StatusReauthRequired, Summary: "structured engine credential is unavailable", Action: "run sum engine login; diagnostics did not read credential contents or invoke a model", Details: details}
	}
	if !authInfo.Mode().IsRegular() || authInfo.Mode().Perm()&0077 != 0 || !ownedByCurrentUser(authInfo) {
		return Check{Name: "structured_engine", Status: StatusLocked, Summary: "structured engine credential file is not owner-only", Action: "repair ownership/mode or sign in again; diagnostics did not read credential contents", Details: details}
	}
	modelPath := filepath.Join(options.EngineDir, "model")
	modelInfo, err := os.Lstat(modelPath)
	if err != nil {
		return Check{Name: "structured_engine", Status: StatusDegraded, Summary: "structured engine credential exists but the pinned model file is missing", Action: "run sum engine login [MODEL] again", Details: details}
	}
	if !modelInfo.Mode().IsRegular() || modelInfo.Mode().Perm()&0077 != 0 || !ownedByCurrentUser(modelInfo) {
		return Check{Name: "structured_engine", Status: StatusLocked, Summary: "structured engine model file is not an owner-only regular file", Action: "repair ownership/mode or sign in again; diagnostics did not follow a model symlink", Details: details}
	}
	modelBody, err := os.ReadFile(modelPath)
	if err != nil {
		return Check{Name: "structured_engine", Status: StatusDegraded, Summary: "structured engine pinned model file could not be read", Action: "run sum engine login [MODEL] again", Details: details}
	}
	details["model"] = strings.TrimSpace(string(modelBody))
	return Check{Name: "structured_engine", Status: StatusOK, Summary: "structured engine files and owner-only credential are present; credential validity was not probed because diagnostics are model-free", Details: details}
}

func custodyState(ctx context.Context, runtimeDir, connectionID, accountEpoch string) (string, string) {
	dir := filepath.Join(runtimeDir, "custody")
	info, err := os.Lstat(dir)
	if err != nil {
		return auth.StateUnavailable, "custody directory does not exist on this host"
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return auth.StateLocked, "custody directory is not owner-only"
	}
	custody, err := auth.OpenFileCustody(dir)
	if err != nil {
		return auth.StateLocked, err.Error()
	}
	state := custody.State(ctx, auth.CredentialKey(connectionID, accountEpoch))
	return state, ""
}

func connectionCheckStatus(state string) Status {
	switch state {
	case auth.StateReady, store.ConnectionActive:
		return StatusOK
	case auth.StateLocked:
		return StatusLocked
	case auth.StateReauthRequired:
		return StatusReauthRequired
	case auth.StateUnavailable:
		return StatusUnavailable
	case auth.StateExpired, auth.StateUnverified, store.ConnectionPaused:
		return StatusDegraded
	default:
		return StatusUnknown
	}
}

func checkConnections(runtimeDir string, info store.Info, inspectErr error) Check {
	details := map[string]any{}
	if !info.Exists {
		return Check{Name: "connections", Status: StatusUnknown, Summary: "connections cannot be inspected because the host database does not exist", Details: details}
	}
	if inspectErr != nil || info.UserVersion < store.SchemaVersion {
		return Check{Name: "connections", Status: StatusUnknown, Summary: "connections cannot be inspected until the store schema is supported and current", Details: details}
	}
	entries := []map[string]any{}
	worst := StatusOK
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, connection := range info.Connections {
		state, stateDetail := custodyState(ctx, runtimeDir, connection.ConnectionID, connection.AccountEpoch)
		healthState, healthReason := auth.ReportedHealth(connection.HealthState, connection.HealthReason, state)
		entry := map[string]any{
			"connection_id":     connection.ConnectionID,
			"account_epoch":     connection.AccountEpoch,
			"provider":          connection.Provider,
			"connection_status": connection.Status,
			"health_state":      healthState,
			"custody_state":     state,
		}
		if healthReason != "" {
			entry["health_reason"] = healthReason
		}
		if stateDetail != "" {
			entry["custody_detail"] = stateDetail
		}
		entries = append(entries, entry)
		for _, candidate := range []Status{connectionCheckStatus(state), connectionCheckStatus(connection.Status)} {
			if statusRank(candidate) > statusRank(worst) {
				worst = candidate
			}
		}
	}
	details["connections"] = entries
	details["uncertain_action_intents"] = info.UncertainActions
	details["pending_provider_questions"] = info.PendingQuestions
	details["waiting_recovery_runs"] = info.RecoveryRuns
	details["continuity_gap_count"] = info.ContinuityGapCount
	details["continuity_gaps"] = info.ContinuityGaps
	correlation := map[string]any{
		"spaces":            info.Spaces,
		"uncertain_actions": info.UncertainActions,
		"questions":         info.PendingQuestions,
		"recovery_runs":     info.RecoveryRuns,
		"continuity_gaps":   info.ContinuityGaps,
	}
	if len(entries) == 0 {
		return Check{Name: "connections", Status: StatusUnknown, Summary: "no provider connections are registered", Details: details, CorrelationIDs: correlation}
	}
	if len(info.UncertainActions) != 0 || len(info.PendingQuestions) != 0 || len(info.RecoveryRuns) != 0 || info.ContinuityGapCount != 0 {
		if statusRank(StatusDegraded) > statusRank(worst) {
			worst = StatusDegraded
		}
	}
	summary := "registered connections and credential custody are ready"
	action := ""
	if worst != StatusOK {
		summary = "connections or credential custody require attention"
		action = "inspect the listed correlation IDs; run sum connections oauth refresh CONNECTION_ID to retry an expired, unverified, or unavailable credential, reauthenticate only the affected connection with sum connections oauth start, or settle the pending recovery state"
	}
	return Check{Name: "connections", Status: worst, Summary: summary, Action: action, Details: details, CorrelationIDs: correlation}
}

func checkRemainder(ctx context.Context, options Options) Check {
	details := map[string]any{"linux_packaged_release_boundary": "the Linux packaged-release qualification remains a separate upstream remainder issue #78 lane; this probe never infers zero or unlimited quota"}
	path := options.RemainderBin
	if filepath.IsAbs(path) {
		details["source"] = "SUM_REMAINDER_BIN"
	} else {
		found, err := exec.LookPath("remainder")
		if err != nil {
			return Check{Name: "remainder", Status: StatusUnavailable, Summary: "remainder executable is not on PATH", Action: "install remainder or correct PATH; quota state remains unknown rather than zero or unlimited", Details: details}
		}
		path = found
		details["source"] = "PATH"
	}
	details["executable"] = path
	result := options.RunCommand(ctx, path, "--format", "json-v2", "--cache", "only", "--freshness", "any", "--all")
	failure, exitCode := commandFailure(result)
	details["exit_code"] = exitCode
	if failure != "" {
		details["probe_error_kind"] = failure
		if failure == "unsupported_flag" {
			return Check{Name: "remainder", Status: StatusIncompatible, Summary: "remainder does not accept the JSON-v2 contract probe arguments", Action: "upgrade remainder to the JSON-v2 contract or remove it from configured lanes", Details: details}
		}
		return Check{Name: "remainder", Status: StatusUnknown, Summary: "remainder JSON-v2 contract probe did not complete successfully", Details: details}
	}
	text := strings.TrimSpace(result.Stdout)
	if text == "" {
		details["probe_error_kind"] = "empty_output"
		return Check{Name: "remainder", Status: StatusUnknown, Summary: "remainder cache-only probe produced no JSON evidence", Details: details}
	}
	var envelope struct {
		SchemaVersion string `json:"schema_version"`
		Outcome       string `json:"outcome"`
		Observations  []any  `json:"observations"`
	}
	if jsonErr := json.Unmarshal([]byte(text), &envelope); jsonErr != nil {
		details["probe_error_kind"] = "invalid_json"
		return Check{Name: "remainder", Status: StatusIncompatible, Summary: "remainder output is not JSON", Action: "upgrade remainder to the JSON-v2 contract or remove it from configured lanes", Details: details}
	}
	details["observation_count"] = len(envelope.Observations)
	if envelope.SchemaVersion != "v2" {
		details["probe_error_kind"] = "unsupported_schema"
		return Check{Name: "remainder", Status: StatusIncompatible, Summary: "remainder output does not use the JSON-v2 envelope", Action: "upgrade remainder; quota state remains unknown rather than zero or unlimited", Details: details}
	}
	details["schema_version"] = "v2"
	switch envelope.Outcome {
	case "complete":
		details["outcome"] = envelope.Outcome
		return Check{Name: "remainder", Status: StatusOK, Summary: "remainder exposes complete JSON-v2 evidence through a cache-only local probe", Details: details}
	case "partial":
		details["outcome"] = envelope.Outcome
		return Check{Name: "remainder", Status: StatusDegraded, Summary: "remainder exposes only partial JSON-v2 evidence through the local cache", Details: details}
	case "unavailable":
		details["outcome"] = envelope.Outcome
		return Check{Name: "remainder", Status: StatusUnavailable, Summary: "remainder JSON-v2 evidence is unavailable in the local cache", Details: details}
	default:
		details["probe_error_kind"] = "unknown_outcome"
		return Check{Name: "remainder", Status: StatusUnknown, Summary: "remainder JSON-v2 envelope has an unknown outcome; quota state remains unknown rather than zero or unlimited", Details: details}
	}
}

// checkRemainderSelection reports whether host worker selection, including
// Thread delegation and routine synthesis admission, collects live usage
// evidence. It inspects file metadata only and never runs Remainder.
func checkRemainderSelection(options Options) Check {
	const name = "remainder_selection"
	details := map[string]any{"setting": "SUM_REMAINDER_BIN", "providers": []string{"codex", "grok", "devin"}, "collection": "bounded one-shot sum-route --remainder-live for approved launch contexts only", "credential_contents_read": false}
	path := options.RemainderBin
	if path == "" {
		return Check{Name: name, Status: StatusUnknown, Summary: "host selection collects no Remainder usage evidence, so Thread delegation and routine synthesis show usage as unknown", Action: "set SUM_REMAINDER_BIN to the absolute Remainder executable before sum host run or sum host setup", Details: details}
	}
	details["executable"] = path
	if !filepath.IsAbs(path) {
		return Check{Name: name, Status: StatusIncompatible, Summary: "SUM_REMAINDER_BIN is not an absolute path, so host selection refuses instead of searching PATH", Action: "set SUM_REMAINDER_BIN to the absolute Remainder executable, then restart the host or rerun sum host setup", Details: details}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return Check{Name: name, Status: StatusUnavailable, Summary: "the configured Remainder executable is missing or not executable, so collected usage evidence stays unknown rather than zero or unlimited", Action: "install Remainder at SUM_REMAINDER_BIN or correct the setting, then restart the host or rerun sum host setup", Details: details}
	}
	return Check{Name: name, Status: StatusOK, Summary: "host selection collects bounded live Remainder evidence for approved launch contexts; a meter failure stays unknown evidence", Details: details}
}

func RedactString(value string) string {
	return redact.String(value)
}

func redactValue(value any) any {
	return redact.Value(value)
}

func redactCheck(check *Check) {
	check.Summary = RedactString(check.Summary)
	check.Action = RedactString(check.Action)
	if check.Details != nil {
		check.Details = redactValue(check.Details).(map[string]any)
	}
	if check.CorrelationIDs != nil {
		check.CorrelationIDs = redactValue(check.CorrelationIDs).(map[string]any)
	}
}

func redactedJSONForTest(report Report) string {
	body, err := marshalReport(report)
	if err != nil {
		return fmt.Sprintf("marshal error: %v", err)
	}
	return string(body)
}
