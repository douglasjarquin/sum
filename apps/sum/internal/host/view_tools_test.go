package host

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestCustomViewThreadToolsAreReceiptedAndHostScoped(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	ctx := context.Background()
	sent, err := h.store.Send(ctx, "work", "thread-view-send", "Create an on-call view")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.BeginDispatch(ctx, sent.AttemptID, "turn-view-1"); err != nil {
		t.Fatal(err)
	}
	attempt := engine.Attempt{ID: sent.AttemptID, Space: "work", ThreadID: "1"}
	spec := []byte(`{"name":"on-call","sections":[{"source":"tasks","columns":["id","title","lifecycle"],"limit":10}],"actions":["queue_task"]}`)
	input := []byte(`{"name":"on-call","spec":` + string(spec) + `,"expected_revision":0}`)
	event := routineToolEvent("view-save", "save_custom_view", input)
	savedText, err := h.handleTool(ctx, attempt, event)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		View store.View `json:"view"`
	}
	if err = jsonv2.Unmarshal([]byte(savedText), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.View.Revision != 1 || saved.View.UpdatedBy != "thread:1" || len(saved.View.Spec.Sections) != 1 || saved.View.Spec.Actions[0] != "queue_task" {
		t.Fatalf("saved view tool outcome: %+v", saved.View)
	}
	again, err := h.handleTool(ctx, attempt, event)
	if err != nil || again != savedText {
		t.Fatalf("exact view tool retry did not use the durable receipt: %q %v", again, err)
	}
	changed := []byte(`{"name":"changed","spec":` + string(spec) + `,"expected_revision":0}`)
	if _, err = h.handleTool(ctx, attempt, routineToolEvent("view-save", "save_custom_view", changed)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("changed input reused the tool call receipt: %v", err)
	}
	listText, err := h.handleTool(ctx, attempt, routineToolEvent("view-list", "list_views", []byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Views []store.View `json:"views"`
	}
	if err = jsonv2.Unmarshal([]byte(listText), &listed); err != nil || len(listed.Views) != 1 {
		t.Fatalf("list views outcome=%q %v", listText, err)
	}
	inspectText, err := h.handleTool(ctx, attempt, routineToolEvent("view-inspect", "inspect_view", []byte(`{"name":"on-call"}`)))
	if err != nil {
		t.Fatal(err)
	}
	var inspected struct {
		View store.View `json:"view"`
	}
	if err = jsonv2.Unmarshal([]byte(inspectText), &inspected); err != nil || inspected.View.Name != "on-call" {
		t.Fatalf("inspect view outcome=%q %v", inspectText, err)
	}
	badSpec := []byte(`{"name":"bad","sections":[{"source":"tasks","columns":["id","shell"],"limit":500}],"actions":["shell"],"executable":"yes"}`)
	badInput := []byte(`{"name":"bad","spec":` + string(badSpec) + `,"expected_revision":0}`)
	badText, err := h.handleTool(ctx, attempt, routineToolEvent("view-bad", "save_custom_view", badInput))
	if err != nil {
		t.Fatal(err)
	}
	var refusal struct {
		Error string `json:"error"`
	}
	if err = json.Unmarshal([]byte(badText), &refusal); err != nil || refusal.Error == "" {
		t.Fatalf("bad declarative view was not fail-closed in a durable typed outcome: %q %v", badText, err)
	}
}
