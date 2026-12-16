package host

import (
	"context"
	"encoding/json"
	"os"

	"github.com/douglasjarquin/sum/apps/sum/internal/judge"
	routineexec "github.com/douglasjarquin/sum/apps/sum/internal/routines"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// hostEventScreener routes optional routine event relevance screening through
// the pinned sum-judge artifact and the exact judge.Gate contract. Every
// failure direction preserves the event with an honest durable disposition;
// only a positive verified suppress_optional_event continuation suppresses.
type hostEventScreener struct {
	host *Host
}

type routineEventRelevanceInput struct {
	RoutineID               string   `json:"routine_id"`
	EventID                 string   `json:"event_id"`
	EventSummary            string   `json:"event_summary"`
	OwnerRelevanceCondition string   `json:"owner_relevance_condition,omitempty"`
	Optional                bool     `json:"optional"`
	Required                bool     `json:"required"`
	RequiredObligations     []string `json:"required_obligations"`
}

func (s hostEventScreener) ScreenRoutineEvent(ctx context.Context, input routineexec.EventScreeningInput) (string, string) {
	h := s.host
	if h == nil {
		return store.RoutineScreeningPassUnavailable, "jev screening has no configured host"
	}
	key := os.Getenv("TYPESAFE_API_KEY")
	disabled := os.Getenv("SUM_JEV_DISABLED") != ""
	if disabled || key == "" {
		return store.RoutineScreeningPassUnavailable, "jev is not opted in"
	}
	gate := judge.Gate{Checkout: h.helperCheckout, Pin: h.judgePin, Endpoint: os.Getenv("SUM_JEV_ENDPOINT"), Qualified: h.judgeHooks, Answerers: []string{"jev"}, FallbackOrder: []string{"jev"}}
	obligations := append([]string{}, input.RequiredObligations...)
	judgeInput, err := json.Marshal(routineEventRelevanceInput{RoutineID: input.RoutineID, EventID: input.EventKey, EventSummary: input.EventSummary, OwnerRelevanceCondition: input.RelevanceCondition, Optional: true, Required: false, RequiredObligations: obligations})
	if err != nil {
		return store.RoutineScreeningPassError, "routine event screening input could not be encoded"
	}
	revision := input.Revision
	if revision <= 0 {
		revision = 1
	}
	hooks := append([]string{}, h.judgeHooks...)
	report, err := gate.Start(ctx, "routine_event_relevance", hooks, key, disabled, revision, uint64(revision), true, []string{"task"}, judgeInput)
	if err != nil {
		switch err.Error() {
		case "judge abstained":
			return store.RoutineScreeningPassAbstained, "jev abstained from the relevance judgment"
		case "judge request failed", "judge result is not usable":
			return store.RoutineScreeningPassError, "jev relevance judgment failed"
		default:
			return store.RoutineScreeningPassUnavailable, "jev screening is unavailable: " + err.Error()
		}
	}
	var parsed struct {
		Continuation struct {
			Action string `json:"action"`
			Reason string `json:"reason"`
		} `json:"continuation"`
	}
	if len(report) == 0 || json.Unmarshal(report, &parsed) != nil {
		return store.RoutineScreeningPassError, "jev relevance report could not be read"
	}
	if parsed.Continuation.Action == "suppress_optional_event" {
		reason := "jev classified the optional event as unrelated to the owner relevance condition"
		if parsed.Continuation.Reason != "" {
			reason = reason + ": " + parsed.Continuation.Reason
		}
		if len(reason) > 512 {
			reason = reason[:512]
		}
		return store.RoutineScreeningSuppress, reason
	}
	return store.RoutineScreeningPassEvent, "jev passed the event as relevant"
}
