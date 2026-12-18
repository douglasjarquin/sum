package connections

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/docs/v1/documents/"):
			mu.Lock()
			proofHeader = r.Header.Get("X-Sum-Settlement-Proof")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"document":"ok"}`)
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
	if _, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: fixture.connection, ActionID: "google.docs.read", Payload: jsontext.Value(`{"doc_id":"doc-1"}`), Credential: credential, Settlement: proof, Now: time.Now()}); actionErr != nil {
		t.Fatalf("proofed restarted resume: %+v", actionErr)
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
