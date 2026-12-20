package route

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
	"time"
)

const (
	InvocationSchema = "sum-route-invocation-v1"
	maxOutputBytes   = 2 << 20
	defaultTimeout   = 5 * time.Second
	maxTimeout       = 60 * time.Second
)

// Envelope is the resolver's bounded invocation result.
// A missing or failed helper is a state, not proof that no worker exists.
type Envelope struct {
	Schema      string          `json:"schema"`
	State       string          `json:"state"`
	Available   bool            `json:"available"`
	ExitCode    *int            `json:"exit_code"`
	Output      json.RawMessage `json:"output"`
	Diagnostics []string        `json:"diagnostics"`
}

type Invoker interface {
	Invoke(ctx context.Context, checkout, target string, timeout time.Duration, helperArgs []string) (Envelope, error)
}

// DiscoverInvoker runs the checkout resolver. It does not search PATH for sum-route or Cargo.
// An empty Python uses ResolvePython: SUM_ROUTE_PYTHON, then python3 on PATH.
type DiscoverInvoker struct {
	Root   string
	Python string
	// LiveRemainder is set by the host when this invocation collects live
	// Remainder evidence. Only then does the resolver environment carry the
	// variables Remainder needs to find its default credential context.
	LiveRemainder bool
}

func (d DiscoverInvoker) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, helperArgs []string) (Envelope, error) {
	var envelope Envelope
	if err := refuseCargo(helperArgs); err != nil {
		return envelope, err
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if timeout > maxTimeout {
		timeout = maxTimeout
	}
	if d.Root == "" {
		return absent("helper checkout is not configured"), nil
	}
	if checkout != "" && filepath.Clean(checkout) != filepath.Clean(d.Root) {
		return incompatible("route resolver is not the configured helper checkout"), nil
	}
	script := filepath.Join(d.Root, "tools", "route", "discover.py")
	info, err := os.Lstat(script)
	if err != nil {
		return absent(err.Error()), nil
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return incompatible("route resolver is not a regular file"), nil
	}
	python := d.Python
	if python == "" {
		if python, err = ResolvePython(); err != nil {
			return absent("route interpreter: " + err.Error()), nil
		}
	}
	if base := filepath.Base(python); base == "cargo" || base == "rustc" {
		return envelope, errors.New("route invocation refused: cargo is not an app startup tool")
	}
	args := []string{
		script,
		"--target", target,
		"--sum-checkout", checkout,
		"--sum-skill", filepath.Join(checkout, "skills", "sum-work", "SKILL.md"),
		"--timeout-ms", fmt.Sprintf("%d", timeout.Milliseconds()),
	}
	if policy := flagValue(helperArgs, "--policy"); policy != "" {
		args = append(args, "--routing-policy", policy)
	}
	if coordination := flagValue(helperArgs, "--coordination-dir"); coordination != "" {
		args = append(args, "--coordination-dir", coordination)
	}
	forward := helperArgs
	if len(helperArgs) > 0 && (helperArgs[0] == "inspect" || admissionCommand(helperArgs) && helperArgs[0] != "reserve" && helperArgs[0] != "commit" && helperArgs[0] != "reconcile") {
		forward = dropFlag(helperArgs, "--policy")
	}
	args = append(args, "--invoke")
	args = append(args, forward...)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, python, args...)
	configureHelperProcess(cmd)
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Env = helperEnv(d.LiveRemainder)
	stdout := &limitedBuffer{limit: maxOutputBytes}
	stderr := &limitedBuffer{limit: maxOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	if stdout.Len() > maxOutputBytes {
		return envelope, errors.New("route invocation refused: output exceeded 2 MiB")
	}
	if runCtx.Err() != nil && ctx.Err() == nil {
		return Envelope{Schema: InvocationSchema, State: "timed-out", Diagnostics: []string{"resolver deadline"}}, nil
	}
	var exitCode *int
	if exit, ok := err.(*exec.ExitError); ok {
		code := exit.ExitCode()
		exitCode = &code
	}
	if stdout.Len() == 0 {
		if err != nil {
			envelope = Envelope{Schema: InvocationSchema, State: "failed", ExitCode: exitCode, Diagnostics: []string{"resolver output is missing"}}
			if reason := stderrReason(stderr.String()); reason != "" {
				envelope.Diagnostics = append(envelope.Diagnostics, "resolver stderr: "+reason)
			}
			if admissionCommand(helperArgs) {
				envelope.Diagnostics = append(envelope.Diagnostics, "reservation-effect-uncertain-reconcile-required")
			}
			return envelope, nil
		}
		return Envelope{Schema: InvocationSchema, State: "malformed-output", Diagnostics: []string{"empty resolver output"}}, nil
	}
	if decodeErr := json.Unmarshal(stdout.Bytes(), &envelope); decodeErr != nil {
		return Envelope{Schema: InvocationSchema, State: "malformed-output", Diagnostics: []string{"resolver output is not JSON"}}, nil
	}
	if envelope.Schema != InvocationSchema {
		return Envelope{Schema: InvocationSchema, State: "malformed-output", Diagnostics: []string{"unexpected resolver schema"}}, nil
	}
	if uncertain(helperArgs, envelope) {
		envelope.Diagnostics = append(envelope.Diagnostics, "reservation-effect-uncertain-reconcile-required")
	}
	return envelope, nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		return 0, errors.New("output cap")
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Len() int { return b.buf.Len() }

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

func (b *limitedBuffer) String() string { return b.buf.String() }

// helperEnv keeps the resolver environment minimal. Host-requested live
// Remainder collection also carries HOME and XDG_DATA_HOME so Remainder can
// resolve the ambient default credential context itself; credential values
// and provider selectors are never forwarded.
func helperEnv(liveRemainder bool) []string {
	path := os.Getenv("PATH")
	if path == "" {
		path = "/usr/bin:/bin"
	}
	env := []string{"PATH=" + path}
	if !liveRemainder {
		return env
	}
	for _, key := range []string{"HOME", "XDG_DATA_HOME"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func admissionCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "reserve", "release", "reconcile", "reservations", "commit":
		return true
	default:
		return false
	}
}

func dropFlag(args []string, name string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == name {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func flagValue(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func refuseCargo(args []string) error {
	for _, arg := range args {
		if arg == "cargo" || strings.HasPrefix(arg, "cargo ") || filepath.Base(arg) == "cargo" {
			return errors.New("route invocation refused: cargo is not an app startup tool")
		}
	}
	return nil
}

func uncertain(args []string, envelope Envelope) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "reserve", "commit", "release", "reconcile":
	default:
		return false
	}
	if envelope.State == "completed" || envelope.State == "no-eligible" || verifiedPreMutationRefusal(envelope) {
		return false
	}
	return true
}

func QualifiedRefusal(envelope Envelope) string {
	if envelope.Schema != InvocationSchema || envelope.State != "failed" || envelope.ExitCode == nil || *envelope.ExitCode != 2 || len(envelope.Diagnostics) != 1 {
		return ""
	}
	if len(envelope.Output) != 0 && string(envelope.Output) != "null" {
		var refusal struct {
			Schema     string `json:"schema"`
			Phase      string `json:"phase"`
			Command    string `json:"command"`
			Diagnostic string `json:"diagnostic"`
		}
		if json.Unmarshal(envelope.Output, &refusal) == nil && refusal.Schema == "sum-route-refusal-v1" && refusal.Phase == "pre-mutation" && refusal.Command != "" && refusal.Diagnostic != "" && refusal.Diagnostic == envelope.Diagnostics[0] {
			return refusal.Diagnostic
		}
	}
	switch envelope.Diagnostics[0] {
	case "checkout-identity-required", "checkout-limit-full", "checkout-writer-active", "configured-limit-mismatch", "invalid reservation identity", "policy-revision-mismatch", "policy-source-mismatch", "policy-source-required", "pool-key-required", "pool-limit-full", "repository-identity-required", "repository-limit-full", "reservation-identity-mismatch", "reservation-not-committable", "reservation-not-releasable", "reservation-state-changed", "template-limit-mismatch", "template-limit-not-in-policy", "template occupancy is full", "template-revision-changed", "total-limit-full":
		return envelope.Diagnostics[0]
	default:
		return ""
	}
}

func verifiedPreMutationRefusal(envelope Envelope) bool {
	return QualifiedRefusal(envelope) != ""
}

func absent(detail string) Envelope {
	return Envelope{Schema: InvocationSchema, State: "absent", Diagnostics: []string{trim(detail)}}
}

func incompatible(detail string) Envelope {
	return Envelope{Schema: InvocationSchema, State: "incompatible", Diagnostics: []string{detail}}
}

func trim(text string) string {
	text = strings.TrimSpace(text)
	if len(text) > 200 {
		return text[:200]
	}
	return text
}
