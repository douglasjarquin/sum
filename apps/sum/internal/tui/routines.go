package tui

import (
	"encoding/json/v2"
	"strconv"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func routineUsage() string {
	return "Usage: /routines [all] · /routine-create JSON · /routine-revise ROUTINE REVISION JSON · /routine-preview ROUTINE [COUNT]|JSON · /routine-enable ROUTINE REVISION · /routine-run ROUTINE [REQUEST] · /routine-pause ROUTINE REVISION · /routine-resume ROUTINE REVISION · /routine-pause-all · /routine-delete ROUTINE REVISION · /routine-inspect ROUTINE · /routine-history ROUTINE · /routine-run-inspect RUN · /routine-run-cancel RUN"
}

func takeRoutineToken(text string) (string, string, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", "", false
	}
	token, rest, found := strings.Cut(text, " ")
	return token, strings.TrimSpace(rest), found || token != ""
}

func parseRoutineRevision(text string) (string, int64, string, bool) {
	routineID, rest, ok := takeRoutineToken(text)
	if !ok || routineID == "" {
		return "", 0, "", false
	}
	revisionText, rest, ok := takeRoutineToken(rest)
	if !ok {
		return "", 0, "", false
	}
	revision, err := strconv.ParseInt(revisionText, 10, 64)
	if err != nil || revision <= 0 {
		return "", 0, "", false
	}
	return routineID, revision, rest, true
}

func decodeRoutineSpec(text string) (store.RoutineSpec, bool) {
	var spec store.RoutineSpec
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "{") {
		return spec, false
	}
	if err := json.Unmarshal([]byte(text), &spec, json.RejectUnknownMembers(true)); err != nil {
		return spec, false
	}
	return spec, true
}

func routineRequest(space, text, requestID string) (protocol.Request, bool) {
	text = strings.TrimSpace(text)
	command, rest, ok := takeRoutineToken(text)
	if !ok {
		return protocol.Request{}, false
	}
	req := protocol.Request{Space: space, RequestID: requestID}
	switch command {
	case "/routines":
		if rest != "" && rest != "all" {
			return req, false
		}
		req.Command = "routine-list"
		req.IncludeDeleted = rest == "all"
	case "/routine-create":
		spec, valid := decodeRoutineSpec(rest)
		if !valid {
			return req, false
		}
		req.Command = "routine-create"
		req.RoutineSpec = &spec
	case "/routine-revise":
		routineID, revision, body, valid := parseRoutineRevision(rest)
		if !valid {
			return req, false
		}
		spec, validSpec := decodeRoutineSpec(body)
		if !validSpec {
			return req, false
		}
		req.Command = "routine-revise"
		req.RoutineID = routineID
		req.TargetRevision = revision
		req.RoutineSpec = &spec
	case "/routine-preview":
		if strings.HasPrefix(strings.TrimSpace(rest), "{") {
			spec, valid := decodeRoutineSpec(rest)
			if !valid {
				return req, false
			}
			req.RoutineSpec = &spec
		} else {
			routineID, remainder, valid := takeRoutineToken(rest)
			if !valid || routineID == "" {
				return req, false
			}
			req.RoutineID = routineID
			if remainder != "" {
				limit, err := strconv.ParseInt(remainder, 10, 64)
				if err != nil || limit <= 0 {
					return req, false
				}
				req.Limit = limit
			}
		}
		req.Command = "routine-preview"
	case "/routine-enable", "/routine-pause", "/routine-resume", "/routine-delete":
		routineID, revision, remainder, valid := parseRoutineRevision(rest)
		if !valid || remainder != "" {
			return req, false
		}
		req.RoutineID = routineID
		req.TargetRevision = revision
		req.Command = strings.TrimPrefix(command, "/routine-")
		req.Command = "routine-" + req.Command
	case "/routine-run":
		routineID, remainder, valid := takeRoutineToken(rest)
		if !valid || routineID == "" {
			return req, false
		}
		if remainder != "" {
			manualID, extra, validManual := takeRoutineToken(remainder)
			if !validManual || manualID == "" || extra != "" {
				return req, false
			}
			req.RequestID = manualID
		}
		req.Command = "routine-run"
		req.RoutineID = routineID
	case "/routine-pause-all":
		if rest != "" {
			return req, false
		}
		req.Command = "routine-pause-all"
	case "/routine-inspect", "/routine-history":
		routineID, remainder, valid := takeRoutineToken(rest)
		if !valid || routineID == "" || remainder != "" {
			return req, false
		}
		req.Command = strings.TrimPrefix(command, "/")
		req.RoutineID = routineID
	case "/routine-run-inspect", "/routine-run-cancel":
		runText, remainder, valid := takeRoutineToken(rest)
		if !valid || remainder != "" {
			return req, false
		}
		runID, err := strconv.ParseInt(runText, 10, 64)
		if err != nil || runID <= 0 {
			return req, false
		}
		req.Command = strings.TrimPrefix(command, "/")
		req.RunID = runID
	default:
		return req, false
	}
	return req, req.Command != ""
}

func upsertRoutineView(views []store.RoutineView, view store.RoutineView) []store.RoutineView {
	updated := make([]store.RoutineView, 0, len(views)+1)
	inserted := false
	for _, existing := range views {
		if existing.Routine.RoutineID == view.Routine.RoutineID {
			if !inserted {
				updated = append(updated, view)
				inserted = true
			}
			continue
		}
		updated = append(updated, existing)
	}
	if !inserted {
		updated = append(updated, view)
	}
	return updated
}

func routineClockText(epochMS int64) string {
	if epochMS == 0 {
		return "never"
	}
	return time.UnixMilli(epochMS).UTC().Format(time.RFC3339)
}

func renderRoutineSummary(b *strings.Builder, view store.RoutineView) {
	routine := view.Routine
	b.WriteString("Routine " + safeText(routine.RoutineID) + " · " + safeText(routine.Name) + " · " + safeText(routine.State) + " · revision " + strconv.FormatInt(routine.CurrentRevision, 10) + " · next " + routineClockText(routine.NextFireAt) + "\n")
}

func renderRoutineDetail(b *strings.Builder, view store.RoutineView) {
	renderRoutineSummary(b, view)
	revision := view.Revision
	b.WriteString("Schedule " + safeText(revision.ScheduleKind) + " · zone " + safeText(revision.Schedule.Timezone) + " · hour " + strconv.FormatInt(revision.Schedule.Hour, 10) + " · minute " + strconv.FormatInt(revision.Schedule.Minute, 10) + "\n")
	if trigger := revision.EventTrigger; trigger != nil {
		b.WriteString("Event trigger " + safeText(trigger.Source) + " · repo " + safeText(trigger.Owner) + "/" + safeText(trigger.Repo) + " · workflow " + safeText(trigger.Workflow) + " · branch " + safeText(trigger.Branch) + " · poll " + strconv.FormatInt(trigger.PollSeconds, 10) + "s · connection " + safeText(trigger.ConnectionID) + " · epoch " + safeText(trigger.AccountEpoch) + " · grant " + safeText(trigger.GrantID) + "\n")
		if trigger.Required {
			b.WriteString("Event screening bypassed · required operational event\n")
		} else if trigger.RelevanceCondition != "" {
			b.WriteString("Event relevance condition " + safeText(trigger.RelevanceCondition) + "\n")
		}
	}
	if cursor := view.EventCursor; cursor != nil {
		b.WriteString("Event cursor " + safeText(cursor.Cursor) + " · baseline " + strconv.FormatBool(cursor.BaselineEstablished) + " · generation " + strconv.FormatInt(cursor.CursorGeneration, 10) + " · updated " + routineClockText(cursor.CursorUpdatedAt) + " · last poll " + routineClockText(cursor.LastPollAt) + " · next poll " + routineClockText(cursor.NextPollAt) + " · retained window " + strconv.FormatInt(cursor.RetainedWindow/1000, 10) + "s · resyncs " + strconv.FormatInt(cursor.ResyncCount, 10) + "\n")
		if cursor.ContinuityGap {
			b.WriteString("Continuity gap since " + routineClockText(cursor.ContinuityGapAt) + " · " + safeText(cursor.ContinuityGapReason) + "\n")
		}
		if cursor.RecoveryClass != "" {
			b.WriteString("Event poll recovery " + safeText(cursor.RecoveryClass) + " · retry " + routineClockText(cursor.RetryAfterAt) + " · attempts " + strconv.FormatInt(cursor.RecoveryAttempts, 10) + " · " + safeText(cursor.RecoveryReason) + "\n")
		}
	}
	for _, screening := range view.Screenings {
		b.WriteString("Screening " + safeText(screening.EventKey) + " · " + safeText(screening.Disposition) + " · " + routineClockText(screening.CreatedAt) + "\n")
		if screening.Reason != "" {
			b.WriteString("Screening reason " + safeText(screening.Reason) + "\n")
		}
	}
	b.WriteString("Prompt " + safeText(revision.Prompt) + "\n")
	for index, step := range revision.Steps {
		b.WriteString("Step " + strconv.Itoa(index) + " · " + safeText(step.StepID) + " · " + safeText(step.Kind) + " · " + safeText(step.ActionID) + " · connection " + safeText(step.ConnectionID) + "\n")
	}
	for _, binding := range revision.PermittedConnections {
		scope, err := json.Marshal(binding.TargetScope)
		if err != nil {
			scope = []byte("{}")
		}
		b.WriteString("Binding " + safeText(binding.ConnectionID) + " · epoch " + safeText(binding.AccountEpoch) + " · " + safeText(binding.ActionID) + " · grant " + safeText(binding.GrantID) + " · scope " + safeText(string(scope)) + "\n")
	}
	b.WriteString("Spend route " + safeText(revision.SpendPolicy.Route) + " · paid fallback " + safeText(revision.SpendPolicy.PaidFallback) + " · engine steps " + strconv.FormatInt(revision.SpendPolicy.MaxEngineSteps, 10) + " · output bytes " + strconv.FormatInt(revision.SpendPolicy.MaxOutputBytes, 10) + "\n")
	for _, occurrence := range view.Occurrences {
		b.WriteString("Occurrence " + safeText(occurrence.OccurrenceID) + " · " + safeText(occurrence.TriggerKind) + " · planned " + routineClockText(occurrence.PlannedAt) + " · state " + safeText(occurrence.State) + " · delivery " + safeText(occurrence.DeliveryState) + " · missed " + strconv.FormatInt(occurrence.MissedCount, 10) + " · coalesced " + strconv.FormatInt(occurrence.CoalescedCount, 10) + " · task " + strconv.FormatInt(occurrence.TaskID, 10) + " · run " + strconv.FormatInt(occurrence.RunID, 10) + " · result " + strconv.FormatInt(occurrence.ResultID, 10) + "\n")
		if occurrence.EventKey != "" {
			b.WriteString("Occurrence event " + safeText(occurrence.EventKey) + "\n")
		}
	}
	for _, delivery := range view.Deliveries {
		b.WriteString("Delivery " + safeText(delivery.DeliveryID) + " · " + safeText(delivery.State) + " · attempts " + strconv.FormatInt(delivery.Attempts, 10) + " · delivered " + routineClockText(delivery.DeliveredAt) + "\n")
		if delivery.LastError != "" {
			b.WriteString("Delivery error " + safeText(delivery.LastError) + "\n")
		}
	}
	for _, run := range view.Runs {
		b.WriteString("Run " + strconv.FormatInt(run.RunID, 10) + " · " + safeText(run.State) + " · step " + strconv.FormatInt(run.CurrentStepIndex, 10) + " · question " + safeText(run.PendingQuestionID) + " · started " + routineClockText(run.StartedAt) + " · finished " + routineClockText(run.FinishedAt) + "\n")
		if run.RecoveryClass != "" {
			b.WriteString("Run recovery " + safeText(run.RecoveryClass) + " · retry " + routineClockText(run.RetryAfterAt) + " · attempts " + strconv.FormatInt(run.RecoveryAttempts, 10) + " · " + safeText(run.RecoveryReason) + "\n")
		}
		if run.ErrorText != "" {
			b.WriteString("Run error " + safeText(run.ErrorText) + "\n")
		}
	}
}

func renderRoutineRunDetail(b *strings.Builder, detail store.RoutineRunDetail) {
	b.WriteString("Run detail " + strconv.FormatInt(detail.Run.RunID, 10) + " · " + safeText(detail.Run.State) + " · occurrence " + safeText(detail.Run.OccurrenceID) + "\n")
	if detail.Run.RecoveryClass != "" {
		b.WriteString("Recovery " + safeText(detail.Run.RecoveryClass) + " · retry " + routineClockText(detail.Run.RetryAfterAt) + " · attempts " + strconv.FormatInt(detail.Run.RecoveryAttempts, 10) + " · " + safeText(detail.Run.RecoveryReason) + "\n")
	}
	if detail.Occurrence.EventKey != "" {
		b.WriteString("Event " + safeText(detail.Occurrence.EventKey) + "\n")
	}
	for _, step := range detail.Steps {
		b.WriteString("Journal " + strconv.FormatInt(step.StepIndex, 10) + " · " + safeText(step.StepID) + " · " + safeText(step.Kind) + " · " + safeText(step.State) + " · action " + safeText(step.ActionCallID) + " · idempotency " + safeText(step.IdempotencyKey) + "\n")
		if step.Output.String() != "" && step.Output.String() != "{}" {
			b.WriteString("Output " + safeText(step.Output.String()) + "\n")
		}
		if step.Receipt.String() != "" && step.Receipt.String() != "{}" {
			b.WriteString("Receipt " + safeText(step.Receipt.String()) + "\n")
		}
		if step.ErrorText != "" {
			b.WriteString("Step error " + safeText(step.ErrorText) + "\n")
		}
	}
}

func renderRoutinePreview(b *strings.Builder, preview []store.RoutineFirePreview) {
	for _, fire := range preview {
		b.WriteString("Preview " + safeText(fire.UTC) + " UTC · " + safeText(fire.Local) + " local · " + safeText(fire.Weekday) + "\n")
	}
}
