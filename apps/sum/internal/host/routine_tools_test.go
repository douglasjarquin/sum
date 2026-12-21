package host

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func routineToolEvent(callID, name string, input []byte) engine.Event {
	return engine.Event{ToolCallID: callID, ToolName: name, ToolInput: json.RawMessage(input)}
}

func TestRoutineThreadToolsCreatePreviewEnableInspectAndPause(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, done := startTestHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	clock := &routineTestClock{now: time.Date(2026, 1, 5, 8, 30, 0, 0, time.UTC)}
	h.SetClock(clock.Now)
	provider := newRoutineProviderServer(t)
	googleConnection, notionConnection, googleGrant, notionGrant := setupHostRoutineConnections(t, h, socket, provider, "thread")
	ctx := context.Background()
	sent, err := h.store.Send(ctx, "work", "thread-routine-send", "Create the weekday operations brief routine")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.BeginDispatch(ctx, sent.AttemptID, "turn-routine-1"); err != nil {
		t.Fatal(err)
	}
	attempt := engine.Attempt{ID: sent.AttemptID, Space: "work", ThreadID: "1"}

	catalogText, err := h.handleTool(ctx, attempt, routineToolEvent("routine-catalog", "list_routine_connections", []byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Connections []store.Connection      `json:"connections"`
		Grants      []store.ConnectionGrant `json:"grants"`
	}
	if err = jsonv2.Unmarshal([]byte(catalogText), &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Connections) != 2 || len(catalog.Grants) != 2 {
		t.Fatalf("catalog=%+v", catalog)
	}

	spec := hostRoutineSpec("thread-weekday-operations", store.RoutineScheduleWeekdays, store.RoutineScheduleSpec{Timezone: "UTC", Weekdays: []string{"mon"}, Hour: 9, Minute: 0}, hostRoutineSteps(googleConnection, notionConnection), googleGrant, notionGrant, googleConnection, notionConnection)
	specBody, err := jsonv2.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	saveInput := []byte(`{"spec":` + string(specBody) + `}`)
	saveEvent := routineToolEvent("routine-save", "save_routine_draft", saveInput)
	savedText, err := h.handleTool(ctx, attempt, saveEvent)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Routine  store.Routine              `json:"routine"`
		Revision store.RoutineRevision      `json:"revision"`
		Preview  []store.RoutineFirePreview `json:"preview"`
	}
	if err = jsonv2.Unmarshal([]byte(savedText), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Routine.RoutineID == "" || saved.Routine.State != store.RoutineDraft || saved.Revision.Revision != 1 || len(saved.Preview) == 0 {
		t.Fatalf("saved routine=%+v revision=%+v preview=%+v", saved.Routine, saved.Revision, saved.Preview)
	}
	if saved.Revision.OriginatingAuthority != "thread:1" || saved.Revision.CreatedBy != "thread-user" {
		t.Fatalf("thread authority was not host-controlled: %+v", saved.Revision)
	}
	if saved.Revision.Schedule.Timezone != "UTC" || len(saved.Revision.Schedule.Weekdays) != 1 || saved.Revision.Schedule.Weekdays[0] != "mon" || len(saved.Revision.PermittedConnections) != 2 || saved.Revision.SpendPolicy.PaidFallback != "denied" || saved.Revision.SpendPolicy.MaxOutputBytes == 0 {
		t.Fatalf("thread draft lost timezone, grants, or spend policy: %+v", saved.Revision)
	}
	if saved.Preview[0].UTC == "" || saved.Preview[0].Local == "" || saved.Preview[0].Weekday != "mon" {
		t.Fatalf("thread draft preview is missing local and UTC fire evidence: %+v", saved.Preview)
	}
	again, err := h.handleTool(ctx, attempt, saveEvent)
	if err != nil || again != savedText {
		t.Fatalf("exact tool retry did not return the durable receipt: %q %v", again, err)
	}
	changedSpec := *spec
	changedSpec.Name = "changed-under-same-call"
	changedBody, err := jsonv2.Marshal(changedSpec)
	if err != nil {
		t.Fatal(err)
	}
	changedInput := []byte(`{"spec":` + string(changedBody) + `}`)
	if _, err = h.handleTool(ctx, attempt, routineToolEvent("routine-save", "save_routine_draft", changedInput)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("changed tool input reused a call receipt: %v", err)
	}

	previewInput := []byte(fmt.Sprintf(`{"routine_id":%q,"limit":2}`, saved.Routine.RoutineID))
	previewText, err := h.handleTool(ctx, attempt, routineToolEvent("routine-preview", "preview_routine", previewInput))
	if err != nil {
		t.Fatal(err)
	}
	var preview struct {
		Preview []store.RoutineFirePreview `json:"preview"`
	}
	if err = jsonv2.Unmarshal([]byte(previewText), &preview); err != nil || len(preview.Preview) != 2 {
		t.Fatalf("thread preview=%q %v", previewText, err)
	}

	controlInput := []byte(fmt.Sprintf(`{"routine_id":%q,"target_revision":1}`, saved.Routine.RoutineID))
	enabledText, err := h.handleTool(ctx, attempt, routineToolEvent("routine-enable", "enable_routine", controlInput))
	if err != nil {
		t.Fatal(err)
	}
	var enabled struct {
		Routine store.Routine `json:"routine"`
	}
	if err = jsonv2.Unmarshal([]byte(enabledText), &enabled); err != nil || enabled.Routine.State != store.RoutineEnabled || enabled.Routine.NextFireAt == 0 {
		t.Fatalf("thread enable=%q %v", enabledText, err)
	}

	inspectInput := []byte(fmt.Sprintf(`{"routine_id":%q}`, saved.Routine.RoutineID))
	inspectedText, err := h.handleTool(ctx, attempt, routineToolEvent("routine-inspect", "inspect_routine", inspectInput))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(inspectedText, `"occurrences":null`) || strings.Contains(inspectedText, `"deliveries":null`) || strings.Contains(inspectedText, `"runs":null`) {
		t.Fatalf("thread inspection is missing non-nil routine evidence projections: %s", inspectedText)
	}

	pausedText, err := h.handleTool(ctx, attempt, routineToolEvent("routine-pause", "pause_routine", controlInput))
	if err != nil {
		t.Fatal(err)
	}
	var paused struct {
		Routine store.Routine `json:"routine"`
	}
	if err = jsonv2.Unmarshal([]byte(pausedText), &paused); err != nil || paused.Routine.State != store.RoutinePaused || paused.Routine.NextFireAt != 0 {
		t.Fatalf("thread pause=%q %v", pausedText, err)
	}
	routines, err := h.store.ListRoutines(ctx, "work", false)
	if err != nil || len(routines) != 1 {
		t.Fatalf("thread-created routines=%+v %v", routines, err)
	}
}
