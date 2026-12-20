package connections

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	redactpkg "github.com/douglasjarquin/sum/apps/sum/internal/redact"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func raiseDirectSettlementQuestion(t *testing.T, fixture gatewayFixture, requestID string, version int64, expiresAt int64) store.ProviderQuestion {
	t.Helper()
	question, created, err := fixture.store.RaiseProviderQuestion(t.Context(), store.ProviderQuestionInput{ConnectionID: fixture.connection.ConnectionID, ProviderRequestID: requestID, ProviderRequestVersion: version, ProviderAction: "provider.confirm", Target: jsontext.Value(`{}`), Choices: []string{"allow", "decline"}, ExpiresAt: expiresAt, PriorCompletedStepReceipts: jsontext.Value(`[]`), ContinuationRef: "continuation-test"}, 1000)
	if err != nil || !created {
		t.Fatalf("raise direct settlement question: %+v created=%v err=%v", question, created, err)
	}
	return question
}

func TestSettlementRESTUsesUnredactedProofOnRestartedResume(t *testing.T) {
	const token = "test-only-rest-proof"
	var mu sync.Mutex
	var settlementPosts int
	var proofHeader string
	var mutationProofHeader string
	fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath:
			mu.Lock()
			settlementPosts++
			mu.Unlock()
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, &body); err != nil || body["request_id"] != "rq-rest" || body["version"] != float64(1) || body["choice"] != "allow" {
				http.Error(w, "bad settlement", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"settled":true,"choice":"allow","receipt_token":"`+token+`","request_id":"rq-rest","version":1}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/documents/doc-1":
			mu.Lock()
			proofHeader = r.Header.Get("X-Sum-Settlement-Proof")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"documentId":"doc-1","title":"`+token+`","tabs":[{"documentTab":{"body":{"content":[{"paragraph":{"elements":[{"textRun":{"content":"echo `+token+`\n"}}]}}]}}}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/mutate":
			mu.Lock()
			mutationProofHeader = r.Header.Get("X-Sum-Settlement-Proof")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"document":"`+token+`"}`)
		default:
			http.NotFound(w, r)
		}
	})
	question := raiseDirectSettlementQuestion(t, fixture, "rq-rest", 1, 0)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "rest-answer"))
	if err != nil {
		t.Fatalf("rest settlement: %v", err)
	}
	if settled.State != "allowed" || settled.SettlementReceiptRef == "" {
		t.Fatalf("rest settlement did not confirm with a custody reference: %+v", settled)
	}
	if strings.Contains(settled.SettlementReceipt.String(), token) || strings.Contains(settled.SettlementReceipt.String(), "receipt_token") {
		t.Fatalf("public REST receipt leaked the private proof: %s", settled.SettlementReceipt.String())
	}

	// Simulate a restart by constructing a fresh gateway and adapter surface over
	// the same store and custody. The resumed request must carry the original
	// provider proof, not the redaction placeholder or the opaque SQLite reference.
	restarted := NewGateway(fixture.store, fixture.custody, DefaultAdapters(fixture.server.Client()), nil)
	proof, err := restarted.verifiedSettlementProof(t.Context(), InvokeInput{SettlementQuestionID: question.QuestionID}, fixture.connection)
	if err != nil {
		t.Fatalf("restarted proof lookup: %v", err)
	}
	if proof.Token != token {
		t.Fatalf("restarted proof token %q, want original unredacted proof", proof.Token)
	}
	credential, err := credentialFor(t.Context(), fixture.custody, fixture.connection)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := adapterFor(restarted.adapters, "google")
	if err != nil {
		t.Fatal(err)
	}
	readResult, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: fixture.connection, ActionID: "google.docs.read", Payload: jsontext.Value(`{"doc_id":"doc-1"}`), Credential: credential, Settlement: proof, Now: time.Now()})
	if actionErr != nil {
		t.Fatalf("proofed restarted resume: %+v", actionErr)
	}
	if strings.Contains(readResult.String(), token) || !strings.Contains(readResult.String(), `"text":"echo [redacted]\n"`) {
		t.Fatalf("restarted REST response leaked echoed proof: %s", readResult.String())
	}
	mutationResult, mutationActionErr := doProviderHTTP(t.Context(), fixture.server.Client(), http.MethodPost, fixture.server.URL+"/mutate", jsontext.Value(`{"update":true}`), credential, true, settlementHeaders(proof), time.Now(), settlementSecret(proof)...)
	if mutationActionErr != nil {
		t.Fatalf("restarted REST mutation proof forwarding: %+v", mutationActionErr)
	}
	if strings.Contains(mutationResult.String(), token) {
		t.Fatalf("restarted REST mutation response leaked echoed proof: %s", mutationResult.String())
	}
	mu.Lock()
	header := proofHeader
	posts := settlementPosts
	mu.Unlock()
	if posts != 1 {
		t.Fatalf("REST settlement transmission count %d", posts)
	}
	var wireProof SettlementProof
	if err = json.Unmarshal([]byte(header), &wireProof); err != nil {
		t.Fatalf("resumed proof header did not decode: %q %v", header, err)
	}
	if wireProof.Token != token || wireProof.RequestID != "rq-rest" || wireProof.Version != 1 || wireProof.Choice != "allow" {
		t.Fatalf("resumed request carried wrong proof: %+v", wireProof)
	}
	mu.Lock()
	mutationHeader := mutationProofHeader
	mu.Unlock()
	var mutationWireProof SettlementProof
	if err = json.Unmarshal([]byte(mutationHeader), &mutationWireProof); err != nil || mutationWireProof.Token != token {
		t.Fatalf("restarted REST mutation carried wrong proof header: %q %v", mutationHeader, err)
	}
}

func TestSettlementProofRequiresExactRunAndStepIdentity(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-proof-binding")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "proof-binding-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("proof binding settlement: %+v %v", settled, err)
	}
	if question.OriginatingRunID == 0 || question.OriginatingStepID == 0 {
		t.Fatalf("test question lacks run/step provenance: %+v", question)
	}
	for _, tc := range []struct {
		name  string
		input InvokeInput
	}{
		{name: "omitted provenance", input: InvokeInput{SettlementQuestionID: question.QuestionID}},
		{name: "wrong task", input: InvokeInput{SettlementQuestionID: question.QuestionID, TaskID: question.OriginatingTaskID + 1, RunID: question.OriginatingRunID, StepID: question.OriginatingStepID}},
		{name: "wrong run", input: InvokeInput{SettlementQuestionID: question.QuestionID, TaskID: question.OriginatingTaskID, RunID: question.OriginatingRunID + 1, StepID: question.OriginatingStepID}},
		{name: "wrong step", input: InvokeInput{SettlementQuestionID: question.QuestionID, TaskID: question.OriginatingTaskID, RunID: question.OriginatingRunID, StepID: question.OriginatingStepID + 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if proof, proofErr := fixture.gateway.verifiedSettlementProof(t.Context(), tc.input, fixture.connection); proofErr == nil || proof != nil {
				t.Fatalf("settlement proof escaped exact run/step binding: %+v %v", proof, proofErr)
			}
		})
	}
	proof, err := fixture.gateway.verifiedSettlementProof(t.Context(), InvokeInput{SettlementQuestionID: question.QuestionID, TaskID: question.OriginatingTaskID, RunID: question.OriginatingRunID, StepID: question.OriginatingStepID}, fixture.connection)
	if err != nil || proof == nil || proof.Token == "" {
		t.Fatalf("exact run/step proof was rejected: %+v %v", proof, err)
	}
}

func TestSettlementRejectsContradictoryReservedPairBeforeDispatch(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-contradiction")
	for _, tc := range []struct {
		operation string
		choice    string
	}{
		{operation: "allow", choice: "decline"},
		{operation: "decline", choice: "allow"},
	} {
		_, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, tc.operation, tc.choice, "contradictory-"+tc.operation))
		if err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Fatalf("%s/%s contradictory settlement: %v", tc.operation, tc.choice, err)
		}
	}
	if strict.Posts() != 0 {
		t.Fatalf("contradictory reserved pairs reached the provider %d times", strict.Posts())
	}
}

func TestSettlementMismatchedConfirmationStaysUncertain(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "opposite choice", mutate: func(structured map[string]any) { structured["choice"] = "decline" }},
		{name: "wrong request id", mutate: func(structured map[string]any) { structured["request_id"] = "rq-other" }},
		{name: "wrong version", mutate: func(structured map[string]any) { structured["version"] = int64(2) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			strict := mcptest.NewStrictProvider()
			hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
				outcome := strict.Hook(tool, arguments)
				if tool == mcpToolSettleQuestion && outcome.Structured != nil {
					tc.mutate(outcome.Structured)
				}
				return outcome
			}
			fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
			question := raiseWriteQuestion(t, fixture, "settle-mismatch-"+strings.ReplaceAll(tc.name, " ", "-"))
			settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "answer-mismatch"))
			if err == nil {
				t.Fatal("mismatched provider confirmation was finalized")
			}
			if settled.State != "uncertain" || settled.SettlementReceiptRef != "" {
				t.Fatalf("mismatched confirmation state %+v", settled)
			}
		})
	}
}

func TestSettlementRESTOppositeChoiceStaysUncertain(t *testing.T) {
	fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath {
			_, _ = io.WriteString(w, `{"settled":true,"choice":"decline","receipt_token":"test-only-opposite","request_id":"rq-rest-opposite","version":1}`)
			return
		}
		http.NotFound(w, r)
	})
	question := raiseDirectSettlementQuestion(t, fixture, "rq-rest-opposite", 1, 0)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "rest-opposite"))
	if err == nil || settled.State != "uncertain" || settled.SettlementReceiptRef != "" {
		t.Fatalf("REST opposite-choice confirmation was finalized: %+v %v", settled, err)
	}
}

func TestSettlementMissingReadbackEvidenceNeverReplays(t *testing.T) {
	t.Run("mcp empty structured evidence", func(t *testing.T) {
		fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			if tool == mcpToolSettleQuestion || tool == mcpToolQuestionStatus {
				return mcptest.ToolOutcome{Structured: map[string]any{"request_id": "rq-empty-mcp", "version": int64(1)}}
			}
			return mcptest.ToolOutcome{}
		})
		question := raiseDirectSettlementQuestion(t, fixture, "rq-empty-mcp", 1, 0)
		settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "empty-mcp"))
		if err == nil || settled.State != "uncertain" {
			t.Fatalf("missing MCP confirmation evidence: %+v %v", settled, err)
		}
		settled, err = fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
		if err == nil || settled.State != "uncertain" {
			t.Fatalf("missing MCP readback evidence: %+v %v", settled, err)
		}
		if got := fake.ToolCalls(mcpToolSettleQuestion); got != 1 {
			t.Fatalf("missing evidence caused %d settlement replays", got)
		}
		if got := fake.ToolCalls(mcpToolQuestionStatus); got != 1 {
			t.Fatalf("missing evidence status read count %d", got)
		}
	})

	t.Run("rest empty json evidence", func(t *testing.T) {
		var posts, gets atomic.Int64
		fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath:
				posts.Add(1)
				_, _ = io.WriteString(w, `{}`)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, settlementSubmitPath+"/"):
				gets.Add(1)
				_, _ = io.WriteString(w, `{}`)
			default:
				http.NotFound(w, r)
			}
		})
		question := raiseDirectSettlementQuestion(t, fixture, "rq-empty-rest", 1, 0)
		settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "empty-rest"))
		if err == nil || settled.State != "uncertain" {
			t.Fatalf("empty REST confirmation evidence: %+v %v", settled, err)
		}
		settled, err = fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
		if err == nil || settled.State != "uncertain" {
			t.Fatalf("empty REST readback evidence: %+v %v", settled, err)
		}
		if posts.Load() != 1 || gets.Load() != 1 {
			t.Fatalf("empty evidence replay shape posts=%d gets=%d", posts.Load(), gets.Load())
		}
	})
}

func TestSettlementRepeatedConflictAndNegativeReadbackIsBounded(t *testing.T) {
	var posts, gets atomic.Int64
	fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath:
			posts.Add(1)
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"duplicate_settlement":true,"request_id":"rq-loop","version":1}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, settlementSubmitPath+"/"):
			gets.Add(1)
			_, _ = io.WriteString(w, `{"settled":false,"request_id":"rq-loop","version":1}`)
		default:
			http.NotFound(w, r)
		}
	})
	question := raiseDirectSettlementQuestion(t, fixture, "rq-loop", 1, 0)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "loop-answer"))
	if err == nil || settled.State != "uncertain" {
		t.Fatalf("repeated conflict did not finish explicitly uncertain: %+v %v", settled, err)
	}
	if posts.Load() != 2 || gets.Load() != 1 {
		t.Fatalf("conflict reconciliation was not bounded at the intended depth: posts=%d gets=%d", posts.Load(), gets.Load())
	}
}

func TestSettlementStaleDriveSkipsReplacementAndExpiry(t *testing.T) {
	t.Run("replacement before dispatch", func(t *testing.T) {
		strict := mcptest.NewStrictProvider()
		fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
		question := raiseDirectSettlementQuestion(t, fixture, "rq-replaced", 1, 0)
		remoteKey := SettlementRemoteKey(question.QuestionID, 1, "allow")
		journaled, drive, err := fixture.store.BeginQuestionSettlement(t.Context(), question.QuestionID, question.ProviderRequestID, 1, "allow", "allow", "owner", "replace-key", remoteKey, 1000)
		if err != nil || drive != store.SettlementTransmit {
			t.Fatalf("journal before replacement: %+v %s %v", journaled, drive, err)
		}
		_, err = fixture.store.ReplaceConnectionAccount(t.Context(), fixture.connection.ConnectionID, store.ConnectionSpec{Provider: "notion", AccountID: "replacement", AccountLabel: "Replacement", WorkspaceID: "ws-1", ServerURL: fake.URL(), SupportedActions: []string{"notion.append_brief"}, EventCapabilities: []string{}}, 1001)
		if err != nil {
			t.Fatal(err)
		}
		// Drive the stale journaled snapshot directly. Revalidation must skip the
		// terminal invalidated row before any byte reaches the replacement account.
		driven, err := fixture.gateway.transmitSettlement(t.Context(), journaled, 0)
		if err != nil {
			t.Fatalf("terminal stale drive returned an error: %+v %v", driven, err)
		}
		if driven.State != "invalidated" {
			t.Fatalf("stale drive state %q", driven.State)
		}
		if strict.Posts() != 0 || fake.ToolCalls(mcpToolQuestionStatus) != 0 {
			t.Fatalf("stale replacement drive transmitted: posts=%d statuses=%d", strict.Posts(), fake.ToolCalls(mcpToolQuestionStatus))
		}
	})

	t.Run("expiry before recovery dispatch", func(t *testing.T) {
		strict := mcptest.NewStrictProvider()
		fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
		now := time.UnixMilli(1000)
		fixture.gateway.now = func() time.Time { return now }
		question := raiseDirectSettlementQuestion(t, fixture, "rq-expired", 1, 1500)
		remoteKey := SettlementRemoteKey(question.QuestionID, 1, "allow")
		journaled, drive, err := fixture.store.BeginQuestionSettlement(t.Context(), question.QuestionID, question.ProviderRequestID, 1, "allow", "allow", "owner", "expiry-key", remoteKey, 1000)
		if err != nil || drive != store.SettlementTransmit {
			t.Fatalf("journal before expiry: %+v %s %v", journaled, drive, err)
		}
		now = time.UnixMilli(2000)
		driven, err := fixture.gateway.reconcileSettlement(t.Context(), journaled, 0)
		if err != nil {
			t.Fatalf("expired recovery drive returned an error: %+v %v", driven, err)
		}
		if driven.State != "expired" {
			t.Fatalf("expired recovery state %q", driven.State)
		}
		if strict.Posts() != 0 || fake.ToolCalls(mcpToolQuestionStatus) != 0 {
			t.Fatalf("expired recovery transmitted: posts=%d statuses=%d", strict.Posts(), fake.ToolCalls(mcpToolQuestionStatus))
		}
	})
}

func TestSettlementConnectionLockCoversJournalAndFirstTransmission(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		outcome := strict.Hook(tool, arguments)
		if tool == mcpToolSettleQuestion {
			enterOnce.Do(func() { close(entered) })
			<-release
		}
		return outcome
	}
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-lock-write")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firstDone := make(chan error, 1)
	go func() {
		_, err := fixture.gateway.SettleProviderQuestion(ctx, settlementInput(question, "allow", "allow", "lock-key"))
		firstDone <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first settlement did not reach the provider barrier")
	}
	secondDone := make(chan error, 1)
	go func() {
		_, err := fixture.gateway.SettleProviderQuestion(ctx, settlementInput(question, "allow", "allow", "lock-key"))
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		t.Fatalf("matching answer completed while the first transmission was inside the provider barrier: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first settlement: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("matching settlement: %v", err)
	}
	if strict.Posts() != 1 {
		t.Fatalf("connection lock allowed %d first-decision transmissions", strict.Posts())
	}
	final, err := fixture.store.InspectProviderQuestion(t.Context(), question.QuestionID)
	if err != nil || final.State != "allowed" {
		t.Fatalf("final lock settlement state %+v %v", final, err)
	}
}

func TestSettlementProofCustodyAndPublicReceiptAllowlist(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		outcome := strict.Hook(tool, arguments)
		if tool == mcpToolSettleQuestion && outcome.Structured != nil {
			if token, _ := outcome.Structured["receipt_token"].(string); token != "" {
				// Nested text content is deliberately poisonous: public settlement
				// evidence must be an allowlist, not a provider-body pass-through.
				outcome.Text = `{"outer":{"receipt_token":"` + token + `"}}`
			}
		}
		return outcome
	}
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-custody-write")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "custody-answer"))
	if err != nil {
		t.Fatalf("custody settlement: %v", err)
	}
	token := strict.Token()
	if token == "" || settled.SettlementReceiptRef == "" {
		t.Fatalf("missing token or custody reference: token=%q question=%+v", token, settled)
	}
	if strings.Contains(settled.SettlementReceipt.String(), token) || strings.Contains(settled.SettlementReceipt.String(), "receipt_token") {
		t.Fatalf("public settlement receipt leaked nested provider proof: %s", settled.SettlementReceipt.String())
	}
	record, err := fixture.custody.Get(t.Context(), settled.SettlementReceiptRef)
	if err != nil || record.Credential.AccessToken != token {
		t.Fatalf("private custody proof mismatch: %+v %v", record, err)
	}
	public, err := json.Marshal(redactpkg.Value(&settled))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(public, []byte(token)) {
		t.Fatalf("redacted public provider question leaked proof: %s", public)
	}
	snapshot, err := fixture.store.Snapshot(t.Context(), "work")
	if err != nil {
		t.Fatal(err)
	}
	snapshotJSON, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(snapshotJSON, []byte(token)) {
		t.Fatal("host snapshot leaked the raw settlement proof")
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, err := os.ReadFile(fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw settlement proof was persisted in SQLite")
	}
}

func TestSettlementConflictClassificationRequiresExactDuplicateEvidence(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "exact duplicate", body: `{"duplicate_settlement":true,"request_id":"rq-conflict","version":1}`, want: "duplicate_settlement"},
		{name: "empty object", body: `{}`, want: "uncertain"},
		{name: "malformed json", body: `{`, want: "uncertain"},
		{name: "definitive non duplicate", body: `{"duplicate_settlement":false,"request_id":"rq-conflict","version":1}`, want: "failed"},
		{name: "wrong request identity", body: `{"duplicate_settlement":true,"request_id":"rq-other","version":1}`, want: "failed"},
		{name: "wrong version", body: `{"duplicate_settlement":true,"request_id":"rq-conflict","version":2}`, want: "failed"},
		{name: "precision-losing version", body: `{"duplicate_settlement":true,"request_id":"rq-conflict","version":1.00000000000000001}`, want: "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifySettlementConflict(jsontext.Value(tc.body), "rq-conflict", 1); got != tc.want {
				t.Fatalf("conflict classification %q want %q", got, tc.want)
			}
		})
	}
}

func TestSettlementMCPExactDuplicateConflictUsesReadbackNotReplay(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-mcp-duplicate-write")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "duplicate-mcp-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("initial settlement: %+v %v", settled, err)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	// Simulate a lost confirmation journal after the provider had already
	// applied the settlement. The row returns to settling, then the private
	// drive is invoked directly so the provider really does answer with its
	// exact duplicate-settlement conflict.
	db, err := sql.Open("sqlite", fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE provider_questions SET state='settling',settlement_receipt_json='',settlement_receipt_ref='' WHERE question_id=?`, question.QuestionID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	stale, err := fixture.store.InspectProviderQuestion(t.Context(), question.QuestionID)
	if err != nil || stale.State != "settling" {
		t.Fatalf("simulated lost journal: %+v %v", stale, err)
	}
	postsBefore := strict.Posts()
	reconciled, err := fixture.gateway.transmitSettlement(t.Context(), stale, 0)
	if err != nil {
		t.Fatalf("exact duplicate conflict reconciliation: %+v %v", reconciled, err)
	}
	if reconciled.State != "allowed" || reconciled.SettlementReceiptRef == "" {
		t.Fatalf("exact duplicate conflict did not converge to proof: %+v", reconciled)
	}
	if strict.Posts() != postsBefore+1 {
		t.Fatalf("duplicate conflict replayed beyond the one triggering transmission: before=%d after=%d", postsBefore, strict.Posts())
	}
	if len(strict.Settlements) != 1 {
		t.Fatalf("provider recorded %d logical settlements", len(strict.Settlements))
	}
}

func TestSettlementRESTReadbackUsesUnredactedProofWithoutReplay(t *testing.T) {
	const token = "test-only-rest-readback-proof"
	var applied atomic.Bool
	var posts, gets atomic.Int64
	fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath:
			posts.Add(1)
			applied.Store(true)
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("fixture does not support hijacking")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, settlementSubmitPath+"/"):
			gets.Add(1)
			if !applied.Load() {
				_, _ = io.WriteString(w, `{"settled":false,"request_id":"rq-rest-readback","version":1}`)
				return
			}
			_, _ = io.WriteString(w, `{"settled":true,"choice":"allow","receipt_token":"`+token+`","request_id":"rq-rest-readback","version":1}`)
		default:
			http.NotFound(w, r)
		}
	})
	question := raiseDirectSettlementQuestion(t, fixture, "rq-rest-readback", 1, 0)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "rest-readback-answer"))
	if err == nil || settled.State != "uncertain" {
		t.Fatalf("lost REST settlement response: %+v %v", settled, err)
	}
	reconciled, err := fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
	if err != nil {
		t.Fatalf("REST settlement readback reconciliation: %+v %v", reconciled, err)
	}
	if reconciled.State != "allowed" || reconciled.SettlementReceiptRef == "" {
		t.Fatalf("REST readback did not produce proof custody: %+v", reconciled)
	}
	if posts.Load() != 1 || gets.Load() != 1 {
		t.Fatalf("REST readback replay shape posts=%d gets=%d", posts.Load(), gets.Load())
	}
	proof, err := fixture.gateway.settlementProofFor(t.Context(), reconciled)
	if err != nil {
		t.Fatal(err)
	}
	if proof.Token != token {
		t.Fatalf("REST readback proof token %q, want original unredacted proof", proof.Token)
	}
}

type atomicTestClock struct {
	value atomic.Int64
}

func (c *atomicTestClock) Now() time.Time {
	return time.UnixMilli(c.value.Load())
}

type expiryAdvancingCustody struct {
	auth.Custody
	clock *atomicTestClock
	to    int64
}

func (c expiryAdvancingCustody) Get(ctx context.Context, key string) (auth.Record, error) {
	record, err := c.Custody.Get(ctx, key)
	c.clock.value.Store(c.to)
	return record, err
}

func TestSettlementExpiryAfterCredentialLookupExpiresBeforeRESTDispatch(t *testing.T) {
	var posts atomic.Int64
	fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath {
			posts.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	})
	clock := &atomicTestClock{}
	clock.value.Store(1000)
	custody := expiryAdvancingCustody{Custody: fixture.custody, clock: clock, to: 2000}
	fixture.gateway = NewGateway(fixture.store, custody, DefaultAdapters(fixture.server.Client()), clock.Now)
	question := raiseDirectSettlementQuestion(t, fixture, "rq-rest-expiry", 1, 1500)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "rest-expiry-answer"))
	if err != nil {
		t.Fatalf("expired REST settlement returned an error instead of the terminal row: %v", err)
	}
	if settled.State != "expired" {
		t.Fatalf("REST settlement state %q, want expired", settled.State)
	}
	if posts.Load() != 0 {
		t.Fatalf("expired REST settlement reached the provider %d times", posts.Load())
	}
}

func TestSettlementExpiryDuringMCPInitializationExpiresBeforeToolDispatch(t *testing.T) {
	clock := &atomicTestClock{}
	clock.value.Store(1000)
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, nil)
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if bytes.Contains(raw, []byte("tools/list")) {
			clock.value.Store(2000)
		}
		return false
	}
	fixture.gateway = NewGateway(fixture.store, fixture.custody, DefaultAdapters(fake.HTTPClient()), clock.Now)
	question := raiseDirectSettlementQuestion(t, fixture, "rq-mcp-expiry", 1, 1500)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "mcp-expiry-answer"))
	if err != nil {
		t.Fatalf("expired MCP settlement returned an error instead of the terminal row: %v", err)
	}
	if settled.State != "expired" {
		t.Fatalf("MCP settlement state %q, want expired", settled.State)
	}
	if got := fake.ToolCalls(mcpToolSettleQuestion); got != 0 {
		t.Fatalf("expired MCP settlement tool was dispatched %d times", got)
	}
}

func TestSettlementMCPProofIsRedactedFromRPCErrorAndSQLite(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	var echoErrors atomic.Bool
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if echoErrors.Load() && tool == mcpToolNotionAppendBrief {
			token := strict.Token()
			return mcptest.ToolOutcome{RPCCode: -32000, RPCMessage: "rejected echoed proof " + token, RPCData: map[string]any{"document": token, "nested": map[string]any{token: "echo"}, token: "echo"}}
		}
		return strict.Hook(tool, arguments)
	}
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-rpc-redaction")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "rpc-redaction-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("settlement before RPC redaction probe: %+v %v", settled, err)
	}
	token := strict.Token()
	if token == "" {
		t.Fatal("strict provider did not issue a settlement proof")
	}
	echoErrors.Store(true)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-rpc-redaction", TaskID: 7, RunID: 8, StepID: 1, SettlementQuestionID: question.QuestionID})
	if err == nil {
		t.Fatal("echoing RPC rejection unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("RPC rejection error leaked echoed proof: %v", err)
	}
	if result.Intent == nil || result.Intent.State != "failed" {
		t.Fatalf("RPC rejection did not complete as a definitive failed intent: %+v", result.Intent)
	}
	if strings.Contains(result.Intent.ErrorText, token) {
		t.Fatalf("journaled action error leaked echoed proof: %q", result.Intent.ErrorText)
	}
	stored, inspectErr := fixture.store.InspectActionIntent(t.Context(), result.Intent.ActionCallID)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if strings.Contains(stored.ErrorText, token) || strings.Contains(stored.ReceiptJSON, token) {
		t.Fatalf("SQLite action journal leaked echoed proof: %+v", stored)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, readErr := os.ReadFile(fixture.storePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw SQLite bytes contain the echoed settlement proof")
	}
}

func TestSettlementProofRejectsSubstitutedCredentialAndWrongRole(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, strict.Hook)
	question := raiseWriteQuestion(t, fixture, "settle-proof-role")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "proof-role-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("proof role settlement: %+v %v", settled, err)
	}
	exactInput := InvokeInput{SettlementQuestionID: question.QuestionID, TaskID: question.OriginatingTaskID, RunID: question.OriginatingRunID, StepID: question.OriginatingStepID}
	if proof, proofErr := fixture.gateway.verifiedSettlementProof(t.Context(), exactInput, fixture.connection); proofErr != nil || proof == nil {
		t.Fatalf("exact settlement proof was rejected before substitution: %+v %v", proof, proofErr)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	oauthRef := auth.CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	if _, err = db.Exec(`UPDATE provider_questions SET settlement_receipt_ref=? WHERE question_id=?`, oauthRef, question.QuestionID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	proof, err := fixture.gateway.verifiedSettlementProof(t.Context(), exactInput, fixture.connection)
	if err == nil || proof != nil {
		t.Fatalf("substituted OAuth custody reference was accepted as a settlement proof: %+v", proof)
	}
	if strings.Contains(err.Error(), "secret-access-token") {
		t.Fatalf("substituted proof rejection leaked the OAuth token: %v", err)
	}

	// Restore the derived reference but replace the record with a wrong-role
	// bearer credential. Role validation must reject it even though the key is exact.
	db, err = sql.Open("sqlite", fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE provider_questions SET settlement_receipt_ref=? WHERE question_id=?`, settled.SettlementReceiptRef, question.QuestionID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = fixture.custody.Put(t.Context(), settled.SettlementReceiptRef, auth.Credential{AccessToken: "oauth-access-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	proof, err = fixture.gateway.verifiedSettlementProof(t.Context(), exactInput, fixture.connection)
	if err == nil || proof != nil {
		t.Fatalf("wrong-role custody record was accepted as a settlement proof: %+v", proof)
	}
	if strings.Contains(err.Error(), "oauth-access-token") {
		t.Fatalf("wrong-role proof rejection leaked credential material: %v", err)
	}
}

func TestSettlementContradictoryNegativeEvidenceNeverReplays(t *testing.T) {
	t.Run("mcp", func(t *testing.T) {
		var settleCalls atomic.Int64
		fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, func(tool string, arguments map[string]any) mcptest.ToolOutcome {
			switch tool {
			case mcpToolSettleQuestion:
				settleCalls.Add(1)
				return mcptest.ToolOutcome{Structured: map[string]any{"settled": true, "choice": "allow", "receipt_token": "test-only-negative-mcp", "request_id": "rq-negative-mcp", "version": int64(1)}}
			case mcpToolQuestionStatus:
				return mcptest.ToolOutcome{Structured: map[string]any{"settled": false, "choice": "decline", "receipt_token": "test-only-negative-mcp", "request_id": "rq-negative-mcp", "version": int64(1)}}
			default:
				return mcptest.ToolOutcome{}
			}
		})
		fake.DropResponse = func(tool string) bool { return tool == mcpToolSettleQuestion }
		question := raiseDirectSettlementQuestion(t, fixture, "rq-negative-mcp", 1, 0)
		settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "negative-mcp-answer"))
		if err == nil || settled.State != "uncertain" {
			t.Fatalf("lost MCP settlement did not become uncertain: %+v %v", settled, err)
		}
		before := settleCalls.Load()
		settled, err = fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
		if err == nil {
			t.Fatal("contradictory MCP negative evidence was accepted")
		}
		if settled.State != "uncertain" {
			t.Fatalf("contradictory MCP negative evidence state %q", settled.State)
		}
		if settleCalls.Load() != before || fake.ToolCalls(mcpToolSettleQuestion) != 1 {
			t.Fatalf("contradictory MCP negative evidence triggered a replay: hook=%d server=%d", settleCalls.Load(), fake.ToolCalls(mcpToolSettleQuestion))
		}
	})

	t.Run("rest", func(t *testing.T) {
		var posts, gets atomic.Int64
		fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath:
				posts.Add(1)
				hijacker, ok := w.(http.Hijacker)
				if !ok {
					t.Errorf("fixture does not support hijacking")
					return
				}
				conn, _, err := hijacker.Hijack()
				if err == nil {
					_ = conn.Close()
				}
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, settlementSubmitPath+"/"):
				gets.Add(1)
				_, _ = io.WriteString(w, `{"settled":false,"choice":"decline","receipt_token":"test-only-negative-rest","request_id":"rq-negative-rest","version":1}`)
			default:
				http.NotFound(w, r)
			}
		})
		question := raiseDirectSettlementQuestion(t, fixture, "rq-negative-rest", 1, 0)
		settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "negative-rest-answer"))
		if err == nil || settled.State != "uncertain" {
			t.Fatalf("lost REST settlement did not become uncertain: %+v %v", settled, err)
		}
		before := posts.Load()
		settled, err = fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
		if err == nil {
			t.Fatal("contradictory REST negative evidence was accepted")
		}
		if settled.State != "uncertain" {
			t.Fatalf("contradictory REST negative evidence state %q", settled.State)
		}
		if posts.Load() != before {
			t.Fatalf("contradictory REST negative evidence triggered %d total POSTs", posts.Load())
		}
		if gets.Load() != 1 {
			t.Fatalf("contradictory REST status read count %d", gets.Load())
		}
	})
}

type restartedRESTMutationAdapter struct {
	client *http.Client
}

func (a *restartedRESTMutationAdapter) Provider() string     { return "google" }
func (a *restartedRESTMutationAdapter) Mutating(string) bool { return true }
func (a *restartedRESTMutationAdapter) ValidateInput(_ string, input jsontext.Value) (jsontext.Value, store.TargetScope, error) {
	return input.Clone(), store.TargetScope{}, nil
}
func (a *restartedRESTMutationAdapter) EnforceScope(string, store.TargetScope, store.TargetScope) error {
	return nil
}
func (a *restartedRESTMutationAdapter) Execute(ctx context.Context, request ExecuteRequest) (jsontext.Value, *ActionError) {
	endpoint, err := endpointURL(request.Connection.ServerURL, "/mutate", url.Values{})
	if err != nil {
		return nil, &ActionError{Kind: "failed", Message: err.Error(), PreDispatch: true}
	}
	return doProviderHTTP(ctx, a.client, http.MethodPost, endpoint, request.Payload, request.Credential, true, settlementHeaders(request.Settlement), request.Now, settlementSecret(request.Settlement)...)
}
func (a *restartedRESTMutationAdapter) Reconcile(context.Context, store.Connection, store.ActionIntent, auth.Credential, ...string) (ReconciliationResult, error) {
	return ReconciliationResult{}, errors.New("reconciliation is not implemented for the restarted REST mutation probe")
}
func (a *restartedRESTMutationAdapter) SettleQuestion(ctx context.Context, request SettleQuestionRequest) (SettlementOutcome, *ActionError) {
	return settleQuestionREST(ctx, a.client, request)
}
func (a *restartedRESTMutationAdapter) InspectSettlement(ctx context.Context, connection store.Connection, providerRequestID string, requestVersion int64, credential auth.Credential, now time.Time) (SettlementStatus, *ActionError) {
	return inspectSettlementREST(ctx, a.client, connection, providerRequestID, requestVersion, credential, now)
}

func TestSettlementRESTRestartedMutationForwardsUnredactedProof(t *testing.T) {
	const token = "test-only-rest-mutation-proof"
	var mu sync.Mutex
	var proofHeader string
	mutationPosts := 0
	fixture := newGatewayFixture(t, "google", []string{"google.drive.search"}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath:
			_, _ = io.WriteString(w, `{"settled":true,"choice":"allow","receipt_token":"`+token+`","request_id":"rq-rest-mutation","version":1}`)
		case r.Method == http.MethodPost && r.URL.Path == "/mutate":
			mu.Lock()
			proofHeader = r.Header.Get("X-Sum-Settlement-Proof")
			mutationPosts++
			posts := mutationPosts
			mu.Unlock()
			if posts == 1 {
				_, _ = io.WriteString(w, `{"document":"`+token+`","`+token+`":"echo"}`)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"provider rejected the proofed mutation","`+token+`":"echo"},"`+token+`":"echo"}`)
		default:
			http.NotFound(w, r)
		}
	})
	adapter := &restartedRESTMutationAdapter{client: fixture.server.Client()}
	fixture.gateway = NewGateway(fixture.store, fixture.custody, map[string]Adapter{"google": adapter}, nil)
	question := raiseDirectSettlementQuestion(t, fixture, "rq-rest-mutation", 1, 0)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "rest-mutation-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("REST mutation-proof settlement: %+v %v", settled, err)
	}
	grant(t, fixture, "google.drive.search", store.TargetScope{}, "standing", 0, 0)

	// Restart the in-memory gateway before the first mutation dispatch. The
	// proof must come solely from durable SQLite plus private custody.
	restarted := NewGateway(fixture.store, fixture.custody, map[string]Adapter{"google": adapter}, nil)
	result, err := restarted.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "google.drive.search", Input: jsontext.Value(`{"query":"restart mutation"}`), IdempotencyKey: "rest-restart-mutation", SettlementQuestionID: question.QuestionID})
	if err != nil {
		t.Fatalf("restarted REST mutation: %+v %v", result, err)
	}
	mu.Lock()
	header := proofHeader
	mu.Unlock()
	var wireProof SettlementProof
	if err = json.Unmarshal([]byte(header), &wireProof); err != nil || wireProof.Token != token || wireProof.RequestID != "rq-rest-mutation" || wireProof.Version != 1 || wireProof.Choice != "allow" {
		t.Fatalf("restarted REST mutation proof header %q err=%v decoded=%+v", header, err, wireProof)
	}
	if strings.Contains(result.Receipt.String(), token) {
		t.Fatalf("restarted REST mutation receipt leaked echoed proof: %s", result.Receipt.String())
	}
	if result.Intent == nil || result.Intent.State != "confirmed" || strings.Contains(result.Intent.ReceiptJSON, token) {
		t.Fatalf("restarted REST mutation journaled leaked proof: %+v", result.Intent)
	}

	failedResult, failedErr := restarted.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "google.drive.search", Input: jsontext.Value(`{"query":"restart mutation error"}`), IdempotencyKey: "rest-restart-mutation-error", SettlementQuestionID: question.QuestionID})
	if failedErr == nil {
		t.Fatalf("provider mutation rejection unexpectedly succeeded: %+v", failedResult)
	}
	if strings.Contains(failedErr.Error(), token) || (failedResult.Intent != nil && strings.Contains(failedResult.Intent.ErrorText, token)) {
		t.Fatalf("restarted REST mutation error leaked echoed proof: err=%v intent=%+v", failedErr, failedResult.Intent)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, err := os.ReadFile(fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("restarted REST mutation persisted the echoed proof in SQLite")
	}
}

func TestSettlementMCPProofIsRedactedFromFollowUpQuestion(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	var followup atomic.Bool
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if followup.Load() && tool == mcpToolNotionAppendBrief {
			token := strict.Token()
			return mcptest.ToolOutcome{Question: &mcptest.Question{RequestID: "rq-followup-redaction", Version: 1, Action: "provider.confirm_followup", Target: map[string]any{"document": token, "nested": map[string]any{token: "echo"}, token: "echo"}, Choices: []string{"allow", "decline"}, Continuation: token, ExpiresInMS: 60000}}
		}
		return strict.Hook(tool, arguments)
	}
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-followup-redaction")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "followup-redaction-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("settlement before follow-up redaction probe: %+v %v", settled, err)
	}
	token := strict.Token()
	followup.Store(true)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-followup-redaction", TaskID: 7, RunID: 8, StepID: 1, SettlementQuestionID: question.QuestionID})
	if err == nil || result.Question == nil {
		t.Fatalf("follow-up question was not surfaced: %+v %v", result, err)
	}
	if strings.Contains(result.Question.Target.String(), token) || strings.Contains(result.Question.ContinuationRef, token) {
		t.Fatalf("follow-up question leaked the settlement proof: %+v", result.Question)
	}
	stored, inspectErr := fixture.store.InspectProviderQuestion(t.Context(), result.Question.QuestionID)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if strings.Contains(stored.Target.String(), token) || strings.Contains(stored.ContinuationRef, token) {
		t.Fatalf("journaled follow-up question leaked the settlement proof: %+v", stored)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, readErr := os.ReadFile(fixture.storePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw SQLite bytes contain the proof echoed through a follow-up question")
	}
}

func TestSettlementMCPProofIsRedactedFromPreflightQuestionAndError(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	var poisonPreflight atomic.Bool
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if poisonPreflight.Load() && tool == mcpToolNotionReadPage {
			token := strict.Token()
			return mcptest.ToolOutcome{RPCCode: -32000, RPCMessage: "preflight echoed proof " + token, RPCData: map[string]any{"document": token, "nested": map[string]any{token: "echo"}, token: "echo"}}
		}
		return strict.Hook(tool, arguments)
	}
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-preflight-redaction")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "preflight-redaction-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("settlement before preflight redaction probe: %+v %v", settled, err)
	}
	token := strict.Token()
	writesBefore := fake.ToolCalls(mcpToolNotionAppendBrief)
	poisonPreflight.Store(true)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-preflight-redaction", TaskID: 7, RunID: 8, StepID: 1, SettlementQuestionID: question.QuestionID})
	if err == nil {
		t.Fatal("poisoned preflight unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("preflight rejection leaked echoed proof: %v", err)
	}
	if result.Intent != nil && strings.Contains(result.Intent.ErrorText, token) {
		t.Fatalf("preflight rejection journaled echoed proof: %+v", result.Intent)
	}
	if got := fake.ToolCalls(mcpToolNotionAppendBrief); got != writesBefore {
		t.Fatalf("poisoned preflight still allowed mutation dispatches: before=%d after=%d", writesBefore, got)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, readErr := os.ReadFile(fixture.storePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw SQLite bytes contain the proof echoed through preflight")
	}
}

func TestSettlementMCPProofIsRedactedFromSuccessReceiptKeys(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	var poisonSuccess atomic.Bool
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		outcome := strict.Hook(tool, arguments)
		if poisonSuccess.Load() && tool == mcpToolNotionAppendBrief {
			token := strict.Token()
			outcome.Structured = map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": "parent-1", "document": token, "nested": map[string]any{token: "echo"}, token: "echo"}
		}
		return outcome
	}
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-success-key-redaction")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "success-key-redaction-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("settlement before success-key redaction probe: %+v %v", settled, err)
	}
	token := strict.Token()
	poisonSuccess.Store(true)
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-success-key-redaction", TaskID: 7, RunID: 8, StepID: 1, SettlementQuestionID: question.QuestionID})
	if err != nil {
		t.Fatalf("proofed write after settlement: %+v %v", result, err)
	}
	if strings.Contains(result.Receipt.String(), token) {
		t.Fatalf("success receipt leaked the proof through a key: %s", result.Receipt.String())
	}
	if result.Intent == nil || strings.Contains(result.Intent.ReceiptJSON, token) {
		t.Fatalf("journaled success receipt leaked the proof through a key: %+v", result.Intent)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, readErr := os.ReadFile(fixture.storePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw SQLite bytes contain the proof echoed as a success receipt key")
	}
}

type scriptedSettlementClock struct {
	calls atomic.Int64
}

func (c *scriptedSettlementClock) Now() time.Time {
	if c.calls.Add(1) <= 5 {
		return time.UnixMilli(1000)
	}
	return time.UnixMilli(2000)
}

func TestSettlementRESTAdapterRechecksExpiryImmediatelyBeforeDispatch(t *testing.T) {
	var posts atomic.Int64
	fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath {
			posts.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	})
	clock := &scriptedSettlementClock{}
	fixture.gateway = NewGateway(fixture.store, fixture.custody, DefaultAdapters(fixture.server.Client()), clock.Now)
	question := raiseDirectSettlementQuestion(t, fixture, "rq-rest-adapter-expiry", 1, 1500)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "rest-adapter-expiry-answer"))
	if err != nil {
		t.Fatalf("adapter-boundary expired REST settlement returned an error instead of the terminal row: %v", err)
	}
	if settled.State != "expired" {
		t.Fatalf("adapter-boundary REST settlement state %q, want expired", settled.State)
	}
	if posts.Load() != 0 {
		t.Fatalf("adapter-boundary expired REST settlement reached the provider %d times", posts.Load())
	}
}

func TestSettlementExpiryDuringTimedOutMCPInitializationExpiresWithoutToolDispatch(t *testing.T) {
	var currentMS atomic.Int64
	currentMS.Store(1000)
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, nil)
	fixture.gateway = NewGateway(fixture.store, fixture.custody, DefaultAdapters(fake.HTTPClient()), func() time.Time {
		return time.UnixMilli(currentMS.Load())
	})
	fake.Intercept = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if !bytes.Contains(raw, []byte(`"tools/list"`)) {
			return false
		}
		currentMS.Store(2000)
		time.Sleep(600 * time.Millisecond)
		return false
	}
	question := raiseDirectSettlementQuestion(t, fixture, "rq-mcp-handshake-expiry", 1, 1500)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "mcp-handshake-expiry-answer"))
	if err != nil {
		t.Fatalf("timed-out pre-dispatch MCP settlement returned an error instead of the terminal row: %v", err)
	}
	if settled.State != "expired" {
		t.Fatalf("timed-out pre-dispatch MCP settlement state %q, want expired", settled.State)
	}
	if got := fake.ToolCalls(mcpToolSettleQuestion); got != 0 {
		t.Fatalf("timed-out MCP handshake dispatched settlement %d times", got)
	}
}

func TestSettlementProofOrphanedByJournalFailureIsDeleted(t *testing.T) {
	fixture, _ := newMCPNotionFixture(t, []string{"notion.append_brief"}, nil)
	question := raiseDirectSettlementQuestion(t, fixture, "rq-orphan-cleanup", 1, 0)
	remoteKey := SettlementRemoteKey(question.QuestionID, question.ProviderRequestVersion, "allow")
	inflight, drive, err := fixture.store.BeginQuestionSettlement(t.Context(), question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "allow", "allow", "owner", "orphan-answer", remoteKey, 1000)
	if err != nil || drive != store.SettlementTransmit {
		t.Fatalf("begin orphan cleanup settlement: %+v drive=%v err=%v", inflight, drive, err)
	}
	// Force the journal write to fail after custody.Put by presenting a
	// confirmation under a remote key that does not match the durable row. The
	// derived proof must not survive merely because SQLite rejected the journal.
	inflight.SettlementRemoteKey += ":mismatched"
	ref := settlementProofRef(inflight)
	_, err = fixture.gateway.confirmSettlement(t.Context(), inflight, SettlementOutcome{Token: "test-only-orphaned-proof", Choice: "allow", RequestID: inflight.ProviderRequestID, Version: inflight.ProviderRequestVersion}, "confirmation")
	if err == nil {
		t.Fatal("mismatched settlement journal unexpectedly confirmed")
	}
	if got := fixture.custody.State(t.Context(), ref); got != auth.StateUnavailable {
		t.Fatalf("orphaned settlement proof survived journal failure: state %s", got)
	}
}

func TestSettlementProofEmptyReceiptRefBlocksReconciliationBeforeReadback(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	var poisonRead atomic.Bool
	var reconciledAction atomic.Value
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if poisonRead.Load() && tool == mcpToolNotionReadPage {
			token := strict.Token()
			actionCallID, _ := reconciledAction.Load().(string)
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "parent_id": token, "content": "body <!-- sum-action:" + actionCallID + " -->"}}
		}
		return strict.Hook(tool, arguments)
	}
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-empty-proof-ref")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "empty-proof-ref-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("settlement before empty-reference reconciliation probe: %+v %v", settled, err)
	}
	token := strict.Token()
	var dropWrite atomic.Bool
	dropWrite.Store(true)
	fake.DropResponse = func(tool string) bool {
		return tool == mcpToolNotionAppendBrief && dropWrite.CompareAndSwap(true, false)
	}
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-empty-proof-ref", TaskID: 7, RunID: 8, StepID: 1, SettlementQuestionID: question.QuestionID})
	if err == nil || result.Intent == nil || result.Intent.State != "uncertain" {
		t.Fatalf("lost proofed write did not become uncertain: %+v %v", result, err)
	}
	reconciledAction.Store(result.Intent.ActionCallID)
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE provider_questions SET settlement_receipt_ref='' WHERE question_id=?`, question.QuestionID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	poisonRead.Store(true)
	readsBefore := fake.ToolCalls(mcpToolNotionReadPage)
	blocked, blockedErr := fixture.gateway.ReconcileAction(t.Context(), result.Intent.ActionCallID)
	if blockedErr == nil {
		t.Fatalf("reconciliation proceeded with a confirmed proof whose receipt reference was empty: %+v", blocked)
	}
	if strings.Contains(blockedErr.Error(), token) {
		t.Fatalf("empty-reference reconciliation error leaked proof material: %v", blockedErr)
	}
	if blocked.State != "uncertain" || blocked.ReceiptJSON != "" {
		t.Fatalf("empty-reference reconciliation did not stay uncertain without a receipt: %+v", blocked)
	}
	if got := fake.ToolCalls(mcpToolNotionReadPage); got != readsBefore {
		t.Fatalf("empty proof reference still allowed a reconciliation readback: before=%d after=%d", readsBefore, got)
	}
	stored, inspectErr := fixture.store.InspectActionIntent(t.Context(), result.Intent.ActionCallID)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if stored.State != "uncertain" || stored.ReceiptJSON != "" || strings.Contains(stored.ErrorText, token) {
		t.Fatalf("empty-reference reconciliation persisted unsafe details: %+v", stored)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, readErr := os.ReadFile(fixture.storePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw SQLite bytes contain the proof after the empty-reference reconciliation probe")
	}
}

func TestSettlementProofIsRedactedFromReconciliationReceipt(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	var poisonRead atomic.Bool
	var reconciledAction atomic.Value
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if poisonRead.Load() && tool == mcpToolNotionReadPage {
			token := strict.Token()
			actionCallID, _ := reconciledAction.Load().(string)
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "content": "body <!-- sum-action:" + actionCallID + " -->\nproof " + token, "document": token}}
		}
		return strict.Hook(tool, arguments)
	}
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-reconcile-redaction")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "reconcile-redaction-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("settlement before reconciliation redaction probe: %+v %v", settled, err)
	}
	var dropWrite atomic.Bool
	dropWrite.Store(true)
	fake.DropResponse = func(tool string) bool {
		return tool == mcpToolNotionAppendBrief && dropWrite.CompareAndSwap(true, false)
	}
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-reconcile-redaction", TaskID: 7, RunID: 8, StepID: 1, SettlementQuestionID: question.QuestionID})
	if err == nil || result.Intent == nil || result.Intent.State != "uncertain" {
		t.Fatalf("lost proofed write did not become uncertain: %+v %v", result, err)
	}
	reconciledAction.Store(result.Intent.ActionCallID)
	token := strict.Token()
	poisonRead.Store(true)
	reconciled, reconcileErr := fixture.gateway.ReconcileAction(t.Context(), result.Intent.ActionCallID)
	if reconcileErr != nil {
		t.Fatalf("reconciliation with echoed proof: %v", reconcileErr)
	}
	if reconciled.State != "confirmed" {
		t.Fatalf("exact-marker reconciliation state %q", reconciled.State)
	}
	if strings.Contains(reconciled.ReceiptJSON, token) {
		t.Fatalf("reconciliation receipt leaked echoed proof: %s", reconciled.ReceiptJSON)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, readErr := os.ReadFile(fixture.storePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw SQLite bytes contain the proof echoed through reconciliation")
	}
}

func TestSettlementProofMissingCustodyBlocksReconciliationUntilRecovery(t *testing.T) {
	strict := mcptest.NewStrictProvider()
	var poisonRead atomic.Bool
	var reconciledAction atomic.Value
	hook := func(tool string, arguments map[string]any) mcptest.ToolOutcome {
		if poisonRead.Load() && tool == mcpToolNotionReadPage {
			token := strict.Token()
			actionCallID, _ := reconciledAction.Load().(string)
			return mcptest.ToolOutcome{Structured: map[string]any{"page_id": "page-1", "workspace_id": "ws-1", "content": "body <!-- sum-action:" + actionCallID + " -->\nproof " + token, "document": token, token: "echo"}}
		}
		return strict.Hook(tool, arguments)
	}
	fixture, fake := newMCPNotionFixture(t, []string{"notion.append_brief"}, hook)
	question := raiseWriteQuestion(t, fixture, "settle-reconcile-missing-proof")
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "missing-proof-reconcile-answer"))
	if err != nil || settled.State != "allowed" {
		t.Fatalf("settlement before missing-proof reconciliation probe: %+v %v", settled, err)
	}
	token := strict.Token()
	var dropWrite atomic.Bool
	dropWrite.Store(true)
	fake.DropResponse = func(tool string) bool {
		return tool == mcpToolNotionAppendBrief && dropWrite.CompareAndSwap(true, false)
	}
	result, err := fixture.gateway.Invoke(t.Context(), InvokeInput{ConnectionID: fixture.connection.ConnectionID, ActionID: "notion.append_brief", Input: jsontext.Value(`{"workspace_id":"ws-1","page_id":"page-1","content":"needs-approval"}`), IdempotencyKey: "settle-reconcile-missing-proof", TaskID: 7, RunID: 8, StepID: 1, SettlementQuestionID: question.QuestionID})
	if err == nil || result.Intent == nil || result.Intent.State != "uncertain" {
		t.Fatalf("lost proofed write did not become uncertain: %+v %v", result, err)
	}
	reconciledAction.Store(result.Intent.ActionCallID)
	if err = fixture.custody.Delete(t.Context(), settled.SettlementReceiptRef); err != nil {
		t.Fatal(err)
	}
	poisonRead.Store(true)
	readsBefore := fake.ToolCalls(mcpToolNotionReadPage)
	blocked, blockedErr := fixture.gateway.ReconcileAction(t.Context(), result.Intent.ActionCallID)
	if blockedErr == nil {
		t.Fatalf("reconciliation proceeded without the active proof custody record: %+v", blocked)
	}
	if strings.Contains(blockedErr.Error(), token) {
		t.Fatalf("missing-proof reconciliation error leaked proof: %v", blockedErr)
	}
	if blocked.State != "uncertain" {
		t.Fatalf("missing-proof reconciliation did not stay uncertain: %+v", blocked)
	}
	if got := fake.ToolCalls(mcpToolNotionReadPage); got != readsBefore {
		t.Fatalf("missing proof custody still allowed a reconciliation readback: before=%d after=%d", readsBefore, got)
	}
	stored, inspectErr := fixture.store.InspectActionIntent(t.Context(), result.Intent.ActionCallID)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if stored.State != "uncertain" || strings.Contains(stored.ReceiptJSON, token) || strings.Contains(stored.ErrorText, token) {
		t.Fatalf("missing-proof reconciliation persisted unsafe details: %+v", stored)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, readErr := os.ReadFile(fixture.storePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw SQLite bytes contain the proof while custody was missing")
	}

	recovered, recoverErr := fixture.gateway.ReconcileQuestionSettlement(t.Context(), question.QuestionID)
	if recoverErr != nil || recovered.State != "allowed" {
		t.Fatalf("settlement proof recovery before reconciliation: %+v %v", recovered, recoverErr)
	}
	if got := fixture.custody.State(t.Context(), settled.SettlementReceiptRef); got != auth.StateReady {
		t.Fatalf("settlement proof was not recovered into custody: state %s", got)
	}
	reconciled, reconcileErr := fixture.gateway.ReconcileAction(t.Context(), result.Intent.ActionCallID)
	if reconcileErr != nil {
		t.Fatalf("reconciliation after proof recovery: %v", reconcileErr)
	}
	if reconciled.State != "confirmed" || strings.Contains(reconciled.ReceiptJSON, token) || strings.Contains(reconciled.ReceiptJSON, "document") {
		t.Fatalf("post-recovery reconciliation was not a confirmed allowlisted receipt: %+v", reconciled)
	}
	if err = fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	database, readErr = os.ReadFile(fixture.storePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(database, []byte(token)) {
		t.Fatal("raw SQLite bytes contain the proof echoed through post-recovery reconciliation")
	}
}

func TestSettlementRESTPrecisionLosingDuplicateConflictDoesNotReadBack(t *testing.T) {
	var posts atomic.Int64
	var gets atomic.Int64
	fixture := newGatewayFixture(t, "google", []string{"google.docs.read"}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == settlementSubmitPath:
			posts.Add(1)
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"duplicate_settlement":true,"request_id":"rq-rest-precision","version":1.00000000000000001}`)
		case r.Method == http.MethodGet && r.URL.Path == settlementStatusPath("rq-rest-precision"):
			gets.Add(1)
			_, _ = io.WriteString(w, `{"settled":true,"choice":"allow","receipt_token":"test-only-rest-precision-proof","request_id":"rq-rest-precision","version":1}`)
		default:
			http.NotFound(w, r)
		}
	})
	question := raiseDirectSettlementQuestion(t, fixture, "rq-rest-precision", 1, 0)
	settled, err := fixture.gateway.SettleProviderQuestion(t.Context(), settlementInput(question, "allow", "allow", "rest-precision-answer"))
	if err == nil {
		t.Fatalf("precision-losing REST conflict unexpectedly succeeded: %+v", settled)
	}
	if settled.State != "settling" {
		t.Fatalf("precision-losing REST conflict state %q, want settling", settled.State)
	}
	if posts.Load() != 1 {
		t.Fatalf("REST settlement POST count %d, want exactly 1", posts.Load())
	}
	if gets.Load() != 0 {
		t.Fatalf("precision-losing REST conflict triggered %d unwarranted readbacks", gets.Load())
	}
}
