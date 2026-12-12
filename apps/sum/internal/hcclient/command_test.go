package hcclient

import (
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedCodexLaunchUsesNoDaemonAndOutlivingParentage(t *testing.T) {
	args, err := Command(store.LaunchSpec{Cwd: "/work", Parentage: "no_parent", Argv: []string{"codex", "--no-daemon", "brief"}}, "w1-1", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, "\n")
	for _, want := range []string{"--bg", "--json", "--no-parent", "--", "codex", "--no-daemon"} {
		if !contains(args, want) {
			t.Fatalf("missing %s in %s", want, joined)
		}
	}
	if contains(args, "--parent") {
		t.Fatalf("no_parent named a parent: %s", joined)
	}
	parented, err := Command(store.LaunchSpec{Cwd: "/work", Parentage: "qualified_parent", ParentAddress: "t3", Argv: []string{"grok"}}, "w1-1", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if contains(parented, "--outlive-parent") || !contains(parented, "t3") {
		t.Fatalf("qualified parent: %v", parented)
	}
	if _, err = Command(store.LaunchSpec{Cwd: "/work", Argv: []string{"codex"}}, "w1-1", 1, 1); err == nil {
		t.Fatal("default parentage was accepted")
	}
}

func TestTerminalObservationKeepsIdentityWithStatus(t *testing.T) {
	observed, err := ParseTerminalObservation(`{"address":"t7","name":"w1-1","host":"local","state":"exited","labels":{"sum_task":"1","sum_attempt":"2"}}`)
	if err != nil || observed.Address != "t7" || observed.Name != "w1-1" || observed.Host != "local" || observed.TaskID != 1 || observed.Attempt != 2 || !observed.Terminal || observed.Live {
		t.Fatalf("terminal observation: %+v %v", observed, err)
	}
}

func TestApprovedLostRunIsAmbiguousUnlessSpawnFailed(t *testing.T) {
	if got := ClassifyRun(1, "", "connection reset"); got.Kind != "ambiguous" {
		t.Fatalf("lost response: %+v", got)
	}
	if got := ClassifyRun(1, "", `{"error":{"kind":"spawn_failed"}}`); got.Kind != "nonstart" {
		t.Fatalf("stderr spawn failure: %+v", got)
	}
	if got := ClassifyRun(1, `{"error":{"data":{"kind":"spawn_failed"}}}`, ""); got.Kind != "nonstart" {
		t.Fatalf("spawn failure: %+v", got)
	}
	if got := ClassifyRun(0, `{"address":"t7","state":"live"}`, ""); got.Kind != "started" || got.Address != "t7" {
		t.Fatalf("started: %+v", got)
	}
	nested := "{\n  \"terminal\": {\n    \"address\": \"t9\",\n    \"host\": \"local\",\n    \"first_message\": {\"sent\": true}\n  }\n}"
	if got := ClassifyRun(0, nested, "warning: extra\n"); got.Address != "t9" || got.Host != "local" || !got.FirstSent {
		t.Fatalf("nested metadata: %+v", got)
	}
	known, status, finished := ParseStatus(`{"address":"t7","state":"live","status":{"state":"working"}}`)
	if !known || status != "working" || finished {
		t.Fatalf("status: %v %s %v", known, status, finished)
	}
	if known, _, _ = ParseStatus(`{"address":"t7","state":"live","status":{"state":"pondering"}}`); known {
		t.Fatal("unsupported status was treated as known")
	}
	live, reported, done := TerminalStatus(`{"address":"t2","state":"live","status":null}`)
	if !live || reported != "" || done {
		t.Fatalf("unreported live terminal: %v %s %v", live, reported, done)
	}
	known, status, finished = ParseStatus(`{"address":"t2","state":"live","status":"idle"}`)
	if !known || status != "idle" || finished {
		t.Fatalf("top-level string status: %v %s %v", known, status, finished)
	}
	known, status, finished = ParseStatus(`{"address":"t2","state":"finished","status":"done"}`)
	if !known || status != "done" || !finished {
		t.Fatalf("finished string status: %v %s %v", known, status, finished)
	}
}

func TestReadScreenTextRequiresTerminalText(t *testing.T) {
	for _, body := range []string{`{"complete":true,"how":"screen","text":"worker screen"}`, `{"complete":true,"how":"screen","text":""}`} {
		if _, err := ReadScreenText(body); err != nil {
			t.Fatalf("valid read response %s: %v", body, err)
		}
	}
	text, err := ReadScreenText(`{"complete":true,"how":"screen","text":"worker screen"}`)
	if err != nil || text != "worker screen" {
		t.Fatalf("read text=%q error=%v", text, err)
	}
	for _, tc := range []struct {
		body string
		want string
	}{
		{`{"complete":false,"how":"screen","text":"partial","why":"restored screen may be missing"}`, "restored screen may be missing"},
		{`{"complete":false,"how":"screen","text":"partial"}`, "incomplete"},
		{`{"how":"screen","text":"worker screen"}`, "no completeness evidence"},
		{`{"complete":true,"how":"screen"}`, "no terminal text"},
		{`{"complete":true,"how":"screen","text":null}`, "no terminal text"},
		{`not-json`, "no terminal text"},
	} {
		if text, err = ReadScreenText(tc.body); err == nil || text != "" || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("invalid read response %s produced text=%q error=%v, want %q", tc.body, text, err, tc.want)
		}
	}
}

func contains(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func TestInterruptRequiresObservedStopEvidence(t *testing.T) {
	for _, tc := range []struct {
		body      string
		confirmed bool
		wantErr   bool
	}{
		{`{"key":"ctrl+c","outcome":"stopped"}`, true, false},
		{`{"key":"ctrl+c","outcome":"exited"}`, true, false},
		{`{"key":"ctrl+c","outcome":"still_working"}`, false, false},
		{`{"key":"ctrl+c","outcome":"unknown"}`, false, false},
		{`{"key":"ctrl+c"}`, false, true},
	} {
		confirmed, err := ParseInterrupt(tc.body)
		if confirmed != tc.confirmed || (err != nil) != tc.wantErr {
			t.Fatalf("ParseInterrupt(%s)=%v,%v", tc.body, confirmed, err)
		}
	}
}
