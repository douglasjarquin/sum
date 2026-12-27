package tui

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const routineCreateJSON = `{"name":"operations-brief","schedule_kind":"weekdays","schedule":{"timezone":"America/New_York","weekdays":["mon","tue"],"hour":9,"minute":30,"interval_seconds":0,"once_at":0,"anchor_at":0},"originating_authority":"thread:test","created_by":"owner","prompt":"Write the brief.","steps":[{"step_id":"format","kind":"format","template":"hello"}],"permitted_connections":[],"spend_policy":{"route":"none","paid_fallback":"denied","max_engine_steps":0,"max_output_bytes":4096}}`

func TestRoutineCommandParsing(t *testing.T) {
	req, ok := routineRequest("work", "/routine-create "+routineCreateJSON, "req-create")
	if !ok || req.Command != "routine-create" || req.Space != "work" || req.RoutineSpec == nil || req.RoutineSpec.Schedule.Timezone != "America/New_York" || len(req.RoutineSpec.Schedule.Weekdays) != 2 {
		t.Fatalf("create parse: %+v %v", req, ok)
	}
	for _, malformed := range []string{
		"/routine-create",
		"/routine-create not-json",
		"/routine-enable rt_1",
		"/routine-enable rt_1 nope",
		"/routine-run",
		"/routine-run-inspect nope",
		"/routine-pause-all extra",
	} {
		if parsed, valid := routineRequest("work", malformed, "req-malformed"); valid {
			t.Fatalf("malformed routine command parsed: %q %+v", malformed, parsed)
		}
	}
	controls := map[string]string{
		"/routine-enable rt_1 2":                "routine-enable",
		"/routine-pause rt_1 2":                 "routine-pause",
		"/routine-resume rt_1 2":                "routine-resume",
		"/routine-delete rt_1 2":                "routine-delete",
		"/routine-run rt_1":                     "routine-run",
		"/routine-pause-all":                    "routine-pause-all",
		"/routine-inspect rt_1":                 "routine-inspect",
		"/routine-history rt_1":                 "routine-history",
		"/routine-run-inspect 42":               "routine-run-inspect",
		"/routine-run-cancel 42":                "routine-run-cancel",
		"/routines all":                         "routine-list",
		"/routine-preview rt_1":                 "routine-preview",
		"/routine-preview rt_1 7":               "routine-preview",
		"/routine-preview " + routineCreateJSON: "routine-preview",
	}
	for text, command := range controls {
		parsed, valid := routineRequest("work", text, "req-control")
		if !valid || parsed.Command != command {
			t.Fatalf("%s parsed as %+v %v", text, parsed, valid)
		}
	}
	revised, ok := routineRequest("work", "/routine-revise rt_1 2 "+routineCreateJSON, "req-revise")
	if !ok || revised.Command != "routine-revise" || revised.RoutineID != "rt_1" || revised.TargetRevision != 2 || revised.RoutineSpec == nil {
		t.Fatalf("revise parse: %+v %v", revised, ok)
	}
}

func TestRoutineRunCommandAcceptsStableManualRequestID(t *testing.T) {
	req, ok := routineRequest("work", "/routine-run rt_test manual-request-1", "generated-request")
	if !ok || req.Command != "routine-run" || req.RoutineID != "rt_test" || req.RequestID != "manual-request-1" {
		t.Fatalf("manual routine request=%+v ok=%v", req, ok)
	}
	if _, ok = routineRequest("work", "/routine-run rt_test manual extra", "generated-request"); ok {
		t.Fatal("extra manual-run token parsed")
	}
}

func TestRoutineProjectionAndDetailRendering(t *testing.T) {
	view := store.RoutineView{
		Routine:     store.Routine{RoutineID: "rt_1", Name: "operations-brief", State: "enabled", CurrentRevision: 2, NextFireAt: 1767229200000},
		Revision:    store.RoutineRevision{RoutineID: "rt_1", Revision: 2, ScheduleKind: "weekdays", Schedule: store.RoutineScheduleSpec{Timezone: "America/New_York", Weekdays: []string{"mon"}, Hour: 9}, Prompt: "Write the brief.", Steps: []store.RoutineStepSpec{{StepID: "write", Kind: "gateway_call", ConnectionID: "cn_1", ActionID: "notion.append_brief", Input: jsontext.Value(`{"page_id":"page-1"}`)}}, PermittedConnections: []store.RoutineConnectionBinding{{ConnectionID: "cn_1", AccountEpoch: "ae_1", ActionID: "notion.append_brief", TargetScope: store.TargetScope{PageID: "page-1"}, GrantID: "cg_1"}}, SpendPolicy: store.RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxOutputBytes: 4096}},
		Occurrences: []store.RoutineOccurrence{{OccurrenceID: "ro_1", TriggerKind: "schedule", PlannedAt: 1767229200000, State: "completed", DeliveryState: "delivered", MissedCount: 2, CoalescedCount: 1, TaskID: 7, RunID: 8, ResultID: 9}},
		Deliveries:  []store.RoutineDelivery{{DeliveryID: "rd_1", State: "delivered", Attempts: 1, DeliveredAt: 1767229201000}},
		Runs:        []store.RoutineRun{{RunID: 8, State: "completed", CurrentStepIndex: 1, StartedAt: 1767229201000, FinishedAt: 1767229202000}},
	}
	m := model{}
	next, _ := answerRead(t, m, response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{Sequence: 1, Routines: []store.RoutineView{view}}}})
	m = next.(model)
	if len(m.routines) != 1 || m.routines[0].Routine.RoutineID != "rt_1" {
		t.Fatalf("routine snapshot projection: %+v", m.routines)
	}
	next, _ = m.Update(response{command: "routine-history", value: protocol.Response{RoutineView: &view}})
	m = next.(model)
	next, _ = m.Update(response{command: "routine-preview", value: protocol.Response{RoutinePreview: []store.RoutineFirePreview{{AtUTC: 1767229200000, UTC: "2026-01-01T09:00:00Z", Local: "2026-01-01T04:00:00-05:00", Weekday: "thu"}}}})
	m = next.(model)
	detail := store.RoutineRunDetail{Run: store.RoutineRun{RunID: 8, OccurrenceID: "ro_1", State: "completed"}, Steps: []store.RoutineStep{{StepIndex: 0, StepID: "write", Kind: "gateway_call", State: "completed", ActionCallID: "ac_1", IdempotencyKey: "routine:8:step:write", Output: jsontext.Value(`{"applied":true}`), Receipt: jsontext.Value(`{"receipt":true}`)}}}
	next, _ = m.Update(response{command: "routine-run-inspect", value: protocol.Response{RoutineRun: &detail}})
	m = next.(model)
	rendered := m.View().Content
	for _, want := range []string{
		"Routine rt_1 · operations-brief · enabled · revision 2",
		"Schedule weekdays · zone America/New_York",
		"Binding cn_1 · epoch ae_1 · notion.append_brief · grant cg_1",
		`"page_id":"page-1"`,
		"Occurrence ro_1 · schedule",
		"missed 2 · coalesced 1 · task 7 · run 8 · result 9",
		"Delivery rd_1 · delivered",
		"Run 8 · completed",
		"Preview 2026-01-01T09:00:00Z UTC",
		"Journal 0 · write · gateway_call · completed · action ac_1",
		"Receipt {\"receipt\":true}",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered routines missing %q:\n%s", want, rendered)
		}
	}
}

func TestRoutineEventStateRendering(t *testing.T) {
	view := store.RoutineView{
		Routine:     store.Routine{RoutineID: "rt_ev", Name: "ci-watch", State: "enabled", CurrentRevision: 1},
		Revision:    store.RoutineRevision{RoutineID: "rt_ev", Revision: 1, ScheduleKind: "event", Prompt: "Summarize.", EventTrigger: &store.RoutineEventTrigger{Source: "github.ci.failure", ConnectionID: "cn_1", AccountEpoch: "ae_1", GrantID: "cg_1", Owner: "octo", Repo: "repo", PollSeconds: 60, RequiredObligations: []string{}}, Steps: []store.RoutineStepSpec{{StepID: "brief", Kind: "format", Template: "x"}}, PermittedConnections: []store.RoutineConnectionBinding{}, SpendPolicy: store.RoutineSpendPolicy{Route: "none", PaidFallback: "denied", MaxOutputBytes: 4096}},
		Occurrences: []store.RoutineOccurrence{{OccurrenceID: "ro_ev", TriggerKind: "event", EventKey: "github.ci.failure:octo/repo:500:1", PlannedAt: 1767229200000, State: "completed", RunID: 8}},
		Deliveries:  []store.RoutineDelivery{},
		Runs:        []store.RoutineRun{{RunID: 8, State: "completed", StartedAt: 1767229201000, FinishedAt: 1767229202000}},
		EventCursor: &store.RoutineEventCursor{RoutineID: "rt_ev", Cursor: "500", BaselineEstablished: true, CursorGeneration: 2, CursorUpdatedAt: 1767229200000, LastPollAt: 1767229200000, NextPollAt: 1767229260000, RetainedWindow: 3600000, ContinuityGap: true, ContinuityGapReason: "retained source history no longer reaches the stored cursor", ContinuityGapAt: 1767229200000, ResyncCount: 1, RecoveryClass: "rate_limit", RetryAfterAt: 1767229260000, RecoveryAttempts: 2, RecoveryReason: "rate limited by provider"},
		Screenings:  []store.RoutineEventScreening{{RoutineID: "rt_ev", EventKey: "github.ci.failure:octo/repo:500:1", Disposition: "pass_event", Reason: "jev passed the event as relevant", OccurrenceID: "ro_ev", CreatedAt: 1767229200000}},
	}
	m := model{}
	next, _ := m.Update(response{command: "routine-history", value: protocol.Response{RoutineView: &view}})
	m = next.(model)
	rendered := m.View().Content
	for _, want := range []string{
		"Event cursor 500",
		"baseline true",
		"resyncs 1",
		"Continuity gap since",
		"retained source history no longer reaches the stored cursor",
		"Event poll recovery rate_limit",
		"attempts 2",
		"Screening github.ci.failure:octo/repo:500:1 · pass_event",
		"Screening reason jev passed the event as relevant",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered event state missing %q:\n%s", want, rendered)
		}
	}
}
