package store

import (
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"encoding/json/jsontext"
)

func openConnectionStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func notionSpec(server string) ConnectionSpec {
	return ConnectionSpec{Provider: "notion", AccountID: "acct-1", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: server, SupportedActions: []string{"notion.search", "notion.read_page", "notion.update_page", "notion.append_brief"}, EventCapabilities: []string{}}
}

func TestConnectionRegistryLifecycleAndEpochInvalidation(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if connection.ConnectionID == "" || connection.AccountEpoch == "" || connection.Status != ConnectionActive {
		t.Fatalf("unexpected connection: %+v", connection)
	}
	encoded, err := json.Marshal(connection.EventCapabilities)
	if err != nil || string(encoded) != "[]" {
		t.Fatalf("empty event capabilities encoded as %q: %v", encoded, err)
	}
	scope := TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant, err := s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	question, created, err := s.RaiseProviderQuestion(ctx, ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "provider-1", ProviderRequestVersion: 1, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow", "decline"}}, 1002)
	if err != nil || !created || question.State != "pending" {
		t.Fatalf("question %+v created=%v err=%v", question, created, err)
	}
	paused, err := s.PauseConnection(ctx, connection.ConnectionID, 1003)
	if err != nil || paused.Status != ConnectionPaused {
		t.Fatalf("pause: %+v %v", paused, err)
	}
	resumed, err := s.ResumeConnection(ctx, connection.ConnectionID, 1004)
	if err != nil || resumed.Status != ConnectionActive {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	replacement := notionSpec("http://127.0.0.2")
	replacement.AccountID = "acct-2"
	replaced, err := s.ReplaceConnectionAccount(ctx, connection.ConnectionID, replacement, 1005)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.AccountEpoch == connection.AccountEpoch || replaced.Status != ConnectionReauthRequired {
		t.Fatalf("replacement did not bump epoch and require auth: %+v", replaced)
	}
	grantAfter, err := s.InspectConnectionGrant(ctx, grant.GrantID)
	if err != nil || grantAfter.RevokedAt != 1005 {
		t.Fatalf("grant after replacement: %+v %v", grantAfter, err)
	}
	questionAfter, err := s.InspectProviderQuestion(ctx, question.QuestionID)
	if err != nil || questionAfter.State != "invalidated" {
		t.Fatalf("question after replacement: %+v %v", questionAfter, err)
	}
}

func TestConnectionRemovalPreservesUncertainActionReceipt(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	scope := TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	if _, err = s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001); err != nil {
		t.Fatal(err)
	}
	intent, execute, err := s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "write-1", RequestDigest: strings.Repeat("a", 64), Now: 1002})
	if err != nil || !execute {
		t.Fatalf("begin: %+v %v %v", intent, execute, err)
	}
	intent, err = s.CompleteActionIntent(ctx, intent.ActionCallID, intent.ConnectionID, intent.AccountEpoch, "uncertain", "", "provider write response was lost after dispatch", 1003)
	if err != nil || intent.State != "uncertain" {
		t.Fatalf("uncertain intent: %+v %v", intent, err)
	}
	removed, err := s.RemoveConnection(ctx, connection.ConnectionID, 1004)
	if err != nil || removed.Status != ConnectionRemoved || removed.RemovedAt != 1004 {
		t.Fatalf("remove: %+v %v", removed, err)
	}
	preserved, err := s.InspectActionIntent(ctx, intent.ActionCallID)
	if err != nil || preserved.State != "uncertain" || preserved.ErrorText == "" {
		t.Fatalf("uncertain receipt was not preserved: %+v %v", preserved, err)
	}
	grants, err := s.ListConnectionGrants(ctx, connection.ConnectionID)
	if err != nil || len(grants) != 1 || grants[0].RevokedAt != 1004 {
		t.Fatalf("grants after removal: %+v %v", grants, err)
	}
}

func TestActionIntentDuplicateDigestAndTerminalBoundaries(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	scope := TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	if _, err = s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("b", 64)
	intent, execute, err := s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "write-1", RequestDigest: digest, Now: 1002})
	if err != nil || !execute {
		t.Fatalf("begin: %+v %v %v", intent, execute, err)
	}
	if _, err = s.CompleteActionIntent(ctx, intent.ActionCallID, intent.ConnectionID, intent.AccountEpoch, "confirmed", `{"ok":true}`, "", 1003); err != nil {
		t.Fatal(err)
	}
	duplicate, execute, err := s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "write-1", RequestDigest: digest, Now: 1004})
	if err != nil || execute || duplicate.ActionCallID != intent.ActionCallID || duplicate.ReceiptJSON != `{"ok":true}` {
		t.Fatalf("duplicate: %+v execute=%v err=%v", duplicate, execute, err)
	}
	_, _, err = s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "write-1", RequestDigest: strings.Repeat("c", 64), Now: 1005})
	if !errors.Is(err, ErrActionDigestMismatch) {
		t.Fatalf("digest mismatch: %v", err)
	}
}

func TestConnectionAndQuestionChangesPublishSnapshotUpdates(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	receipt, err := s.Send(ctx, "work", "seed", "seed thread")
	if err != nil {
		t.Fatal(err)
	}
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.RaiseProviderQuestion(ctx, ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "update-visible", ProviderRequestVersion: 1, ProviderAction: "act", Target: jsontext.Value(`{}`), Choices: []string{"allow"}}, 1001); err != nil {
		t.Fatal(err)
	}
	updates, err := s.Updates(ctx, "work", receipt.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if updates.Resnapshot || len(updates.Items) != 2 || updates.Items[0].Kind != "connections" || updates.Items[1].Kind != "provider_question" || updates.Items[0].Sequence != receipt.Sequence+1 || updates.Items[1].Sequence != receipt.Sequence+2 {
		t.Fatalf("updates: %+v", updates)
	}
}

func TestExpiredProviderQuestionSettlementCommitsExpiration(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	question, _, err := s.RaiseProviderQuestion(ctx, ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "expire-on-settle", ProviderRequestVersion: 1, ProviderAction: "act", Target: jsontext.Value(`{}`), Choices: []string{"allow"}, ExpiresAt: 1005}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SettleProviderQuestion(ctx, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "allow", "allow", "test", "settle-expired", 1005)
	if err == nil || err.Error() != "provider question expired" {
		t.Fatalf("expired settlement error: %v", err)
	}
	question, err = s.InspectProviderQuestion(ctx, question.QuestionID)
	if err != nil || question.State != "expired" {
		t.Fatalf("expired settlement did not commit expiration: %+v %v", question, err)
	}
	_, err = s.SettleProviderQuestion(ctx, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, "allow", "allow", "test", "settle-expired-again", 1006)
	if err == nil || err.Error() != "provider question is expired" {
		t.Fatalf("already expired settlement error: %v", err)
	}
}

func TestIdentityChangeLeavesInterruptedWriteExplicitlyUncertain(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	scope := TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	if _, err = s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001); err != nil {
		t.Fatal(err)
	}
	intent, execute, err := s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "identity-interrupted", RequestDigest: strings.Repeat("e", 64), Now: 1002})
	if err != nil || !execute {
		t.Fatalf("begin: %+v %v %v", intent, execute, err)
	}
	replacement := notionSpec("http://127.0.0.2")
	replacement.AccountID = "acct-2"
	if _, err = s.ReplaceConnectionAccount(ctx, connection.ConnectionID, replacement, 1003); err != nil {
		t.Fatal(err)
	}
	intent, err = s.InspectActionIntent(ctx, intent.ActionCallID)
	if err != nil || intent.State != "uncertain" || !strings.Contains(intent.ErrorText, "identity changed") {
		t.Fatalf("identity-interrupted intent: %+v %v", intent, err)
	}
}

func TestActionIdempotencyIsScopedToAccountEpoch(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	scope := TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	if _, err = s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 64)
	first, execute, err := s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "write-shared-key", RequestDigest: digest, Now: 1002})
	if err != nil || !execute {
		t.Fatalf("first begin: %+v %v %v", first, execute, err)
	}
	if _, err = s.CompleteActionIntent(ctx, first.ActionCallID, first.ConnectionID, first.AccountEpoch, "confirmed", `{"ok":true}`, "", 1003); err != nil {
		t.Fatal(err)
	}
	replacement := notionSpec("http://127.0.0.2")
	replacement.AccountID = "acct-2"
	replaced, err := s.ReplaceConnectionAccount(ctx, connection.ConnectionID, replacement, 1004)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetConnectionStatus(ctx, connection.ConnectionID, ConnectionActive, "test reauthenticated replacement", 1005); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: replaced.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1006); err != nil {
		t.Fatal(err)
	}
	second, execute, err := s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "write-shared-key", RequestDigest: digest, Now: 1007})
	if err != nil || !execute || second.ActionCallID == first.ActionCallID || second.AccountEpoch != replaced.AccountEpoch {
		t.Fatalf("replacement did not get a fresh intent: %+v execute=%v err=%v", second, execute, err)
	}
	old, err := s.FindActionIntent(ctx, connection.ConnectionID, connection.AccountEpoch, "write-shared-key")
	if err != nil || old.ActionCallID != first.ActionCallID || old.State != "confirmed" {
		t.Fatalf("old epoch receipt was not preserved: %+v %v", old, err)
	}
}

func TestProviderQuestionRevalidation(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	expired, _, err := s.RaiseProviderQuestion(ctx, ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "expires", ProviderRequestVersion: 1, ProviderAction: "act", Target: jsontext.Value(`{}`), Choices: []string{"allow"}, ExpiresAt: 1010}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RevalidateProviderQuestions(ctx, 1010); err != nil {
		t.Fatal(err)
	}
	expired, err = s.InspectProviderQuestion(ctx, expired.QuestionID)
	if err != nil || expired.State != "expired" {
		t.Fatalf("expired question: %+v %v", expired, err)
	}
	locked, _, err := s.RaiseProviderQuestion(ctx, ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "locked", ProviderRequestVersion: 1, ProviderAction: "act", Target: jsontext.Value(`{}`), Choices: []string{"allow"}}, 1002)
	if err != nil {
		t.Fatal(err)
	}
	scope := TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	if _, err = s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1002); err != nil {
		t.Fatal(err)
	}
	pendingWrite, execute, err := s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "status-interrupted", RequestDigest: strings.Repeat("f", 64), Now: 1002})
	if err != nil || !execute {
		t.Fatalf("begin status-interrupted write: %+v %v %v", pendingWrite, execute, err)
	}
	if _, err = s.SetConnectionStatus(ctx, connection.ConnectionID, ConnectionLocked, "custody locked", 1003); err != nil {
		t.Fatal(err)
	}
	pendingWrite, err = s.InspectActionIntent(ctx, pendingWrite.ActionCallID)
	if err != nil || pendingWrite.State != "uncertain" {
		t.Fatalf("status-interrupted write: %+v %v", pendingWrite, err)
	}
	if err = s.RevalidateProviderQuestions(ctx, 1004); err != nil {
		t.Fatal(err)
	}
	locked, err = s.InspectProviderQuestion(ctx, locked.QuestionID)
	if err != nil || locked.State != "invalidated" {
		t.Fatalf("invalidated question: %+v %v", locked, err)
	}
}

func TestProviderQuestionIdentityIsScopedToAccountEpoch(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	input := ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "shared-provider-request", ProviderRequestVersion: 3, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow", "decline"}}
	first, created, err := s.RaiseProviderQuestion(ctx, input, 1001)
	if err != nil || !created {
		t.Fatalf("first question: %+v %v %v", first, created, err)
	}
	replacement := notionSpec("http://127.0.0.2")
	replacement.AccountID = "acct-2"
	replaced, err := s.ReplaceConnectionAccount(ctx, connection.ConnectionID, replacement, 1002)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetConnectionStatus(ctx, connection.ConnectionID, ConnectionActive, "test reauthenticated replacement", 1003); err != nil {
		t.Fatal(err)
	}
	second, created, err := s.RaiseProviderQuestion(ctx, input, 1004)
	if err != nil || !created {
		t.Fatalf("same provider request in replacement epoch did not raise distinctly: %+v %v %v", second, created, err)
	}
	if second.QuestionID == first.QuestionID || second.AccountEpoch != replaced.AccountEpoch || first.AccountEpoch != connection.AccountEpoch {
		t.Fatalf("epoch-scoped question identity mismatch first=%+v second=%+v", first, second)
	}
	questions, err := s.ListProviderQuestions(ctx, connection.ConnectionID)
	if err != nil || len(questions) != 2 {
		t.Fatalf("epoch-scoped questions: %+v %v", questions, err)
	}
}

func TestActionIntentRecordsAuthorizingGrantProvenance(t *testing.T) {
	ctx := t.Context()
	s := openConnectionStore(t)
	connection, err := s.RegisterConnection(ctx, notionSpec("http://127.0.0.1"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	scope := TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}
	grant, err := s.GrantConnection(ctx, GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.update_page", TargetScope: scope, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	intent, execute, err := s.BeginActionIntent(ctx, ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: "notion.update_page", TargetScope: scope, IdempotencyKey: "grant-provenance", RequestDigest: strings.Repeat("e", 64), Now: 1002})
	if err != nil || !execute {
		t.Fatalf("begin: %+v %v %v", intent, execute, err)
	}
	if intent.GrantID != grant.GrantID {
		t.Fatalf("intent provenance grant %q want %q", intent.GrantID, grant.GrantID)
	}
}

func TestInspectConnectionNotFoundIsStable(t *testing.T) {
	s := openConnectionStore(t)
	_, err := s.InspectConnection(t.Context(), "cn_missing")
	if err == nil || err.Error() != "connection not found" {
		t.Fatalf("stable connection not-found error: %v", err)
	}
}
