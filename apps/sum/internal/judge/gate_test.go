package judge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExactCheckBeforeJev(t *testing.T) {
	dir := t.TempDir()
	checkout := filepath.Join(dir, "checkout")
	artifact := Artifact(checkout)
	if err := os.MkdirAll(filepath.Dir(artifact), 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	invocation, err := consumerInvocation("reviewer", nil, 1, 1, true, nil, []byte(`{"use":"reviewer"}`))
	if err != nil {
		t.Fatal(err)
	}
	const independent = "fnv1a64:0123456789abcdef"
	if independent == invocationDigest(invocation) {
		t.Fatal("independent digest collided with the Go wire digest")
	}
	report := fmt.Sprintf(`{"use_id":"reviewer","request_id":"task-1","invocation_digest":%q,"deadline_ms":5000,"activation":{"state":"judged","reason":"answered"},"judgment":{"outcome":"answered","answer":"grok-4-7-high","use_id":"reviewer","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"application":{"decision":"applied","answer":"grok-4-7-high"},"continuation":{"action":"reviewer_preference","reason":"answered"},"revisions":{"task":1,"policy":1}}`, independent)
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = contract ]; then\n  printf '%%s\\n' contract >> %q\n  printf '%%s\\n' '{\"schema\":\"sum-judge-contract-v1\",\"package\":\"sum-judge\",\"cli_contract_version\":1,\"uses\":[{\"use_id\":\"reviewer\"},{\"use_id\":\"saved_reset\",\"required_capability\":\"saved-reset-provider-hook\"},{\"use_id\":\"inside_approved_job\",\"required_capability\":\"inside-approved-job-enforcing-hook\"}]}'\n  exit 0\nfi\nif [ \"$1\" = digest ]; then\n  printf '%%s\\n' digest >> %q\n  printf '%%s\\n' %q\n  exit 0\nfi\nprintf '%%s\\n' judgment >> %q\nprintf '%%s\\n' %q\nexit 0\n", log, log, independent, log, report)
	if err := os.WriteFile(artifact, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(script))
	pin := hex.EncodeToString(sum[:])
	gate := Gate{Checkout: checkout, Pin: pin}
	ctx := context.Background()
	for _, item := range []struct {
		name     string
		key      string
		disabled bool
	}{{"empty", "", false}, {"disabled", "present", true}} {
		if _, err := gate.Start(ctx, "reviewer", nil, item.key, item.disabled, 1, 0, false, nil, []byte(`{"use":"no"}`)); err == nil {
			t.Fatalf("%s started", item.name)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("empty or disabled key started the helper")
	}
	gate.Pin = "not-the-artifact"
	if _, err := gate.Start(ctx, "reviewer", nil, "present", false, 1, 0, false, nil, []byte(`{"use":"no"}`)); err == nil {
		t.Fatal("unpinned helper started")
	}
	gate.Pin = pin
	if _, err := gate.Start(ctx, "saved_reset", nil, "present", false, 1, 0, false, nil, []byte(`{"use":"saved"}`)); err == nil {
		t.Fatal("missing hook started a judgment")
	}
	body, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != "contract" {
		t.Fatalf("hook refusal reached Jev: %s", body)
	}
	advice, err := gate.Start(ctx, "reviewer", nil, "present", false, 1, 1, true, nil, []byte(`{"use":"reviewer"}`))
	if err != nil || !strings.Contains(string(advice), `"outcome":"answered"`) {
		t.Fatalf("answered report: %v %s", err, advice)
	}
	body, err = os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 4 || lines[0] != "contract" || lines[1] != "contract" || lines[2] != "digest" || lines[3] != "judgment" {
		t.Fatalf("judgment did not follow the exact check: %#v", lines)
	}
}

func TestExplicitEmptyCategoriesSerializeAsEmptyArray(t *testing.T) {
	body, err := consumerInvocation("reviewer", nil, 1, 1, true, []string{}, []byte(`{"use":"reviewer"}`))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Policy struct {
			Categories []string `json:"permitted_data_categories"`
		} `json:"policy"`
	}
	if json.Unmarshal(body, &document) != nil {
		t.Fatalf("invocation is not JSON: %s", body)
	}
	if document.Policy.Categories == nil || len(document.Policy.Categories) != 0 || !strings.Contains(string(body), `"permitted_data_categories":[]`) {
		t.Fatalf("explicit empty categories did not serialize as an empty array: %s", body)
	}
}

func TestExplicitEmptyQualifiedCapabilitiesSerializeAsEmptyArray(t *testing.T) {
	body, err := consumerInvocation("reviewer", []string{}, 1, 1, true, nil, []byte(`{"use":"reviewer"}`))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Policy struct {
			Qualified []string `json:"qualified_capabilities"`
		} `json:"policy"`
	}
	if err = json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	if document.Policy.Qualified == nil || len(document.Policy.Qualified) != 0 || !strings.Contains(string(body), `"qualified_capabilities":[]`) || strings.Contains(string(body), `"qualified_capabilities":["native"]`) {
		t.Fatalf("explicit empty qualified capabilities did not serialize as an empty array: %s", body)
	}
}

func TestRealHelperAcceptsExplicitEmptyCategories(t *testing.T) {
	_, source, _, _ := runtime.Caller(0)
	repo := filepath.Clean(filepath.Join(filepath.Dir(source), "../../../.."))
	binary := Artifact(repo)
	if _, err := os.Stat(binary); err != nil {
		t.Skip("qualified local judge artifact is not built")
	}
	body, err := consumerInvocation("reviewer", nil, 1, 1, true, []string{}, []byte(`{"use":"reviewer"}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "digest")
	cmd.Stdin = strings.NewReader(string(body))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("real helper rejected explicit empty categories: %v output %s invocation %s", err, output, body)
	}
	if !validDigest(strings.TrimSpace(string(output))) {
		t.Fatalf("real helper digest for explicit empty categories: %q", output)
	}
}

func TestTypedContinuationCoversEveryNamedAnswer(t *testing.T) {
	cases := []struct {
		use, applied, action string
		want                 bool
	}{
		{"tags", "bug", "apply_tag", true},
		{"tags", "no_tag", "no_positive_tag", true},
		{"tags", "no_tag", "apply_tag", false},
		{"tags", "", "no_positive_tag", true},
		{"routine_event_relevance", "unrelated", "suppress_optional_event", true},
		{"routine_event_relevance", "related", "pass_event", true},
		{"routine_event_relevance", "", "pass_event", true},
		{"output_readability", "revise", "advise_revision", true},
		{"output_readability", "clear", "keep_draft", true},
		{"output_readability", "", "keep_draft", true},
		{"inside_approved_job", "inside", "inside_approved_single_request", true},
		{"inside_approved_job", "outside", "normal_permission_handling", true},
		{"inside_approved_job", "", "normal_permission_handling", true},
		{"saved_reset", "use", "saved_reset_authorized_candidate", true},
		{"saved_reset", "wait", "saved_reset_wait", true},
		{"saved_reset", "", "saved_reset_wait", true},
		{"saved_reset", "other", "saved_reset_unavailable", true},
		{"correction_retention", "retain", "instruction_proposal", true},
		{"correction_retention", "retain", "persist_instruction", true},
		{"reviewer", "grok-4-7-high", "reviewer_preference", true},
		{"reviewer", "", "ordinary_reviewer_selection", true},
		{"reviewer", "grok-4-7-high", "ordinary_reviewer_selection", false},
		{"work_kind", "route", "route_task", true},
		{"work_kind", "", "ordinary_native", true},
		{"computer", "studio", "computer_preference", true},
		{"computer", "", "ordinary_computer_placement", true},
	}
	for _, item := range cases {
		if got := typedContinuation(item.use, item.applied, item.action); got != item.want {
			t.Fatalf("%s applied %q %s: got %v want %v", item.use, item.applied, item.action, got, item.want)
		}
	}
}

func TestJudgmentRecheckAndTypedResults(t *testing.T) {
	dir := t.TempDir()
	checkout := filepath.Join(dir, "checkout")
	artifact := Artifact(checkout)
	if err := os.MkdirAll(filepath.Dir(artifact), 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	const digest = "fnv1a64:0123456789abcdef"
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = contract ]; then\n  printf '%%s\\n' '{\"schema\":\"sum-judge-contract-v1\",\"package\":\"sum-judge\",\"cli_contract_version\":1,\"uses\":[{\"use_id\":\"reviewer\"}]}'\n  exit 0\nfi\nif [ \"$1\" = digest ]; then\n  printf '%%s\\n' digest >> %q\n  printf '%%s\\n' %q\n  exit 0\nfi\nprintf '%%s\\n' judgment >> %q\nexit 0\n", log, digest, log)
	if err := os.WriteFile(artifact, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(script))
	gate := Gate{Checkout: checkout, Pin: hex.EncodeToString(sum[:])}
	calls := 0
	gate.Recheck = func() error {
		calls++
		if calls > 1 {
			return fmt.Errorf("revoked")
		}
		return nil
	}
	if _, err := gate.Start(context.Background(), "reviewer", nil, "present", false, 1, 1, true, nil, []byte(`{"use":"reviewer"}`)); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("intervening revocation: %v", err)
	}
	body, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "judgment") || !strings.Contains(string(body), "digest") {
		t.Fatalf("revocation did not stop the consumer after the digest: %s", body)
	}
	if !validDigest(digest) || validDigest("fnv1a64:independent") || validDigest("sha256:0123456789abcdef") {
		t.Fatal("digest syntax check accepted a malformed value")
	}
	missing, err := bindReport([]byte(`{"use_id":"reviewer","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged"},"judgment":{"outcome":"answered","use_id":"reviewer","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"continuation":{"action":"ordinary_reviewer_selection"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"reviewer","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || missing != nil {
		t.Fatal("answered report without an answer was usable")
	}
	contradiction, err := bindReport([]byte(`{"use_id":"reviewer","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged"},"judgment":{"outcome":"answered","answer":"grok-4-7-high","use_id":"reviewer","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"application":{"decision":"applied","answer":"grok-4-7-high"},"continuation":{"action":"ordinary_reviewer_selection"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"reviewer","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || contradiction != nil {
		t.Fatal("answered report kept the abstaining continuation")
	}
	abstained, err := bindReport([]byte(`{"use_id":"reviewer","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"unapproved"},"continuation":{"action":"ordinary_reviewer_selection"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"reviewer","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || !strings.Contains(err.Error(), "abstained") || abstained == nil {
		t.Fatalf("typed abstention: %v", err)
	}
	failed, err := bindReport([]byte(`{"use_id":"reviewer","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged"},"judgment":{"outcome":"failed","use_id":"reviewer","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"application":{"decision":"rejected","reason":"not applied"},"continuation":{"action":"ordinary_reviewer_selection"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"reviewer","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || !strings.Contains(err.Error(), "failed") || failed == nil {
		t.Fatalf("typed failure: %v", err)
	}
	unusable, err := bindReport([]byte(`{"use_id":"reviewer","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"failed"},"judgment":{"outcome":"failed","use_id":"reviewer","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"continuation":{"action":"ordinary_reviewer_selection"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"reviewer","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || unusable != nil || strings.Contains(err.Error(), "request failed") {
		t.Fatalf("activation failed was treated as a typed failure: %v", err)
	}
	tagged, err := bindReport([]byte(`{"use_id":"tags","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged"},"judgment":{"outcome":"abstained","use_id":"tags","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"application":{"decision":"rejected","reason":"not applied"},"continuation":{"action":"no_positive_tag"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"tags","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || !strings.Contains(err.Error(), "abstained") || tagged == nil {
		t.Fatalf("no_positive_tag was not bound: %v", err)
	}
	reset, err := bindReport([]byte(`{"use_id":"saved_reset","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"unapproved"},"continuation":{"action":"saved_reset_unavailable"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"saved_reset","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || !strings.Contains(err.Error(), "abstained") || reset == nil {
		t.Fatalf("preflight saved_reset_unavailable was rejected: %v", err)
	}
	inner, err := bindReport([]byte(`{"use_id":"saved_reset","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"unapproved"},"judgment":{"outcome":"abstained","use_id":"saved_reset","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"continuation":{"action":"saved_reset_unavailable"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"saved_reset","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || inner != nil {
		t.Fatal("unapproved activation with an inner judgment was accepted")
	}
	unapplied, err := bindReport([]byte(`{"use_id":"reviewer","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged"},"judgment":{"outcome":"answered","answer":"grok-4-7-high","use_id":"reviewer","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"continuation":{"action":"reviewer_preference"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"reviewer","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || unapplied != nil {
		t.Fatal("answered report without an application decision was usable")
	}
	exact, err := bindReport([]byte(`{"use_id":"inside_approved_job","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"not_applicable","reason":"an exact existing grant matches before semantic classification"},"continuation":{"action":"inside_approved_single_request","reason":"exact existing grant wins before judgment"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"inside_approved_job","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || !strings.Contains(err.Error(), "exact grant does not authorize a new effect") || strings.Contains(err.Error(), "abstained") || exact != nil {
		t.Fatalf("exact grant continuation was rejected: %v", err)
	}
	missingProvenance, err := bindReport([]byte(`{"use_id":"tags","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged"},"judgment":{"outcome":"abstained","use_id":"tags","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"continuation":{"action":"no_positive_tag"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"tags","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err == nil || missingProvenance != nil || strings.Contains(err.Error(), "abstained") {
		t.Fatalf("abstention without application provenance was accepted: %v", err)
	}
	retained, err := bindReport([]byte(`{"use_id":"correction_retention","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged"},"judgment":{"outcome":"answered","answer":"retain","use_id":"correction_retention","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"application":{"decision":"applied","answer":"retain"},"continuation":{"action":"persist_instruction"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"correction_retention","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1,"explicitly_authorized_persistence":true}`), digest)
	if err == nil || retained != nil {
		t.Fatal("retain persistence without nested authority was usable")
	}
	judgedInside, err := bindReport([]byte(`{"use_id":"inside_approved_job","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged","reason":"eligible consumer invoked the configured judgment chain"},"judgment":{"outcome":"answered","answer":"inside","use_id":"inside_approved_job","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"application":{"decision":"applied","answer":"inside"},"continuation":{"action":"inside_approved_single_request","reason":"the judged answer stays inside the approved job"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"inside_approved_job","request_id":"task-1","deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err != nil || judgedInside == nil {
		t.Fatalf("judged inside result was refused: %v", err)
	}
	authorized, err := bindReport([]byte(`{"use_id":"correction_retention","request_id":"task-1","invocation_digest":"fnv1a64:0123456789abcdef","deadline_ms":5000,"activation":{"state":"judged"},"judgment":{"outcome":"answered","answer":"retain","use_id":"correction_retention","request_id":"task-1","task_revision":1,"policy_revision":1,"deadline_ms":5000},"application":{"decision":"applied","answer":"retain"},"continuation":{"action":"persist_instruction"},"revisions":{"task":1,"policy":1}}`), []byte(`{"use_id":"correction_retention","request_id":"task-1","input":{"explicitly_authorized_persistence":true},"deadline_ms":5000,"task_revision":1,"policy_revision":1}`), digest)
	if err != nil || authorized == nil {
		t.Fatalf("authorized nested retain was refused: %v", err)
	}
}

// TestAdmitRunsItsArtifactCopyWhileOtherGoroutinesFork admits a pinned
// artifact repeatedly while other goroutines of the process keep forking, as
// the host does when it starts hc and other helpers. Each admission copies
// the artifact and runs the copy; on Linux a fork that copies the copy's
// write descriptor makes that run fail with "text file busy".
func TestAdmitRunsItsArtifactCopyWhileOtherGoroutinesFork(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux refuses to exec a file that another process holds open for writing")
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true is unavailable")
	}
	checkout := filepath.Join(t.TempDir(), "checkout")
	artifact := Artifact(checkout)
	if err = os.MkdirAll(filepath.Dir(artifact), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' '{\"schema\":\"sum-judge-contract-v1\",\"package\":\"sum-judge\",\"cli_contract_version\":1,\"uses\":[{\"use_id\":\"reviewer\"}]}'\n"
	if err = os.WriteFile(artifact, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(script))
	gate := Gate{Checkout: checkout, Pin: hex.EncodeToString(sum[:])}
	stop := make(chan struct{})
	var forkers sync.WaitGroup
	forkErrs := make(chan error, 4)
	for range 4 {
		forkers.Add(1)
		go func() {
			defer forkers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := exec.Command(truePath).Run(); err != nil {
					forkErrs <- err
					return
				}
			}
		}()
	}
	defer func() {
		close(stop)
		forkers.Wait()
		close(forkErrs)
		for err := range forkErrs {
			t.Errorf("forker: %v", err)
		}
	}()
	for i := range 200 {
		if err := gate.Admit(context.Background(), "reviewer", "present", false); err != nil {
			t.Fatalf("admission %d: %v", i, err)
		}
	}
}
