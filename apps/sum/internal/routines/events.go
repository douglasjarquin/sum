package routines

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const (
	eventPollPerPage        int64 = 100
	eventPollMaxPages       int64 = 5
	eventPollMaxEvents      int   = 32
	eventMaxRecoveryTries   int64 = 8
	eventTransportBaseMS    int64 = 5000
	eventTransportCapMS     int64 = 5 * 60 * 1000
	eventRateLimitMinWaitMS int64 = 1000
	eventRateLimitMaxWaitMS int64 = 60 * 60 * 1000
)

// EventScreeningInput is the exact evidence a screener may judge. Required
// operational events never reach the screener; the service bypasses screening
// for them before this input is built.
type EventScreeningInput struct {
	RoutineID           string
	Revision            int64
	EventKey            string
	EventSummary        string
	RelevanceCondition  string
	RequiredObligations []string
}

// EventScreener judges one optional event and returns a durable disposition.
// Implementations must preserve the event with an honest pass disposition on
// any helper unavailability, abstention, or failure.
type EventScreener interface {
	ScreenRoutineEvent(ctx context.Context, input EventScreeningInput) (disposition string, reason string)
}

type workflowRun struct {
	ID         int64  `json:"id"`
	RunAttempt int64  `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	HeadBranch string `json:"head_branch"`
	HTMLURL    string `json:"html_url"`
	CreatedAt  string `json:"created_at"`
}

type workflowRunsPage struct {
	TotalCount   int64         `json:"total_count"`
	WorkflowRuns []workflowRun `json:"workflow_runs"`
}

func (s *Service) pollDueEvents(ctx context.Context, nowMS int64) error {
	due, err := s.store.ListDueEventRoutines(ctx, nowMS, 100)
	if err != nil {
		return err
	}
	for _, item := range due {
		s.StartEventPoll(item.Routine.RoutineID)
	}
	return nil
}

// StartEventPoll launches at most one poll worker per routine. Overlapping
// polls for the same routine are impossible by construction, and the durable
// snapshot guard discards any late result that crosses a lifecycle change.
func (s *Service) StartEventPoll(routineID string) bool {
	if routineID == "" {
		return false
	}
	s.mu.Lock()
	if s.activePolls[routineID] {
		s.mu.Unlock()
		return false
	}
	s.activePolls[routineID] = true
	s.wg.Add(1)
	s.mu.Unlock()
	go s.pollWorker(routineID)
	return true
}

func (s *Service) pollWorker(routineID string) {
	defer func() {
		s.mu.Lock()
		delete(s.activePolls, routineID)
		s.mu.Unlock()
		s.wg.Done()
		s.Notify()
	}()
	if err := s.executeEventPoll(s.ctx, routineID); err != nil {
		s.mu.Lock()
		s.pollErrors[routineID] = err.Error()
		s.mu.Unlock()
	}
}

// PollError reports the last background poll error for operator visibility.
func (s *Service) PollError(routineID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pollErrors[routineID]
}

type ciRunEvent struct {
	run       workflowRun
	eventKey  string
	summary   string
	eventJSON string
}

func parseCursorRunID(cursor string) (int64, error) {
	if cursor == "" {
		return 0, errors.New("empty cursor")
	}
	value, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil || value < 0 {
		return 0, errors.New("cursor is not a workflow run high-water mark")
	}
	return value, nil
}

func eventSummaryFor(trigger *store.RoutineEventTrigger, run workflowRun) string {
	workflow := run.Name
	if workflow == "" {
		workflow = run.Path
	}
	parts := []string{"GitHub CI failure in " + trigger.Owner + "/" + trigger.Repo}
	if workflow != "" {
		parts = append(parts, "workflow "+workflow)
	}
	if run.HeadBranch != "" {
		parts = append(parts, "branch "+run.HeadBranch)
	}
	parts = append(parts, "run "+strconv.FormatInt(run.ID, 10)+" attempt "+strconv.FormatInt(run.RunAttempt, 10))
	return strings.Join(parts, ", ")
}

func ciEventFromRun(trigger *store.RoutineEventTrigger, run workflowRun, observedAt int64) (ciRunEvent, error) {
	event := ciRunEvent{run: run}
	event.eventKey = trigger.EventKey(run.ID, run.RunAttempt)
	event.summary = eventSummaryFor(trigger, run)
	encoded, err := json.Marshal(map[string]any{
		"source":      store.RoutineEventSourceGitHubCIFailure,
		"owner":       trigger.Owner,
		"repo":        trigger.Repo,
		"run_id":      run.ID,
		"run_attempt": run.RunAttempt,
		"workflow":    run.Name,
		"path":        run.Path,
		"branch":      run.HeadBranch,
		"conclusion":  run.Conclusion,
		"url":         run.HTMLURL,
		"created_at":  run.CreatedAt,
		"observed_at": observedAt,
		"summary":     event.summary,
	})
	if err != nil {
		return event, err
	}
	event.eventJSON = string(encoded)
	return event, nil
}

func (s *Service) fetchRunPage(ctx context.Context, trigger *store.RoutineEventTrigger, page int64) (workflowRunsPage, error) {
	var pageResult workflowRunsPage
	input := map[string]any{"owner": trigger.Owner, "repo": trigger.Repo, "per_page": eventPollPerPage, "page": page}
	if trigger.Branch != "" {
		input["branch"] = trigger.Branch
	}
	if trigger.Workflow != "" {
		input["workflow"] = trigger.Workflow
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return pageResult, err
	}
	result, invokeErr := s.gateway.Invoke(ctx, connections.InvokeInput{ConnectionID: trigger.ConnectionID, ActionID: "github.ci.list_runs", Input: jsontext.Value(encoded), GrantID: trigger.GrantID, RequiredTargetScope: store.TargetScope{Owner: trigger.Owner, Repo: trigger.Repo}})
	if invokeErr != nil {
		return pageResult, invokeErr
	}
	if len(result.Receipt) == 0 {
		return pageResult, errors.New("github run listing returned an empty receipt")
	}
	if err = json.Unmarshal(result.Receipt, &pageResult); err != nil {
		return pageResult, errors.New("github run listing receipt is not a workflow run page")
	}
	return pageResult, nil
}

func runCreatedMS(run workflowRun) int64 {
	parsed, err := time.Parse(time.RFC3339, run.CreatedAt)
	if err != nil {
		return 0
	}
	return parsed.UnixMilli()
}

func (s *Service) executeEventPoll(ctx context.Context, routineID string) error {
	nowMS := s.now().UnixMilli()
	routine, revision, err := s.store.InspectRoutineByID(ctx, routineID)
	if err != nil {
		return err
	}
	if routine.State != store.RoutineEnabled || revision.ScheduleKind != store.RoutineScheduleEvent || revision.EventTrigger == nil {
		return nil
	}
	trigger := revision.EventTrigger
	if _, err = s.store.EnsureEventCursor(ctx, routineID, *trigger, nowMS); err != nil {
		return err
	}
	snapshot, err := s.store.CaptureEventPollSnapshot(ctx, routineID, trigger.ConnectionID)
	if err != nil {
		return err
	}
	if snapshot.RoutineState != store.RoutineEnabled {
		return nil
	}
	pollSeconds := trigger.PollSeconds
	if snapshot.ConnectionStatus != store.ConnectionActive {
		return s.store.RearmEventPoll(ctx, routineID, snapshot.CursorGeneration, nowMS+pollSeconds*1000, nowMS)
	}
	cursor, err := s.store.InspectEventCursor(ctx, routineID)
	if err != nil {
		return err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if !cursor.BaselineEstablished {
		return s.pollBaseline(fetchCtx, routineID, trigger, snapshot, cursor, nowMS, pollSeconds)
	}
	return s.pollCatchUp(fetchCtx, routineID, trigger, snapshot, cursor, nowMS, pollSeconds)
}

func (s *Service) pollBaseline(ctx context.Context, routineID string, trigger *store.RoutineEventTrigger, snapshot store.EventPollSnapshot, cursor store.RoutineEventCursor, nowMS, pollSeconds int64) error {
	return s.pollBaselineScan(ctx, routineID, trigger, snapshot, cursor, nowMS, pollSeconds, false)
}

// pollBaselineScan establishes the first-look high-water cursor honestly: it
// scans the bounded retained-history window, records baseline-skipped marker
// evidence for every completed failure visible in that window (so later
// overlap scans can never flood pre-baseline history), and persists the scan
// floor below which unobservable pre-baseline history begins. Runs still in
// progress at baseline time carry no marker; when they later complete as
// failures they are legitimately new events.
func (s *Service) pollBaselineScan(ctx context.Context, routineID string, trigger *store.RoutineEventTrigger, snapshot store.EventPollSnapshot, cursor store.RoutineEventCursor, nowMS, pollSeconds int64, resync bool) error {
	highWater := int64(0)
	oldest := int64(0)
	newest := int64(0)
	scanFloor := int64(0)
	retentionEnd := false
	markers := make([]store.PolledEvent, 0)
	for page := int64(1); page <= eventPollMaxPages; page++ {
		pageResult, err := s.fetchRunPage(ctx, trigger, page)
		if err != nil {
			return s.recordPollRecovery(ctx, routineID, trigger, snapshot, cursor, err, nowMS, pollSeconds)
		}
		for _, run := range pageResult.WorkflowRuns {
			if run.ID > highWater {
				highWater = run.ID
			}
			if scanFloor == 0 || run.ID < scanFloor {
				scanFloor = run.ID
			}
			created := runCreatedMS(run)
			if created != 0 {
				if newest == 0 || created > newest {
					newest = created
				}
				if oldest == 0 || created < oldest {
					oldest = created
				}
			}
			if run.Status == "completed" && run.Conclusion == "failure" {
				if trigger.Branch == "" || run.HeadBranch == trigger.Branch {
					event, eventErr := ciEventFromRun(trigger, run, nowMS)
					if eventErr != nil {
						return eventErr
					}
					markers = append(markers, store.PolledEvent{EventKey: event.eventKey, RunID: run.ID, RunAttempt: run.RunAttempt, Workflow: run.Name, Branch: run.HeadBranch, URL: run.HTMLURL, Conclusion: run.Conclusion, Summary: event.summary, EventJSON: event.eventJSON, ObservedAt: nowMS, Disposition: store.RoutineScreeningBaseline, Reason: "visible at first-look baseline; intentionally skipped by documented first-look policy"})
				}
			}
		}
		if int64(len(pageResult.WorkflowRuns)) < eventPollPerPage {
			retentionEnd = true
			break
		}
	}
	retained := int64(0)
	if retentionEnd && newest > oldest {
		retained = newest - oldest
	}
	commit := store.EventPollCommit{RoutineID: routineID, Snapshot: snapshot, Now: nowMS, PollSeconds: pollSeconds, Baseline: true, BaselineCursor: strconv.FormatInt(highWater, 10), ScanFloor: scanFloor, Events: markers, RetainedWindow: retained}
	if resync {
		commit.ContinuityGap = true
		commit.GapReason = "stored event cursor was lost or invalid; baseline re-established from current retained history"
		commit.Resync = true
	}
	_, err := s.store.CommitEventPoll(ctx, commit)
	return err
}

func (s *Service) pollCatchUp(ctx context.Context, routineID string, trigger *store.RoutineEventTrigger, snapshot store.EventPollSnapshot, cursor store.RoutineEventCursor, nowMS, pollSeconds int64) error {
	cursorID, parseErr := parseCursorRunID(cursor.Cursor)
	if parseErr != nil {
		return s.rebaselineAfterCursorLoss(ctx, routineID, trigger, snapshot, cursor, nowMS, pollSeconds)
	}
	// Scan the bounded window backwards from the newest runs until the scan
	// reaches the persisted scan floor, retained history ends, or the page cap
	// is hit. The high-water cursor is scan evidence only, never the stopping
	// condition: durable dedup evidence decides event novelty. This detects
	// retries and late completions after newer runs push them beyond page one,
	// while baseline markers and the scan floor keep pre-baseline history from
	// flooding.
	runs := make([]workflowRun, 0, eventPollPerPage)
	scanFloorReached := false
	retentionEnd := false
	scanCapped := false
	statusGone := false
	for page := int64(1); page <= eventPollMaxPages; page++ {
		pageResult, err := s.fetchRunPage(ctx, trigger, page)
		if err != nil {
			if class, statusCode, _, classified := connections.ClassifyFailure(err); classified && class == "" && statusCode == 410 {
				statusGone = true
				break
			}
			return s.recordPollRecovery(ctx, routineID, trigger, snapshot, cursor, err, nowMS, pollSeconds)
		}
		if len(pageResult.WorkflowRuns) == 0 {
			retentionEnd = true
			break
		}
		for _, run := range pageResult.WorkflowRuns {
			if cursor.ScanFloor != 0 && run.ID <= cursor.ScanFloor {
				scanFloorReached = true
			}
			runs = append(runs, run)
		}
		if int64(len(pageResult.WorkflowRuns)) < eventPollPerPage {
			retentionEnd = true
			break
		}
		if cursor.ScanFloor != 0 && scanFloorReached {
			break
		}
		if page == eventPollMaxPages {
			scanCapped = true
		}
	}
	if statusGone {
		return s.recordPollGone(ctx, routineID, snapshot, cursor, nowMS, pollSeconds)
	}
	// Sort ascending by run id so the oldest unobserved events are processed
	// first and a processing cap never skips newer events silently.
	for left := 0; left+1 < len(runs); left++ {
		for right := left + 1; right < len(runs); right++ {
			if runs[right].ID < runs[left].ID {
				runs[left], runs[right] = runs[right], runs[left]
			}
		}
	}
	maxRunID := cursorID
	oldest := int64(0)
	newest := int64(0)
	for _, run := range runs {
		if run.ID > maxRunID {
			maxRunID = run.ID
		}
		created := runCreatedMS(run)
		if created != 0 {
			if newest == 0 || created > newest {
				newest = created
			}
			if oldest == 0 || created < oldest {
				oldest = created
			}
		}
	}
	events := make([]ciRunEvent, 0)
	seenKeys := map[string]bool{}
	for _, run := range runs {
		if run.Status != "completed" || run.Conclusion != "failure" {
			continue
		}
		if trigger.Branch != "" && run.HeadBranch != trigger.Branch {
			continue
		}
		if cursor.ScanFloor != 0 && run.ID < cursor.ScanFloor {
			continue
		}
		event, eventErr := ciEventFromRun(trigger, run, nowMS)
		if eventErr != nil {
			return eventErr
		}
		if seenKeys[event.eventKey] {
			continue
		}
		seenKeys[event.eventKey] = true
		events = append(events, event)
	}
	keys := make([]string, 0, len(events))
	for _, event := range events {
		keys = append(keys, event.eventKey)
	}
	unseen, err := s.store.FilterUnseenEventKeys(ctx, routineID, keys)
	if err != nil {
		return err
	}
	filtered := make([]ciRunEvent, 0, len(events))
	for _, event := range events {
		if unseen[event.eventKey] {
			filtered = append(filtered, event)
		}
	}
	capped := len(filtered) > eventPollMaxEvents
	if capped {
		filtered = filtered[:eventPollMaxEvents]
	}
	newCursor := maxRunID
	if capped && len(filtered) != 0 {
		newCursor = filtered[len(filtered)-1].run.ID
	}
	// Continuity is broken when the bounded scan cannot prove that it covered
	// the durable scan window: either the page cap stopped it early, or the
	// provider's retained history ended before the persisted scan floor. The
	// high-water cursor's position is irrelevant to that proof.
	gap := false
	gapReason := ""
	switch {
	case scanCapped && cursor.ScanFloor != 0:
		gap = true
		gapReason = "bounded retained-history scan hit the page limit before reaching the scan floor; intervening events are unobservable"
	case scanCapped:
		gap = true
		gapReason = "bounded retained-history scan hit the page limit before reaching the end of retained history; intervening events are unobservable"
	case cursor.ScanFloor != 0 && retentionEnd && !scanFloorReached:
		gap = true
		gapReason = "retained source history ended before reaching the persisted scan floor; intervening events are unobservable"
	}
	retained := int64(0)
	if retentionEnd && newest > oldest {
		retained = newest - oldest
	}
	polled := make([]store.PolledEvent, 0, len(filtered))
	for _, event := range filtered {
		disposition, reason := s.screenEvent(ctx, routineID, snapshot.Revision, trigger, event)
		polled = append(polled, store.PolledEvent{EventKey: event.eventKey, RunID: event.run.ID, RunAttempt: event.run.RunAttempt, Workflow: event.run.Name, Branch: event.run.HeadBranch, URL: event.run.HTMLURL, Conclusion: event.run.Conclusion, Summary: event.summary, EventJSON: event.eventJSON, ObservedAt: nowMS, Disposition: disposition, Reason: reason})
	}
	commit := store.EventPollCommit{RoutineID: routineID, Snapshot: snapshot, Now: nowMS, PollSeconds: pollSeconds, Events: polled, NewCursor: strconv.FormatInt(newCursor, 10), ContinuityGap: gap, GapReason: gapReason, RetainedWindow: retained}
	_, err = s.store.CommitEventPoll(ctx, commit)
	return err
}

func (s *Service) rebaselineAfterCursorLoss(ctx context.Context, routineID string, trigger *store.RoutineEventTrigger, snapshot store.EventPollSnapshot, cursor store.RoutineEventCursor, nowMS, pollSeconds int64) error {
	return s.pollBaselineScan(ctx, routineID, trigger, snapshot, cursor, nowMS, pollSeconds, true)
}

func (s *Service) recordPollGone(ctx context.Context, routineID string, snapshot store.EventPollSnapshot, cursor store.RoutineEventCursor, nowMS, pollSeconds int64) error {
	// A definitive 410 means the source declared the requested history gone.
	// Record the honest continuity gap and re-arm; the next successful window
	// scan performs ordinary overlap analysis and catch-up.
	commit := store.EventPollCommit{RoutineID: routineID, Snapshot: snapshot, Now: nowMS, PollSeconds: pollSeconds, Events: []store.PolledEvent{}, NewCursor: cursor.Cursor, ContinuityGap: true, GapReason: "source responded 410 Gone; retained history no longer covers the stored cursor", Resync: true}
	if commit.NewCursor == "" {
		commit.NewCursor = "0"
	}
	_, err := s.store.CommitEventPoll(ctx, commit)
	return err
}

func (s *Service) recordPollRecovery(ctx context.Context, routineID string, trigger *store.RoutineEventTrigger, snapshot store.EventPollSnapshot, cursor store.RoutineEventCursor, pollErr error, nowMS, pollSeconds int64) error {
	class, _, retryAfterMS, classified := connections.ClassifyFailure(pollErr)
	if !classified || class == "" {
		class = store.RoutineRecoveryTransport
	}
	attempts := cursor.RecoveryAttempts + 1
	if cursor.RecoveryClass != class {
		attempts = 1
	}
	if class == store.RoutineRecoveryAuthFailure {
		reason := "event polling requires operator attention: " + pollErr.Error()
		if len(reason) > 512 {
			reason = reason[:512]
		}
		applied, err := s.store.RecordEventPollRecovery(ctx, routineID, snapshot, class, 0, attempts, reason, true, nowMS)
		if err != nil {
			return err
		}
		if !applied {
			return nil
		}
		return nil
	}
	if attempts > eventMaxRecoveryTries {
		reason := fmt.Sprintf("event polling exhausted %d bounded %s recovery attempts: %s", eventMaxRecoveryTries, class, pollErr.Error())
		if len(reason) > 512 {
			reason = reason[:512]
		}
		applied, err := s.store.RecordEventPollRecovery(ctx, routineID, snapshot, class, 0, attempts, reason, true, nowMS)
		if err != nil {
			return err
		}
		if !applied {
			return nil
		}
		return nil
	}
	var retryAfterAt int64
	switch class {
	case store.RoutineRecoveryRateLimit, store.RoutineRecoveryQuotaWait:
		wait := retryAfterMS
		if wait < eventRateLimitMinWaitMS {
			wait = eventRateLimitMinWaitMS
		}
		if wait > eventRateLimitMaxWaitMS {
			wait = eventRateLimitMaxWaitMS
		}
		retryAfterAt = nowMS + wait
	default:
		shift := attempts - 1
		if shift > 8 {
			shift = 8
		}
		backoff := eventTransportBaseMS << shift
		if backoff > eventTransportCapMS {
			backoff = eventTransportCapMS
		}
		retryAfterAt = nowMS + backoff
	}
	reason := class + " during event polling: " + pollErr.Error()
	if len(reason) > 512 {
		reason = reason[:512]
	}
	_, err := s.store.RecordEventPollRecovery(ctx, routineID, snapshot, class, retryAfterAt, attempts, reason, false, nowMS)
	return err
}

func (s *Service) screenEvent(ctx context.Context, routineID string, revision int64, trigger *store.RoutineEventTrigger, event ciRunEvent) (string, string) {
	if trigger.Required || len(trigger.RequiredObligations) != 0 {
		return store.RoutineScreeningPassRequired, "required operational event bypasses relevance screening"
	}
	if strings.TrimSpace(trigger.RelevanceCondition) == "" {
		return store.RoutineScreeningPassNoCondition, "no owner relevance condition is configured"
	}
	if s.screener == nil {
		return store.RoutineScreeningPassUnavailable, "jev screening is not configured"
	}
	screenCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.screener.ScreenRoutineEvent(screenCtx, EventScreeningInput{RoutineID: routineID, Revision: revision, EventKey: event.eventKey, EventSummary: event.summary, RelevanceCondition: trigger.RelevanceCondition, RequiredObligations: append([]string{}, trigger.RequiredObligations...)})
}
