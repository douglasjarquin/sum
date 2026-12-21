package host

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type scriptedRoutes struct {
	envelopes  []route.Envelope
	args       [][]string
	assignment string
	dispatch   string
}

func (s *scriptedRoutes) Invoke(_ context.Context, _, _ string, _ time.Duration, args []string) (route.Envelope, error) {
	s.args = append(s.args, append([]string(nil), args...))
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--assignment-id" && args[i+1] != "" {
			s.assignment = args[i+1]
		}
		if args[i] == "--expect-dispatch-id" && args[i+1] != "" {
			s.dispatch = args[i+1]
		}
	}
	if len(s.envelopes) == 0 {
		return route.Envelope{Schema: route.InvocationSchema, State: "absent", Diagnostics: []string{"helper-absent"}}, nil
	}
	next := s.envelopes[0]
	s.envelopes = s.envelopes[1:]
	if s.assignment != "" && strings.Contains(string(next.Output), "assignment_id") {
		var rows []map[string]any
		if json.Unmarshal(next.Output, &rows) == nil {
			for _, row := range rows {
				if _, ok := row["assignment_id"]; ok {
					row["assignment_id"] = s.assignment
				}
			}
			if encoded, err := json.Marshal(rows); err == nil {
				next.Output = encoded
			}
		}
	}
	return next, nil
}

type commandRoutes struct {
	bin  string
	args [][]string
}

func (c *commandRoutes) Invoke(ctx context.Context, _, _ string, _ time.Duration, args []string) (route.Envelope, error) {
	c.args = append(c.args, append([]string(nil), args...))
	cmd := exec.CommandContext(ctx, c.bin, args...)
	out, err := cmd.Output()
	envelope := route.Envelope{Schema: route.InvocationSchema, State: "completed", Available: true, Output: json.RawMessage(out)}
	if err != nil {
		envelope.State = "failed"
		envelope.Available = false
		if exit, ok := err.(*exec.ExitError); ok {
			code := exit.ExitCode()
			envelope.ExitCode = &code
			envelope.Diagnostics = []string{strings.TrimSpace(string(exit.Stderr))}
		} else {
			envelope.Diagnostics = []string{err.Error()}
		}
	}
	return envelope, nil
}

func TestPinnedSelectionSurvivesAnotherEligibleProfile(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "pin")
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(fmt.Sprintf(`{"task_grants":{"pin":{"task_id":"task-%d","role":"worker","template":"grok-4-7-high-worker","expires_at":4102444800}}}`, task)), 0o600); err != nil {
		t.Fatal(err)
	}
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{decisionEnvelope("user-pin", "grok-4-7-high-worker", "grok-4-7-high-worker")}})
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Checkout: t.TempDir(), Cwd: t.TempDir(), PolicyPath: policy, Pin: "grok-4-7-high-worker", Preference: route.PreferIncluded})
	if selected.Error != "" || selected.Task.Selection == nil || selected.Task.Selection.Template != "grok-4-7-high-worker" {
		t.Fatalf("select: %+v", selected)
	}
	text := selected.Task.Selection.Text
	for _, want := range []string{"pin grok-4-7-high-worker", "grant standing-policy", "included-allowance", "independent-review", route.PreferIncluded} {
		if !strings.Contains(text, want) {
			t.Fatalf("inspect lost %s: %s", want, text)
		}
	}
	other := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: task, Profile: "codex-astra-62-med-fast", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if other.Error == "" || !strings.Contains(other.Error, "pin grok-4-7-high-worker") {
		t.Fatalf("other profile replaced the pin: %+v", other)
	}
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage("[]")}}})
	unbound := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: task, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if unbound.Error == "" || !strings.Contains(unbound.Error, "namespace") {
		t.Fatalf("enrolled selection launched without coordination: %+v", unbound)
	}
	cwd := t.TempDir()
	root, err := comparableCheckout(cwd)
	if err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-1","task_id":"task-%d","assignment_id":"task-%d-selection","role":"worker","template":"grok-4-7-high-worker","checkout":%q,"policy_revision":"policy-7c1e","template_revision":"template-7c1e","state":"reserved"}]`, task, task, root)
	uncertain := strings.Replace(receipt, `"state":"reserved"`, `"state":"uncertain","dispatch_claim":"1"`, 1)
	active := strings.Replace(receipt, `"state":"reserved"`, `"state":"active","dispatch_claim":"1"`, 1)
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage("[]")},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`{"reservation_id":"rsv-1","state":"reserved"}`)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`{"reservation_id":"rsv-1","state":"uncertain","dispatch_claim":"1"}`)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(uncertain)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`{"reservation_id":"rsv-1","state":"active","dispatch_claim":"1"}`)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(active)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(active)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(active)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`{"reservation_id":"rsv-1","state":"active","dispatch_claim":"1"}`)},
	}}
	h.SetRoutes(routes)
	launcher.template = "grok-4-7-high-worker"
	launcher.readback = []string{"grok"}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: task, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd, Coordination: t.TempDir()})
	if launched.Error != "" || len(launcher.args) == 0 || !strings.Contains(strings.Join(launcher.args, " "), "grok") {
		t.Fatalf("pinned launch: %+v %v", launched, launcher.args)
	}
	var reserved string
	committed := false
	for _, args := range routes.args {
		if len(args) == 0 {
			continue
		}
		if args[0] == "commit" {
			committed = true
		}
		for i := 0; i+1 < len(args); i++ {
			if args[0] == "reserve" && args[i] == "--assignment-id" {
				reserved = args[i+1]
			}
		}
	}
	if !committed || reserved == "" || reserved != routes.assignment || reserved == fmt.Sprintf("task-%d-selection", task) {
		t.Fatalf("reserve assignment did not reach commit: %q %q %v", reserved, routes.assignment, routes.args)
	}
	var committedID string
	for _, args := range routes.args {
		if len(args) == 0 || args[0] != "commit" {
			continue
		}
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--reservation-id" {
				committedID = args[i+1]
			}
		}
	}
	if committedID != "rsv-1" {
		t.Fatalf("commit did not use the reserved receipt: %q", committedID)
	}
}

func TestEnrolledCheckoutBindsAnotherTask(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	checkout := t.TempDir()
	namespace := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"templates":{"grok-4-7-high-worker":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	first := startSelectionTask(t, call, "enroll-a")
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage("[]")}, decisionEnvelope("policy", "grok-4-7-high-worker", "")}})
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: first, Role: "worker", Cwd: checkout, PolicyPath: policy, Coordination: namespace, Preference: route.PreferIncluded})
	if selected.Error != "" || selected.Task.Selection == nil || selected.Task.Selection.Coordination == "" {
		t.Fatalf("select: %+v", selected)
	}
	second := startSelectionTask(t, call, "enroll-b")
	h.SetRoutes(&scriptedRoutes{})
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: second, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout})
	if launched.Error == "" || !strings.Contains(launched.Error, "admission") {
		t.Fatalf("second task skipped the enrolled checkout: %+v", launched)
	}
	if selected.Task.Selection.Coordination != namespace {
		t.Fatalf("enrolled directory was not stored: %s", selected.Task.Selection.Coordination)
	}
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{decisionEnvelope("policy", "grok-4-7-high-worker", "")}})
	conflict := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: second, Role: "worker", Cwd: checkout, PolicyPath: policy, Coordination: t.TempDir(), Preference: route.PreferIncluded})
	if conflict.Error == "" || !strings.Contains(conflict.Error, "admission namespace") {
		t.Fatalf("conflicting directory was accepted: %+v", conflict)
	}
}

func TestUnpinnedInspectShowsPreferenceAndExclusions(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "reason")
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{decisionEnvelope("policy", "grok-4-7-high-worker", "")}})
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Checkout: t.TempDir(), Cwd: t.TempDir(), Preference: route.PreferReset})
	if selected.Error != "" || selected.Task.Selection == nil {
		t.Fatalf("select: %+v", selected)
	}
	text := selected.Task.Selection.Text
	if !strings.Contains(text, "chosen grok-4-7-high-worker") || !strings.Contains(text, route.PreferReset) || !strings.Contains(text, "excluded codex-astra-62-med-fast") {
		t.Fatalf("inspect: %s", text)
	}
}

func TestRemainderContextKeepsUnknowns(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "remainder")
	evidence := filepath.Join(t.TempDir(), "unknown.json")
	if err := os.WriteFile(evidence, []byte(`{"schema_version":"v2","outcome":"unavailable"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := &scriptedRoutes{envelopes: []route.Envelope{allowanceEnvelope()}}
	h.SetRoutes(routes)
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Cwd: t.TempDir(), Remainder: []string{evidence}})
	if selected.Error != "" || selected.Task.Selection == nil {
		t.Fatalf("select: %+v", selected)
	}
	var views []route.RemainderContext
	if err := json.Unmarshal(selected.Task.Selection.Remainder, &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Outcome != "unknown" || views[0].Value != "unknown" || strings.Contains(views[0].Outcome, "exhausted") {
		t.Fatalf("selector assessment was relabeled: %+v", views)
	}
	if len(routes.args) == 0 || !strings.Contains(strings.Join(routes.args[0], " "), evidence) {
		t.Fatalf("remainder file was not passed to the selector: %v", routes.args)
	}
}

func TestSharedAdmissionNamespace(t *testing.T) {
	t.Parallel()
	h, dir, call, _ := serveSelection(t)
	task := startSelectionTask(t, call, "admit")
	checkout := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"templates":{"grok-4-7-high-worker":{"max_concurrent":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed", PolicyPath: policy, PolicyRevision: "policy-7c1e", TemplateRevision: "template-7c1e", PoolKeys: []byte(`["included"]`), Limits: []byte(`{"total":2}`), Text: "controlled selection"}); err != nil {
		t.Fatal(err)
	}
	namespace := t.TempDir()
	holding, err := json.Marshal([]map[string]string{{"reservation_id": "rsv-1", "task_id": "task-" + strconv.FormatInt(task, 10), "checkout": checkout, "state": "reserved"}})
	if err != nil {
		t.Fatal(err)
	}
	empty := route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage("[]")}
	reserved := route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`{"reservation_id":"rsv-1","state":"reserved"}`)}
	blocked := route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: holding}
	routes := &scriptedRoutes{envelopes: []route.Envelope{empty, reserved, blocked, blocked, empty, reserved}}
	h.SetRoutes(routes)
	first := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "reserve", Cwd: checkout, Coordination: namespace})
	if first.Error != "" || first.Task.Selection == nil || first.Task.Selection.ReservationState != "reserved" {
		t.Fatalf("reserve: %+v", first)
	}
	joined := strings.Join(routes.args[len(routes.args)-1], " ")
	if !strings.Contains(joined, "--policy "+policy) || !strings.Contains(joined, "--pool-key included") || !strings.Contains(joined, "--total-limit 2") || strings.Contains(joined, "--total-limit 1") {
		t.Fatalf("reserve did not keep the approved policy and limits: %s", joined)
	}
	second := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "reserve", Cwd: checkout, Coordination: namespace})
	if second.Error == "" {
		t.Fatal("second reserve reused a live namespace")
	}
	h.Close()
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.SetRoutes(routes)
	reopened.SetClock(func() time.Time { return time.UnixMilli(1_700_000_000_000) })
	seen, err := reopened.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || seen.Selection.ReservationState != "reserved" {
		t.Fatalf("restart: %+v %v", seen.Selection, err)
	}
	if err = admissionAgain(reopened, task, checkout, namespace); err == nil {
		t.Fatal("restart cleared the reservation")
	}
	if err = admissionAgain(reopened, task, checkout, t.TempDir()); err == nil || !strings.Contains(err.Error(), "namespace") {
		t.Fatalf("other directory replaced the saved namespace: %v", err)
	}
}

type recordingLauncher struct {
	args                  []string
	readback              []string
	finished              bool
	launchedWhileFinished bool
}

func (r *recordingLauncher) launchBinding(ctx context.Context) (launchAuthority, error) {
	return (&scriptedLauncher{}).launchBinding(ctx)
}

func (r *recordingLauncher) Launch(_ context.Context, args []string) (store.LaunchRecord, error) {
	r.args = append(r.args, args...)
	r.launchedWhileFinished = r.finished
	return store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: cwdFromArgs(args)}, nil
}
func (r *recordingLauncher) List(context.Context, string) (bool, []store.ListedTerminal, error) {
	return true, nil, nil
}
func (r *recordingLauncher) Get(context.Context, string) (bool, string, bool, error) {
	if r.launchedWhileFinished {
		return true, "idle", false, nil
	}
	return true, "idle", r.finished, nil
}
func (r *recordingLauncher) ObservedSession(context.Context, string) (string, string, string, error) {
	cwd := ""
	for i, arg := range r.args {
		if arg == "--cwd" && i+1 < len(r.args) {
			cwd = r.args[i+1]
		}
	}
	return cwd, "local", "", nil
}
func (r *recordingLauncher) Readback(ctx context.Context, address string) (terminalReadback, error) {
	if r.finished && !r.launchedWhileFinished {
		return terminalReadback{Address: address, Finished: true}, nil
	}
	argv, err := r.ObservedArgv(ctx, address)
	if err != nil {
		return terminalReadback{}, err
	}
	if len(r.readback) > 0 {
		argv = append([]string(nil), r.readback...)
	} else if len(argv) > 0 {
		if command, ok := store.TemplateCommand(argv[0]); ok {
			if fields, fieldsErr := store.CommandFields(command); fieldsErr == nil {
				argv = fields
			}
		}
	}
	workspace, host, account, err := r.ObservedSession(ctx, address)
	if err != nil {
		return terminalReadback{}, err
	}
	name, taskID, attempt := launchTestIdentity(r.args)
	return terminalReadback{Live: !r.finished || r.launchedWhileFinished, Finished: r.finished && !r.launchedWhileFinished, Workspace: workspace, Host: host, Account: account, Model: "grok-4-7-high-worker", Template: "grok-4-7-high-worker", Address: address, Name: name, TaskID: taskID, Attempt: attempt, CoreID: "scripted-core", CoreGeneration: 1, Argv: argv}, nil
}
func (r *recordingLauncher) ObservedArgv(context.Context, string) ([]string, error) {
	last := -1
	for i, arg := range r.args {
		if arg == "--" {
			last = i
		}
	}
	if last < 0 || last+1 >= len(r.args) {
		return nil, nil
	}
	return append([]string(nil), r.args[last+1:]...), nil
}
func (r *recordingLauncher) Send(context.Context, string, string, string) error { return nil }
func (r *recordingLauncher) Read(context.Context, string) (string, error)       { return "", nil }
func (r *recordingLauncher) Keys(context.Context, string, []string) error       { return nil }
func (r *recordingLauncher) Interrupt(context.Context, string) (bool, error)    { return true, nil }

func TestFallbackWaitsForWriterAndUncertainReservation(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	launcher := &recordingLauncher{readback: []string{"grok"}}
	h.SetLauncher(launcher)
	task := startSelectionTask(t, call, "writer")
	cwd := t.TempDir()
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: task, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd})
	if launched.Error != "" {
		t.Fatalf("launch: %+v", launched)
	}
	h.SetRoutes(&scriptedRoutes{})
	fallback := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: task, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd, Coordination: t.TempDir()})
	if fallback.Error == "" || !strings.Contains(fallback.Error, "writer") {
		t.Fatalf("fallback replaced a claimed writer: %+v", fallback)
	}
	launcher.finished = true
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if observed.Error != "" || observed.Task.Writer == nil || !observed.Task.Writer.Claimed {
		t.Fatalf("status-only evidence released an unbound writer: %+v", observed)
	}
	second := startSelectionTask(t, call, "uncertain")
	cwd = t.TempDir()
	namespace := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	saved, err := h.store.SaveSelection(context.Background(), "work", second, store.Selection{Role: "worker", State: "absent", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "absent", PolicyPath: policy, ReservationState: "uncertain", Coordination: namespace, AdmissionAttempt: `{"host":"local"}`, Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "uncertain reservation"})
	if err != nil {
		t.Fatal(err)
	}
	uncertain := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: second, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd, Coordination: namespace})
	if uncertain.Error == "" || !strings.Contains(uncertain.Error, "uncertain") {
		t.Fatalf("fallback released an uncertain reservation: %+v", uncertain)
	}
	if err = h.store.NoteReservation(context.Background(), "work", second, saved.ID, "rsv-1", "settled"); err != nil {
		t.Fatal(err)
	}
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage("[]")}}})
	before := len(launcher.args)
	settled := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: second, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd, Coordination: namespace})
	if settled.Error != "" || len(launcher.args) <= before || !strings.Contains(strings.Join(launcher.args, " "), "grok") {
		t.Fatalf("settled fallback: %+v %v", settled, launcher.args)
	}
}

func serveSelection(t *testing.T) (*Host, string, func(protocol.Request) protocol.Response, *scriptedLauncher) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-select-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &scriptedLauncher{t: t, dir: dir, listOK: true, known: true, status: "idle"}
	h.SetLauncher(launcher)
	h.SetClock(func() time.Time { return time.UnixMilli(1_700_000_000_000) })
	go h.Serve()
	conn, err := net.Dial("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return h, dir, func(req protocol.Request) protocol.Response {
		t.Helper()
		if err := json.NewEncoder(conn).Encode(req); err != nil {
			t.Fatal(err)
		}
		var out protocol.Response
		if err := json.NewDecoder(conn).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}, launcher
}

func currentTaskRevision(t *testing.T, call func(protocol.Request) protocol.Response, task int64) int64 {
	t.Helper()
	inspected := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: task})
	if inspected.Error != "" || inspected.Task == nil {
		t.Fatalf("inspect revision: %+v", inspected)
	}
	return inspected.Task.Revision
}

func startSelectionTask(t *testing.T, call func(protocol.Request) protocol.Response, requestID string) int64 {
	t.Helper()
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: requestID, Text: "Select a worker", Policy: "on-request"})
	if created.Error != "" || created.Task == nil {
		t.Fatalf("create: %+v", created)
	}
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: requestID + "-start", ExpectedRevision: created.Task.Revision})
	if started.Error != "" {
		t.Fatalf("start: %+v", started)
	}
	return created.Task.ID
}

func allowanceEnvelope() route.Envelope {
	body := map[string]any{
		"schema": "sum-route-decision-v1", "outcome": "selected", "source": "policy", "template": "grok-4-7-high-worker",
		"reasons":       []string{"allowance"},
		"authorization": map[string]string{"source": "standing-policy", "policy_revision": "policy-7c1e", "template_revision": "template-7c1e"},
		"candidates": []any{map[string]any{
			"template": "grok-4-7-high-worker", "eligible": true, "reasons": []string{"eligible"},
			"spend":     map[string]any{"route": "included-allowance", "paid_authorization": "standing", "saved_reset_authorization": "denied"},
			"allowance": map[string]any{"current_zero": true, "applicability": "unrelated"},
		}},
	}
	encoded, _ := json.Marshal(body)
	return route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: encoded}
}

func decisionEnvelope(source, template, pin string) route.Envelope {
	body := map[string]any{
		"schema": "sum-route-decision-v1", "outcome": "selected", "source": source, "template": template,
		"reasons": []string{"eligible-before-ranking"}, "launch": map[string]any{"harness": "grok", "executable": "grok", "command_argv": []string{"grok"}, "host": "local"},
		"authorization": map[string]string{"source": "standing-policy", "policy_revision": "policy-7c1e", "template_revision": "template-7c1e"},
		"candidates": []any{
			map[string]any{"template": template, "eligible": true, "reasons": []string{"eligible"}, "spend": map[string]any{"route": "included-allowance", "paid_authorization": "standing", "saved_reset_authorization": "denied"}},
			map[string]any{"template": "codex-astra-62-med-fast", "eligible": false, "reasons": []string{"allowance-preference"}},
		},
	}
	if template == "devin-swe2-high" {
		body["launch"] = map[string]any{"harness": "devin", "executable": "devin", "command_argv": []string{"devin"}}
	}
	if pin != "" {
		body["requested_pin"] = pin
	}
	encoded, _ := json.Marshal(body)
	return route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: encoded}
}

func TestHoldingPhaseRecoversTheOwnedReceipt(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "holding-recover")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-1", ReservationState: "uncertain", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "held selection",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-1", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-1","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"uncertain","dispatch_claim":%q}]`, task, assignment, root, claim)
	failed := fmt.Sprintf(`{"reservation_id":"rsv-1","state":"failed","dispatch_claim":%q}`, claim)
	failedList := fmt.Sprintf(`[{"reservation_id":"rsv-1","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"failed","dispatch_claim":%q}]`, task, assignment, root, claim)
	receiptEnv := route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)}
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		receiptEnv,
		receiptEnv,
		receiptEnv,
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(failed)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(failedList)},
	}}
	h.SetRoutes(routes)
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("owned hold was not recovered: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("a pre-hold recovery launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].State != "nonstart" || seen.Intents[0].Outcome != "nonstart" {
		t.Fatalf("owned hold stayed unresolved: %s %s", seen.Intents[0].State, seen.Intents[0].Outcome)
	}
	if routes.dispatch != claim {
		t.Fatalf("owned hold was not settled by its dispatch: %q", routes.dispatch)
	}
	for _, args := range routes.args {
		if len(args) > 0 && args[0] != "reservations" && args[0] != "reconcile" {
			t.Fatalf("pre-hold recovery invoked %s", args[0])
		}
	}
}

func TestHoldingPhaseDoesNotAdoptAnotherClaim(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "holding-other")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-1", ReservationState: "uncertain", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "held selection",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-1", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-1","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"uncertain","dispatch_claim":"999"}]`, assignment, root)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("another claim was treated as this attempt: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("another claim launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].Outcome != "holding" {
		t.Fatalf("another claim cleared the pre-hold phase: %s", seen.Intents[0].Outcome)
	}
}

func TestHoldingPhaseDoesNotClearOnAnotherSelection(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "holding-other-selection")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-1", ReservationState: "uncertain", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "held selection",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-1", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	if err = h.store.NoteReservation(context.Background(), "work", task, 1, "rsv-1", admission.Released); err != nil {
		t.Fatal(err)
	}
	other := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"reservation_id":"rsv-2"}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-2", ReservationState: "reserved", Coordination: namespace, AdmissionAttempt: other,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "later selection",
	}); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-2","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"reserved"}]`, assignment, root)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("another selection was treated as this attempt: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("another selection launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].Outcome != "holding" {
		t.Fatalf("another selection cleared the pre-hold phase: %s", seen.Intents[0].Outcome)
	}
}

func TestHoldingPhaseAccountsForATerminalReceipt(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "holding-terminal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	saved, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-1", ReservationState: "uncertain", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "held selection",
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-1", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-1","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"failed","dispatch_claim":%q}]`, task, assignment, root, claim)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("a terminal receipt left the pre-hold phase stuck: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("a terminal receipt launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].State != "nonstart" || seen.Intents[0].Outcome != "nonstart" {
		t.Fatalf("a terminal receipt stayed unresolved: %s %s", seen.Intents[0].State, seen.Intents[0].Outcome)
	}
	if seen.Selection == nil || seen.Selection.ID != saved.ID || seen.Selection.ReservationState != admission.Failed {
		t.Fatal("a terminal receipt was not accounted")
	}
}

func TestHoldingPhaseLeavesAFailedSharedCleanup(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "holding-retry")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-1", ReservationState: "uncertain", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "held selection",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-1", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-1","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"uncertain","dispatch_claim":%q}]`, task, assignment, root, claim)
	receiptEnv := route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)}
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		receiptEnv,
		receiptEnv,
		receiptEnv,
		{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"reservation-not-releasable"}},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("a failed shared cleanup was treated as this attempt: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("a failed shared cleanup launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].Outcome != "holding" {
		t.Fatalf("a failed shared cleanup cleared the pre-hold phase: %s", seen.Intents[0].Outcome)
	}
}

func TestHoldingPhaseDoesNotAdoptAForeignTerminal(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "holding-foreign-terminal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-1", ReservationState: "uncertain", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "held selection",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-1", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-1","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"failed","dispatch_claim":"999"}]`, task, assignment, root)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("a foreign terminal was treated as this attempt: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("a foreign terminal launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].Outcome != "holding" {
		t.Fatalf("a foreign terminal cleared the pre-hold phase: %s", seen.Intents[0].Outcome)
	}
}

func TestHoldingPhaseRecoversAnUnusedRelease(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "holding-released")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-1", ReservationState: "reserved", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "held selection",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-1", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-1","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"released"}]`, task, assignment, root)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("an unused release stayed unresolved: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("an unused release launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].Outcome != "nonstart" {
		t.Fatalf("an unused release left the pre-hold phase stuck: %s", seen.Intents[0].Outcome)
	}
	if seen.Selection == nil || seen.Selection.ReservationState != admission.Released {
		t.Fatal("an unused release was not accounted")
	}
}

func TestClaimedPhaseNeedsSharedTerminalEvidence(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "claimed-cached-terminal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Released, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "cached terminal",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "claimed"); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"uncertain","dispatch_claim":%q}]`, task, assignment, root, claim)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("shared terminal evidence was not readable: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("a cached terminal launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].Outcome != "claimed" {
		t.Fatalf("a cached terminal cleared the claimed phase: %s", seen.Intents[0].Outcome)
	}
}

func TestOpenedPhaseDoesNotFinishFromCachedTerminal(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "opened-cached-terminal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Released, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "cached terminal",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	if _, err = h.store.BeginLaunch(context.Background(), "work", task, spec); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"reserved"}]`, task, assignment, root)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("shared reserved evidence was not readable: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("a cached terminal launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Intents[0].Outcome != "opened" {
		t.Fatalf("a cached terminal cleared the opened phase: %+v %v", seen.Intents, err)
	}
}

func TestClaimedPhaseRejectsUnclaimedRelease(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "claimed-unclaimed-release")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Reserved, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "unclaimed release",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "claimed"); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"released"}]`, task, assignment, root)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("an unclaimed release was not readable: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("an unclaimed release launched HC: %v", launcher.args)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Intents[0].Outcome != "claimed" {
		t.Fatalf("an unclaimed release cleared the claimed phase: %+v %v", seen.Intents, err)
	}
}

func TestHoldingPhaseCleansUpDespiteCachedTerminal(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "holding-cached-terminal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Released, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "cached terminal",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "holding"); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"reserved"}]`, task, assignment, root)
	env := route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)}
	routes := &scriptedRoutes{envelopes: []route.Envelope{env, env, env}}
	h.SetRoutes(routes)
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("shared reserved evidence was not readable: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("a cached terminal launched HC: %v", launcher.args)
	}
	released := false
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "release" {
			released = true
		}
	}
	if !released {
		t.Fatal("a cached terminal skipped shared cleanup")
	}
}

func TestClaimedPhaseDoesNotReleaseUnclaimed(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "claimed-no-release")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Reserved, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "unclaimed reserved",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "claimed"); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"reserved"}]`, task, assignment, root)
	env := route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)}
	routes := &scriptedRoutes{envelopes: []route.Envelope{env, env, env, env}}
	h.SetRoutes(routes)
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("an unclaimed reserved receipt was not readable: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("an unclaimed reserved receipt launched HC: %v", launcher.args)
	}
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "release" {
			t.Fatalf("a claimed phase released an unclaimed receipt: %v", args)
		}
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Intents[0].Outcome != "claimed" {
		t.Fatalf("a claimed phase finished without its claim: %+v %v", seen.Intents, err)
	}
}

func TestFinishedCleanupUsesSharedReceipt(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "finished-shared")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q}`, assignment, root, namespace)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Active, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "finished worker",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, OriginalHost: "local", OriginalAccount: "scripted-account", OriginalCoreID: "scripted-core", OriginalCoreGeneration: 1, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_selections SET reservation_state=? WHERE reservation_id=?`, admission.Released, "rsv-owned"); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"active","dispatch_claim":%q}]`, task, assignment, root, namespace, claim)
	reply := fmt.Sprintf(`{"reservation_id":"rsv-owned","state":"settled","dispatch_claim":%q}`, claim)
	settledList := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"settled","dispatch_claim":%q}]`, task, assignment, root, namespace, claim)
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(reply)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(settledList)},
	}}
	h.SetRoutes(routes)
	launcher.finished = true
	launcher.terminal = &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if observed.Error != "" {
		t.Fatalf("finished cleanup was not readable: %s", observed.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("a finished cleanup launched HC: %v", launcher.args)
	}
	owned := false
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "reconcile" && containsArg(args, "--evidence") && containsArg(args, "settled") && containsArg(args, "--expect-dispatch-id") && containsArg(args, claim) {
			owned = true
		}
	}
	if !owned {
		t.Fatal("a cached terminal skipped finished cleanup")
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || seen.Selection.ReservationState != admission.Settled {
		t.Fatalf("finished cleanup was not recorded: %+v %v", seen.Selection, err)
	}
}

func TestFinishedCleanupStaysUnresolved(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "finished-unresolved")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q}`, assignment, root, namespace)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Active, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "unresolved finish",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, OriginalHost: "local", OriginalAccount: "scripted-account", OriginalCoreID: "scripted-core", OriginalCoreGeneration: 1, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_selections SET reservation_state=? WHERE reservation_id=?`, admission.Released, "rsv-owned"); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"active","dispatch_claim":%q}]`, task, assignment, root, namespace, claim)
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "failed", Output: json.RawMessage(`{"diagnostic":"reservation-not-releasable"}`)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}}
	h.SetRoutes(routes)
	launcher.finished = true
	launcher.terminal = &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if observed.Error == "" || !strings.Contains(observed.Error, "uncertain") {
		t.Fatalf("a refused settlement was reported finished: %+v", observed)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || seen.Selection.ReservationState != admission.Released {
		t.Fatalf("a refused settlement rewrote the local row: %+v %v", seen.Selection, err)
	}
	if len(seen.Intents) == 0 || seen.Intents[0].Outcome == "finished" || seen.Writer == nil || !seen.Writer.Claimed {
		t.Fatalf("a refused settlement was recorded as finished: %+v writer=%+v", seen.Intents, seen.Writer)
	}
}

func TestReleaseUsesHeldReceiptDespiteTerminalCache(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "release-held")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q}`, assignment, root, namespace)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Released, Coordination: namespace, AdmissionAttempt: attempt, Text: "stale release",
	}); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"reserved"}]`, task, assignment, root, namespace)
	reply := `{"reservation_id":"rsv-owned","state":"released"}`
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(reply)},
	}}
	h.SetRoutes(routes)
	released := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if strings.Contains(released.Error, "admission journal was not written") {
		t.Fatalf("a stale terminal row blocked a held release: %s", released.Error)
	}
	if released.Error != "" {
		t.Fatalf("held release was not readable: %s", released.Error)
	}
	invoked := false
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "release" {
			invoked = true
		}
	}
	if !invoked {
		t.Fatal("a held release did not use the shared receipt")
	}
}

func TestActiveReleaseIsNotSentDespiteTerminalCache(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "release-active")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q}`, assignment, root, namespace)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Released, Coordination: namespace, AdmissionAttempt: attempt, Text: "stale active",
	}); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"active"}]`, task, assignment, root, namespace)
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}}
	h.SetRoutes(routes)
	released := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "release" {
			t.Fatalf("an active receipt was released: %v", args)
		}
	}
	if !strings.Contains(released.Error, "admission journal was not written") {
		t.Fatalf("an active receipt was treated as releasable: %s", released.Error)
	}
}

func TestUnusedReleaseDoesNotNeedAClaim(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "unused-release-reconcile")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q}`, assignment, root, namespace)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Released, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "unused release",
	}); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_intents SET state='nonstart', outcome='nonstart' WHERE id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"released"}]`, task, assignment, root, namespace)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if strings.Contains(reconciled.Error, "uncertain") {
		t.Fatalf("an unused release was reported unresolved: %s", reconciled.Error)
	}
	if reconciled.Error != "" {
		t.Fatalf("unused release was not readable: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("an unused release launched HC: %v", launcher.args)
	}
}

func TestReserveRefusesUnjournaledTerminal(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "reserve-terminal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"templates":{"grok-4-7-high-worker":{"max_concurrent":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		PolicyPath: policy, PolicyRevision: "policy-7c1e", TemplateRevision: "template-7c1e",
		ReservationID: "rsv-old", ReservationState: admission.Released, Coordination: namespace, Text: "terminal selection",
	}); err != nil {
		t.Fatal(err)
	}
	routes := &scriptedRoutes{envelopes: []route.Envelope{{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage("[]")}}}
	h.SetRoutes(routes)
	reserved := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "reserve", Cwd: checkout, Coordination: namespace})
	if reserved.Error == "" || !strings.Contains(reserved.Error, "admission journal was not written") {
		t.Fatalf("an unjournaled reserve ran: %+v", reserved)
	}
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "reserve" {
			t.Fatalf("an unjournaled reserve invoked the resolver: %v", args)
		}
	}
}

func TestUncertainNoteDoesNotDemoteTerminal(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "terminal-note")
	if _, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: admission.Released, Text: "terminal",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.NoteReservation(context.Background(), "work", task, 1, "rsv-owned", admission.Uncertain); err == nil || !strings.Contains(err.Error(), "admission note was not written") {
		t.Fatalf("an unwritten note was reported: %v", err)
	}
	seen, err := h.store.SelectionByReservation(context.Background(), task, "rsv-owned")
	if err != nil || seen == nil || seen.ReservationState != admission.Released {
		t.Fatalf("an uncertain note replaced terminal accounting: %+v %v", seen, err)
	}
}

func TestOpenedPhaseIsNotLegacyAmbiguity(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "opened-phase")
	checkout := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	if _, err = h.store.BeginLaunch(context.Background(), "work", task, spec); err != nil {
		t.Fatal(err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) != 1 || seen.Intents[0].Outcome != "opened" {
		t.Fatalf("a new pre-dispatch row was not distinguishable: %+v %v", seen.Intents, err)
	}
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("an opened phase stayed unresolved: %s", reconciled.Error)
	}
	if len(launcher.args) != 0 {
		t.Fatalf("an opened phase launched HC: %v", launcher.args)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Intents[0].Outcome != "nonstart" {
		t.Fatalf("an opened phase stayed indistinguishable: %+v %v", seen.Intents, err)
	}
}

func TestClaimedPhaseDoesNotUseAnotherSelection(t *testing.T) {
	t.Parallel()
	h, dir, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "claimed-other-selection")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q}`, assignment, root)
	owned, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: "released", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "owned selection",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-later", ReservationState: "released", Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "later selection",
	}); err != nil {
		t.Fatal(err)
	}
	// The product writer must not demote a terminal row. This fixture only starts the older row uncertain beside a later selection.
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_selections SET reservation_state=? WHERE id=? AND reservation_state=?`, admission.Uncertain, owned.ID, admission.Released); err != nil {
		t.Fatal(err)
	}
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkLaunchBoundary(context.Background(), intent.ID, "claimed"); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"uncertain","dispatch_claim":%q}]`, task, assignment, root, claim)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"reservation-not-releasable"}},
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("another selection was treated as this attempt: %s", reconciled.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Intents[0].Outcome != "claimed" {
		t.Fatalf("another selection cleared the claimed phase: %s", seen.Intents[0].Outcome)
	}
	kept, err := h.store.SelectionByReservation(context.Background(), task, "rsv-owned")
	if err != nil || kept == nil || kept.ID != owned.ID || kept.ReservationState == admission.Released {
		t.Fatal("another selection changed the owned receipt")
	}
}

func TestReservedReceiptReachesDispatch(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "reserved-launch")
	checkout := t.TempDir()
	namespace := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		PolicyPath: policy, PolicyRevision: "policy-7c1e", TemplateRevision: "template-7c1e",
		ReservationID: "rsv-1", ReservationState: "reserved", Coordination: namespace, AdmissionAttempt: `{"host":"local","role":"worker","template":"grok-4-7-high-worker"}`,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: "reserved selection",
	}); err != nil {
		t.Fatal(err)
	}
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-1","task_id":"task-%d","assignment_id":"task-%d-selection","role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":"reserved"}]`, task, task, root)
	uncertain := strings.Replace(receipt, `"state":"reserved"`, `"state":"uncertain","dispatch_claim":"1"`, 1)
	active := strings.Replace(receipt, `"state":"reserved"`, `"state":"active","dispatch_claim":"1"`, 1)
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`{"reservation_id":"rsv-1","state":"uncertain","dispatch_claim":"1"}`)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(uncertain)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`{"reservation_id":"rsv-1","state":"active","dispatch_claim":"1"}`)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(active)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(active)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(active)},
		{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`{"reservation_id":"rsv-1","state":"active","dispatch_claim":"1"}`)},
	}}
	h.SetRoutes(routes)
	launcher.template = "grok-4-7-high-worker"
	launcher.readback = []string{"grok"}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: task, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout})
	if launched.Error != "" || len(launcher.args) == 0 {
		t.Fatalf("reserved receipt blocked dispatch: %+v %v", launched, launcher.args)
	}
	held := false
	committed := false
	for _, args := range routes.args {
		if len(args) == 0 {
			continue
		}
		if args[0] == "reconcile" && !committed {
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--evidence" && args[i+1] == "uncertain" {
					held = true
				}
			}
		}
		if args[0] == "commit" {
			committed = true
		}
	}
	if !held || !committed || routes.args[0][0] != "reservations" {
		t.Fatalf("dispatch did not hold the receipt before commit: %v", routes.args)
	}
	var owner string
	for _, item := range launched.Task.Intents {
		if item.ID > 0 {
			owner = strconv.FormatInt(item.ID, 10)
		}
	}
	sawOwner := false
	for _, args := range routes.args {
		if len(args) == 0 {
			continue
		}
		if args[0] == "release" {
			for _, arg := range args {
				if arg == "--expect-dispatch-id" {
					t.Fatalf("unused release carried a dispatch id: %v", args)
				}
			}
		}
		if args[0] != "commit" {
			continue
		}
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--expect-dispatch-id" && args[i+1] == owner && owner != "" {
				sawOwner = true
			}
		}
	}
	if !sawOwner {
		t.Fatalf("commit omitted the owning dispatch: %v", routes.args)
	}
}

func TestJudgmentGrantConfigAuthorizesAdvice(t *testing.T) {
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "judge-grant")
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"task_grants":{"launch":{"task_id":"task-`+strconv.FormatInt(task, 10)+`","operation":"launch"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{Role: "worker", State: "completed", Template: "grok-4-7-high-worker", HelperState: "absent", PolicyPath: policy, Text: "launch grant only"}); err != nil {
		t.Fatal(err)
	}
	refused := call(protocol.Request{Version: protocol.Version, Command: "judge-advice", Space: "work", TaskID: task, UseID: "reviewer", Text: `{"use":"reviewer"}`})
	if refused.Error == "" || !strings.Contains(refused.Error, "judgment grant") {
		t.Fatalf("launch grant authorized judgment: %+v", refused)
	}
	checkout := t.TempDir()
	artifact := filepath.Join(checkout, "tools", "judge", "target", "release", "sum-judge")
	if err := os.MkdirAll(filepath.Dir(artifact), 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "judge-log")
	mode := filepath.Join(t.TempDir(), "judge-mode")
	script := "#!/usr/bin/env python3\nimport json,os,sys\nlog=" + strconv.Quote(log) + "\nmode=" + strconv.Quote(mode) + "\nif len(sys.argv)>1 and sys.argv[1]==\"contract\":\n open(log,\"a\").write(\"contract\\n\")\n sys.stdout.write('{\"schema\":\"sum-judge-contract-v1\",\"package\":\"sum-judge\",\"cli_contract_version\":1,\"uses\":[{\"use_id\":\"reviewer\",\"required_capability\":\"reviewer-hook\"}]}')\n sys.exit(0)\nif len(sys.argv)>1 and sys.argv[1]==\"digest\":\n open(log,\"a\").write(\"digest-start\\n\")\n sys.stdout.write(\"fnv1a64:0123456789abcdef\\n\")\n sys.exit(0)\ndata=sys.stdin.buffer.read()\ndoc=json.loads(data)\nopts=doc.get(\"input\",{}).get(\"options\") or []\nif \"decision_context\" not in doc.get(\"input\",{}) or not opts or not opts[0].get(\"eligible\"):\n sys.exit(1)\nopen(log,\"a\").write(\"consumer-start\\n\")\nopen(log,\"ab\").write(data)\nkind=open(mode).read().strip() if os.path.exists(mode) else \"answered\"\nif kind==\"unusable\":\n sys.stdout.write(\"not-json\")\n sys.exit(0)\nreport={\"use_id\":doc[\"use_id\"],\"request_id\":doc[\"request_id\"],\"invocation_digest\":\"fnv1a64:0123456789abcdef\",\"deadline_ms\":doc[\"deadline_ms\"],\"activation\":{\"state\":\"judged\",\"reason\":\"answered\"},\"judgment\":{\"outcome\":\"answered\",\"answer\":\"grok-4-7-high\",\"use_id\":doc[\"use_id\"],\"request_id\":doc[\"request_id\"],\"task_revision\":doc[\"task_revision\"],\"policy_revision\":doc[\"policy_revision\"],\"deadline_ms\":doc[\"deadline_ms\"]},\"application\":{\"decision\":\"applied\",\"answer\":\"grok-4-7-high\"},\"continuation\":{\"action\":\"reviewer_preference\",\"reason\":\"answered\"},\"revisions\":{\"task\":doc[\"task_revision\"],\"policy\":doc[\"policy_revision\"]}}\nif kind==\"abstain\":\n report[\"judgment\"][\"outcome\"]=\"abstained\"\n report[\"judgment\"][\"answer\"]=\"\"\n report[\"application\"]={\"decision\":\"rejected\",\"answer\":\"\"}\n report[\"continuation\"]={\"action\":\"ordinary_reviewer_selection\",\"reason\":\"abstained\"}\nsys.stdout.write(json.dumps(report))\n"
	if err := os.WriteFile(artifact, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(script))
	h.SetHelper(checkout, hex.EncodeToString(sum[:]), "reviewer-hook")
	t.Setenv("TYPESAFE_API_KEY", "present")
	grants := filepath.Join(t.TempDir(), "judgment-grants.json")
	writeGrant := func(hook string) {
		t.Helper()
		body := `{"uses":{"reviewer":{"task_id":"task-` + strconv.FormatInt(task, 10) + `","approved":true,"policy_revision":7,"permitted_data_categories":["review"],"qualified_capabilities":["` + hook + `"],"allowed_answerers":["jev","native"],"fallback_order":["jev","native"],"account_context":null,"usage_cap":null}}}`
		if err := os.WriteFile(grants, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		h.SetJudgmentGrants(grants)
	}
	writeGrant("missing-hook")
	missing := call(protocol.Request{Version: protocol.Version, Command: "judge-advice", Space: "work", TaskID: task, UseID: "reviewer", Text: `{"use":"reviewer"}`})
	if missing.Error == "" || !strings.Contains(missing.Error, "hook is not installed") {
		t.Fatalf("uninstalled hook was accepted: %+v", missing)
	}
	empty := `{"uses":{"reviewer":{"task_id":"task-` + strconv.FormatInt(task, 10) + `","approved":true,"policy_revision":7,"permitted_data_categories":["review"],"qualified_capabilities":[],"allowed_answerers":["jev","native"],"fallback_order":["jev","native"],"account_context":null,"usage_cap":null}}}`
	if err := os.WriteFile(grants, []byte(empty), 0o600); err != nil {
		t.Fatal(err)
	}
	inherited := call(protocol.Request{Version: protocol.Version, Command: "judge-advice", Space: "work", TaskID: task, UseID: "reviewer", Text: `{"decision_context":"review","options":[{"id":"grok-4-7-high","eligible":true}]}`})
	if inherited.Error == "" {
		t.Fatal("empty grant hooks inherited the host hook")
	}
	if body, err := os.ReadFile(log); err == nil && strings.Contains(string(body), "decision_context") {
		t.Fatalf("empty grant hooks started the key-bearing consumer: %s", body)
	}
	writeGrant("reviewer-hook")
	advised := call(protocol.Request{Version: protocol.Version, Command: "judge-advice", Space: "work", TaskID: task, UseID: "reviewer", Text: `{"decision_context":"review","options":[{"id":"grok-4-7-high","eligible":true}]}`})
	if advised.Error != "" || !strings.Contains(string(advised.Advice), `"outcome":"answered"`) {
		t.Fatalf("granted advice: %+v %s", advised, advised.Advice)
	}
	body, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "digest-start") || strings.Index(string(body), "digest-start") > strings.Index(string(body), "consumer-start") || !strings.Contains(string(body), "consumer-start") || !strings.Contains(string(body), `"fallback_order":["jev","native"]`) || !strings.Contains(string(body), `"qualified_capabilities":["reviewer-hook"]`) || !strings.Contains(string(body), `"permitted_data_categories":["review"]`) || !strings.Contains(string(body), `"eligible":true`) {
		t.Fatalf("advice did not use the grant: %s", body)
	}
	if strings.Contains(string(body), "task_grants") {
		t.Fatalf("launch grant was sent to the judge: %s", body)
	}
	starts := strings.Count(string(body), "consumer-start")
	wrong := `{"uses":{"reviewer":{"task_id":"task-other","approved":true,"policy_revision":7,"permitted_data_categories":["review"],"qualified_capabilities":["reviewer-hook"],"allowed_answerers":["jev","native"],"fallback_order":["jev","native"],"account_context":null,"usage_cap":null}}}`
	if err = os.WriteFile(grants, []byte(wrong), 0o600); err != nil {
		t.Fatal(err)
	}
	wrongScope := call(protocol.Request{Version: protocol.Version, Command: "judge-advice", Space: "work", TaskID: task, UseID: "reviewer", Text: `{"decision_context":"review","options":[{"id":"grok-4-7-high","eligible":true},{"id":"devin-swe2-high","eligible":true}]}`})
	if wrongScope.Error == "" || !strings.Contains(wrongScope.Error, "judgment grant") {
		t.Fatalf("wrong scope started advice: %+v", wrongScope)
	}
	writeGrant("unobserved-hook")
	unobserved := call(protocol.Request{Version: protocol.Version, Command: "judge-advice", Space: "work", TaskID: task, UseID: "reviewer", Text: `{"decision_context":"review","options":[{"id":"grok-4-7-high","eligible":true},{"id":"devin-swe2-high","eligible":true}]}`})
	if unobserved.Error == "" || !strings.Contains(unobserved.Error, "hook is not installed") {
		t.Fatalf("unobserved hook started advice: %+v", unobserved)
	}
	after, err := os.ReadFile(log)
	if err != nil || strings.Count(string(after), "consumer-start") != starts {
		t.Fatalf("wrong scope or an unobserved hook started the consumer: %s", after)
	}
	if err = os.WriteFile(mode, []byte("abstain"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeGrant("reviewer-hook")
	abstained := call(protocol.Request{Version: protocol.Version, Command: "judge-advice", Space: "work", TaskID: task, UseID: "reviewer", Text: `{"decision_context":"review","options":[{"id":"grok-4-7-high","eligible":true},{"id":"devin-swe2-high","eligible":true}]}`})
	if !strings.Contains(abstained.Error, "judge abstained") {
		t.Fatalf("typed abstention was not distinct: %s", abstained.Error)
	}
	if err = os.WriteFile(mode, []byte("unusable"), 0o600); err != nil {
		t.Fatal(err)
	}
	unusable := call(protocol.Request{Version: protocol.Version, Command: "judge-advice", Space: "work", TaskID: task, UseID: "reviewer", Text: `{"decision_context":"review","options":[{"id":"grok-4-7-high","eligible":true},{"id":"devin-swe2-high","eligible":true}]}`})
	if !strings.Contains(unusable.Error, "not usable") || strings.Contains(unusable.Error, "abstained") {
		t.Fatalf("unusable output was treated as abstention: %s", unusable.Error)
	}
}

func TestAdmissionRecoveryKeepsTheExactReceipt(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	for _, state := range []string{"reserved", "active", "uncertain", "settled", "failed", "released"} {
		task := startSelectionTask(t, call, "recover-"+state)
		checkout := t.TempDir()
		root, err := comparableCheckout(checkout)
		if err != nil {
			t.Fatal(err)
		}
		namespace := t.TempDir()
		policy := filepath.Join(t.TempDir(), "policy.json")
		if err = os.WriteFile(policy, []byte(`{"version":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		wantID := "rsv-" + state
		attempt := fmt.Sprintf(`{"operation":"reserve","namespace":%q,"checkout":%q,"assignment":"attempt-1","role":"worker","template":"grok-4-7-high-worker","task":"task-%d","policy_path":%q,"policy_revision":"rev","template_revision":"trev"}`, namespace, root, task, policy)
		if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{Role: "worker", State: "completed", Template: "grok-4-7-high-worker", PolicyPath: policy, PolicyRevision: "rev", TemplateRevision: "trev", HelperState: "completed", Coordination: namespace, AdmissionAttempt: attempt, Text: "recover"}); err != nil {
			t.Fatal(err)
		}
		receipt := fmt.Sprintf(`[{"reservation_id":%q,"task_id":"task-%d","assignment_id":"attempt-1","role":"worker","template":"grok-4-7-high-worker","checkout":%q,"state":%q,"policy_revision":"rev","template_revision":"trev"}]`, wantID, task, root, state)
		release := fmt.Sprintf(`{"reservation_id":%q,"state":%q}`, wantID, state)
		routes := &scriptedRoutes{envelopes: []route.Envelope{
			{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
			{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(receipt)},
			{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(release)},
		}}
		h.SetRoutes(routes)
		got := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
		if strings.Contains(got.Error, "did not start") {
			t.Fatalf("%s was treated as nonstart: %s", state, got.Error)
		}
		seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
		if err != nil || seen.Selection == nil || seen.Selection.ReservationID != wantID {
			t.Fatalf("%s recovered id: %+v %v %s", state, seen.Selection, err, got.Error)
		}
		var released bool
		for _, args := range routes.args {
			if len(args) > 0 && args[0] == "release" && containsArg(args, wantID) {
				released = true
			}
		}
		if state == "settled" || state == "failed" || state == "released" {
			if released {
				t.Fatalf("%s replayed a terminal receipt: %v", state, routes.args)
			}
			if seen.Selection.ReservationState != state {
				t.Fatalf("%s did not keep the terminal state: %s", state, seen.Selection.ReservationState)
			}
			continue
		}
		if !released {
			t.Fatalf("%s release did not use the recovered receipt: %v", state, routes.args)
		}
	}
	task := startSelectionTask(t, call, "recover-empty")
	checkout := t.TempDir()
	namespace := t.TempDir()
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	attempt := fmt.Sprintf(`{"operation":"reserve","namespace":%q,"checkout":%q,"assignment":"attempt-1","role":"worker","template":"grok-4-7-high-worker","task":"task-%d","policy_path":%q}`, namespace, root, task, policy)
	if _, err = h.store.SaveSelection(context.Background(), "work", task, store.Selection{Role: "worker", State: "completed", Template: "grok-4-7-high-worker", PolicyPath: policy, HelperState: "completed", Coordination: namespace, AdmissionAttempt: attempt, Text: "empty"}); err != nil {
		t.Fatal(err)
	}
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(`[]`)}}})
	empty := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if !strings.Contains(empty.Error, "uncertain") || strings.Contains(empty.Error, "did not start") {
		t.Fatalf("empty list: %s", empty.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || seen.Selection.ReservationID != "" || seen.Selection.ReservationState == "released" {
		t.Fatalf("empty list cleared the attempt: %+v %v", seen.Selection, err)
	}
}

func admissionAgain(h *Host, task int64, checkout, namespace string) error {
	_, err := h.admitWorker(context.Background(), protocol.Request{Space: "work", TaskID: task, Admission: "reserve", Checkout: checkout, Cwd: checkout, Coordination: namespace, Origin: "app"}, 1)
	return err
}

func TestIsolationUsesTheConfiguredPolicy(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "isolated-policy")
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{Role: "worker", State: "completed", Template: "grok-4-7-high-worker", HelperState: "completed", PolicyPath: policy, Text: "configured"}); err != nil {
		t.Fatal(err)
	}
	routes := &scriptedRoutes{envelopes: []route.Envelope{{Schema: route.InvocationSchema, State: "absent"}}}
	h.SetRoutes(routes)
	checkout := t.TempDir()
	h.helperCheckout = checkout
	absent, err := h.helperAbsentOrDisabled(context.Background(), checkout)
	if err != nil || !absent {
		t.Fatalf("a missing route artifact was not absence: %v %v", absent, err)
	}
	artifact := filepath.Join(checkout, "tools", "route", "target", "release", "sum-route")
	if err = os.MkdirAll(filepath.Dir(artifact), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(artifact, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	disabled, err := h.helperAbsentOrDisabled(context.Background(), checkout)
	if err != nil || disabled {
		t.Fatalf("a missing guessed default policy was treated as disablement: %v %v", disabled, err)
	}
	gap, err := h.confirmedHelperGap(&store.Selection{PolicyPath: filepath.Join(t.TempDir(), "missing-policy.json")})
	if err != nil || gap {
		t.Fatalf("a missing selection policy was treated as disablement: %v %v", gap, err)
	}
	if err = os.WriteFile(filepath.Join(checkout, "routing-policy.json"), []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	present, err := h.helperAbsentOrDisabled(context.Background(), checkout)
	if err != nil || present {
		t.Fatalf("a present routing policy was treated as isolation: %v %v", present, err)
	}
	if len(routes.args) != 0 {
		t.Fatalf("isolation used a reservations probe: %#v", routes.args)
	}
	completed, err := h.currentIsolation(context.Background(), t.TempDir(), "")
	if err != nil || completed {
		t.Fatalf("a configured helper with no current policy was treated as isolated: %v %v", completed, err)
	}
	h.helperCheckout = ""
	empty, err := h.currentIsolation(context.Background(), t.TempDir(), "")
	if err != nil || empty {
		t.Fatalf("an unset helper checkout was treated as isolated: %v %v", empty, err)
	}
}

func TestRequestAuthorityFlagsAreNotTrusted(t *testing.T) {
	t.Parallel()
	_, err := verifiedJudgmentSubject(`{"exact_grant_matches":true,"input":{"account_standing_grant":true}}`, "inside_approved_job", "work", nil, judgmentGrant{}, nil)
	if err == nil || !strings.Contains(err.Error(), "unverified authority") {
		t.Fatalf("request authority was accepted: %v", err)
	}
	subject, err := verifiedJudgmentSubject(`{"action_shape":"ordinary_add"}`, "inside_approved_job", "work", nil, judgmentGrant{hooks: []string{"hook"}}, []string{"hook"})
	if err != nil || strings.Contains(string(subject), "same_task") || strings.Contains(string(subject), "qualified_hook_observed") || strings.Contains(string(subject), "exact_grant_matches") {
		t.Fatalf("weak scope was treated as verified: %s %v", subject, err)
	}
	if _, err = verifiedJudgmentSubject(`null`, "inside_approved_job", "work", nil, judgmentGrant{}, nil); err == nil {
		t.Fatal("null judgment input was accepted")
	}
}

func TestGitProbeFailureIsNotAMissingRepository(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	if err := exec.Command("git", "-C", repo, "init").Run(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", repo, "rev-parse", "--verify", "does-not-exist")
	_, err := cmd.Output()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || gitNotRepository(exitErr) {
		t.Fatalf("a missing revision was treated as a non-Git launch: %v", err)
	}
	plain := t.TempDir()
	cmd = exec.Command("git", "-C", plain, "rev-parse", "--show-toplevel")
	_, err = cmd.Output()
	exitErr, ok = err.(*exec.ExitError)
	if !ok || !gitNotRepository(exitErr) {
		t.Fatalf("a directory outside a repository was not recognized: %v", err)
	}
}

func TestFixedLaunchKeepsEveryArgument(t *testing.T) {
	t.Parallel()
	argv := []string{"/bin/grok", "--model", "grok-4"}
	req := protocol.Request{Argv: argv}
	selection := &store.Selection{Launch: []byte(`{"launch_digest":"` + argvDigest(argv) + `","executable":"/bin/grok"}`)}
	if err := verifiedLaunch(&req, selection); err != nil {
		t.Fatal(err)
	}
	if strings.Join(req.Argv, "\x00") != strings.Join(argv, "\x00") {
		t.Fatalf("arguments dropped: %#v", req.Argv)
	}
	req.Argv = []string{"/bin/grok"}
	if err := verifiedLaunch(&req, selection); err == nil {
		t.Fatal("a shortened command matched the saved digest")
	}
}

func TestRecoveryRejectsAnOmittedSavedRole(t *testing.T) {
	t.Parallel()
	task := store.WorkTask{Selection: &store.Selection{ReservationID: "rsv-1", AdmissionAttempt: `{"operation":"reserve","role":"worker","policy_revision":"rev","template_revision":"trev","checkout":"/checkout"}`}}
	receipt := admissionReceipt("rsv-1", "reserved", "/checkout")
	receipt.PolicyRevision = "rev"
	receipt.TemplateRevision = "trev"
	if recoveryMatch(receipt, task, "/checkout") {
		t.Fatal("omitted role matched a saved attempt")
	}
}

func admissionReceipt(id, state, checkout string) admission.Receipt {
	return admission.Receipt{ID: id, State: state, Checkout: checkout, Namespace: "ns"}
}

func sharedReceiptJSON(task int64, assignment, root, namespace, state, claim string) string {
	return fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":%q,"dispatch_claim":%q}]`, task, assignment, root, namespace, state, claim)
}

func completedEnvelope(output string) route.Envelope {
	return route.Envelope{Schema: route.InvocationSchema, State: "completed", Output: json.RawMessage(output)}
}

func exitCode(code int) *int {
	return &code
}

func saveOwnedSelection(t *testing.T, h *Host, task int64, checkout, namespace, root, state, text string) string {
	t.Helper()
	assignment := fmt.Sprintf("task-%d-selection", task)
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q}`, assignment, root, namespace)
	if _, err := h.store.SaveSelection(context.Background(), "work", task, store.Selection{
		Role: "worker", State: "completed", Template: "grok-4-7-high-worker", Harness: "grok", HelperState: "completed",
		ReservationID: "rsv-owned", ReservationState: state, Coordination: namespace, AdmissionAttempt: attempt,
		Launch: []byte(`{"harness":"grok","executable":"grok","command_argv":["grok"],"host":"local"}`), Text: text,
	}); err != nil {
		t.Fatal(err)
	}
	return assignment
}

func beginOwnedLaunch(t *testing.T, h *Host, task int64, root string) store.WorkIntent {
	t.Helper()
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, OriginalHost: "local", ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	return intent
}

func beginQualifiedOwnedLaunch(t *testing.T, h *Host, task int64, root string) store.WorkIntent {
	t.Helper()
	spec := store.LaunchSpec{Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: root, OriginalHost: "local", OriginalAccount: "scripted-account", OriginalCoreID: "scripted-core", OriginalCoreGeneration: 1, ReservationID: "rsv-owned", TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"}
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, spec)
	if err != nil {
		t.Fatal(err)
	}
	return intent
}

func TestHCTerminalSurvivesAFailedSettlement(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "hc-terminal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "saved termination")
	intent := beginQualifiedOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	launcher.found = []store.ListedTerminal{{Address: "t7", Terminal: true}}
	launcher.terminal = &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		completedEnvelope(sharedReceiptJSON(task, assignment, root, namespace, "active", claim)),
		{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"reservation-not-releasable"}},
		completedEnvelope(sharedReceiptJSON(task, assignment, root, namespace, "active", claim)),
	}})
	first := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if !strings.Contains(first.Error, "admission effect is uncertain and must be reconciled") {
		t.Fatalf("a failed settlement was not kept unresolved: %s", first.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 {
		t.Fatal(err)
	}
	if seen.Intents[0].Outcome != "hc-terminal" || seen.Intents[0].Address != "t7" || seen.Writer == nil || !seen.Writer.Claimed {
		t.Fatalf("a failed settlement dropped the HC termination: %+v writer=%+v", seen.Intents[0], seen.Writer)
	}
	launcher.found = []store.ListedTerminal{{Address: "t7", Terminal: true}}
	settled := sharedReceiptJSON(task, assignment, root, namespace, "settled", claim)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		completedEnvelope(settled),
		completedEnvelope(settled),
	}})
	second := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if second.Error != "" {
		t.Fatalf("a saved termination was dropped: %s", second.Error)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].State != "reconciled_lost" || seen.Intents[0].Outcome != "finished" || seen.Intents[0].Address != "t7" {
		t.Fatalf("a saved termination was dropped: %+v %v", seen.Intents, err)
	}
}

func TestRejectedTerminalIsNotAnOrdinaryFinish(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "rejected-terminal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "rejected terminal")
	intent := beginQualifiedOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "rejected", Address: "t7"}); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	launcher.found = []store.ListedTerminal{{Address: "t7", Terminal: true}}
	launcher.terminal = &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
	failed := sharedReceiptJSON(task, assignment, root, namespace, "failed", claim)
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		completedEnvelope(failed),
		completedEnvelope(failed),
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("rejected terminal was not readable: %s", reconciled.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 {
		t.Fatal(err)
	}
	if seen.Intents[0].State != "rejected" || seen.Intents[0].Outcome != "rejected" || seen.Intents[0].Address != "t7" {
		t.Fatalf("a rejected launch was recorded as an ordinary finish: %s %s %s", seen.Intents[0].State, seen.Intents[0].Outcome, seen.Intents[0].Address)
	}
}

func TestDiscoveredTerminalAddressIsKept(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "found-address")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "found address")
	intent := beginQualifiedOwnedLaunch(t, h, task, root)
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_intents SET state='ambiguous', outcome='ambiguous', hc_address='' WHERE id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	launcher.found = []store.ListedTerminal{{Address: "unrelated", Name: "other", Terminal: true}, {Address: "t-found", Name: seen.Intents[0].Name, Terminal: true}}
	launcher.terminal = &terminalReadback{Address: "t-found", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		completedEnvelope(sharedReceiptJSON(task, assignment, root, namespace, "active", claim)),
		{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"reservation-not-releasable"}},
		completedEnvelope(sharedReceiptJSON(task, assignment, root, namespace, "active", claim)),
	}})
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if !strings.Contains(reconciled.Error, "admission effect is uncertain and must be reconciled") {
		t.Fatalf("a failed settlement hid the discovered address: %s", reconciled.Error)
	}
	if len(launcher.readbackCalls) != 1 || launcher.readbackCalls[0] != "t-found" {
		t.Fatalf("addressless recovery read unrelated terminals: %v", launcher.readbackCalls)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Address != "t-found" || seen.Intents[0].Outcome != "hc-terminal" {
		t.Fatalf("a discovered terminal address was dropped: %+v %v", seen.Intents, err)
	}
}

func TestRecordedFinishDoesNotReread(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "no-reread")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "recorded finish")
	intent := beginQualifiedOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	launcher.found = []store.ListedTerminal{{Address: "t7", Terminal: true}}
	launcher.terminal = &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
	active := sharedReceiptJSON(task, assignment, root, namespace, "active", claim)
	settled := sharedReceiptJSON(task, assignment, root, namespace, "settled", claim)
	reply := fmt.Sprintf(`{"reservation_id":"rsv-owned","state":"settled","dispatch_claim":%q}`, claim)
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		completedEnvelope(active),
		completedEnvelope(reply),
		completedEnvelope(settled),
	}}
	h.SetRoutes(routes)
	first := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if first.Error != "" {
		t.Fatalf("finished reconcile was not readable: %s", first.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "finished" {
		t.Fatalf("finished reconcile was not recorded: %+v %v", seen.Intents, err)
	}
	again := &scriptedRoutes{}
	h.SetRoutes(again)
	second := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if second.Error != "" || len(again.args) != 0 {
		t.Fatalf("a recorded finish reported a later shared read: %s", second.Error)
	}
}

func TestLiveListRowPrecedesATerminalRow(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "list-order")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "list order")
	intent := beginOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	launcher.found = []store.ListedTerminal{{Address: "t7", Live: true}, {Address: "t7", Terminal: true}}
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome == "finished" || seen.Intents[0].Outcome == "hc-terminal" || seen.Intents[0].State == "reconciled_lost" {
		t.Fatalf("a later terminal row overrode a live list row: %+v %s %v", seen.Intents, reconciled.Error, err)
	}
	if reconciled.Error != "" {
		t.Fatalf("a live list row was not readable: %s", reconciled.Error)
	}
}

func TestCloseAndCancelRefuseTheSameSharedHold(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "same-hold")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Released, "shared hold")
	held := sharedReceiptJSON(task, assignment, root, namespace, "active", "")
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(held), completedEnvelope(held)}})
	closed := call(protocol.Request{Version: protocol.Version, Command: "close-task", Space: "work", TaskID: task, Text: "done", Authority: "owner", RequestID: "same-hold-close", ExpectedRevision: 2})
	if !strings.Contains(closed.Error, "settle the live or uncertain reservation first") {
		t.Fatalf("close accepted a held shared receipt: %s", closed.Error)
	}
	cancelled := call(protocol.Request{Version: protocol.Version, Command: "cancel-task", Space: "work", TaskID: task, RequestID: "same-hold-cancel", ExpectedRevision: 2})
	if !strings.Contains(cancelled.Error, "settle the live or uncertain reservation first") {
		t.Fatalf("cancel accepted a held shared receipt: %s", cancelled.Error)
	}
	released := sharedReceiptJSON(task, assignment, root, namespace, "released", "")
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(released)}})
	closed = call(protocol.Request{Version: protocol.Version, Command: "close-task", Space: "work", TaskID: task, Text: "done", Authority: "owner", RequestID: "same-hold-close-final", ExpectedRevision: 2})
	if closed.Error != "" || closed.Task.Lifecycle != "done" {
		t.Fatalf("a terminal shared receipt blocked close: %s %+v", closed.Error, closed.Task.Lifecycle)
	}
}

func TestExplicitReleaseFailureStaysUnresolved(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "release-unresolved")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Released, "unresolved release")
	held := sharedReceiptJSON(task, assignment, root, namespace, "reserved", "")
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		completedEnvelope(held),
		{Schema: route.InvocationSchema, State: "failed", ExitCode: exitCode(2), Diagnostics: []string{"reservation-not-releasable"}},
		completedEnvelope(held),
		completedEnvelope(held),
	}}
	h.SetRoutes(routes)
	released := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if released.Error != "reservation-not-releasable" {
		t.Fatalf("a resolver refusal was reported as unknown: %s", released.Error)
	}
	invoked := false
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "release" {
			invoked = true
		}
	}
	if !invoked {
		t.Fatal("an unresolved release did not reach the resolver")
	}
	closed := call(protocol.Request{Version: protocol.Version, Command: "close-task", Space: "work", TaskID: task, Text: "done", Authority: "owner", RequestID: "release-unresolved-close", ExpectedRevision: currentTaskRevision(t, call, task)})
	if !strings.Contains(closed.Error, "settle the live or uncertain reservation first") {
		t.Fatalf("close accepted an unresolved release: %s", closed.Error)
	}
	cancelled := call(protocol.Request{Version: protocol.Version, Command: "cancel-task", Space: "work", TaskID: task, RequestID: "release-unresolved-cancel", ExpectedRevision: currentTaskRevision(t, call, task)})
	if !strings.Contains(cancelled.Error, "settle the live or uncertain reservation first") {
		t.Fatalf("cancel accepted an unresolved release: %s", cancelled.Error)
	}
}

func TestLiveReplyDoesNotPromoteSavedTermination(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "live-marker")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "live marker")
	intent := beginOwnedLaunch(t, h, task, root)
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_intents SET state='ambiguous', outcome='hc-terminal-rejected', hc_address='t7' WHERE id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	launcher.found = []store.ListedTerminal{{Address: "t7", Live: true}, {Address: "t7", Terminal: true}}
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("a live reply was not readable: %s", reconciled.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "hc-terminal-rejected" || seen.Intents[0].State == "reconciled_lost" || seen.Intents[0].Outcome == "finished" {
		t.Fatalf("a live reply promoted a saved termination: %+v %v", seen.Intents, err)
	}
	if seen.Selection == nil || !strings.Contains(seen.Selection.AdmissionAttempt, `"terminal_conflict":"`+strconv.FormatInt(intent.ID, 10)+`"`) {
		t.Fatalf("a contradicted termination was not retained: %+v", seen.Selection)
	}
	launcher.listOK = false
	launcher.found = nil
	unreadable := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if unreadable.Error != "" {
		t.Fatalf("an unreadable list after a contradiction was not readable: %s", unreadable.Error)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "hc-terminal-rejected" || seen.Intents[0].State == "reconciled_lost" || seen.Intents[0].Outcome == "finished" {
		t.Fatalf("an unreadable list settled a contradicted termination: %+v %v", seen.Intents, err)
	}
}

func TestAddresslessTerminalNeedsOneIdentity(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "addressless")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "addressless")
	intent := beginOwnedLaunch(t, h, task, root)
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_intents SET state='ambiguous', outcome='ambiguous', hc_address='' WHERE id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 {
		t.Fatal(err)
	}
	launcher.found = []store.ListedTerminal{{Address: "t-found", Name: seen.Intents[0].Name, Terminal: true}}
	launcher.terminal = &terminalReadback{Address: "t-found", Name: intent.Name, Host: "local", TaskID: task, Attempt: intent.Ordinal + 1, Finished: true}
	unmatched := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if unmatched.Error != "" || len(unmatched.Task.Intents) == 0 || unmatched.Task.Intents[0].Outcome == "hc-terminal" || unmatched.Task.Intents[0].Outcome == "finished" {
		t.Fatalf("a label-free lead accepted another attempt: %+v", unmatched)
	}
	launcher.found = []store.ListedTerminal{{Address: "t-found", Name: seen.Intents[0].Name, TaskID: task, Attempt: seen.Intents[0].Ordinal, Terminal: true}, {Address: "t-found", Live: true}}
	launcher.terminal = &terminalReadback{Address: "t-found", Name: intent.Name, Host: "local", TaskID: task, Attempt: intent.Ordinal, Finished: true}
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if reconciled.Error != "" {
		t.Fatalf("a contradicted addressless list was not readable: %s", reconciled.Error)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Address != "" || seen.Intents[0].Outcome == "hc-terminal" || seen.Intents[0].Outcome == "finished" {
		t.Fatalf("a contradicted addressless list saved settlement evidence: %+v %v", seen.Intents, err)
	}
}

func TestConfirmedFinishDoesNotReread(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "confirmed-finish")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "confirmed finish")
	intent := beginOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_selections SET reservation_state=? WHERE task_id=?`, admission.Settled, task); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE work_intents SET outcome='finished' WHERE id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE work_writers SET claimed=0 WHERE intent_id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "finished" || seen.Writer == nil || seen.Writer.IntentID != intent.ID {
		t.Fatalf("the confirmed finish was not visible: %+v writer=%+v %v", seen.Intents, seen.Writer, err)
	}
	launcher.finished = true
	routes := &scriptedRoutes{}
	h.SetRoutes(routes)
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if observed.Error != "" || len(routes.args) != 0 {
		t.Fatalf("a confirmed finish reported a later shared read: %s", observed.Error)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "finished" {
		t.Fatalf("a confirmed finish was reopened: %+v %v", seen.Intents, err)
	}
	closed := call(protocol.Request{Version: protocol.Version, Command: "close-task", Space: "work", TaskID: task, Text: "done", Authority: "owner", RequestID: "confirmed-finish-close", ExpectedRevision: currentTaskRevision(t, call, task)})
	if closed.Error != "" || len(routes.args) != 0 {
		t.Fatalf("a confirmed finish was blocked by an absent helper: %s", closed.Error)
	}
}

func TestTimedOutReleaseStaysPending(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "release-timeout")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Released, "timed out release")
	held := sharedReceiptJSON(task, assignment, root, namespace, "reserved", "")
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{
		completedEnvelope(held),
		{Schema: route.InvocationSchema, State: "timed-out", Diagnostics: []string{"resolver deadline"}},
	}})
	released := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if !strings.Contains(released.Error, "admission effect is uncertain and must be reconciled") {
		t.Fatalf("a timed-out release was not kept pending: %s", released.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("a timed-out release did not keep pending evidence: %+v %v", seen.Selection, err)
	}
	overlapRoutes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(held)}}
	h.SetRoutes(overlapRoutes)
	overlap := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if !strings.Contains(overlap.Error, "admission effect is uncertain") {
		t.Fatalf("an overlapping release was not refused: %+v", overlap)
	}
	for _, args := range overlapRoutes.args {
		if len(args) != 0 && args[0] == "release" {
			t.Fatal("an overlapping release reached the resolver")
		}
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("the overlapping release retired the original operation: %+v %v", seen.Selection, err)
	}
	before := len(launcher.args)
	launch := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: task, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout, Coordination: namespace})
	if !strings.Contains(launch.Error, "admission effect is uncertain") || len(launcher.args) != before {
		t.Fatalf("a launch bypassed the pending operation: %+v", launch)
	}
	h.SetRoutes(&scriptedRoutes{})
	closed := call(protocol.Request{Version: protocol.Version, Command: "close-task", Space: "work", TaskID: task, Text: "done", Authority: "owner", RequestID: "pending-release-close", ExpectedRevision: currentTaskRevision(t, call, task)})
	if !strings.Contains(closed.Error, "settle the live or uncertain reservation first") {
		t.Fatalf("close accepted a pending release: %s", closed.Error)
	}
}

func TestClosedTaskRefusesAdmission(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "closed-admit")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Released, "closed admit")
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(sharedReceiptJSON(task, fmt.Sprintf("task-%d-selection", task), root, namespace, "released", ""))}})
	closed := call(protocol.Request{Version: protocol.Version, Command: "close-task", Space: "work", TaskID: task, Text: "done", Authority: "owner", RequestID: "closed-admit-close", ExpectedRevision: currentTaskRevision(t, call, task)})
	if closed.Error != "" {
		t.Fatalf("close was not readable: %s", closed.Error)
	}
	admitted := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if !strings.Contains(admitted.Error, "admission refused: the task is closed") {
		t.Fatalf("a closed task accepted admission: %s", admitted.Error)
	}
}

func TestClosedLaunchDoesNotReserve(t *testing.T) {
	t.Parallel()
	h, dir, call, _ := serveSelection(t)
	defer h.Close()
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	launchClosed := func(task int64, name string) *scriptedRoutes {
		t.Helper()
		checkout := t.TempDir()
		namespace := t.TempDir()
		root, err := comparableCheckout(checkout)
		if err != nil {
			t.Fatal(err)
		}
		saveOwnedSelection(t, h, task, checkout, namespace, root, "", name)
		policy := filepath.Join(t.TempDir(), "policy.json")
		if err = os.WriteFile(policy, []byte(`{"templates":{"grok-4-7-high-worker":{}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`UPDATE work_selections SET policy_revision='rev', template_revision='trev', policy_path=?, reservation_id='', reservation_state='' WHERE task_id=?`, policy, task); err != nil {
			t.Fatal(err)
		}
		routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope("[]"), completedEnvelope(`{"reservation_id":"rsv-closed","state":"reserved"}`)}}
		h.SetRoutes(routes)
		launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: task, Profile: "grok-4-7-high-worker", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout, Coordination: namespace})
		for _, args := range routes.args {
			if len(args) > 0 && args[0] == "reserve" {
				t.Fatalf("automatic reserve ran after %s", name)
			}
		}
		if !strings.Contains(launched.Error, "launch refused: the task is closed") {
			t.Fatalf("a %s task reserved a launch: %s", name, launched.Error)
		}
		return routes
	}
	task := startSelectionTask(t, call, "closed-launch")
	closed := call(protocol.Request{Version: protocol.Version, Command: "close-task", Space: "work", TaskID: task, Text: "done", Authority: "owner", RequestID: "closed-launch-close", ExpectedRevision: currentTaskRevision(t, call, task)})
	if closed.Error != "" {
		t.Fatalf("close was not readable: %s", closed.Error)
	}
	for _, args := range launchClosed(task, "closed").args {
		if len(args) > 0 && args[0] == "reserve" {
			t.Fatal("automatic reserve ran after close")
		}
	}
	dropped := startSelectionTask(t, call, "dropped-launch")
	cancelled := call(protocol.Request{Version: protocol.Version, Command: "cancel-task", Space: "work", TaskID: dropped, RequestID: "dropped-launch-cancel", ExpectedRevision: currentTaskRevision(t, call, dropped)})
	if cancelled.Error != "" {
		t.Fatalf("cancel was not readable: %s", cancelled.Error)
	}
	for _, args := range launchClosed(dropped, "dropped").args {
		if len(args) > 0 && args[0] == "reserve" {
			t.Fatal("automatic reserve ran after cancel")
		}
	}
}

func TestNonstartDoesNotConfirmTheHold(t *testing.T) {
	t.Parallel()
	h, dir, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "nonstart-hold")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Reserved, "nonstart hold")
	intent := beginOwnedLaunch(t, h, task, root)
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_intents SET state='nonstart', outcome='nonstart' WHERE id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	closed := call(protocol.Request{Version: protocol.Version, Command: "close-task", Space: "work", TaskID: task, Text: "done", Authority: "owner", RequestID: "nonstart-hold-close", ExpectedRevision: currentTaskRevision(t, call, task)})
	if !strings.Contains(closed.Error, "settle the live or uncertain reservation first") {
		t.Fatalf("a local nonstart confirmed the hold: %s", closed.Error)
	}
	if _, err = closeStoreTaskForTest(h.store, context.Background(), "work", task, 1, "done", "owner"); err == nil {
		t.Fatal("store treated a local nonstart as confirmed")
	}
}

func TestExactReadbackClearsPendingEffect(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "pending-clear")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Reserved, "pending clear")
	held := sharedReceiptJSON(task, assignment, root, namespace, "reserved", "")
	released := sharedReceiptJSON(task, assignment, root, namespace, "released", "")
	h.SetRoutes(&scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(held), completedEnvelope(released)}})
	done := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if done.Error != "" {
		t.Fatalf("an exact release was not confirmed: %s", done.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || strings.Contains(seen.Selection.AdmissionAttempt, `"pending_effect"`) {
		t.Fatalf("an exact readback left a pending effect: %+v %v", seen.Selection, err)
	}
}

func TestSettlementDecisionsUseAnIndependentTable(t *testing.T) {
	t.Parallel()
	states := []string{"", "started", "ambiguous", "reconciled_lost", "rejected", "nonstart"}
	outcomes := []string{"", "started", "finished", "rejected", "hc-terminal", "hc-terminal-rejected", "nonstart"}
	sharedConfirmed := map[string]bool{
		"reconciled_lost/finished": true,
		"rejected/rejected":        true,
		"started/finished":         true,
	}
	confirmed := 0
	for _, state := range states {
		for _, outcome := range outcomes {
			want := sharedConfirmed[state+"/"+outcome]
			if confirmedSettlement(state, outcome) != want {
				t.Fatalf("confirmed settlement disagreed for %s/%s in the six-by-seven table, which is not every string", state, outcome)
			}
			if want {
				confirmed++
			}
			if outcome == "hc-terminal" || outcome == "hc-terminal-rejected" {
				if admissionOutcome(state, outcome) == "finished" || admissionOutcome(state, outcome) == "failed" {
					t.Fatalf("a saved termination was promoted: %s/%s", state, outcome)
				}
			}
		}
	}
	if confirmed != 3 {
		t.Fatalf("confirmed pairs were not exactly the three shared finishes: %d", confirmed)
	}
	if confirmedSettlement("nonstart", "nonstart") {
		t.Fatal("a local nonstart was treated as shared settlement")
	}
	cases := []struct {
		saved    string
		listOK   bool
		rows     []store.ListedTerminal
		live     bool
		address  string
		identity bool
	}{
		{saved: "t7", listOK: false, rows: []store.ListedTerminal{{Address: "t7", Terminal: true}}, live: false, identity: false},
		{saved: "t7", listOK: true, rows: []store.ListedTerminal{{Address: "t7", Live: true}}, live: true, identity: false},
		{saved: "t7", listOK: true, rows: []store.ListedTerminal{{Address: "t7", Terminal: true}}, live: false, address: "t7", identity: true},
		{saved: "", listOK: true, rows: []store.ListedTerminal{{Address: "", Name: "w1-1", TaskID: 1, Attempt: 1, Terminal: true}}, live: false, identity: false},
		{saved: "", listOK: true, rows: []store.ListedTerminal{{Address: "t-found", Name: "w1-1", TaskID: 1, Attempt: 1, Terminal: true}, {Address: "t-other", Name: "w1-1", TaskID: 1, Attempt: 1, Terminal: true}}, live: false, identity: false},
		{saved: "", listOK: true, rows: []store.ListedTerminal{{Address: "t-found", Name: "w1-1", TaskID: 1, Attempt: 1, Terminal: true}, {Address: "t-found", Live: true}}, live: true, identity: false},
		{saved: "t7", listOK: true, rows: []store.ListedTerminal{{Address: "t7", Terminal: true}, {Address: "other", Name: "w1-1", TaskID: 1, Attempt: 1, Live: true}}, live: false, address: "t7", identity: true},
	}
	for _, item := range cases {
		intent := store.WorkIntent{Address: item.saved, Name: "w1-1", Ordinal: 1}
		if got := listContradictsSavedTerminal(intent, 1, item.listOK, item.rows); got != item.live {
			t.Fatalf("selected list example disagreed for %q %+v: got %v; these seven rows are not every list shape", item.saved, item.rows, got)
		}
		address, ok := listedTerminalAddress(intent, 1, item.listOK, item.rows)
		if ok != item.identity || address != item.address {
			t.Fatalf("terminal identity disagreed for %q %+v: got %q %v", item.saved, item.rows, address, ok)
		}
	}
}

func TestCanonicalAliasReachesLaunch(t *testing.T) {
	t.Parallel()
	h, dir, call, _ := serveSelection(t)
	defer h.Close()
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	aliasTask := startSelectionTask(t, call, "alias-launch")
	saveOwnedSelection(t, h, aliasTask, checkout, namespace, root, admission.Reserved, "alias")
	if _, err = db.Exec(`UPDATE work_selections SET launch_json=? WHERE task_id=?`, `{"harness":"grok","executable":"/home/u/.grok/downloads/grok-macos-aarch64","command_argv":["/usr/local/bin/worker"],"no_daemon":false}`, aliasTask); err != nil {
		t.Fatal(err)
	}
	alias := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: aliasTask, Profile: "grok-4-7-high-worker", Harness: "grok", Parentage: "no_parent", Cwd: checkout, Coordination: namespace})
	if strings.Contains(alias.Error, "argv does not match the verified launch") {
		t.Fatalf("a canonical-only alias was refused: %s", alias.Error)
	}
	mismatchCheckout := t.TempDir()
	mismatchNamespace := t.TempDir()
	mismatchRoot, err := comparableCheckout(mismatchCheckout)
	if err != nil {
		t.Fatal(err)
	}
	mismatchTask := startSelectionTask(t, call, "mismatch-launch")
	saveOwnedSelection(t, h, mismatchTask, mismatchCheckout, mismatchNamespace, mismatchRoot, admission.Reserved, "mismatch")
	if _, err = db.Exec(`UPDATE work_selections SET launch_json=? WHERE task_id=?`, `{"harness":"devin","executable":"/opt/devin","command_argv":["/usr/local/bin/worker"],"no_daemon":false}`, mismatchTask); err != nil {
		t.Fatal(err)
	}
	mismatch := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: mismatchTask, Profile: "grok-4-7-high-worker", Harness: "devin", Parentage: "no_parent", Cwd: mismatchCheckout, Coordination: mismatchNamespace})
	if !strings.Contains(mismatch.Error, "argv does not match the verified launch") {
		t.Fatalf("a true mismatch was accepted: %s", mismatch.Error)
	}
}

func TestLiveGetRetainsASavedTermination(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "live-get")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "live get")
	intent := beginOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_intents SET state='ambiguous', outcome='hc-terminal-rejected', hc_address='t7' WHERE id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if observed.Error != "" {
		t.Fatalf("a live get was not readable: %s", observed.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "hc-terminal-rejected" || seen.Intents[0].State == "reconciled_lost" {
		t.Fatalf("a live get promoted a saved termination: %+v %v", seen.Intents, err)
	}
	if seen.Selection == nil || !strings.Contains(seen.Selection.AdmissionAttempt, `"terminal_conflict":"`+strconv.FormatInt(intent.ID, 10)+`"`) {
		t.Fatalf("a live get did not retain the contradiction: %+v", seen.Selection)
	}
	launcher.listOK = false
	unreadable := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if unreadable.Error != "" {
		t.Fatalf("an unreadable list after a live get was not readable: %s", unreadable.Error)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "hc-terminal-rejected" || seen.Intents[0].Outcome == "finished" {
		t.Fatalf("an unreadable list settled a live contradiction: %+v %v", seen.Intents, err)
	}
}

func TestLiveGetKeepsTheHoldWhenTheConflictCannotBeRecorded(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "missing-conflict-owner")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "missing owner")
	intent := beginOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work_intents SET state='ambiguous', outcome='hc-terminal-rejected', hc_address='t7', reservation_id='missing' WHERE id=?`, intent.ID); err != nil {
		t.Fatal(err)
	}
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if !strings.Contains(observed.Error, "terminal conflict was not written") {
		t.Fatalf("a missing conflict owner was forgotten: %s", observed.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "hc-terminal-rejected" || seen.Intents[0].Outcome == "finished" {
		t.Fatalf("a missing conflict owner settled the hold: %+v %v", seen.Intents, err)
	}
	launcher.listOK = false
	unreadable := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: task})
	if unreadable.Error != "" {
		t.Fatalf("an unreadable list after a failed conflict write was not readable: %s", unreadable.Error)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || len(seen.Intents) == 0 || seen.Intents[0].Outcome != "hc-terminal-rejected" {
		t.Fatalf("an unreadable list settled a saved termination: %+v %v", seen.Intents, err)
	}
}

// recoveryCallerBudget is the caller deadline in both recovery read tests.
// Neither test waits for it to pass: one read returns at once and the other
// ends on an explicit cancel. It must stay below the 5 second recovery read
// bound so the caller's deadline is the earliest one the read may receive, and
// it only has to outlast the setup between creating the context and the read.
const recoveryCallerBudget = 4 * time.Second

// errRecoveryCallerCanceled is the cause the caller cancels with, so a read can
// tell the caller's cancellation apart from a bound or timer of its own.
var errRecoveryCallerCanceled = errors.New("recovery caller canceled")

// startRecoveryReadTask leaves one started intent at t7 for reconcile to read.
func startRecoveryReadTask(t *testing.T, requestID string) (*Host, string, int64) {
	t.Helper()
	h, dir, call, _ := serveSelection(t)
	t.Cleanup(func() { h.Close() })
	task := startSelectionTask(t, call, requestID)
	intent, err := h.store.BeginLaunch(context.Background(), "work", task, store.LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: dir, OriginalHost: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	return h, dir, task
}

// blockedRecoveryRead blocks the first recovery read until its context is done
// and records how it ended. It publishes the context the read received in ctx
// before it closes entered, so the test can inspect that exact context.
type blockedRecoveryRead struct {
	*scriptedLauncher
	entered chan struct{}
	ctx     context.Context
	err     error
	cause   error
}

func (l *blockedRecoveryRead) Readback(ctx context.Context, address string) (terminalReadback, error) {
	if l.entered == nil {
		return l.scriptedLauncher.Readback(ctx, address)
	}
	l.readbackCalls = append(l.readbackCalls, address)
	l.ctx = ctx
	close(l.entered)
	l.entered = nil
	<-ctx.Done()
	l.err, l.cause = ctx.Err(), context.Cause(ctx)
	return terminalReadback{}, l.err
}

// TestRecoveryReadCarriesTheCallerDeadline proves the recovery List and read
// receive the caller's own deadline, not a detached, rebuilt, shortened, or
// lengthened one. The read returns at once, so nothing waits on the deadline.
func TestRecoveryReadCarriesTheCallerDeadline(t *testing.T) {
	t.Parallel()
	h, dir, task := startRecoveryReadTask(t, "read-deadline")
	launcher := &scriptedLauncher{t: t, dir: dir, listOK: true, found: []store.ListedTerminal{{Address: "t7", Terminal: true}}}
	h.SetLauncher(launcher)
	caller, cancel := context.WithDeadline(context.Background(), time.Now().Add(recoveryCallerBudget))
	defer cancel()
	want, _ := caller.Deadline()
	_, _ = h.reconcileWorker(caller, protocol.Request{Space: "work", TaskID: task}, 1)
	if len(launcher.readbackCalls) != 1 || !launcher.listDeadline.Equal(want) || !launcher.readbackDeadline.Equal(want) {
		t.Fatalf("recovery read lost the caller deadline: caller=%v list=%v read=%v calls=%v", want, launcher.listDeadline, launcher.readbackDeadline, launcher.readbackCalls)
	}
}

// TestRecoveryReadHonorsSharedDeadline proves the caller's cancellation ends a
// blocked recovery read: the read's own context is already done when the
// caller's cancel returns, and it records the caller's cancel cause. The writer
// stays claimed, and a later recovery shares one bounded deadline between List
// and the read.
func TestRecoveryReadHonorsSharedDeadline(t *testing.T) {
	t.Parallel()
	h, dir, task := startRecoveryReadTask(t, "read-cancel")
	launcher := &scriptedLauncher{t: t, dir: dir, listOK: true, found: []store.ListedTerminal{{Address: "t7", Terminal: true}}}
	read := &blockedRecoveryRead{scriptedLauncher: launcher, entered: make(chan struct{})}
	entered := read.entered
	h.SetLauncher(read)
	bounded, cancelBound := context.WithDeadline(context.Background(), time.Now().Add(recoveryCallerBudget))
	defer cancelBound()
	caller, cancel := context.WithCancelCause(bounded)
	defer cancel(nil)
	returned := make(chan error, 1)
	go func() {
		_, err := h.reconcileWorker(caller, protocol.Request{Space: "work", TaskID: task}, 1)
		returned <- err
	}()
	select {
	case <-entered:
	case err := <-returned:
		t.Fatalf("reconcile returned before the recovery read began: %v", err)
	}
	cancel(errRecoveryCallerCanceled)
	// The cause alone cannot show what released the read: a context that keeps
	// the bounded chain for Value but takes Done and Err from its own timer
	// still reports the caller's cause once that timer fires. So require the
	// read's context to be done the moment cancel returns. This pins the
	// synchronous propagation the standard library's context chain performs
	// today; the general Context interface allows Done to close later. Report
	// without stopping, so reconcile is still joined before the test ends.
	select {
	case <-read.ctx.Done():
	default:
		t.Error("the caller's cancellation did not reach the recovery read's context synchronously")
	}
	err := <-returned
	if read.err != context.Canceled || read.cause != errRecoveryCallerCanceled {
		t.Fatalf("the caller's cancellation did not end the recovery read: err=%v cause=%v", read.err, read.cause)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("reconcile did not return the caller's cancellation: %v", err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Writer == nil || !seen.Writer.Claimed {
		t.Fatalf("cancellation released writer: %+v %v", seen.Writer, err)
	}
	launcher.found = []store.ListedTerminal{{Address: "t7", Terminal: true}}
	launcher.readbackDeadline = time.Time{}
	_, _ = h.reconcileWorker(context.Background(), protocol.Request{Space: "work", TaskID: task}, 1)
	if len(launcher.readbackCalls) != 2 || launcher.listDeadline.IsZero() || launcher.readbackDeadline.IsZero() || !launcher.listDeadline.Equal(launcher.readbackDeadline) || time.Until(launcher.readbackDeadline) > 5*time.Second {
		t.Fatalf("List and Get did not share a recovery deadline: list=%v get=%v", launcher.listDeadline, launcher.readbackDeadline)
	}
}

func TestTerminalPhasesUseOneQualifiedProductionReadback(t *testing.T) {
	for _, phase := range []string{"finished", "exited", "dead"} {
		t.Run(phase, func(t *testing.T) {
			h, dir, call, _ := serveSelection(t)
			defer h.Close()
			task := startSelectionTask(t, call, "terminal-phase")
			intent, err := h.store.BeginLaunch(context.Background(), "work", task, store.LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: dir, OriginalHost: "local", OriginalCoreID: "mock-core", OriginalCoreGeneration: 1})
			if err != nil {
				t.Fatal(err)
			}
			if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local"}); err != nil {
				t.Fatal(err)
			}
			socketDir, err := os.MkdirTemp("/tmp", "sum-phase-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(socketDir)
			socket := filepath.Join(socketDir, "core.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			t.Setenv("HC_SOCKET", socket)
			calls := make(chan string, 2)
			go func() {
				for {
					conn, e := listener.Accept()
					if e != nil {
						return
					}
					go func() {
						defer conn.Close()
						dec, enc := json.NewDecoder(conn), json.NewEncoder(conn)
						var request struct {
							ID     int    `json:"id"`
							Method string `json:"method"`
						}
						if dec.Decode(&request) != nil {
							return
						}
						_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.get"}}})
						if dec.Decode(&request) != nil {
							return
						}
						calls <- request.Method
						_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"address": "t7", "name": intent.Name, "cwd": dir, "state": phase, "labels": map[string]string{"sum_task": strconv.FormatInt(task, 10), "sum_attempt": strconv.FormatInt(intent.Ordinal, 10)}}})
					}()
				}
			}()
			h.SetLauncher(realLauncher{})
			intent.Address = "t7"
			intent.ReservationID = "rsv-owned"
			evidenceTask := store.WorkTask{ID: task, Selection: &store.Selection{ReservationID: "rsv-owned"}, Intents: []store.WorkIntent{intent}}
			if err = h.confirmedEvidence(context.Background(), evidenceTask, "settled"); err != nil {
				t.Fatalf("qualified %s settlement: %v", phase, err)
			}
			if got := <-calls; got != "terminal.get" {
				t.Fatalf("settlement call: %s", got)
			}
			seen, err := h.observeWorker(context.Background(), protocol.Request{Space: "work", TaskID: task}, 1)
			if err != nil || seen.Writer == nil || seen.Writer.Claimed {
				t.Fatalf("qualified %s observation: writer=%+v err=%v", phase, seen.Writer, err)
			}
			if got := <-calls; got != "terminal.get" {
				t.Fatalf("observation call: %s", got)
			}
		})
	}
}

func TestLegacyTerminalReportsUnresolvedAfterUpgrade(t *testing.T) {
	t.Parallel()
	h, dir, call, _ := serveSelection(t)
	task := startSelectionTask(t, call, "legacy-terminal")
	checkout, namespace := t.TempDir(), t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "legacy terminal")
	intent := beginOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	legacyName := fmt.Sprintf("w%d-%d", task, intent.Ordinal)
	if _, err = db.Exec(`UPDATE work_intents SET name=? WHERE id=?`, legacyName, intent.ID); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	terminal := &terminalReadback{Address: "t7", Name: legacyName, Host: "local", TaskID: task, Attempt: intent.Ordinal, Finished: true}
	h.SetLauncher(&scriptedLauncher{t: t, dir: dir, listOK: true, found: []store.ListedTerminal{{Address: "t7", Terminal: true}}, terminal: terminal})
	routes := &scriptedRoutes{}
	h.SetRoutes(routes)
	request := protocol.Request{Space: "work", TaskID: task}
	for _, action := range []func() error{
		func() error { _, err := h.reconcileWorker(context.Background(), request, 1); return err },
		func() error { _, err := h.observeWorker(context.Background(), request, 1); return err },
		func() error {
			intent.Name = legacyName
			intent.Address = "t7"
			intent.ReservationID = "receipt"
			return h.confirmedEvidence(context.Background(), store.WorkTask{ID: task, Selection: &store.Selection{ReservationID: "receipt"}, Intents: []store.WorkIntent{intent}}, "settled")
		},
	} {
		if err = action(); err == nil || !strings.Contains(err.Error(), "legacy launch identity") {
			t.Fatalf("missing legacy diagnostic: %v", err)
		}
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Writer == nil || !seen.Writer.Claimed || seen.Intents[0].Outcome == "finished" || seen.Selection == nil || seen.Selection.ReservationState != admission.Active || len(routes.args) != 0 {
		t.Fatalf("legacy worker or reservation was released: writer=%+v selection=%+v routes=%v err=%v", seen.Writer, seen.Selection, routes.args, err)
	}
}

func TestReopenedHostRejectsOtherStoreWorker(t *testing.T) {
	t.Parallel()
	for _, entry := range []struct{ kind, path string }{{"started", "list"}, {"rejected", "list"}, {"started", "observe"}, {"started", "settle"}} {
		kind := entry.kind
		t.Run(kind+"/"+entry.path, func(t *testing.T) {
			h, dir, call, _ := serveSelection(t)
			taskID := startSelectionTask(t, call, "cross-store")
			spec := store.LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: dir, OriginalHost: "local"}
			intent, err := h.store.BeginLaunch(context.Background(), "work", taskID, spec)
			if err != nil {
				t.Fatal(err)
			}
			if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: kind, Address: "t7", Host: "local"}); err != nil {
				t.Fatal(err)
			}
			other, err := store.Open(filepath.Join(t.TempDir(), "other.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			otherTask, err := other.CreateTask(context.Background(), "work", "create", "Other", "on-request", 1)
			if err != nil {
				t.Fatal(err)
			}
			otherTask, err = startStoreTaskForTest(other, context.Background(), "work", otherTask.ID, 1)
			if err != nil {
				t.Fatal(err)
			}
			foreign, err := other.BeginLaunch(context.Background(), "work", otherTask.ID, spec)
			if err != nil {
				t.Fatal(err)
			}
			if err = other.Close(); err != nil {
				t.Fatal(err)
			}
			if taskID != otherTask.ID || intent.Ordinal != foreign.Ordinal || intent.Name == foreign.Name {
				t.Fatalf("invalid cross-store fixture: %+v %+v", intent, foreign)
			}
			if err = h.Close(); err != nil {
				t.Fatal(err)
			}
			h, err = Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			readback := &terminalReadback{Address: "t7", Name: foreign.Name, Host: "local", TaskID: taskID, Attempt: foreign.Ordinal, Finished: true}
			launcher := &scriptedLauncher{t: t, dir: dir, listOK: true, found: []store.ListedTerminal{{Address: "t7", Terminal: true}}, terminal: readback}
			h.SetLauncher(launcher)
			switch entry.path {
			case "list":
				seen, readErr := h.reconcileWorker(context.Background(), protocol.Request{Space: "work", TaskID: taskID}, 1)
				if readErr != nil || len(seen.Intents) != 1 || seen.Intents[0].Outcome == "finished" || seen.Intents[0].State == "rejected" {
					t.Fatalf("foreign List recovery: %+v %v", seen.Intents, readErr)
				}
			case "observe":
				seen, readErr := h.observeWorker(context.Background(), protocol.Request{Space: "work", TaskID: taskID}, 1)
				if readErr != nil || seen.Writer == nil || !seen.Writer.Claimed {
					t.Fatalf("foreign observation released writer: %+v %v", seen.Writer, readErr)
				}
			case "settle":
				intent.Address = "t7"
				intent.ReservationID = "receipt"
				evidenceTask := store.WorkTask{ID: taskID, Selection: &store.Selection{ReservationID: "receipt"}, Intents: []store.WorkIntent{intent}}
				if err = h.confirmedEvidence(context.Background(), evidenceTask, "settled"); err == nil {
					t.Fatal("foreign explicit settlement was accepted")
				}
			}

		})
	}
}

func TestReopenedHostSettlesOnlyQualifiedOriginalTerminal(t *testing.T) {
	t.Parallel()
	for _, matching := range []bool{true, false} {
		t.Run(fmt.Sprintf("matching=%t", matching), func(t *testing.T) {
			h, dir, call, _ := serveSelection(t)
			task := startSelectionTask(t, call, "qualified-terminal")
			checkout := t.TempDir()
			namespace := t.TempDir()
			root, err := comparableCheckout(checkout)
			if err != nil {
				t.Fatal(err)
			}
			assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "qualified terminal")
			intent := beginQualifiedOwnedLaunch(t, h, task, root)
			if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
				t.Fatal(err)
			}
			if err = h.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			observed := &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
			if !matching {
				observed.Attempt++
			}
			launcher := &scriptedLauncher{t: t, dir: dir, listOK: true, found: []store.ListedTerminal{{Address: "unrelated", Terminal: true}, {Address: "t7", Terminal: true}}, terminal: observed}
			reopened.SetLauncher(launcher)
			claim := strconv.FormatInt(intent.ID, 10)
			settled := sharedReceiptJSON(task, assignment, root, namespace, "settled", claim)
			routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(settled), completedEnvelope(settled)}}
			reopened.SetRoutes(routes)
			seen, err := reopened.reconcileWorker(context.Background(), protocol.Request{Version: protocol.Version, Space: "work", TaskID: task}, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(seen.Intents) != 1 {
				t.Fatalf("missing original intent: %+v", seen.Intents)
			}
			if len(launcher.readbackCalls) != 1 || launcher.readbackCalls[0] != "t7" {
				t.Fatalf("recovery read unrelated terminals: %v", launcher.readbackCalls)
			}
			if matching && seen.Intents[0].Outcome != "finished" {
				t.Fatalf("qualified terminal did not settle: %+v", seen.Intents[0])
			}
			if !matching && (seen.Intents[0].Outcome == "finished" || len(routes.args) != 0) {
				t.Fatalf("reused address settled custody: %+v routes=%v", seen.Intents[0], routes.args)
			}
		})
	}
}

func TestFailedConflictWriteNeedsFreshExitAfterRestart(t *testing.T) {
	t.Parallel()
	h, dir, call, _ := serveSelection(t)
	task := startSelectionTask(t, call, "restart-after-conflict-write")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "restart after conflict")
	intent := beginOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	if err = h.store.NoteHCTerminal(context.Background(), intent.ID, "t7", false); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TRIGGER reject_conflict BEFORE UPDATE OF admission_attempt ON work_selections WHEN NEW.admission_attempt LIKE '%terminal_conflict%' BEGIN SELECT RAISE(ABORT, 'conflict write failed'); END`); err != nil {
		t.Fatal(err)
	}
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if observed.Error == "" {
		t.Fatal("a failed contradiction write was accepted")
	}
	if _, err = db.Exec(`DROP TRIGGER reject_conflict`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	restarted.SetLauncher(&scriptedLauncher{t: t, dir: dir, listOK: false})
	claim := strconv.FormatInt(intent.ID, 10)
	settled := sharedReceiptJSON(task, assignment, root, namespace, "settled", claim)
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(settled), completedEnvelope(settled), completedEnvelope(settled)}}
	restarted.SetRoutes(routes)
	req := protocol.Request{Version: protocol.Version, Space: "work", TaskID: task}
	seen, err := restarted.reconcileWorker(context.Background(), req, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].Outcome != "hc-terminal" || len(routes.args) != 0 {
		t.Fatalf("an unreadable list after restart used stale exit evidence: %+v routes=%v", seen.Intents, routes.args)
	}
}

func TestPendingWriteFailureSendsNoMutation(t *testing.T) {
	t.Parallel()
	h, dir, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "unjournaled-mutation")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "unjournaled mutation")
	intent := beginQualifiedOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// A non-string field keeps the receipt readable and makes only the pending-effect writer fail.
	if _, err = db.Exec(`UPDATE work_selections SET admission_attempt=? WHERE reservation_id=?`, fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"extra":1}`, assignment, root, namespace), "rsv-owned"); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	receipt := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"active","dispatch_claim":%q}]`, task, assignment, root, namespace, claim)
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(receipt), completedEnvelope(receipt)}}
	h.SetRoutes(routes)
	launcher.finished = true
	launcher.terminal = &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
	observed := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if observed.Error == "" {
		t.Fatal("an unjournaled mutation was reported finished")
	}
	for _, args := range routes.args {
		if len(args) > 0 && (args[0] == "reconcile" || args[0] == "release" || args[0] == "commit") {
			t.Fatalf("a failed pending write still sent a mutation: %v", args)
		}
	}
}

func TestLostReplyClearsOnlyAfterExactRead(t *testing.T) {
	t.Parallel()
	h, _, call, launcher := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "lost-reply")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Active, "lost reply")
	intent := beginQualifiedOwnedLaunch(t, h, task, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	active := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"active","dispatch_claim":%q}]`, task, assignment, root, namespace, claim)
	lost := route.Envelope{Schema: route.InvocationSchema, State: "timed-out", Diagnostics: []string{"resolver deadline"}}
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(active), lost, completedEnvelope(active)}}
	h.SetRoutes(routes)
	launcher.finished = true
	launcher.terminal = &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: task, Attempt: intent.Ordinal, Finished: true}
	first := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if first.Error == "" || !strings.Contains(first.Error, "uncertain") {
		t.Fatalf("a lost reply was reported confirmed: %+v", first)
	}
	mutated := false
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "reconcile" {
			mutated = true
		}
	}
	if !mutated {
		t.Fatal("a committed mutation was not sent")
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("a lost reply cleared the pending effect: %+v %v", seen.Selection, err)
	}
	settled := fmt.Sprintf(`[{"reservation_id":"rsv-owned","task_id":"task-%d","assignment_id":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"state":"settled","dispatch_claim":%q}]`, task, assignment, root, namespace, claim)
	routes.envelopes = []route.Envelope{completedEnvelope(settled), completedEnvelope(settled)}
	launcher.known = false
	second := call(protocol.Request{Version: protocol.Version, Command: "observe-worker", Space: "work", TaskID: task})
	if second.Error != "" {
		t.Fatalf("an exact shared read was not readable: %s", second.Error)
	}
	seen, err = h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || hasAdmissionEffects(seen.Selection.AdmissionAttempt) || seen.Selection.ReservationState != admission.Settled {
		t.Fatalf("an exact shared read left the pending effect: %+v %v", seen.Selection, err)
	}
}

type ledgerRoutes struct {
	dir   string
	write bool
	list  string
	args  [][]string
}

func (l *ledgerRoutes) Invoke(_ context.Context, _, _ string, _ time.Duration, helperArgs []string) (route.Envelope, error) {
	l.args = append(l.args, append([]string(nil), helperArgs...))
	if len(helperArgs) == 0 {
		return route.Envelope{Schema: route.InvocationSchema, State: "malformed-output"}, nil
	}
	if helperArgs[0] == "reservations" {
		return completedEnvelope(l.list), nil
	}
	if l.write {
		if err := os.WriteFile(filepath.Join(l.dir, "mutated"), []byte("mutated"), 0o600); err != nil {
			return route.Envelope{}, err
		}
	}
	return route.Envelope{Schema: route.InvocationSchema, State: "timed-out", Diagnostics: []string{"resolver deadline"}}, nil
}

func TestLostLedgerWriteKeepsThePendingEffect(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "lost-ledger")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Reserved, "lost ledger")
	held := sharedReceiptJSON(task, assignment, root, namespace, "reserved", "")
	mutated := &ledgerRoutes{dir: namespace, write: true, list: held}
	h.SetRoutes(mutated)
	lost := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if !strings.Contains(lost.Error, "uncertain") {
		t.Fatalf("a reply lost after mutation was confirmed: %s", lost.Error)
	}
	if _, err = os.Stat(filepath.Join(namespace, "mutated")); err != nil {
		t.Fatal("a lost reply was treated as no mutation")
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("a lost mutation did not keep its pending effect: %+v %v", seen.Selection, err)
	}
	quiet := t.TempDir()
	quietTask := startSelectionTask(t, call, "no-mutation")
	saveOwnedSelection(t, h, quietTask, checkout, namespace, root, admission.Reserved, "no mutation")
	none := &ledgerRoutes{dir: quiet, write: false, list: held}
	h.SetRoutes(none)
	unsent := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: quietTask, Admission: "release", Cwd: checkout, Coordination: namespace})
	if !strings.Contains(unsent.Error, "uncertain") {
		t.Fatalf("a reply with no mutation was confirmed: %s", unsent.Error)
	}
	if _, err = os.Stat(filepath.Join(quiet, "mutated")); !os.IsNotExist(err) {
		t.Fatal("no mutation still wrote the shared ledger")
	}
}

func TestUnqualifiedRefusalTokenDoesNotClearPending(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "unqualified-refusal")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, task, checkout, namespace, root, admission.Reserved, "unqualified")
	held := sharedReceiptJSON(task, assignment, root, namespace, "reserved", "")
	routes := &scriptedRoutes{envelopes: []route.Envelope{
		completedEnvelope(held),
		{Schema: route.InvocationSchema, State: "failed", Diagnostics: []string{"reservation-not-releasable"}},
	}}
	h.SetRoutes(routes)
	released := call(protocol.Request{Version: protocol.Version, Command: "admit-worker", Space: "work", TaskID: task, Admission: "release", Cwd: checkout, Coordination: namespace})
	if released.Error == "reservation-not-releasable" || !strings.Contains(released.Error, "uncertain") {
		t.Fatalf("an unqualified refusal token cleared the effect: %s", released.Error)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task, 1)
	if err != nil || seen.Selection == nil || !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("an unqualified refusal token cleared the pending effect: %+v %v", seen.Selection, err)
	}
}

func TestSelectionAccountEvidenceMustComeFromConfiguredHostEvidence(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	task := startSelectionTask(t, call, "account-evidence")
	h.SetAccountEvidence("trusted-account,other-account")
	routes := &scriptedRoutes{envelopes: []route.Envelope{decisionEnvelope("user-pin", "grok-4-7-high-worker", "grok-4-7-high-worker")}}
	h.SetRoutes(routes)
	cwd := t.TempDir()
	refused := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Cwd: cwd, Pin: "grok-4-7-high-worker", AccountEvidence: []string{"client-supplied"}})
	if refused.Error == "" || !strings.Contains(refused.Error, "account evidence is not usable") {
		t.Fatalf("untrusted client account evidence was accepted: %+v", refused)
	}
	if len(routes.args) != 0 {
		t.Fatalf("untrusted account evidence reached the selector: %v", routes.args)
	}
	selected := call(protocol.Request{Version: protocol.Version, Command: "select-worker", Space: "work", TaskID: task, Role: "worker", Cwd: cwd, Pin: "grok-4-7-high-worker", AccountEvidence: []string{"trusted-account"}})
	if selected.Error != "" {
		t.Fatalf("trusted host account evidence was refused: %+v", selected)
	}
	if len(routes.args) != 1 || !containsArg(routes.args[0], "trusted-account") {
		t.Fatalf("trusted account evidence was not narrowed into selection: %v", routes.args)
	}
}
