package tui

import (
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestDomainCommandParsing(t *testing.T) {
	read, ok := domainReadRequest("work", "/memory-inspect notes project /repo")
	if !ok || read.Command != "inspect-memory" || read.Scope != "project" || read.ProjectRoot != "/repo" {
		t.Fatalf("memory inspect parse: %+v %v", read, ok)
	}
	read, ok = domainReadRequest("work", "/result-export 7")
	if !ok || read.Command != "export-result" || read.ResultID != 7 {
		t.Fatalf("result export parse: %+v %v", read, ok)
	}
	read, ok = domainReadRequest("work", "/view-evaluate on-call")
	if !ok || read.Command != "evaluate-view" || read.Name != "on-call" {
		t.Fatalf("view evaluation parse: %+v %v", read, ok)
	}
	mutation, ok := domainMutationRequest("work", `/memory-edit {"name":"notes","content":"two","scope":"space","revision":1}`, "req-1")
	if !ok || mutation.Command != "edit-memory" || mutation.ExpectedRevision != 1 || mutation.RequestID != "req-1" {
		t.Fatalf("memory edit parse: %+v %v", mutation, ok)
	}
	mutation, ok = domainMutationRequest("work", `/view-action on-call queue_task {"task_id":3}`, "req-2")
	if !ok || mutation.Command != "invoke-view-action" || mutation.Operation != "queue_task" || mutation.TaskID != 3 {
		t.Fatalf("view action parse: %+v %v", mutation, ok)
	}
	mutation, ok = domainMutationRequest("work", `/view-action decisions answer_decision {"kind":"memory","decision_id":1,"decision_revision":1,"text":"accept"}`, "req-2b")
	if !ok || mutation.Command != "invoke-view-action" || mutation.Operation != "answer_decision" || mutation.Kind != "memory" || mutation.DecisionID != 1 {
		t.Fatalf("view action kind parse: %+v %v", mutation, ok)
	}
	mutation, ok = domainMutationRequest("work", `/view-custom-save on-call 0 {"name":"on-call","sections":[{"source":"tasks"}],"actions":[]}`, "req-3")
	if !ok || mutation.Command != "save-custom-view" || len(mutation.ViewSpec) == 0 {
		t.Fatalf("custom view parse: %+v %v", mutation, ok)
	}
}

func TestDomainViewActionResultResponseIsRendered(t *testing.T) {
	inspection := &protocol.ResultInspection{Result: store.Result{ID: 7, Kind: "markdown", EvidenceClass: "checked_evidence", Revision: 1}}
	m := model{width: 100, height: 40}
	next, _ := m.Update(response{command: "invoke-view-action", send: true, value: protocol.Response{ResultInspection: inspection}})
	updated := next.(model)
	if updated.resultInspection == nil || updated.resultInspection.Result.ID != 7 {
		t.Fatalf("view-action result inspection was not retained: %+v", updated.resultInspection)
	}
}

func TestDomainRenderingIncludesProvenanceAndEvaluation(t *testing.T) {
	m := model{width: 100, height: 40}
	memory := store.Memory{Name: "notes", Content: "two", Revision: 2, Scope: "space", ContentHash: "abc", UpdatedBy: "tester", Origin: "test", UpdatedAt: 1000}
	m.memoryItem = &memory
	memoryItem := m.View().Content
	if !strings.Contains(memoryItem, "scope space") || !strings.Contains(memoryItem, "revision 2") {
		t.Fatalf("memory provenance rendering missing: %q", memoryItem)
	}
}
