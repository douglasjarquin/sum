package host

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/judge"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func (h *Host) routesOf() route.Invoker {
	if h.routes != nil {
		return h.routes
	}
	return route.DiscoverInvoker{Root: h.helperCheckout}
}

func (h *Host) markInFlight(id int64, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.inflight == nil {
		h.inflight = map[int64]struct{}{}
	}
	if on {
		h.inflight[id] = struct{}{}
		return
	}
	delete(h.inflight, id)
}

func (h *Host) launchInFlight(id int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.inflight[id]
	return ok
}

func (h *Host) lockPublication(id int64) func() {
	h.publicationMu.Lock()
	if h.publications == nil {
		h.publications = map[int64]*publicationLock{}
	}
	lock := h.publications[id]
	if lock == nil {
		lock = &publicationLock{}
		h.publications[id] = lock
	}
	lock.refs++
	h.publicationMu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		h.publicationMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(h.publications, id)
		}
		h.publicationMu.Unlock()
	}
}

// selectWorker runs one host select under a single deadline that covers
// preparation, the resolver, persistence, and readback, so every caller,
// including a protocol client waiting LongRequestTimeout, receives the outcome
// that was saved. Cancellation is honored until the store begins committing
// the outcome: a select that misses the deadline before then saves nothing
// and says so, while a commit already under way is not interrupted and can
// finish after the deadline. Once the outcome is committed, a deadline or
// other failure while reading it back is reported as a saved outcome that
// could not be read, never as an unsaved one. A caller whose reply was lost
// or late should inspect the saved selection before retrying.
func (h *Host) selectWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	timing := h.selectTiming()
	ctx, cancel := context.WithTimeout(ctx, timing.deadline)
	defer cancel()
	committed, err := h.decideWorker(ctx, req, now, timing.reserve)
	if !committed {
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(err, errSelectionTimedOut) {
			return store.WorkTask{}, selectDeadlineError(err)
		}
		return store.WorkTask{}, err
	}
	if h.afterSelectionSaveForTest != nil {
		h.afterSelectionSaveForTest(ctx)
	}
	if err != nil {
		// The refusal itself is the committed outcome.
		return store.WorkTask{}, err
	}
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return store.WorkTask{}, fmt.Errorf("%w: %v", errSelectionUnread, err)
	}
	return task, nil
}

// decideWorker runs the resolver for one select and saves its outcome. It
// reports whether that outcome was committed; a committed refusal is returned
// as its error.
func (h *Host) decideWorker(ctx context.Context, req protocol.Request, now int64, reserve time.Duration) (bool, error) {
	if req.Role == "" || req.Cwd == "" {
		return false, errors.New("role and launch directory are required")
	}
	if !route.KnownPreference(req.Preference) {
		return false, errors.New("unknown allowance preference")
	}
	if !accountEvidenceAllowed(h.accountEvidence, req.AccountEvidence) {
		return false, errors.New("account evidence is not usable")
	}
	cwd, err := canonicalPath(req.Cwd)
	if err != nil {
		return false, err
	}
	args := []string{"select", "--role", req.Role, "--task-id", taskKey(store.WorkTask{ID: req.TaskID}), "--launch-cwd", cwd, "--context", req.Space}
	if req.PolicyPath != "" {
		args = append(args, "--policy", req.PolicyPath)
	}
	if hint := standingPreference(req.Preference, req.PolicyPath, req.Role); hint != "" {
		args = append(args, "--prefer-template", hint)
	}
	if req.Preference == route.PreferIncluded || req.Preference == route.PreferReset {
		args = append(args, "--allowance-preference", req.Preference)
	}
	if helpers := h.configuredHelpers(req.HelpersPath); helpers != "" {
		args = append(args, "--helpers", helpers)
	}
	if req.Pin != "" {
		args = append(args, "--pin", req.Pin)
	}
	if req.Repo != "" {
		args = append(args, "--project", req.Repo)
	}
	if req.Operation != "" {
		args = append(args, "--operation", req.Operation)
	}
	for _, capability := range req.Require {
		args = append(args, "--require", capability)
	}
	for _, evidence := range req.AccountEvidence {
		args = append(args, "--account-evidence", evidence)
	}
	if req.TechnicalBoundary != "" {
		args = append(args, "--require-technical-boundary", req.TechnicalBoundary)
	}
	for _, file := range req.Remainder {
		if err = regularEvidence(file); err != nil {
			return false, err
		}
		args = append(args, "--remainder-file", file)
	}
	live, err := h.remainderLive()
	if err != nil {
		return false, err
	}
	args = append(args, live...)
	templates, err := installedTemplatesDir()
	if err != nil {
		return false, err
	}
	args = append(args, "--templates-dir", templates)
	bound, bindErr := h.boundNamespace(ctx, req, nil, cwd)
	if bindErr != nil {
		return false, bindErr
	}
	if bound != "" {
		req.Coordination = bound
	}
	if req.Coordination != "" {
		facts, factsErr := h.occupancyFacts(ctx, req.PolicyPath, req.Coordination, cwd)
		if factsErr != nil {
			return false, factsErr
		}
		if facts != "" {
			defer os.Remove(facts)
			args = append(args, "--facts", facts)
		}
	}
	timeout := resolverBudget(ctx, len(live) > 0, reserve)
	if timeout <= 0 {
		return false, selectDeadlineError(context.DeadlineExceeded)
	}
	envelope, err := h.selectRoutes(len(live) > 0).Invoke(ctx, h.helperCheckout, cwd, timeout, args)
	if err != nil {
		return false, err
	}
	accepted, err := route.AcceptDecision(req.Pin, req.Role, req.Preference, envelope, nil)
	record := store.Selection{
		Role: req.Role, State: accepted.State, Source: accepted.Source, Template: accepted.Template,
		RequestedPin: accepted.RequestedPin, Harness: accepted.Harness, Preference: req.Preference,
		Reasons: accepted.Reasons, Spend: accepted.Spend, Grant: accepted.Grant, Review: accepted.Review,
		PolicyRevision: accepted.PolicyRevision, TemplateRevision: accepted.TemplateRevision,
		PolicyPath: req.PolicyPath, PreferenceApplied: accepted.PreferenceApplied,
		HelperState: envelope.State, Coordination: req.Coordination, Text: route.ReasonText(accepted),
		Limits: configuredLimitRecord(req.PolicyPath, accepted.Template, req.Repo),
	}
	poolKeys := accepted.PoolKeys
	if encoded, encodeErr := json.Marshal(poolKeys); encodeErr == nil {
		record.PoolKeys = encoded
	}
	if len(accepted.Launch) > 0 {
		record.Launch = annotateHelpers(accepted.Launch, h.configuredHelpers(req.HelpersPath))
	}
	if len(accepted.Remainder) > 0 {
		if encoded, encodeErr := json.Marshal(accepted.Remainder); encodeErr == nil {
			record.Remainder = encoded
		}
	}
	scope := map[string]string{"operation": "select", "task": taskKey(store.WorkTask{ID: req.TaskID}), "role": req.Role, "project": req.Repo, "boundary": req.Operation, "capability": strings.Join(req.Require, ","), "context": req.Space, "account": strings.Join(req.AccountEvidence, ","), "technical_boundary": req.TechnicalBoundary, "host": selectedHost(record.Launch, envelope.Output), "grant": accepted.Grant, "source": accepted.Source}
	for key, value := range synthesisDecisionEvidenceFields(envelope.Output, accepted.Template) {
		scope[key] = value
	}
	if root, rootErr := comparableCheckout(cwd); rootErr != nil {
		if req.Coordination != "" {
			return false, rootErr
		}
	} else {
		scope["checkout"] = root
	}
	if req.Coordination != "" {
		scope["namespace"] = req.Coordination
	}
	if req.Operation == "routine-synthesize" && record.Template != "" {
		execution, executionErr := synthesisExecutionEvidence(ctx, h, req, &record, scope)
		if executionErr != nil {
			return false, executionErr
		}
		scope[executionModelKey] = execution.Model
		scope[executionTemplateKey] = execution.Template
	}
	if encoded, encodeErr := json.Marshal(scope); encodeErr == nil {
		record.AdmissionAttempt = string(encoded)
	}
	if encoded, encodeErr := json.Marshal(accepted.Exclusions); encodeErr == nil {
		record.Exclusions = encoded
	}
	decisionErr := err
	h.scopeMu.Lock()
	if err = ctx.Err(); err != nil {
		// The caller may already have been told the select failed; never
		// save an outcome it will not receive.
		h.scopeMu.Unlock()
		return false, err
	}
	if err = h.guardCustody(ctx, cwd, req.Coordination, false); err != nil {
		h.scopeMu.Unlock()
		return false, err
	}
	if decisionErr != nil {
		record.State = "refused"
		record.HelperState = envelope.State
		record.Text = decisionErr.Error()
		_, saveErr := h.store.SaveSelection(ctx, req.Space, req.TaskID, record)
		h.scopeMu.Unlock()
		if saveErr != nil {
			return false, saveErr
		}
		return true, decisionErr
	}
	_, err = h.store.SaveSelection(ctx, req.Space, req.TaskID, record)
	h.scopeMu.Unlock()
	if err != nil {
		return false, err
	}
	return true, nil
}

// remainderProviders are the providers sum-route can collect live. The helper
// collects only frozen pre-quota-approved launch contexts whose harness
// matches, so naming every supported provider never collects for a harness
// that is not an eligible candidate.
var remainderProviders = []string{"codex", "grok", "devin"}

const (
	selectTimeout = 5 * time.Second
	// liveSelectCeiling is the resolver's live maximum. A select always has
	// a shorter shared deadline, so this applies only to a context without one.
	liveSelectCeiling = 60 * time.Second
	// selectResponseMargin separates the host's select deadline from the
	// client's request deadline, for writing and reading the answer.
	selectResponseMargin = 5 * time.Second
	// selectPersistReserve is kept back from the resolver so the outcome can
	// be saved and inspected before the select deadline.
	selectPersistReserve = 3 * time.Second
)

// selectTiming bounds one host select. deadline covers preparation, the
// resolver, and persistence; reserve is kept back from the resolver so a
// decision can be saved and answered before the deadline.
type selectTiming struct {
	deadline time.Duration
	reserve  time.Duration
}

// selectTiming derives the select deadline from the client's existing
// request deadline instead of extending it. Live collection is sequential
// with a ten-second deadline per Remainder child, so when slow meters
// together outlast the resolver budget the whole select ends as the
// resolver's typed timed-out outcome, never as a later decision.
func (h *Host) selectTiming() selectTiming {
	if h.selectBounds.deadline > 0 {
		return h.selectBounds
	}
	return selectTiming{deadline: protocol.LongRequestTimeout - selectResponseMargin, reserve: selectPersistReserve}
}

// errSelectionTimedOut marks a select that missed its host deadline before
// any outcome was saved.
var errSelectionTimedOut = errors.New("selection did not finish within its host deadline; no decision was saved")

// errSelectionUnread marks a select whose outcome was saved but could not be
// read back, for example because the host deadline passed after the save.
var errSelectionUnread = errors.New("selection was saved but could not be read back; inspect the task for the saved outcome")

func selectDeadlineError(err error) error {
	return fmt.Errorf("%w: %v", errSelectionTimedOut, err)
}

// resolverBudget is the resolver deadline for one select. A file-only select
// keeps the five-second default. Live collection gets what remains of ctx's
// shared select deadline after the persistence reserve; zero or less means
// the deadline is already spent and the resolver must not start.
func resolverBudget(ctx context.Context, live bool, reserve time.Duration) time.Duration {
	if !live {
		return selectTimeout
	}
	budget := liveSelectCeiling
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)-reserve)
	}
	return budget
}

// selectRoutes returns the invoker for one select. Whether it collects live
// usage evidence is host-owned state, so the default resolver forwards the
// variables Remainder needs only then, never because an option value happens
// to look like a live-collection flag.
func (h *Host) selectRoutes(live bool) route.Invoker {
	invoker := h.routesOf()
	if discover, ok := invoker.(route.DiscoverInvoker); ok {
		discover.LiveRemainder = live
		return discover
	}
	return invoker
}

// remainderLive returns the select arguments for host-configured live usage
// evidence. An unset executable collects nothing, so usage stays unknown
// unless the operator supplied captured evidence; a relative path is a
// configuration error and is never resolved through PATH. A missing or
// failing executable is left to the helper, which records missing evidence
// rather than exhaustion.
func (h *Host) remainderLive() ([]string, error) {
	if h.remainderBin == "" {
		return nil, nil
	}
	if !filepath.IsAbs(h.remainderBin) {
		return nil, errors.New("SUM_REMAINDER_BIN must be an absolute path to the Remainder executable")
	}
	args := make([]string, 0, 2*len(remainderProviders)+2)
	for _, provider := range remainderProviders {
		args = append(args, "--remainder-live", provider)
	}
	return append(args, "--remainder-bin", h.remainderBin), nil
}

func (h *Host) admitWorker(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, error) {
	h.scopeMu.Lock()
	defer h.scopeMu.Unlock()
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, err
	}
	if task.Lifecycle == "done" || task.Lifecycle == "dropped" {
		return task, errors.New("admission refused: the task is closed")
	}
	if task.Selection == nil {
		return task, errors.New("admission needs the approved routing policy")
	}
	frozen := frozenAttempt(task.Selection.AdmissionAttempt)
	policy := task.Selection.PolicyPath
	if req.Admission != "reserve" && frozen.PolicyPath != "" {
		policy = frozen.PolicyPath
	}
	if policy == "" && req.Admission != "release" && !(req.Admission == "reconcile" && (req.Evidence == admission.Settled || req.Evidence == admission.Failed || req.Evidence == "live")) {
		return task, errors.New("admission needs the approved routing policy")
	}
	var checkout string
	if req.Admission != "reserve" && frozen.Checkout != "" {
		checkout = frozen.Checkout
	} else {
		checkout, err = comparableCheckout(req.Cwd)
		if err != nil {
			return task, err
		}
	}
	scopeCheckout := checkout
	var namespace string
	if req.Admission != "reserve" && frozen.Namespace != "" {
		namespace = frozen.Namespace
		enrolled, enrolledErr := h.store.EnrolledCoordination(ctx, scopeCheckout)
		if enrolledErr != nil {
			return task, enrolledErr
		}
		if enrolled != "" && enrolled != namespace {
			return task, errors.New("admission namespace does not match the saved reservation")
		}
	} else {
		namespace, err = h.boundNamespace(ctx, req, task.Selection, scopeCheckout)
		if err != nil {
			return task, err
		}
	}
	if req.Admission != "reserve" && task.Selection.ReservationID == "" {
		if err = h.recoverReservation(ctx, req.Space, &task, namespace, scopeCheckout); err != nil {
			return task, err
		}
		if task.Selection.Coordination != "" {
			namespace = task.Selection.Coordination
		}
	}
	settling := req.Admission == "release" || req.Admission == "reconcile"
	if err = h.guardCustody(ctx, scopeCheckout, namespace, settling); err != nil {
		return task, err
	}
	if namespace == "" && req.Admission == "reserve" && fixedCommand(task.Selection) {
		isolated, isoErr := h.confirmedIsolated(ctx, scopeCheckout, policy, task.Selection.Role, approvedHelpers(task.Selection), 0, "")
		if isoErr != nil {
			return task, isoErr
		}
		if isolated {
			return h.store.InspectTask(ctx, req.Space, task.ID, now)
		}
	}
	if namespace == "" {
		return task, errors.New("admission namespace needs an absolute coordination directory")
	}
	receiptID := ""
	assignmentFilter := ""
	if req.Admission != "reserve" {
		receiptID = task.Selection.ReservationID
		assignmentFilter = attemptField(task.Selection.AdmissionAttempt, "assignment")
	}
	receipts, _, err := h.reservationView(ctx, policy, namespace, scopeCheckout, receiptID, assignmentFilter)
	if err != nil {
		return task, err
	}
	claimed := task.Writer != nil && task.Writer.Claimed
	switch req.Admission {
	case "reserve":
		if err = admission.MayReserve(receipts, namespace, taskKey(task), checkout, claimed); err != nil {
			return task, err
		}
		if err = templateOccupancyAllows(task.Selection.PolicyPath, task.Selection.Template, receipts); err != nil {
			return task, err
		}
	case "release", "reconcile":
		matched := savedReceipt(receipts, task, scopeCheckout)
		if matched != nil && terminalReservation(matched.State) {
			if !terminalReceiptOwned(*matched, task, scopeCheckout, namespace) {
				return task, errors.New("launch refused: the reserved receipt is not still reserved")
			}
			if err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, task.Selection.ID, matched.ID, matched.State, *matched); err != nil {
				return task, err
			}
			return h.store.InspectTask(ctx, req.Space, task.ID, now)
		}
		if req.Admission == "reconcile" && !knownEvidence(req.Evidence) {
			return task, errors.New("reconcile needs explicit evidence")
		}
		if req.Admission == "reconcile" {
			if err = h.confirmedEvidence(ctx, task, req.Evidence); err != nil {
				return task, err
			}
			if req.Evidence == "live" && matched != nil && matched.State == admission.Active && dispatchReceiptAgrees(*matched, task, scopeCheckout, namespace) && claimOwned(*matched, observedIntentID(task)) {
				original := intentForReservation(task)
				if original == nil {
					return task, errors.New("reconcile needs HC evidence")
				}
				scopeReq, scopeErr := frozenLaunchRequest(req, task.Selection)
				if scopeErr != nil {
					return task, scopeErr
				}
				scopeReq.Cwd = original.Cwd
				account, scopeErr := h.currentScopeAllows(ctx, scopeReq)
				if scopeErr != nil {
					return task, scopeErr
				}
				if account != "" && (original.OriginalAccount == "" || account != original.OriginalAccount) {
					return task, errors.New("launch refused: the current grant does not match the original account")
				}
				if err = h.qualifyActiveGovernedReceipt(ctx, req.Space, task.ID, task.Selection.ID, *matched); err != nil {
					return task, err
				}
				if err = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, matched.ID, matched.State); err != nil {
					return task, err
				}
				evidence := store.AdmissionEffect{Operation: "commit", Reservation: matched.ID, Assignment: matched.Assignment, Namespace: matched.Namespace, Checkout: matched.Checkout, Task: matched.TaskKey, Role: matched.Role, Template: matched.Template, PolicyRevision: matched.PolicyRevision, TemplateRevision: matched.TemplateRevision, Expected: matched.State, Claim: matched.DispatchClaim}
				resolved, matchErr := h.store.MatchAdmissionEvidence(ctx, req.Space, task.ID, task.Selection.ID, evidence)
				if matchErr != nil {
					return task, matchErr
				}
				if resolved {
					fresh, inspectErr := h.store.InspectTask(ctx, req.Space, task.ID, now)
					if inspectErr != nil {
						return task, inspectErr
					}
					if fresh.Selection == nil || attemptField(fresh.Selection.AdmissionAttempt, "pending_effect") != "" || hasAdmissionEffects(fresh.Selection.AdmissionAttempt) {
						return fresh, errors.New("admission effect is uncertain and must be reconciled")
					}
					return fresh, nil
				}
			}
		}
	default:
		return task, errors.New("admission command must be reserve, release or reconcile")
	}
	if policy == "" && req.Admission == "reconcile" && req.Evidence == "live" {
		return task, errors.New("admission needs the approved routing policy")
	}
	if req.Admission == "reserve" && admissionHolding(task.Selection.ReservationState) {
		return task, errors.New("admission effect is uncertain and must be reconciled")
	}

	assignment := attemptField(task.Selection.AdmissionAttempt, "assignment")
	journalReservation := task.Selection.ReservationID
	localTerminal := task.Selection != nil && (task.Selection.ReservationState == admission.Failed || task.Selection.ReservationState == admission.Released || task.Selection.ReservationState == admission.Settled)
	var heldReceipt *admission.Receipt
	switch {
	case req.Admission == "reserve":
		assignment = uniqueAssignment(task)
		journalReservation = ""
		task.Selection.ReservationID = ""
	case assignment == "":
		assignment = assignmentKey(task)
	}
	if req.Admission != "reserve" {
		matched := savedReceipt(receipts, task, scopeCheckout)
		if matched == nil {
			_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return task, errors.New("admission effect is uncertain and must be reconciled")
		}
		task.Selection.ReservationID = matched.ID
		task.Selection.ReservationState = matched.State
		if !terminalReservation(matched.State) {
			copied := *matched
			heldReceipt = &copied
		}
		if terminalReservation(matched.State) {
			if !terminalReceiptOwned(*matched, task, scopeCheckout, namespace) {
				return task, errors.New("launch refused: the reserved receipt is not still reserved")
			}
			if err = h.confirmOwnedReceipt(ctx, req.Space, task.ID, task.Selection.ID, matched.ID, matched.State, *matched); err != nil {
				return task, err
			}
			return h.store.InspectTask(ctx, req.Space, task.ID, now)
		}
	}
	args := []string{req.Admission, "--coordination-dir", namespace}
	if policy != "" && (req.Admission == "reserve" || req.Admission == "commit" || (req.Admission == "reconcile" && req.Evidence == "live")) {
		args = append(args, "--policy", policy)
	}
	if req.Admission == "reserve" {
		if reservationTemplate(task.Selection) == "" && fixedCommand(task.Selection) {
			if err = h.reserveFixedCommand(ctx, req, &task, namespace, scopeCheckout, assignment); err != nil {
				return task, err
			}
			return h.store.InspectTask(ctx, req.Space, task.ID, now)
		}
		if reservationTemplate(task.Selection) == "" || task.Selection.PolicyRevision == "" || task.Selection.TemplateRevision == "" {
			return task, errors.New("reserve needs the selected template and helper revisions")
		}
		args = append(args, "--task-id", taskKey(task), "--assignment-id", assignment, "--role", task.Selection.Role, "--template", reservationTemplate(task.Selection), "--policy-revision", task.Selection.PolicyRevision, "--template-revision", task.Selection.TemplateRevision, "--checkout", scopeCheckout)
		args = append(args, poolArgs(task.Selection.PoolKeys)...)
		if err = refuseUnverifiedScope(task.Selection.Limits, storedPoolKeys(task.Selection.PoolKeys)); err != nil {
			return task, err
		}
		limits := limitArgs(task.Selection.Limits)
		args = append(args, limits...)
		if !containsArg(limits, "--template-limit") {
			args = append(args, templateLimitArgs(policy, task.Selection.Template)...)
		}
	} else {
		if task.Selection.ReservationID == "" {
			return task, errors.New("admission needs a reservation id")
		}
		args = append(args, "--reservation-id", task.Selection.ReservationID)
		if req.Admission == "release" && inFlightAttempt(task) {
			return task, errors.New("release needs evidence for the in-flight attempt")
		}
		if req.Admission == "release" {
			role := attemptField(task.Selection.AdmissionAttempt, "role")
			if role == "" {
				role = task.Selection.Role
			}
			template := attemptField(task.Selection.AdmissionAttempt, "template")
			if template == "" {
				template = reservationTemplate(task.Selection)
			}
			args = append(args, "--expect-state", task.Selection.ReservationState, "--expect-assignment-id", assignment, "--expect-role", role, "--expect-template", template, "--expect-task-id", taskKey(task))
		} else {
			args = append(args, "--evidence", req.Evidence)
		}
	}
	journalRole := task.Selection.Role
	journalTemplate := reservationTemplate(task.Selection)
	journalPolicyRevision := task.Selection.PolicyRevision
	journalTemplateRevision := task.Selection.TemplateRevision
	if req.Admission != "reserve" {
		if value := attemptField(task.Selection.AdmissionAttempt, "role"); value != "" {
			journalRole = value
		}
		if value := attemptField(task.Selection.AdmissionAttempt, "template"); value != "" {
			journalTemplate = value
		}
		if value := attemptField(task.Selection.AdmissionAttempt, "policy_revision"); value != "" {
			journalPolicyRevision = value
		}
		if value := attemptField(task.Selection.AdmissionAttempt, "template_revision"); value != "" {
			journalTemplateRevision = value
		}
	}
	savedProject := attemptField(task.Selection.AdmissionAttempt, "project")
	journalProject := savedProject
	if req.Repo != "" && savedProject != "" && req.Repo != savedProject {
		return task, errors.New("launch refused: the current grant does not match the project")
	}
	if savedProject == "" && req.Repo != "" {
		if req.Admission != "reserve" {
			return task, errors.New("launch refused: the current grant does not match the project")
		}
		journalProject = req.Repo
	}
	attempt, err := json.Marshal(withFrozenScope(map[string]string{"operation": req.Admission, "namespace": namespace, "checkout": scopeCheckout, "assignment": assignment, "role": journalRole, "template": journalTemplate, "task": taskKey(task), "reservation_id": journalReservation, "policy_path": policy, "policy_revision": journalPolicyRevision, "template_revision": journalTemplateRevision, "project": journalProject}, task.Selection.AdmissionAttempt))
	if err != nil {
		return task, err
	}
	if req.Admission != "reserve" {
		if err = mutationOwnerAgrees(receipts, task, scopeCheckout, req); err != nil {
			return task, err
		}
	}
	if attemptField(task.Selection.AdmissionAttempt, "pending_effect") != "" || hasAdmissionEffects(task.Selection.AdmissionAttempt) {
		return task, errors.New("admission effect is uncertain and must be reconciled")
	}
	if !(localTerminal && maySkipUncertainJournal(req, heldReceipt)) {
		if err = h.store.NoteAdmissionAttempt(ctx, req.Space, task.ID, task.Selection.ID, journalReservation, admission.Uncertain, string(attempt), namespace); err != nil {
			if !(err.Error() == "admission journal was not written" && exactTerminalCleanup(req)) {
				return task, err
			}
		}
	}
	task.Selection.Coordination = namespace
	task.Selection.AdmissionAttempt = string(attempt)
	if req.Admission == "reconcile" && req.Evidence == "live" && policy != "" && reservationTemplate(task.Selection) != "" {
		refreshed := req
		refreshed.Cwd = scopeCheckout
		if observed := intentForReservation(task); observed != nil && observed.Cwd != "" {
			refreshed.Cwd = observed.Cwd
		}
		if err = h.bindPrivateCommand(ctx, &refreshed, task.Selection); err != nil {
			return task, err
		}
		if refreshed.CurrentRevision == "" {
			return task, errors.New("launch refused: the reserved receipt is not still reserved")
		}
		args = append(args, "--template-revision", refreshed.CurrentRevision)
	}
	expectedClaim := ""
	if req.Admission == "reconcile" || req.Admission == "commit" {
		observed := intentForReservation(task)
		matched := savedReceipt(receipts, task, scopeCheckout)
		byID := receiptByID(receipts, task.Selection.ReservationID)
		if byID != nil && byID.DispatchClaim != "" && (matched == nil || observed == nil || strconv.FormatInt(observed.ID, 10) != matched.DispatchClaim) {
			return task, errors.New("launch refused: the reserved receipt is not still reserved")
		}
		if matched != nil && matched.DispatchClaim != "" {
			expectedClaim = matched.DispatchClaim
			if !containsArg(args, "--expect-dispatch-id") {
				args = append(args, "--expect-dispatch-id", matched.DispatchClaim)
			}
		}
	}
	expected := admission.Reserved
	if req.Admission == "release" {
		expected = admission.Released
	} else if req.Admission == "reconcile" {
		expected = req.Evidence
		if expected == "live" {
			expected = admission.Active
		}
	}
	effect := store.AdmissionEffect{Operation: req.Admission, Reservation: journalReservation, Assignment: assignment, Namespace: namespace, Checkout: scopeCheckout, Task: taskKey(task), Role: journalRole, Template: journalTemplate, PolicyRevision: journalPolicyRevision, TemplateRevision: journalTemplateRevision, Expected: expected, Claim: expectedClaim}
	effectID, err := h.store.BeginAdmissionEffect(ctx, req.Space, task.ID, task.Selection.ID, journalReservation, effect)
	if err != nil {
		return task, err
	}
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, scopeCheckout, 5*time.Second, args)
	if refusal := refusalDiagnostic(envelope); err == nil && refusal != "" && !containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		if journalReservation == "" {
			if clearErr := h.clearRefusedReserveEffect(ctx, req.Space, task.ID, task.Selection.ID, effectID); clearErr != nil {
				return task, clearErr
			}
		} else if clearErr := h.store.EndAdmissionEffect(ctx, req.Space, task.ID, task.Selection.ID, journalReservation, effectID); clearErr != nil {
			return task, clearErr
		}
		return task, errors.New(refusal)
	}
	if err != nil || envelope.State != "completed" || containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		return task, errors.New("admission effect is uncertain and must be reconciled")
	}
	id, state, returnedClaim := readReservation(envelope.Output)
	if id == "" || state != expected || (journalReservation != "" && id != journalReservation) || !explicitClaimAgrees(req.Admission, expectedClaim, returnedClaim) {
		return task, errors.New("admission effect is uncertain and must be reconciled")
	}
	if err = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, id, state); err != nil {
		return task, err
	}
	if err = h.store.EndAdmissionEffect(ctx, req.Space, task.ID, task.Selection.ID, journalReservation, effectID); err != nil {
		return task, err
	}
	return h.store.InspectTask(ctx, req.Space, task.ID, now)
}

func hasAdmissionEffects(attempt string) bool {
	if attempt == "" {
		return false
	}
	fields := map[string]string{}
	if json.Unmarshal([]byte(attempt), &fields) != nil {
		return true
	}
	for key := range fields {
		if strings.HasPrefix(key, "effect:") {
			return true
		}
	}
	return false
}

func (h *Host) qualifyActiveGovernedReceipt(ctx context.Context, space string, taskID, selectionID int64, receipt admission.Receipt) error {
	if receipt.State != admission.Active || !receipt.PolicyGoverned {
		return nil
	}
	if receipt.PolicySource == "" {
		return errors.New("admission needs current governed policy qualification")
	}
	task, err := h.store.InspectTask(ctx, space, taskID, 0)
	if err != nil || task.Selection == nil || task.Selection.ID != selectionID {
		return errors.New("admission needs current governed policy qualification")
	}
	selection := *task.Selection
	selection.PolicyPath = receipt.PolicySource
	req := protocol.Request{Cwd: receipt.Checkout}
	if savedAccount := attemptField(selection.AdmissionAttempt, "account"); savedAccount != "" {
		req.AccountEvidence = strings.Split(savedAccount, ",")
	}
	if err = h.bindPrivateCommand(ctx, &req, &selection); err != nil {
		return errors.New("admission needs current governed policy qualification")
	}
	revision := req.CurrentRevision
	if revision == "" {
		revision = receipt.TemplateRevision
	}
	args := []string{"qualify-reservation", "--coordination-dir", receipt.Namespace, "--reservation-id", receipt.ID, "--policy", receipt.PolicySource, "--template-revision", revision}
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, receipt.Checkout, 5*time.Second, args)
	if refusal := route.QualifiedRefusal(envelope); err == nil && refusal != "" {
		return errors.New("admission needs current governed policy qualification: " + refusal)
	}
	if err != nil || envelope.State != "completed" {
		return errors.New("admission needs current governed policy qualification")
	}
	id, state, _ := readReservation(envelope.Output)
	if id != receipt.ID || state != admission.Active {
		return errors.New("admission needs current governed policy qualification")
	}
	return nil
}

func (h *Host) confirmOwnedReceipt(ctx context.Context, space string, taskID, selectionID int64, id, state string, receipt admission.Receipt) error {
	if receipt.ID != id || receipt.State != state {
		return errors.New("admission evidence does not match the receipt")
	}
	if err := h.qualifyActiveGovernedReceipt(ctx, space, taskID, selectionID, receipt); err != nil {
		return err
	}
	if err := h.store.NoteReservation(ctx, space, taskID, selectionID, id, state); err != nil {
		return err
	}
	evidence := store.AdmissionEffect{Reservation: receipt.ID, Assignment: receipt.Assignment, Namespace: receipt.Namespace, Checkout: receipt.Checkout, Task: receipt.TaskKey, Role: receipt.Role, Template: receipt.Template, PolicyRevision: receipt.PolicyRevision, TemplateRevision: receipt.TemplateRevision, Expected: receipt.State, Claim: receipt.DispatchClaim}
	if receipt.State == admission.Active {
		evidence.Operation = "commit"
	}
	_, err := h.store.MatchAdmissionEvidence(ctx, space, taskID, selectionID, evidence)
	return err
}

func (h *Host) reservationView(ctx context.Context, policy, namespace, checkout, receiptID, assignment string) ([]admission.Receipt, string, error) {
	args := []string{"reservations", "--coordination-dir", namespace}
	if policy != "" {
		args = append(args, "--policy", policy)
	}
	if receiptID != "" {
		args = append(args, "--reservation-id", receiptID)
	} else if assignment != "" {
		args = append(args, "--assignment-id", assignment)
	}
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, checkout, 5*time.Second, args)
	if err != nil {
		return nil, "", err
	}
	if envelope.State == "absent" || envelope.State == "explicitly-disabled" {
		return nil, envelope.State, errors.New("admission namespace is not readable")
	}
	if envelope.State != "completed" {
		return nil, envelope.State, errors.New("admission namespace is not readable")
	}
	var rows []struct {
		ID               string   `json:"reservation_id"`
		TaskID           string   `json:"task_id"`
		Assignment       string   `json:"assignment_id"`
		Role             string   `json:"role"`
		Template         string   `json:"template"`
		Checkout         string   `json:"checkout"`
		State            string   `json:"state"`
		PolicyRevision   string   `json:"policy_revision"`
		TemplateRevision string   `json:"template_revision"`
		PoolKeys         []string `json:"pool_keys"`
		DispatchClaim    string   `json:"dispatch_claim"`
		PolicyGoverned   bool     `json:"policy_governed"`
		PolicySource     string   `json:"policy_source"`
		TemplateLimit    *uint32  `json:"template_limit"`
		FixedCommand     bool     `json:"fixed_command"`
	}
	if err = json.Unmarshal(envelope.Output, &rows); err != nil {
		return nil, envelope.State, errors.New("admission list is not usable")
	}
	var receipts []admission.Receipt
	for _, row := range rows {
		receipts = append(receipts, admission.Receipt{Namespace: namespace, TaskKey: row.TaskID, Assignment: row.Assignment, Role: row.Role, Template: row.Template, Checkout: row.Checkout, ID: row.ID, State: row.State, PolicyRevision: row.PolicyRevision, TemplateRevision: row.TemplateRevision, PoolKeys: row.PoolKeys, DispatchClaim: row.DispatchClaim, PolicyGoverned: row.PolicyGoverned, PolicySource: row.PolicySource, TemplateLimit: row.TemplateLimit, FixedCommand: row.FixedCommand})
	}
	return receipts, envelope.State, nil
}

func pendingReserveEffectKey(attempt, assignment, namespace, checkout string, task store.WorkTask) string {
	fields := map[string]string{}
	if json.Unmarshal([]byte(attempt), &fields) != nil {
		return ""
	}
	key := ""
	matches := 0
	for name, raw := range fields {
		if !strings.HasPrefix(name, "effect:") {
			continue
		}
		var effect store.AdmissionEffect
		if json.Unmarshal([]byte(raw), &effect) != nil {
			return ""
		}
		if effect.Operation != "reserve" {
			continue
		}
		matches++
		if effect.Reservation == "" && effect.Assignment == assignment && effect.Namespace == namespace && effect.Checkout == checkout && effect.Task == taskKey(task) && effect.Role == task.Selection.Role && effect.Template == reservationTemplate(task.Selection) && effect.Expected == admission.Reserved {
			key = name
		}
	}
	if matches != 1 {
		return ""
	}
	return key
}

func (h *Host) recoverReservation(ctx context.Context, space string, task *store.WorkTask, namespace, checkout string) error {
	if task == nil || task.Selection == nil {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	frozen := frozenAttempt(task.Selection.AdmissionAttempt)
	policy := task.Selection.PolicyPath
	if frozen.PolicyPath != "" {
		policy = frozen.PolicyPath
	}
	if frozen.Namespace != "" {
		namespace = frozen.Namespace
	}
	if saved := attemptField(task.Selection.AdmissionAttempt, "checkout"); saved != "" {
		checkout = saved
	}
	receipts, _, err := h.reservationView(ctx, policy, namespace, checkout, task.Selection.ReservationID, attemptField(task.Selection.AdmissionAttempt, "assignment"))
	if err != nil {
		_ = h.store.NoteReservation(ctx, space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
		return err
	}
	var matches []admission.Receipt
	for _, receipt := range receipts {
		if recoveryMatch(receipt, *task, checkout) {
			matches = append(matches, receipt)
		}
	}
	if len(matches) > 1 {
		_ = h.store.NoteReservation(ctx, space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
		return errors.New("admission recovery is not unique")
	}
	if len(matches) == 1 {
		if terminalReservation(matches[0].State) && !terminalReceiptOwned(matches[0], *task, checkout, namespace) {
			_ = h.store.NoteReservation(ctx, space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return errors.New("admission effect is uncertain and must be reconciled")
		}
		err = h.confirmOwnedReceipt(ctx, space, task.ID, task.Selection.ID, matches[0].ID, matches[0].State, matches[0])
		if err != nil {
			return err
		}
		fresh, readErr := h.store.InspectTask(ctx, space, task.ID, 0)
		if readErr != nil || fresh.Selection == nil || fresh.Selection.ID != task.Selection.ID {
			return errors.New("admission effect is uncertain and must be reconciled")
		}
		task.Selection = fresh.Selection
		return nil
	}
	assignment := attemptField(task.Selection.AdmissionAttempt, "assignment")
	for _, receipt := range receipts {
		if assignment != "" && receipt.Assignment == assignment {
			_ = h.store.NoteReservation(ctx, space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return errors.New("admission effect is uncertain and must be reconciled")
		}
	}
	if assignment != "" {
		if key := pendingReserveEffectKey(task.Selection.AdmissionAttempt, assignment, namespace, checkout, *task); key != "" {
			if err = h.store.EndAdmissionEffect(ctx, space, task.ID, task.Selection.ID, "", key); err != nil {
				return err
			}
			if err = h.store.NoteReservation(ctx, space, task.ID, task.Selection.ID, "", ""); err != nil {
				return err
			}
			fresh, readErr := h.store.InspectTask(ctx, space, task.ID, 0)
			if readErr != nil || fresh.Selection == nil || fresh.Selection.ID != task.Selection.ID {
				return errors.New("admission effect is uncertain and must be reconciled")
			}
			task.Selection = fresh.Selection
			return nil
		}
	}
	_ = h.store.NoteReservation(ctx, space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
	return errors.New("admission effect is uncertain and must be reconciled")
}

func (h *Host) judgeAdvice(ctx context.Context, req protocol.Request, now int64) (store.WorkTask, json.RawMessage, error) {
	task, err := h.store.InspectTask(ctx, req.Space, req.TaskID, now)
	if err != nil {
		return task, nil, err
	}
	key := os.Getenv("TYPESAFE_API_KEY")
	disabled := os.Getenv("SUM_JEV_DISABLED") != ""
	gate := judge.Gate{Checkout: h.helperCheckout, Pin: h.judgePin, Endpoint: os.Getenv("SUM_JEV_ENDPOINT"), Qualified: h.judgeHooks}
	if req.Text == "" {
		return task, nil, gate.Admit(ctx, req.UseID, key, disabled)
	}
	grant, err := h.judgmentAuthority(task, req.UseID)
	if err != nil {
		return task, nil, err
	}
	if !hostAccountAllows(h.accountEvidence, grant.account) {
		return task, nil, errors.New("judge needs a current use-bound judgment grant")
	}
	gate.Answerers = grant.allowed
	gate.FallbackOrder = grant.fallback
	gate.Account = grant.account
	gate.Usage = grant.usage
	gate.Recheck = func() error {
		currentNow := now
		if h != nil {
			currentNow = h.currentTime().UnixMilli()
		}
		current, currentErr := h.store.InspectTask(ctx, req.Space, req.TaskID, currentNow)
		if currentErr != nil {
			return currentErr
		}
		again, againErr := h.judgmentAuthority(current, req.UseID)
		if againErr != nil {
			return againErr
		}
		if current.Revision != task.Revision {
			return errors.New("judge needs current task approval")
		}
		if again.revision != grant.revision || !sameStrings(again.categories, grant.categories) || !sameStrings(again.hooks, grant.hooks) || !sameStrings(again.allowed, grant.allowed) || !sameStrings(again.fallback, grant.fallback) || !sameOptional(again.account, grant.account) || !sameOptionalUint(again.usage, grant.usage) || !hostAccountAllows(h.accountEvidence, again.account) {
			return errors.New("judge needs a current use-bound judgment grant")
		}
		return nil
	}
	hooks := grant.hooks
	if hooks == nil {
		hooks = []string{}
	}
	subject, subjectErr := verifiedJudgmentSubject(req.Text, req.UseID, req.Space, h.accountEvidence, grant, h.judgeHooks)
	if subjectErr != nil {
		return task, nil, subjectErr
	}
	if !keyedStartAllowed(req.UseID, hostVerifiedFlags(taskKey(task), h.accountEvidence, grant)) {
		return task, nil, errors.New("judge advice is unavailable")
	}
	advice, err := gate.Start(ctx, req.UseID, hooks, key, disabled, task.Revision, grant.revision, true, grant.categories, subject)
	return task, advice, err
}

func (h *Host) fallbackAllowed(ctx context.Context, req protocol.Request, task store.WorkTask, checkout string) error {
	if task.Writer != nil && task.Writer.Claimed {
		return errors.New("fallback refused: settle the claimed writer first")
	}
	if task.Selection != nil && task.Selection.ReservationState == admission.Uncertain {
		return errors.New("fallback refused: settle the uncertain reservation first")
	}
	namespace, err := h.boundNamespace(ctx, req, task.Selection, checkout)
	if err != nil {
		return err
	}
	if namespace == "" {
		if admissionHolding(reservationState(task)) {
			return errors.New("fallback needs the shared admission namespace")
		}
		if task.Selection == nil {
			return h.unselectedWorktreeAllows(ctx, req, task, checkout)
		}
		if err := h.taskWorktreeReady(ctx, req, task, checkout); err != nil {
			return err
		}
		isolated, probeErr := h.currentIsolation(ctx, checkout, task.Selection.PolicyPath)
		if probeErr != nil {
			return probeErr
		}
		if !isolated {
			disabled, disabledErr := h.roleExplicitlyDisabled(task.Selection.Role, approvedHelpers(task.Selection))
			if disabledErr != nil {
				return disabledErr
			}
			isolated = disabled
		}
		if !isolated {
			return errors.New("fallback needs the shared admission namespace")
		}
		return nil
	}
	root, err := comparableCheckout(checkout)
	if err != nil {
		return err
	}
	policy := ""
	if task.Selection != nil {
		policy = task.Selection.PolicyPath
	}
	receipts, helperState, err := h.reservationView(ctx, policy, namespace, root, "", "")
	if err != nil {
		if (helperState == "absent" || helperState == "explicitly-disabled") && !admissionHolding(reservationState(task)) {
			return errors.New("admission helper is absent")
		}
		return err
	}
	if task.Selection != nil {
		if err = templateOccupancyAllows(policy, task.Selection.Template, receipts); err != nil {
			return err
		}
	}
	return admission.MayFallback(receipts, namespace, taskKey(task), root, false)
}

func (h *Host) unselectedWorktreeAllows(ctx context.Context, req protocol.Request, task store.WorkTask, checkout string) error {
	_, inGit, gitErr := gitToplevel(checkout)
	if gitErr != nil {
		return errors.New("task worktree path is not usable")
	}
	if !inGit {
		return nil
	}
	if err := h.taskWorktreeReady(ctx, req, task, checkout); err != nil {
		return err
	}
	absent, err := h.helperAbsentOrDisabled(ctx, checkout)
	if err != nil || !absent {
		return errors.New("fallback needs the shared admission namespace")
	}
	return nil
}

func (h *Host) taskWorktreeReady(ctx context.Context, req protocol.Request, task store.WorkTask, checkout string) error {
	_, inGit, gitErr := gitToplevel(checkout)
	if gitErr != nil {
		return errors.New("task worktree path is not usable")
	}
	if !inGit {
		return nil
	}
	expected, err := h.taskWorktreePath(req.Space, task.ID)
	if err != nil {
		return err
	}
	actual, err := canonicalPath(checkout)
	if err != nil {
		return err
	}
	want, err := canonicalPath(expected)
	if err != nil || actual != want {
		return errors.New("fallback needs a task worktree")
	}
	holding, holdErr := h.store.CheckoutHolding(ctx, want)
	if holdErr != nil || holding {
		return errors.New("fallback needs the shared admission namespace")
	}
	return nil
}

func (h *Host) prepareTaskWorktree(ctx context.Context, source, space string, taskID int64) (string, error) {
	toplevel, inGit, gitErr := gitToplevel(source)
	if gitErr != nil {
		return "", errors.New("task worktree path is not usable")
	}
	if !inGit {
		return source, nil
	}
	dest, err := h.taskWorktreePath(space, taskID)
	if err != nil {
		return "", err
	}
	if same, sameErr := samePath(source, dest); sameErr == nil && same {
		return canonicalPath(dest)
	}
	if info, statErr := os.Lstat(dest); statErr == nil {
		if info.IsDir() && sameRepo(ctx, toplevel, dest) {
			return canonicalPath(dest)
		}
		return "", errors.New("task worktree path is not usable")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", statErr
	}
	if err = os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return "", err
	}
	prepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(prepCtx, "git", "-C", toplevel, "worktree", "add", "--detach", dest)
	cmd.Env = []string{"PATH=" + pathEnv()}
	var output limitedWriter
	output.n = 1 << 20
	cmd.Stdout = &output
	cmd.Stderr = &output
	if runErr := cmd.Run(); runErr != nil {
		return "", errors.New("task worktree was not prepared")
	}
	return canonicalPath(dest)
}

func (h *Host) taskWorktreePath(space string, taskID int64) (string, error) {
	if h.runtimeDir == "" || space == "" || strings.Contains(space, "..") || strings.ContainsAny(space, `/\\`) {
		return "", errors.New("task worktree path is not usable")
	}
	return filepath.Join(h.runtimeDir, "task-worktrees", space, strconv.FormatInt(taskID, 10)), nil
}

func (h *Host) helperAbsentOrDisabled(_ context.Context, _ string) (bool, error) {
	if h.helperCheckout == "" {
		return false, nil
	}
	return routeArtifactAbsent(h.helperCheckout)
}

func (h *Host) confirmedHelperGap(selection *store.Selection) (bool, error) {
	if h.helperCheckout == "" {
		return false, nil
	}
	return routeArtifactAbsent(h.helperCheckout)
}

func policyFileDisabled(policy string) (bool, error) {
	info, statErr := os.Lstat(policy)
	if errors.Is(statErr, os.ErrNotExist) {
		return false, nil
	}
	if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, errors.New("task worktree path is not usable")
	}
	return false, nil
}

func routeArtifactAbsent(checkout string) (bool, error) {
	current := checkout
	parts := []string{"tools", "route", "target", "release", "sum-route"}
	for i, part := range parts {
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, errors.New("task worktree path is not usable")
		}
		last := i == len(parts)-1
		if last {
			if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
				return false, errors.New("task worktree path is not usable")
			}
			return false, nil
		}
		if !info.IsDir() {
			return false, errors.New("task worktree path is not usable")
		}
		current = next
	}
	return false, errors.New("task worktree path is not usable")
}

func gitToplevel(path string) (string, bool, error) {
	canonical, err := canonicalPath(path)
	if err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", canonical, "rev-parse", "--show-toplevel")
	cmd.Env = []string{"PATH=" + pathEnv()}
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", false, errors.New("task worktree path is not usable")
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && gitNotRepository(exitErr) {
			return "", false, nil
		}
		return "", false, errors.New("task worktree path is not usable")
	}
	resolved, err := canonicalPath(strings.TrimSpace(string(out)))
	if err != nil {
		return "", false, err
	}
	return resolved, true, nil
}

func gitNotRepository(exitErr *exec.ExitError) bool {
	if exitErr == nil || exitErr.ExitCode() != 128 {
		return false
	}
	return strings.Contains(strings.ToLower(string(exitErr.Stderr)), "not a git repository")
}

type limitedWriter struct {
	n int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.n > 0 {
		n := len(p)
		if n > w.n {
			n = w.n
		}
		w.n -= n
	}
	return len(p), nil
}

func samePath(left, right string) (bool, error) {
	one, err := canonicalPath(left)
	if err != nil {
		return false, err
	}
	two, err := canonicalPath(right)
	if err != nil {
		return false, err
	}
	return one == two, nil
}

func sameRepo(ctx context.Context, left, right string) bool {
	return gitCommonDir(ctx, left) != "" && gitCommonDir(ctx, left) == gitCommonDir(ctx, right)
}

func gitCommonDir(ctx context.Context, path string) string {
	cmd := exec.CommandContext(ctx, "git", "-C", path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	cmd.Env = []string{"PATH=" + pathEnv()}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	resolved, err := canonicalPath(strings.TrimSpace(string(out)))
	if err != nil {
		return ""
	}
	return resolved
}

func (h *Host) boundNamespace(ctx context.Context, req protocol.Request, selection *store.Selection, checkout string) (string, error) {
	root, err := comparableCheckout(checkout)
	if err != nil {
		return "", err
	}
	enrolled, err := h.store.EnrolledCoordination(ctx, root)
	if err != nil {
		return "", err
	}
	requested, err := boundCoordination(req, selection)
	if err != nil {
		return "", err
	}
	if enrolled == "" {
		return requested, nil
	}
	if requested != "" && requested != enrolled {
		return "", errors.New("admission namespace does not match the saved reservation")
	}
	return enrolled, nil
}

func (h *Host) currentIsolation(ctx context.Context, checkout, policy string) (bool, error) {
	root, err := comparableCheckout(checkout)
	if err != nil {
		return false, err
	}
	enrolled, err := h.store.EnrolledCoordination(ctx, root)
	if err != nil || enrolled != "" {
		return false, err
	}
	holding, err := h.store.CheckoutHolding(ctx, root)
	if err != nil || holding {
		return false, err
	}
	if h.helperCheckout == "" {
		return false, nil
	}
	absent, err := routeArtifactAbsent(h.helperCheckout)
	if err != nil || absent {
		return absent, err
	}
	if policy == "" {
		return false, nil
	}
	return policyFileDisabled(policy)
}

func (h *Host) roleExplicitlyDisabled(role, helpersPath string) (bool, error) {
	if role == "" || helpersPath == "" || strings.Contains(role, "..") || strings.ContainsAny(role, `/\\`) {
		return false, nil
	}
	info, err := os.Lstat(helpersPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, errors.New("task worktree path is not usable")
	}
	body, err := readBoundedPolicy(helpersPath)
	if err != nil {
		return false, err
	}
	var helpers map[string]struct {
		Auto     *bool    `json:"auto"`
		Template string   `json:"template"`
		Argv     []string `json:"argv"`
	}
	if json.Unmarshal(body, &helpers) != nil {
		return false, nil
	}
	entry, ok := helpers[role]
	if !ok || entry.Auto == nil || *entry.Auto || entry.Template != "" || len(entry.Argv) > 0 {
		return false, nil
	}
	return false, nil
}

func taskKey(task store.WorkTask) string {
	return "task-" + strconv.FormatInt(task.ID, 10)
}

func assignmentKey(task store.WorkTask) string {
	return taskKey(task) + "-selection"
}

func uniqueAssignment(task store.WorkTask) string {
	return taskKey(task) + "-attempt-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func attemptField(raw, name string) string {
	var fields map[string]string
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return ""
	}
	return fields[name]
}

func admissionHolding(state string) bool {
	return state == admission.Reserved || state == admission.Active || state == admission.Uncertain
}

func knownReceiptState(state string) bool {
	switch state {
	case admission.Reserved, admission.Active, admission.Uncertain, admission.Settled, admission.Failed, admission.Released:
		return true
	default:
		return false
	}
}

func knownEvidence(value string) bool {
	switch value {
	case "live", "settled", "failed", "uncertain":
		return true
	default:
		return false
	}
}

func containsDiagnostic(envelope route.Envelope, want string) bool {
	for _, item := range envelope.Diagnostics {
		if item == want {
			return true
		}
	}
	return false
}

func canonicalPath(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", errors.New("launch directory must be absolute")
	}
	cleaned := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved, nil
	}
	return cleaned, nil
}

func regularEvidence(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > 2<<20 {
		return errors.New("remainder evidence must be a regular file within 2 MiB")
	}
	return nil
}

func standingPreference(preference, policyPath, role string) string {
	if preference != route.PreferStanding || policyPath == "" {
		return ""
	}
	body, err := readBoundedPolicy(policyPath)
	if err != nil {
		return ""
	}
	var policy struct {
		Roles map[string]struct {
			Preference []string `json:"preference"`
		} `json:"roles"`
	}
	if json.Unmarshal(body, &policy) != nil || policy.Roles == nil {
		return ""
	}
	rolePolicy, ok := policy.Roles[role]
	if !ok || len(rolePolicy.Preference) == 0 {
		return ""
	}
	return rolePolicy.Preference[0]
}

func poolArgs(raw json.RawMessage) []string {
	var keys []string
	if json.Unmarshal(raw, &keys) != nil {
		return nil
	}
	var args []string
	for _, key := range keys {
		if key != "" {
			args = append(args, "--pool-key", key)
		}
	}
	return args
}

func limitArgs(raw json.RawMessage) []string {
	return scopedLimitArgs(raw, false)
}

func commitLimitArgs(raw json.RawMessage) []string {
	return scopedLimitArgs(raw, true)
}

func fixedCommandLimitArgs(raw json.RawMessage) []string {
	return scopedLimitArgsSelect(raw, true, false)
}

func scopedLimitArgs(raw json.RawMessage, commit bool) []string {
	return scopedLimitArgsSelect(raw, !commit, !commit)
}

func scopedLimitArgsSelect(raw json.RawMessage, includeRepository, includeTemplate bool) []string {
	var limits struct {
		Total         *int   `json:"total"`
		PerRepository *int   `json:"per_repository"`
		PerPool       *int   `json:"per_pool"`
		PerCheckout   *int   `json:"per_checkout"`
		Template      *int   `json:"template"`
		Repository    string `json:"repository"`
		Pool          string `json:"pool"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &limits) != nil {
		return nil
	}
	var args []string
	if limits.Total != nil {
		args = append(args, "--total-limit", strconv.Itoa(*limits.Total))
	}
	if includeRepository && limits.Repository != "" && limits.Repository != "unknown" {
		args = append(args, "--repository", limits.Repository)
	}
	if limits.PerRepository != nil && limits.Repository != "" && limits.Repository != "unknown" {
		args = append(args, "--repository-limit", strconv.Itoa(*limits.PerRepository))
	}
	if limits.PerPool != nil && limits.Pool != "" && limits.Pool != "unknown" {
		args = append(args, "--pool-limit", strconv.Itoa(*limits.PerPool))
	}
	if limits.PerCheckout != nil {
		args = append(args, "--checkout-limit", strconv.Itoa(*limits.PerCheckout))
	}
	if includeTemplate && limits.Template != nil {
		args = append(args, "--template-limit", strconv.Itoa(*limits.Template))
	}
	return args
}

func refuseUnverifiedScope(raw json.RawMessage, poolKeys []string) error {
	var limits struct {
		PerRepository *int   `json:"per_repository"`
		PerPool       *int   `json:"per_pool"`
		Repository    string `json:"repository"`
		Pool          string `json:"pool"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &limits) != nil {
		return nil
	}
	if limits.PerRepository != nil && (limits.Repository == "" || limits.Repository == "unknown") {
		return errors.New("admission refused: repository scope is not verified")
	}
	if limits.PerPool != nil && (limits.Pool == "" || limits.Pool == "unknown" || !poolKeyBound(limits.Pool, poolKeys)) {
		return errors.New("admission refused: pool scope is not verified")
	}
	return nil
}

func storedPoolKeys(raw json.RawMessage) []string {
	var keys []string
	if json.Unmarshal(raw, &keys) != nil {
		return nil
	}
	return keys
}

func receiptPoolKeys(selection *store.Selection, receipts []admission.Receipt) []string {
	if selection == nil || selection.ReservationID == "" {
		if selection == nil {
			return nil
		}
		return storedPoolKeys(selection.PoolKeys)
	}
	for _, receipt := range receipts {
		if receipt.ID == selection.ReservationID {
			return append([]string(nil), receipt.PoolKeys...)
		}
	}
	return nil
}

func poolKeyBound(pool string, poolKeys []string) bool {
	if len(poolKeys) == 0 {
		return false
	}
	for _, key := range poolKeys {
		if key == pool {
			return true
		}
	}
	return false
}

func qualifiedRefusal(selection *store.Selection) bool {
	if selection == nil || selection.HelperState == "absent" || selection.HelperState == "explicitly-disabled" || selection.HelperState == "" {
		return false
	}
	return selection.State == "refused" || selection.State == "no-eligible"
}

func verifiedLaunch(req *protocol.Request, selection *store.Selection) error {
	if selection == nil || len(selection.Launch) == 0 || string(selection.Launch) == "{}" {
		return nil
	}
	var facts struct {
		Executable *string  `json:"executable"`
		Wrapper    *string  `json:"env_wrapper"`
		Command    []string `json:"command_argv"`
		Harness    string   `json:"harness"`
		Permission string   `json:"permission"`
		Effective  string   `json:"effective_permission"`
		NoDaemon   bool     `json:"no_daemon"`
		Digest     string   `json:"launch_digest"`
	}
	if json.Unmarshal(selection.Launch, &facts) != nil {
		return errors.New("verified launch is not usable")
	}
	if selection.Template != "" && req.Profile != "" && req.Profile != selection.Template && req.Profile != selection.RequestedPin {
		return errors.New("launch refused: profile does not match the verified launch")
	}
	if facts.Harness != "" && req.Harness != "" && req.Harness != facts.Harness {
		return errors.New("launch refused: harness does not match the verified launch")
	}
	if facts.Harness != "" {
		req.Harness = facts.Harness
	}
	if len(facts.Command) == 0 {
		if selection.Template != "" {
			return nil
		}
		if facts.Digest == "" || argvDigest(req.Argv) != facts.Digest {
			return errors.New("launch refused: argv does not match the verified launch")
		}
		return nil
	}
	if facts.Executable == nil || *facts.Executable == "" {
		return errors.New("verified launch is not usable")
	}
	expected := append([]string(nil), facts.Command...)
	if len(req.Argv) == 0 {
		req.Argv = expected
		return nil
	}
	if !argvEqual(req.Argv, expected) {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	return nil
}

func (h *Host) bindPrivateCommand(ctx context.Context, req *protocol.Request, selection *store.Selection) error {
	if selection == nil || len(selection.Launch) == 0 || string(selection.Launch) == "{}" || string(selection.Launch) == "null" {
		return nil
	}
	if selection.Template == "" {
		return h.bindFixedArgv(ctx, req, selection)
	}
	var stored struct {
		Digest     string  `json:"launch_digest"`
		Revision   string  `json:"template_revision"`
		Executable *string `json:"executable"`
		Wrapper    *string `json:"env_wrapper"`
		Permission string  `json:"effective_permission"`
		Posture    string  `json:"permission_posture"`
		Config     *string `json:"permission_config_digest"`
	}
	if json.Unmarshal(selection.Launch, &stored) != nil {
		return errors.New("verified launch is not usable")
	}
	if stored.Digest == "" && stored.Revision == "" {
		var saved struct {
			Command    []string `json:"command_argv"`
			Harness    string   `json:"harness"`
			Executable *string  `json:"executable"`
			NoDaemon   bool     `json:"no_daemon"`
		}
		if json.Unmarshal(selection.Launch, &saved) != nil || len(saved.Command) == 0 || saved.Harness == "" || saved.Executable == nil || *saved.Executable == "" {
			return errors.New("launch refused: argv does not match the verified launch")
		}
		req.InspectedArgv = append([]string(nil), saved.Command...)
		req.InspectedHarness = saved.Harness
		req.InspectedExecutable = *saved.Executable
		req.InspectedNoDaemon = saved.NoDaemon
		return nil
	}
	if selection.PolicyPath == "" {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	templates, err := installedTemplatesDir()
	if err != nil {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	args := []string{"inspect", "--templates-dir", templates, "--launch-cwd", req.Cwd, "--policy", selection.PolicyPath, "--private-command"}
	if project := attemptField(selection.AdmissionAttempt, "project"); project != "" {
		args = append(args, "--project", project)
	}
	if operation := attemptField(selection.AdmissionAttempt, "boundary"); operation != "" {
		args = append(args, "--operation", operation)
	}
	if taskID := attemptField(selection.AdmissionAttempt, "task"); taskID != "" {
		args = append(args, "--task-id", taskID)
	}
	if contextName := attemptField(selection.AdmissionAttempt, "context"); contextName != "" {
		args = append(args, "--context", contextName)
	}
	savedAccount := attemptField(selection.AdmissionAttempt, "account")
	if savedAccount != "" && strings.Join(req.AccountEvidence, ",") != savedAccount {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	for _, evidence := range req.AccountEvidence {
		if evidence != "" {
			args = append(args, "--account-evidence", evidence)
		}
	}
	if boundary := attemptField(selection.AdmissionAttempt, "technical_boundary"); boundary != "" {
		if req.TechnicalBoundary != "" && req.TechnicalBoundary != boundary {
			return errors.New("launch refused: argv does not match the verified launch")
		}
		args = append(args, "--require-technical-boundary", boundary)
	} else if req.TechnicalBoundary != "" {
		args = append(args, "--require-technical-boundary", req.TechnicalBoundary)
	}
	for _, capability := range strings.Split(attemptField(selection.AdmissionAttempt, "capability"), ",") {
		if capability != "" {
			args = append(args, "--require", capability)
		}
	}
	args = append(args, "--", selection.Template)
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, req.Cwd, 5*time.Second, args)
	if err != nil || envelope.State != "completed" {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	var inspected struct {
		Digest     string   `json:"launch_digest"`
		Revision   string   `json:"template_revision"`
		Harness    string   `json:"harness"`
		Executable *string  `json:"executable"`
		NoDaemon   bool     `json:"no_daemon"`
		Wrapper    *string  `json:"env_wrapper"`
		Permission string   `json:"effective_permission"`
		Posture    string   `json:"permission_posture"`
		Config     *string  `json:"permission_config_digest"`
		Command    []string `json:"command_argv"`
		Scalar     string   `json:"command"`
	}
	if json.Unmarshal(envelope.Output, &inspected) != nil || len(inspected.Command) == 0 {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	req.InspectedCommand = inspected.Scalar
	if inspected.Harness == "" || inspected.Executable == nil || *inspected.Executable == "" {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	req.InspectedHarness = inspected.Harness
	req.InspectedExecutable = *inspected.Executable
	req.InspectedNoDaemon = inspected.NoDaemon
	if stored.Digest != "" && inspected.Digest != stored.Digest || stored.Revision != "" && inspected.Revision != stored.Revision {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	if inspected.Revision != "" {
		req.CurrentRevision = inspected.Revision
	}
	req.InspectedArgv = append([]string(nil), inspected.Command...)
	if stored.Executable != nil && (inspected.Executable == nil || *stored.Executable != *inspected.Executable) {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	if stored.Wrapper != nil && (inspected.Wrapper == nil || *stored.Wrapper != *inspected.Wrapper) {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	if stored.Permission != "" && inspected.Permission != stored.Permission {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	if stored.Posture != "" && inspected.Posture != stored.Posture {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	if stored.Config != nil && (inspected.Config == nil || *stored.Config != *inspected.Config) {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	if len(req.Argv) == 0 {
		req.Argv = append([]string(nil), inspected.Command...)
	} else if !argvEqual(req.Argv, inspected.Command) {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	return nil
}

func (h *Host) bindFixedArgv(ctx context.Context, req *protocol.Request, selection *store.Selection) error {
	var stored struct {
		Digest     string  `json:"launch_digest"`
		Executable *string `json:"executable"`
		Spec       *string `json:"executable_spec"`
		Wrapper    *string `json:"env_wrapper"`
	}
	if json.Unmarshal(selection.Launch, &stored) != nil || stored.Digest == "" {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	var argv []string
	var err error
	helpers := approvedHelpers(selection)
	if helpers == "" {
		return errors.New("launch refused: argv does not match the verified launch")
	}
	{
		var snapshot string
		snapshot, err = privateHelpersSnapshot(helpers)
		if err != nil {
			return errors.New("launch refused: argv does not match the verified launch")
		}
		defer os.Remove(snapshot)
		argv, err = helpersRoleArgv(snapshot, selection.Role)
		if err != nil || argvDigest(argv) != stored.Digest {
			return errors.New("launch refused: argv does not match the verified launch")
		}
		if stored.Wrapper == nil || *stored.Wrapper == "" {
			if stored.Spec != nil && *stored.Spec != "" && argv[0] != *stored.Spec {
				return errors.New("launch refused: argv does not match the verified launch")
			}
			if (stored.Spec == nil || *stored.Spec == "") && stored.Executable != nil && *stored.Executable != "" && argv[0] != *stored.Executable {
				return errors.New("launch refused: argv does not match the verified launch")
			}
		}
		templates, templatesErr := installedTemplatesDir()
		if templatesErr != nil {
			return errors.New("launch refused: argv does not match the verified launch")
		}
		selectArgs := []string{"select", "--helpers", snapshot, "--templates-dir", templates, "--role", selection.Role, "--policy", selection.PolicyPath, "--launch-cwd", req.Cwd, "--task-id", attemptField(selection.AdmissionAttempt, "task")}
		if contextName := attemptField(selection.AdmissionAttempt, "context"); contextName != "" {
			selectArgs = append(selectArgs, "--context", contextName)
		}
		if project := attemptField(selection.AdmissionAttempt, "project"); project != "" {
			selectArgs = append(selectArgs, "--project", project)
		}
		savedAccount := attemptField(selection.AdmissionAttempt, "account")
		if savedAccount != "" && strings.Join(req.AccountEvidence, ",") != savedAccount {
			return errors.New("launch refused: argv does not match the verified launch")
		}
		for _, evidence := range req.AccountEvidence {
			if evidence != "" {
				selectArgs = append(selectArgs, "--account-evidence", evidence)
			}
		}
		if boundary := attemptField(selection.AdmissionAttempt, "technical_boundary"); boundary != "" {
			selectArgs = append(selectArgs, "--require-technical-boundary", boundary)
		}
		if operation := attemptField(selection.AdmissionAttempt, "boundary"); operation != "" {
			selectArgs = append(selectArgs, "--operation", operation)
		}
		for _, capability := range strings.Split(attemptField(selection.AdmissionAttempt, "capability"), ",") {
			if capability != "" {
				selectArgs = append(selectArgs, "--require", capability)
			}
		}
		live, liveErr := h.remainderLive()
		if liveErr != nil {
			return liveErr
		}
		selectArgs = append(selectArgs, live...)
		timing := h.selectTiming()
		recheckCtx := ctx
		if _, bounded := ctx.Deadline(); !bounded && len(live) > 0 {
			// A live recheck is a select: it shares the caller's select
			// deadline when there is one and otherwise gets its own.
			var cancel context.CancelFunc
			recheckCtx, cancel = context.WithTimeout(ctx, timing.deadline)
			defer cancel()
		}
		timeout := resolverBudget(recheckCtx, len(live) > 0, timing.reserve)
		if timeout <= 0 {
			return selectDeadlineError(context.DeadlineExceeded)
		}
		envelope, invokeErr := h.selectRoutes(len(live) > 0).Invoke(recheckCtx, h.helperCheckout, req.Cwd, timeout, selectArgs)
		if invokeErr != nil || envelope.State != "completed" || !decisionDigestMatches(envelope.Output, stored.Digest, stored.Executable) || !currentLaunchFactsMatch(envelope.Output, selection) {
			return errors.New("launch refused: argv does not match the verified launch")
		}
		req.Argv = append([]string(nil), argv...)
		return nil
	}
}

func withFrozenScope(attempt map[string]string, previous string) map[string]string {
	for _, key := range append([]string{"context", "account", "capability", "boundary", "technical_boundary", "host", "grant", "source", "pending_effect", "terminal_conflict"}, executionIdentityKeys()...) {
		if attempt[key] == "" {
			if value := attemptField(previous, key); value != "" {
				attempt[key] = value
			}
		}
	}
	return attempt
}

func privateHelpersSnapshot(path string) (string, error) {
	body, err := readBoundedPolicy(path)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp("", "sum-helpers-*.json")
	if err != nil {
		return "", err
	}
	if _, err = file.Write(body); err != nil {
		file.Close()
		os.Remove(file.Name())
		return "", err
	}
	if err = file.Chmod(0o400); err != nil {
		file.Close()
		os.Remove(file.Name())
		return "", err
	}
	name := file.Name()
	return name, file.Close()
}

func helpersRoleArgv(path, role string) ([]string, error) {
	body, err := readBoundedPolicy(path)
	if err != nil {
		return nil, err
	}
	var versioned struct {
		Version *int `json:"version"`
		Roles   map[string]struct {
			Argv []string `json:"argv"`
		} `json:"roles"`
	}
	if json.Unmarshal(body, &versioned) == nil && versioned.Version != nil && len(versioned.Roles[role].Argv) > 0 {
		return append([]string(nil), versioned.Roles[role].Argv...), nil
	}
	var document map[string]struct {
		Argv []string `json:"argv"`
	}
	if json.Unmarshal(body, &document) != nil || len(document[role].Argv) == 0 {
		return nil, errors.New("helpers snapshot has no argv")
	}
	return append([]string(nil), document[role].Argv...), nil
}

func annotateHelpers(launch json.RawMessage, helpers string) json.RawMessage {
	if helpers == "" || len(launch) == 0 {
		return launch
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(launch, &object) != nil {
		return launch
	}
	encoded, err := json.Marshal(helpers)
	if err != nil {
		return launch
	}
	object["helpers_path"] = encoded
	out, err := json.Marshal(object)
	if err != nil {
		return launch
	}
	return out
}

func approvedHelpers(selection *store.Selection) string {
	if selection == nil {
		return ""
	}
	var facts struct {
		Helpers string `json:"helpers_path"`
	}
	if json.Unmarshal(selection.Launch, &facts) != nil || facts.Helpers == "" {
		return ""
	}
	info, err := os.Lstat(facts.Helpers)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return ""
	}
	return facts.Helpers
}

func (h *Host) configuredHelpers(requestPath string) string {
	if requestPath != "" {
		return requestPath
	}
	if h.helperCheckout == "" {
		return ""
	}
	candidate := filepath.Join(h.helperCheckout, "helpers.json")
	info, err := os.Stat(candidate)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return candidate
}

func argvDigest(argv []string) string {
	var canonical []byte
	appendPrefixed(&canonical, []byte("sum-route-argv-v2"))
	for _, part := range argv {
		appendPrefixed(&canonical, []byte(part))
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func appendPrefixed(out *[]byte, part []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(part)))
	*out = append(*out, length[:]...)
	*out = append(*out, part...)
}

func currentLaunchFactsMatch(raw json.RawMessage, selection *store.Selection) bool {
	var decision struct {
		Authorization *struct {
			PolicyRevision string `json:"policy_revision"`
		} `json:"authorization"`
		Launch struct {
			Permission string  `json:"effective_permission"`
			Posture    string  `json:"permission_posture"`
			Config     *string `json:"permission_config_digest"`
			Revision   string  `json:"template_revision"`
		} `json:"launch"`
	}
	if json.Unmarshal(raw, &decision) != nil || selection == nil {
		return false
	}
	if selection.PolicyRevision != "" && (decision.Authorization == nil || decision.Authorization.PolicyRevision != selection.PolicyRevision) {
		return false
	}
	var stored struct {
		Permission string  `json:"effective_permission"`
		Posture    string  `json:"permission_posture"`
		Config     *string `json:"permission_config_digest"`
		Revision   string  `json:"template_revision"`
	}
	if json.Unmarshal(selection.Launch, &stored) != nil {
		return false
	}
	if stored.Revision != "" && decision.Launch.Revision != stored.Revision {
		return false
	}
	if stored.Permission != "" && decision.Launch.Permission != stored.Permission {
		return false
	}
	if stored.Posture != "" && decision.Launch.Posture != stored.Posture {
		return false
	}
	if stored.Config != nil && (decision.Launch.Config == nil || *decision.Launch.Config != *stored.Config) {
		return false
	}
	return true
}

func decisionDigestMatches(raw json.RawMessage, digest string, executable *string) bool {
	var decision struct {
		State      string  `json:"state"`
		ArgvDigest *string `json:"argv_digest"`
		Launch     struct {
			Digest     string  `json:"launch_digest"`
			Executable *string `json:"executable"`
		} `json:"launch"`
	}
	if json.Unmarshal(raw, &decision) != nil {
		return false
	}
	if decision.State == "refused" || decision.State == "no-eligible" || decision.State == "no_eligible" {
		return false
	}
	if decision.State != "" && decision.State != "selected" && decision.State != "completed" {
		return false
	}
	if decision.ArgvDigest == nil || *decision.ArgvDigest != digest {
		if decision.Launch.Digest != digest {
			return false
		}
	}
	if executable != nil && *executable != "" && (decision.Launch.Executable == nil || *decision.Launch.Executable != *executable) {
		return false
	}
	return true
}

func maySkipUncertainJournal(req protocol.Request, receipt *admission.Receipt) bool {
	return receipt != nil && req.Admission == "release" && receipt.State == admission.Reserved && receipt.DispatchClaim == ""
}

func exactTerminalCleanup(req protocol.Request) bool {
	return req.Admission == "reconcile" && (req.Evidence == admission.Settled || req.Evidence == admission.Failed)
}

func refusalDiagnostic(envelope route.Envelope) string {
	if containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		return ""
	}
	return route.QualifiedRefusal(envelope)
}

func (h *Host) settleLaunchReservation(ctx context.Context, req protocol.Request, task store.WorkTask, observed *store.WorkIntent, kind string) {
	if observed == nil || observed.ReservationID == "" {
		return
	}
	intent := observed
	owner, ownerErr := h.store.SelectionByReservation(ctx, task.ID, intent.ReservationID)
	if ownerErr != nil || owner == nil {
		return
	}
	cleanup := kind == "nonstart" || kind == "failed" || kind == "rejected" || kind == "finished"
	if !cleanup && (owner.ReservationState == admission.Released || owner.ReservationState == admission.Settled || owner.ReservationState == admission.Failed) {
		return
	}
	task.Selection = owner
	frozen := frozenAttempt(task.Selection.AdmissionAttempt)
	namespaceSource := task.Selection.Coordination
	if frozen.Namespace != "" {
		namespaceSource = frozen.Namespace
	}
	namespace, err := admission.Namespace(namespaceSource)
	if err != nil {
		_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
		return
	}
	policyPath := task.Selection.PolicyPath
	if frozen.PolicyPath != "" {
		policyPath = frozen.PolicyPath
	}
	limits := intent.Limits
	if len(limits) == 0 {
		limits = task.Selection.Limits
	}
	args := []string{"reconcile", "--coordination-dir", namespace, "--reservation-id", task.Selection.ReservationID}
	if kind == "started" && policyPath != "" {
		args = append(args, "--policy", policyPath)
	}
	state := admission.Uncertain
	switch kind {
	case "started":
		if task.Selection.ReservationState == admission.Reserved || task.Selection.ReservationState == admission.Uncertain {
			args[0] = "commit"
			revisionPolicy := task.Selection.PolicyRevision
			revisionTemplate := task.Selection.TemplateRevision
			if frozen.PolicyRevision != "" {
				revisionPolicy = frozen.PolicyRevision
			}
			if frozen.TemplateRevision != "" {
				revisionTemplate = frozen.TemplateRevision
			}
			refreshed := req
			if intent.Cwd != "" {
				refreshed.Cwd = intent.Cwd
			}
			if bindErr := h.bindPrivateCommand(ctx, &refreshed, task.Selection); bindErr != nil {
				_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
				return
			}
			if reservationTemplate(task.Selection) != "" && policyPath != "" {
				if refreshed.CurrentRevision == "" {
					_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
					return
				}
				revisionTemplate = refreshed.CurrentRevision
			} else if refreshed.CurrentRevision != "" {
				revisionTemplate = refreshed.CurrentRevision
			}
			args = append(args, "--policy-revision", revisionPolicy, "--template-revision", revisionTemplate)
			commitReceipts, _, _ := h.reservationView(ctx, policyPath, namespace, intent.Cwd, task.Selection.ReservationID, "")
			if err = refuseUnverifiedScope(limits, receiptPoolKeys(task.Selection, commitReceipts)); err != nil {
				_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
				return
			}
			args = append(args, commitLimitArgs(limits)...)
			lookupCheckout := intent.Cwd
			if frozen.Checkout != "" {
				lookupCheckout = frozen.Checkout
			}
			commitMatched := savedReceipt(commitReceipts, task, lookupCheckout)
			claim := strconv.FormatInt(intent.ID, 10)
			if commitMatched == nil || commitMatched.DispatchClaim != claim {
				_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
				return
			}
			args = append(args, "--expect-dispatch-id", claim)
			state = admission.Active
			break
		}
		refreshed := req
		if intent.Cwd != "" {
			refreshed.Cwd = intent.Cwd
		}
		if bindErr := h.bindPrivateCommand(ctx, &refreshed, task.Selection); bindErr != nil {
			_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return
		}
		if reservationTemplate(task.Selection) != "" && policyPath != "" {
			if refreshed.CurrentRevision == "" {
				_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
				return
			}
			args = append(args, "--template-revision", refreshed.CurrentRevision)
		}
		args = append(args, "--evidence", "live")
		state = admission.Active
	case "finished":
		args = append(args, "--evidence", "settled")
		state = admission.Settled
	case "failed", "rejected":
		args = append(args, "--evidence", "failed")
		state = admission.Failed
	case "nonstart":
		if intent.Address != "" {
			_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return
		}
		lookupCheckout := intent.Cwd
		if frozen.Checkout != "" {
			lookupCheckout = frozen.Checkout
		}
		receipts, _, viewErr := h.reservationView(ctx, policyPath, namespace, lookupCheckout, task.Selection.ReservationID, attemptField(task.Selection.AdmissionAttempt, "assignment"))
		if viewErr != nil {
			_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return
		}
		matched := savedReceipt(receipts, task, lookupCheckout)
		if matched == nil {
			_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return
		}
		if terminalReservation(matched.State) {
			qualified := (matched.State == admission.Failed && claimOwned(*matched, intent.ID)) || (matched.State == admission.Released && matched.DispatchClaim == "" && intent.Outcome != "claimed" && intent.Outcome != "dispatched")
			if !dispatchReceiptAgrees(*matched, task, lookupCheckout, namespace) || !qualified {
				return
			}
			if err := h.confirmOwnedReceipt(ctx, req.Space, task.ID, task.Selection.ID, matched.ID, matched.State, *matched); err != nil {
				return
			}
			return
		}
		if matched.State == admission.Reserved {
			if intent.Outcome == "claimed" {
				return
			}
			args[0] = "release"
			role := matched.Role
			if role == "" {
				role = attemptField(task.Selection.AdmissionAttempt, "role")
			}
			template := matched.Template
			if template == "" {
				template = reservationTemplate(task.Selection)
			}
			assignment := matched.Assignment
			if assignment == "" {
				assignment = attemptField(task.Selection.AdmissionAttempt, "assignment")
			}
			args = append(args, "--expect-state", admission.Reserved, "--expect-assignment-id", assignment, "--expect-role", role, "--expect-template", template, "--expect-task-id", taskKey(task))
			state = admission.Released
			break
		}
		if matched.State == admission.Active {
			return
		}
		if matched.State == admission.Uncertain {
			expected := attemptField(task.Selection.AdmissionAttempt, "assignment")
			if expected == "" || matched.Assignment != expected {
				return
			}
			if matched.DispatchClaim != strconv.FormatInt(intent.ID, 10) {
				return
			}
			role := matched.Role
			if role == "" {
				role = attemptField(task.Selection.AdmissionAttempt, "role")
			}
			template := matched.Template
			if template == "" {
				template = reservationTemplate(task.Selection)
			}
			args = append(args, "--evidence", "failed", "--expect-assignment-id", matched.Assignment, "--expect-role", role, "--expect-template", template, "--expect-task-id", taskKey(task), "--expect-dispatch-id", strconv.FormatInt(intent.ID, 10))
			state = admission.Failed
			break
		}
		_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
		return
	default:
		args = append(args, "--evidence", admission.Uncertain)
	}
	cwd := intent.Cwd
	if cwd == "" {
		cwd = req.Cwd
	}
	lookup := intent.Cwd
	if frozen.Checkout != "" {
		lookup = frozen.Checkout
	}
	bound, _, viewErr := h.reservationView(ctx, policyPath, namespace, lookup, task.Selection.ReservationID, attemptField(task.Selection.AdmissionAttempt, "assignment"))
	if viewErr != nil {
		_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
		return
	}
	boundReceipt := savedReceipt(bound, task, lookup)
	if boundReceipt == nil || !dispatchReceiptAgrees(*boundReceipt, task, lookup, namespace) {
		_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
		return
	}
	if cleanup && terminalReservation(boundReceipt.State) {
		expected := admission.Failed
		if kind == "finished" {
			expected = admission.Settled
		}
		if boundReceipt.State == expected && claimOwned(*boundReceipt, intent.ID) {
			_ = h.confirmOwnedReceipt(ctx, req.Space, task.ID, task.Selection.ID, boundReceipt.ID, boundReceipt.State, *boundReceipt)
		}
		return
	}
	claim := strconv.FormatInt(intent.ID, 10)
	switch {
	case args[0] == "release":
		if boundReceipt.State != admission.Reserved || boundReceipt.DispatchClaim != "" {
			_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return
		}
	case boundReceipt.DispatchClaim == "":
		if args[0] == "commit" || boundReceipt.State == admission.Reserved || boundReceipt.State == admission.Uncertain || boundReceipt.State == admission.Active {
			_ = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, admission.Uncertain)
			return
		}
	case boundReceipt.DispatchClaim != claim:
		return
	default:
		if !containsArg(args, "--expect-dispatch-id") {
			args = append(args, "--expect-dispatch-id", claim)
		}
	}
	effectClaim := boundReceipt.DispatchClaim
	effect := store.AdmissionEffect{Operation: args[0], Reservation: boundReceipt.ID, Assignment: boundReceipt.Assignment, Namespace: namespace, Checkout: boundReceipt.Checkout, Task: boundReceipt.TaskKey, Role: boundReceipt.Role, Template: boundReceipt.Template, PolicyRevision: boundReceipt.PolicyRevision, TemplateRevision: boundReceipt.TemplateRevision, Expected: state, Claim: effectClaim}
	effectID, err := h.store.BeginAdmissionEffect(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, effect)
	if err != nil {
		return
	}
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, cwd, 5*time.Second, args)
	if refusal := refusalDiagnostic(envelope); err == nil && refusal != "" && !containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		_ = h.store.EndAdmissionEffect(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, effectID)
		return
	}
	if err != nil || envelope.State != "completed" {
		return
	}
	returnedID, returnedState, returnedClaim := readReservation(envelope.Output)
	if returnedID != task.Selection.ReservationID || returnedState != state || returnedClaim != effectClaim {
		return
	}
	if err = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, returnedID, returnedState); err != nil {
		return
	}
	_ = h.store.EndAdmissionEffect(ctx, req.Space, task.ID, task.Selection.ID, task.Selection.ReservationID, effectID)
}

func (h *Host) holdDispatchReceipt(ctx context.Context, req protocol.Request, task store.WorkTask, checkout, attemptID string) error {
	selection := task.Selection
	if selection == nil || selection.ReservationID == "" || selection.ReservationState == "" || selection.ReservationState == admission.Settled || selection.ReservationState == admission.Released || selection.ReservationState == admission.Failed {
		return nil
	}
	if selection.ReservationState != admission.Reserved && selection.ReservationState != admission.Uncertain {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	checkout, err := comparableCheckout(checkout)
	if err != nil {
		return err
	}
	policyPath := selection.PolicyPath
	if frozenPath := attemptField(selection.AdmissionAttempt, "policy_path"); frozenPath != "" {
		policyPath = frozenPath
	}
	namespace := selection.Coordination
	if frozenNamespace := attemptField(selection.AdmissionAttempt, "namespace"); frozenNamespace != "" {
		namespace = frozenNamespace
	}
	receipts, _, err := h.reservationView(ctx, policyPath, namespace, checkout, selection.ReservationID, "")
	if err != nil {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	recovered := recoveredDispatchClaim(receipts, task, checkout, namespace, selection.ReservationID, attemptID)
	if recovered != nil {
		return h.confirmOwnedReceipt(ctx, req.Space, task.ID, selection.ID, recovered.ID, admission.Uncertain, *recovered)
	}
	var matched *admission.Receipt
	for i := range receipts {
		if receipts[i].ID != selection.ReservationID || receipts[i].State != admission.Reserved || !dispatchReceiptAgrees(receipts[i], task, checkout, namespace) {
			continue
		}
		if matched != nil {
			return errors.New("launch refused: the reserved receipt is not still reserved")
		}
		matched = &receipts[i]
	}
	if matched == nil {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	effect := store.AdmissionEffect{Operation: "claim", Reservation: matched.ID, Assignment: matched.Assignment, Namespace: namespace, Checkout: matched.Checkout, Task: matched.TaskKey, Role: matched.Role, Template: matched.Template, PolicyRevision: matched.PolicyRevision, TemplateRevision: matched.TemplateRevision, Expected: admission.Uncertain, Claim: attemptID}
	effectID, err := h.store.BeginAdmissionEffect(ctx, req.Space, task.ID, selection.ID, selection.ReservationID, effect)
	if err != nil {
		return err
	}
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, checkout, 5*time.Second, []string{"reconcile", "--coordination-dir", namespace, "--reservation-id", selection.ReservationID, "--evidence", "uncertain", "--expect-assignment-id", matched.Assignment, "--expect-role", matched.Role, "--expect-template", matched.Template, "--expect-task-id", matched.TaskKey, "--expect-dispatch-id", attemptID})
	if refusal := refusalDiagnostic(envelope); err == nil && refusal != "" && !containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		if clearErr := h.store.EndAdmissionEffect(ctx, req.Space, task.ID, selection.ID, selection.ReservationID, effectID); clearErr != nil {
			return clearErr
		}
		return errors.New(refusal)
	}
	if err != nil || envelope.State != "completed" {
		again, _, viewErr := h.reservationView(ctx, policyPath, namespace, checkout, selection.ReservationID, "")
		if viewErr == nil {
			if recovered = recoveredDispatchClaim(again, task, checkout, namespace, selection.ReservationID, attemptID); recovered != nil {
				if noteErr := h.store.NoteReservation(ctx, req.Space, task.ID, selection.ID, recovered.ID, admission.Uncertain); noteErr != nil {
					return noteErr
				}
				return h.store.EndAdmissionEffect(ctx, req.Space, task.ID, selection.ID, selection.ReservationID, effectID)
			}
		}
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	id, state, claim := readReservation(envelope.Output)
	if attemptID == "" || id != selection.ReservationID || state != admission.Uncertain || claim != attemptID {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	if err = h.store.NoteReservation(ctx, req.Space, task.ID, selection.ID, id, admission.Uncertain); err != nil {
		return err
	}
	return h.store.EndAdmissionEffect(ctx, req.Space, task.ID, selection.ID, selection.ReservationID, effectID)
}

func recoveredDispatchClaim(receipts []admission.Receipt, task store.WorkTask, checkout, namespace, reservationID, attemptID string) *admission.Receipt {
	if attemptID == "" {
		return nil
	}
	var matched *admission.Receipt
	for i := range receipts {
		if receipts[i].ID != reservationID || receipts[i].State != admission.Uncertain || receipts[i].DispatchClaim != attemptID || !dispatchReceiptAgrees(receipts[i], task, checkout, namespace) {
			continue
		}
		if matched != nil {
			return nil
		}
		matched = &receipts[i]
	}
	return matched
}

func mutationOwnerAgrees(receipts []admission.Receipt, task store.WorkTask, checkout string, req protocol.Request) error {
	matched := savedReceipt(receipts, task, checkout)
	namespace := ""
	if task.Selection != nil {
		namespace = attemptField(task.Selection.AdmissionAttempt, "namespace")
	}
	if matched == nil || !dispatchReceiptAgrees(*matched, task, checkout, namespace) {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	observed := intentForReservation(task)
	claim := ""
	if observed != nil {
		claim = strconv.FormatInt(observed.ID, 10)
	}
	switch req.Admission {
	case "release":
		if matched.DispatchClaim != "" && (observed == nil || matched.DispatchClaim != claim) {
			return errors.New("launch refused: the reserved receipt is not still reserved")
		}
	case "commit", "reconcile":
		if req.Admission == "reconcile" && req.Evidence != "live" && matched.DispatchClaim == "" && (observed == nil || matched.State == admission.Released) {
			return nil
		}
		if matched.DispatchClaim == "" || observed == nil || matched.DispatchClaim != claim {
			return errors.New("launch refused: the reserved receipt is not still reserved")
		}
	}
	return nil
}

func dispatchReceiptAgrees(receipt admission.Receipt, task store.WorkTask, checkout, namespace string) bool {
	selection := task.Selection
	if selection == nil {
		return false
	}
	expectedAssignment := attemptField(selection.AdmissionAttempt, "assignment")
	if expectedAssignment == "" {
		expectedAssignment = assignmentKey(task)
	}
	frozenTemplate := attemptField(selection.AdmissionAttempt, "template")
	if frozenTemplate == "" {
		frozenTemplate = reservationTemplate(selection)
	}
	frozenCheckout := attemptField(selection.AdmissionAttempt, "checkout")
	if frozenCheckout == "" {
		frozenCheckout = checkout
	}
	if receipt.TaskKey != taskKey(task) || receipt.Assignment != expectedAssignment || receipt.Template != frozenTemplate || receipt.Checkout != frozenCheckout {
		return false
	}
	if frozenPolicy := attemptField(selection.AdmissionAttempt, "policy_revision"); frozenPolicy != "" && receipt.PolicyRevision != frozenPolicy {
		return false
	}
	if frozenTemplateRevision := attemptField(selection.AdmissionAttempt, "template_revision"); frozenTemplateRevision != "" && receipt.TemplateRevision != frozenTemplateRevision {
		return false
	}
	if frozenNamespace := attemptField(selection.AdmissionAttempt, "namespace"); frozenNamespace != "" && namespace != frozenNamespace {
		return false
	}
	savedRole := attemptField(selection.AdmissionAttempt, "role")
	if savedRole == "" {
		savedRole = selection.Role
	}
	return receipt.Role != "" && receipt.Role == savedRole
}

func (h *Host) claimReserved(ctx context.Context, space string, task store.WorkTask, checkout, currentRevision, attemptID string) error {
	selection := task.Selection
	if selection == nil || selection.ReservationID == "" || (selection.ReservationState != admission.Reserved && selection.ReservationState != admission.Uncertain) {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	root, err := comparableCheckout(checkout)
	if err != nil {
		return err
	}
	namespace, err := h.boundNamespace(ctx, protocol.Request{Coordination: selection.Coordination}, selection, root)
	if err != nil {
		return err
	}
	if namespace == "" {
		return errors.New("admission namespace needs an absolute coordination directory")
	}
	policyPath := selection.PolicyPath
	if frozenPath := attemptField(selection.AdmissionAttempt, "policy_path"); frozenPath != "" {
		policyPath = frozenPath
	}
	receipts, _, err := h.reservationView(ctx, policyPath, namespace, root, selection.ReservationID, attemptField(selection.AdmissionAttempt, "assignment"))
	if err != nil {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	var matched *admission.Receipt
	for i := range receipts {
		receipt := receipts[i]
		if receipt.ID != selection.ReservationID || (receipt.State != admission.Reserved && receipt.State != admission.Uncertain) {
			continue
		}
		expectedAssignment := attemptField(selection.AdmissionAttempt, "assignment")
		if expectedAssignment == "" {
			expectedAssignment = assignmentKey(task)
		}
		frozenTemplate := attemptField(selection.AdmissionAttempt, "template")
		if frozenTemplate == "" {
			frozenTemplate = reservationTemplate(selection)
		}
		frozenCheckout := attemptField(selection.AdmissionAttempt, "checkout")
		if frozenCheckout == "" {
			frozenCheckout = root
		}
		if receipt.TaskKey != taskKey(task) || receipt.Assignment != expectedAssignment || receipt.Template != frozenTemplate || receipt.Checkout != frozenCheckout || root != frozenCheckout {
			continue
		}
		if frozenPolicy := attemptField(selection.AdmissionAttempt, "policy_revision"); frozenPolicy != "" && receipt.PolicyRevision != frozenPolicy {
			continue
		}
		if frozenTemplateRevision := attemptField(selection.AdmissionAttempt, "template_revision"); frozenTemplateRevision != "" && receipt.TemplateRevision != frozenTemplateRevision {
			continue
		}
		if frozenNamespace := attemptField(selection.AdmissionAttempt, "namespace"); frozenNamespace != "" && namespace != frozenNamespace {
			continue
		}
		savedRole := attemptField(selection.AdmissionAttempt, "role")
		if savedRole == "" {
			savedRole = selection.Role
		}
		if receipt.Role == "" || receipt.Role != savedRole {
			continue
		}
		if matched != nil {
			return errors.New("launch refused: the reserved receipt is not still reserved")
		}
		matched = &receipts[i]
	}
	if matched == nil {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	commitAssignment := matched.Assignment
	if commitAssignment == "" {
		commitAssignment = attemptField(selection.AdmissionAttempt, "assignment")
	}
	if commitAssignment == "" {
		commitAssignment = assignmentKey(task)
	}
	savedProject := attemptField(selection.AdmissionAttempt, "project")
	policyRevision := attemptField(selection.AdmissionAttempt, "policy_revision")
	if policyRevision == "" {
		policyRevision = matched.PolicyRevision
	}
	var governed struct {
		Digest string `json:"launch_digest"`
	}
	_ = json.Unmarshal(selection.Launch, &governed)
	if governed.Digest != "" && reservationTemplate(selection) != "" && policyPath != "" && currentRevision == "" {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	templateRevision := currentRevision
	if templateRevision == "" {
		templateRevision = attemptField(selection.AdmissionAttempt, "template_revision")
	}
	if templateRevision == "" && (reservationTemplate(selection) == "" || policyPath == "") {
		templateRevision = matched.TemplateRevision
	}
	if currentRevision != "" && matched.TemplateRevision != "" && currentRevision != matched.TemplateRevision {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	if matched.PolicyGoverned && policyPath == "" {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	if matched.PolicyRevision != "" && policyRevision != matched.PolicyRevision || matched.TemplateRevision != "" && templateRevision != matched.TemplateRevision {
		return errors.New("launch refused: the reserved receipt is not still reserved")
	}
	attempt, err := json.Marshal(withFrozenScope(map[string]string{"operation": "commit", "namespace": namespace, "checkout": root, "reservation_id": selection.ReservationID, "assignment": commitAssignment, "role": matched.Role, "template": matched.Template, "task": taskKey(task), "policy_path": policyPath, "policy_revision": policyRevision, "template_revision": templateRevision, "project": savedProject}, selection.AdmissionAttempt))
	if err != nil {
		return err
	}
	if err = h.store.NoteAdmissionAttempt(ctx, space, task.ID, selection.ID, selection.ReservationID, admission.Uncertain, string(attempt), namespace); err != nil {
		return err
	}
	if err = refuseUnverifiedScope(selection.Limits, receiptPoolKeys(selection, receipts)); err != nil {
		return err
	}
	args := []string{"commit", "--coordination-dir", namespace, "--reservation-id", selection.ReservationID, "--policy-revision", policyRevision, "--template-revision", templateRevision}
	if policyPath != "" {
		args = append(args, "--policy", policyPath)
	}
	if attemptID != "" {
		if matched.DispatchClaim != attemptID {
			return errors.New("launch refused: the reserved receipt is not still reserved")
		}
		args = append(args, "--expect-dispatch-id", attemptID)
	}
	args = append(args, commitLimitArgs(selection.Limits)...)
	effect := store.AdmissionEffect{Operation: "commit", Reservation: matched.ID, Assignment: matched.Assignment, Namespace: namespace, Checkout: matched.Checkout, Task: matched.TaskKey, Role: matched.Role, Template: matched.Template, PolicyRevision: policyRevision, TemplateRevision: templateRevision, Expected: admission.Active, Claim: matched.DispatchClaim}
	effectID, err := h.store.BeginAdmissionEffect(ctx, space, task.ID, selection.ID, selection.ReservationID, effect)
	if err != nil {
		return err
	}
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, root, 5*time.Second, args)
	if refusal := refusalDiagnostic(envelope); err == nil && refusal != "" && !containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		if clearErr := h.store.EndAdmissionEffect(ctx, space, task.ID, selection.ID, selection.ReservationID, effectID); clearErr != nil {
			return clearErr
		}
		return errors.New(refusal)
	}
	if err != nil || envelope.State != "completed" {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	id, state, claim := readReservation(envelope.Output)
	if id != selection.ReservationID || state != admission.Active || claim != matched.DispatchClaim {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	if err = h.store.NoteReservation(ctx, space, task.ID, selection.ID, id, admission.Active); err != nil {
		return err
	}
	return h.store.EndAdmissionEffect(ctx, space, task.ID, selection.ID, selection.ReservationID, effectID)
}

func (h *Host) reserveCheckout(ctx context.Context, req protocol.Request, task *store.WorkTask, checkout string) error {
	if task == nil || task.Selection == nil {
		return nil
	}
	selection := task.Selection
	if selection.ReservationState == admission.Reserved && selection.ReservationID != "" {
		return nil
	}
	if selection.ReservationState == admission.Uncertain {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	if reservationTemplate(selection) == "" && fixedCommand(selection) {
		root, rootErr := comparableCheckout(checkout)
		if rootErr != nil {
			return rootErr
		}
		bound, boundErr := h.boundNamespace(ctx, req, selection, root)
		if boundErr != nil {
			return boundErr
		}
		if bound == "" {
			isolated, isoErr := h.confirmedIsolated(ctx, root, selection.PolicyPath, selection.Role, approvedHelpers(selection), 0, "")
			if isoErr != nil {
				return isoErr
			}
			if isolated {
				return nil
			}
			return errors.New("reserve needs the selected template and helper revisions")
		}
		return h.reserveFixedCommand(ctx, req, task, bound, root, uniqueAssignment(*task))
	}
	if reservationTemplate(selection) == "" || selection.PolicyRevision == "" || selection.TemplateRevision == "" || selection.PolicyPath == "" {
		if selection.HelperState == "" || selection.HelperState == "absent" || selection.HelperState == "explicitly-disabled" {
			return nil
		}
		return errors.New("reserve needs the selected template and helper revisions")
	}
	root, err := comparableCheckout(checkout)
	if err != nil {
		return err
	}
	namespace, err := h.boundNamespace(ctx, req, selection, root)
	if err != nil || namespace == "" {
		return err
	}
	assignment := uniqueAssignment(*task)
	args := []string{"reserve", "--coordination-dir", namespace, "--policy", selection.PolicyPath, "--task-id", taskKey(*task), "--assignment-id", assignment, "--role", selection.Role, "--template", reservationTemplate(selection), "--policy-revision", selection.PolicyRevision, "--template-revision", selection.TemplateRevision, "--checkout", root}
	if err = refuseUnverifiedScope(selection.Limits, storedPoolKeys(selection.PoolKeys)); err != nil {
		return err
	}
	args = append(args, poolArgs(selection.PoolKeys)...)
	limits := limitArgs(selection.Limits)
	args = append(args, limits...)
	if !containsArg(limits, "--template-limit") {
		args = append(args, templateLimitArgs(selection.PolicyPath, selection.Template)...)
	}
	attempt, err := json.Marshal(withFrozenScope(map[string]string{"operation": "reserve", "namespace": namespace, "checkout": root, "assignment": assignment, "role": selection.Role, "template": reservationTemplate(selection), "task": taskKey(*task), "policy_path": selection.PolicyPath, "policy_revision": selection.PolicyRevision, "template_revision": selection.TemplateRevision, "project": req.Repo, "host": attemptField(selection.AdmissionAttempt, "host")}, selection.AdmissionAttempt))
	if err != nil {
		return err
	}
	if err = h.store.NoteAdmissionAttempt(ctx, req.Space, task.ID, selection.ID, "", admission.Uncertain, string(attempt), namespace); err != nil {
		return err
	}
	selection.AdmissionAttempt = string(attempt)
	selection.ReservationID = ""
	effect := store.AdmissionEffect{Operation: "reserve", Assignment: assignment, Namespace: namespace, Checkout: root, Task: taskKey(*task), Role: selection.Role, Template: reservationTemplate(selection), PolicyRevision: selection.PolicyRevision, TemplateRevision: selection.TemplateRevision, Expected: admission.Reserved}
	effectID, err := h.store.BeginAdmissionEffect(ctx, req.Space, task.ID, selection.ID, "", effect)
	if err != nil {
		return err
	}
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, root, 5*time.Second, args)
	if refusal := refusalDiagnostic(envelope); err == nil && refusal != "" && !containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		if clearErr := h.clearRefusedReserveEffect(ctx, req.Space, task.ID, selection.ID, effectID); clearErr != nil {
			return clearErr
		}
		return errors.New(refusal)
	}
	if err != nil || envelope.State != "completed" {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	id, state, claim := readReservation(envelope.Output)
	if id == "" || state != admission.Reserved || claim != "" {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	if err = h.store.NoteReservation(ctx, req.Space, task.ID, selection.ID, id, state); err != nil {
		return err
	}
	if err = h.store.EndAdmissionEffect(ctx, req.Space, task.ID, selection.ID, "", effectID); err != nil {
		return err
	}
	selection.ReservationID = id
	selection.ReservationState = state
	selection.Coordination = namespace
	selection.AdmissionAttempt = string(attempt)
	return nil
}

func exactReservedLaunch(req protocol.Request, task store.WorkTask) bool {
	selection := task.Selection
	if selection == nil || selection.ReservationState != admission.Reserved || selection.ReservationID == "" {
		return false
	}
	if selection.Template != "" && req.Profile != selection.Template && req.Profile != selection.RequestedPin {
		return false
	}
	return true
}

func launchExecutable(selection *store.Selection) string {
	if selection == nil || len(selection.Launch) == 0 {
		return ""
	}
	var facts struct {
		Executable *string `json:"executable"`
	}
	if json.Unmarshal(selection.Launch, &facts) != nil || facts.Executable == nil {
		return ""
	}
	return *facts.Executable
}

func boundCoordination(req protocol.Request, selection *store.Selection) (string, error) {
	saved := ""
	if selection != nil {
		saved = selection.Coordination
	}
	if saved != "" && req.Coordination != "" {
		left, err := admission.Namespace(saved)
		if err != nil {
			return "", err
		}
		right, err := admission.Namespace(req.Coordination)
		if err != nil {
			return "", err
		}
		if left != right {
			return "", errors.New("admission namespace does not match the saved reservation")
		}
		return left, nil
	}
	chosen := req.Coordination
	if chosen == "" {
		chosen = saved
	}
	if chosen == "" {
		return "", nil
	}
	return admission.Namespace(chosen)
}

func comparableCheckout(path string) (string, error) {
	canonical, err := canonicalPath(path)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", canonical, "rev-parse", "--show-toplevel")
	cmd.Env = []string{"PATH=" + pathEnv()}
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && gitNotRepository(exitErr) {
			return canonical, nil
		}
		return "", errors.New("checkout worktree is not resolvable")
	}
	root := strings.TrimSpace(string(out))
	resolved, err := canonicalPath(root)
	if err != nil || (resolved != canonical && !strings.HasPrefix(canonical, resolved+string(os.PathSeparator))) {
		return "", errors.New("checkout worktree is not resolvable")
	}
	return resolved, nil
}

func pathEnv() string {
	if path := os.Getenv("PATH"); path != "" {
		return path
	}
	return "/usr/bin:/bin"
}

func installedTemplatesDir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "herdr-core", "templates"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("installed template directory is not configured")
	}
	return filepath.Join(home, ".config", "herdr-core", "templates"), nil
}

func (h *Host) occupancyFacts(ctx context.Context, policy, coordination, checkout string) (string, error) {
	namespace, err := admission.Namespace(coordination)
	if err != nil {
		return "", err
	}
	receipts, _, err := h.reservationView(ctx, policy, namespace, checkout, "", "")
	if err != nil {
		return "", err
	}
	active := map[string]int{}
	for _, receipt := range receipts {
		if receipt.Template != "" && admissionHolding(receipt.State) {
			active[receipt.Template]++
		}
	}
	templates := map[string]any{}
	for _, name := range policyTemplates(policy) {
		templates[name] = map[string]any{"active": active[name], "quota": "unknown", "ref": "shared-occupancy"}
	}
	for name, count := range active {
		if _, seen := templates[name]; !seen {
			templates[name] = map[string]any{"active": count, "quota": "unknown", "ref": "shared-occupancy"}
		}
	}
	body, err := json.Marshal(map[string]any{"version": 1, "templates": templates})
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp("", "sum-occupancy-*.json")
	if err != nil {
		return "", err
	}
	if _, err = file.Write(body); err != nil {
		file.Close()
		return "", err
	}
	return file.Name(), file.Close()
}

func (h *Host) confirmedEvidence(ctx context.Context, task store.WorkTask, evidence string) error {
	if evidence == admission.Uncertain {
		return nil
	}
	intent := intentForReservation(task)
	if intent == nil {
		return errors.New("reconcile needs HC evidence")
	}
	if intent.Address == "" {
		return errors.New("reconcile needs HC evidence")
	}
	if task.Writer != nil && task.Writer.Claimed && task.Writer.Address != "" && task.Writer.IntentID != intent.ID {
		return errors.New("reconcile needs HC evidence")
	}
	observed, err := h.readbackForIntent(ctx, *intent, intent.Address)
	if err != nil {
		return errors.New("reconcile needs HC evidence")
	}
	switch evidence {
	case "live":
		observed, err = h.qualifyLiveAuthority(ctx, task, *intent, observed)
		if err != nil {
			return err
		}
		if !qualifiedLiveWorker(*intent, task.ID, intent.Address, observed) {
			return errors.New("reconcile evidence does not match HC")
		}
		if intent.Cwd != "" && observed.Workspace != intent.Cwd {
			return errors.New("reconcile evidence does not match HC")
		}
		if intent.Host != "" && observed.Host != intent.Host {
			return errors.New("reconcile evidence does not match HC")
		}
		owner, ownerErr := h.attemptSelection(ctx, task, *intent)
		if ownerErr != nil {
			return errors.New("reconcile evidence does not match HC")
		}
		probe := protocol.Request{Cwd: intent.Cwd}
		scalar := ""
		if owner != nil {
			if bindErr := h.bindPrivateCommand(ctx, &probe, owner); inspectionBindFailed(owner, bindErr) {
				return errors.New("reconcile evidence does not match HC")
			}
			scalar = probe.InspectedCommand
			if scalar == "" {
				scalar = namedTemplateScalar(attemptTemplate(owner))
			}
		}
		expected := savedArgv(owner)
		if len(expected) == 0 {
			expected = probe.InspectedArgv
		}
		if len(expected) == 0 {
			expected = legacyArgv(*intent)
		}
		templateName := attemptTemplate(owner)
		named := templateName != ""
		if intent.CommandDigest != "" && !store.CommandDigestMatches(intent.CommandDigest, commandForDigest(observed.Argv, named, scalar, expected)) {
			return errors.New("reconcile evidence does not match HC")
		}
		if len(expected) > 0 && !argvReadbackMatches(expected, observed.Argv, named, scalar) {
			return errors.New("reconcile evidence does not match HC")
		}
		if intent.Account != "" && observed.Account != intent.Account {
			return errors.New("reconcile evidence does not match HC")
		}
		if templateName != "" && !templateReadbackMatches(templateName, observed.Template) {
			return errors.New("reconcile evidence does not match HC")
		}
	case "settled", "failed":
		if observed.Finished && store.LegacyLaunchIdentity(*intent, task.ID) {
			return errors.New("legacy launch identity cannot qualify terminal evidence; writer and reservation remain unresolved")
		}
		row := observed.listedTerminal()
		if row.Address != intent.Address || row.Live || !row.Terminal || !store.TerminalIdentityMatches(*intent, task.ID, row) {
			return errors.New("reconcile evidence does not match HC")
		}
	default:
		return errors.New("reconcile needs HC evidence")
	}
	return nil
}

func helperUnavailable(selection *store.Selection) bool {
	return selection != nil && (selection.HelperState == "absent" || selection.HelperState == "explicitly-disabled")
}

func reservationState(task store.WorkTask) string {
	if task.Selection == nil {
		return ""
	}
	return task.Selection.ReservationState
}

func containsArg(argv []string, permission string) bool {
	for _, arg := range argv {
		if arg == permission {
			return true
		}
	}
	return false
}

func recoveryMatch(receipt admission.Receipt, task store.WorkTask, checkout string) bool {
	selection := task.Selection
	if selection == nil || !knownReceiptState(receipt.State) {
		return false
	}
	var attempt struct {
		Operation        string `json:"operation"`
		ReservationID    string `json:"reservation_id"`
		Assignment       string `json:"assignment"`
		Namespace        string `json:"namespace"`
		Checkout         string `json:"checkout"`
		Role             string `json:"role"`
		Template         string `json:"template"`
		Task             string `json:"task"`
		PolicyRevision   string `json:"policy_revision"`
		TemplateRevision string `json:"template_revision"`
	}
	if selection.AdmissionAttempt != "" && json.Unmarshal([]byte(selection.AdmissionAttempt), &attempt) != nil {
		return false
	}
	if attempt.Operation == "enroll" {
		return false
	}
	id := attempt.ReservationID
	if id == "" {
		id = selection.ReservationID
	}
	if id != "" && receipt.ID != id {
		return false
	}
	if id == "" && attempt.Operation != "reserve" && attempt.Operation != "commit" {
		return false
	}
	if attempt.Assignment != "" && receipt.Assignment != attempt.Assignment {
		return false
	}
	if attempt.PolicyRevision != "" && receipt.PolicyRevision != attempt.PolicyRevision {
		return false
	}
	if attempt.TemplateRevision != "" && receipt.TemplateRevision != attempt.TemplateRevision {
		return false
	}
	if attempt.Task != "" && receipt.TaskKey != attempt.Task {
		return false
	}
	if attempt.Role != "" && receipt.Role != attempt.Role {
		return false
	}
	if attempt.Template != "" && receipt.Template != attempt.Template {
		return false
	}
	wantCheckout := checkout
	if attempt.Checkout != "" {
		wantCheckout = attempt.Checkout
	}
	if receipt.Checkout != wantCheckout {
		return false
	}
	if attempt.Namespace != "" && receipt.Namespace != attempt.Namespace {
		return false
	}
	return true
}

func receiptByID(receipts []admission.Receipt, id string) *admission.Receipt {
	if id == "" {
		return nil
	}
	var matched *admission.Receipt
	for i := range receipts {
		if receipts[i].ID != id {
			continue
		}
		if matched != nil {
			return nil
		}
		matched = &receipts[i]
	}
	return matched
}

func intentOwnsClaim(task store.WorkTask, reservationID, claim string) bool {
	if claim == "" || reservationID == "" {
		return false
	}
	for _, item := range task.Intents {
		if item.ReservationID == reservationID && strconv.FormatInt(item.ID, 10) == claim {
			return true
		}
	}
	return false
}

func savedReceipt(receipts []admission.Receipt, task store.WorkTask, checkout string) *admission.Receipt {
	if task.Selection == nil || task.Selection.ReservationID == "" {
		return nil
	}
	var matched *admission.Receipt
	for i := range receipts {
		if receipts[i].ID == task.Selection.ReservationID && recoveryMatch(receipts[i], task, checkout) {
			if matched != nil {
				return nil
			}
			matched = &receipts[i]
		}
	}
	return matched
}

func mutationAttempt(raw string) bool {
	var attempt struct {
		Operation string `json:"operation"`
	}
	return json.Unmarshal([]byte(raw), &attempt) == nil && (attempt.Operation == "reserve" || attempt.Operation == "commit")
}

func attemptStillHolding(receipts []admission.Receipt, task store.WorkTask, checkout string) bool {
	for _, receipt := range receipts {
		if recoveryMatch(receipt, task, checkout) {
			return true
		}
	}
	return false
}

type frozenAdmission struct {
	Namespace        string `json:"namespace"`
	Checkout         string `json:"checkout"`
	PolicyPath       string `json:"policy_path"`
	PolicyRevision   string `json:"policy_revision"`
	TemplateRevision string `json:"template_revision"`
}

func frozenAttempt(raw string) frozenAdmission {
	var frozen frozenAdmission
	_ = json.Unmarshal([]byte(raw), &frozen)
	return frozen
}

func intentForReservation(task store.WorkTask) *store.WorkIntent {
	if task.Selection == nil || task.Selection.ReservationID == "" {
		return nil
	}
	var unresolved, newest *store.WorkIntent
	for i := range task.Intents {
		item := &task.Intents[i]
		if item.ReservationID != task.Selection.ReservationID {
			continue
		}
		if item.State == "dispatching" || item.State == "ambiguous" || item.Outcome == "matched-live" || item.Outcome == "pending" || item.Outcome == "pending-live" || item.Outcome == "holding" || item.Outcome == "claimed" || item.Outcome == "hc-terminal" || item.Outcome == "hc-terminal-rejected" {
			if unresolved == nil || item.ID < unresolved.ID {
				unresolved = item
			}
			continue
		}
		if newest == nil || item.ID > newest.ID {
			newest = item
		}
	}
	if unresolved != nil {
		return unresolved
	}
	return newest
}

func intentForSettlement(task store.WorkTask) *store.WorkIntent {
	if task.Writer != nil {
		for i := range task.Intents {
			if task.Intents[i].ID == task.Writer.IntentID && task.Intents[i].ReservationID != "" {
				return &task.Intents[i]
			}
		}
	}
	for i := len(task.Intents) - 1; i >= 0; i-- {
		if task.Intents[i].ReservationID != "" {
			return &task.Intents[i]
		}
	}
	return nil
}

func inFlightAttempt(task store.WorkTask) bool {
	if task.Selection == nil || task.Selection.ReservationID == "" {
		return false
	}
	for _, intent := range task.Intents {
		if intent.ReservationID == task.Selection.ReservationID && intent.State == "dispatching" && intent.Address == "" {
			return true
		}
	}
	return false
}

func currentGrantAllows(task store.WorkTask, req protocol.Request, now int64) (string, error) {
	if task.Selection == nil || task.Selection.PolicyPath == "" {
		return "", nil
	}
	body, err := readBoundedPolicy(task.Selection.PolicyPath)
	if err != nil {
		if os.IsNotExist(err) && !namedGrant(task.Selection.Grant) {
			return "", nil
		}
		return "", errors.New("launch refused: current grant is not readable")
	}
	var policy struct {
		Grants map[string]struct {
			TaskID    string `json:"task_id"`
			Role      string `json:"role"`
			Template  string `json:"template"`
			Operation string `json:"operation"`
			Project   string `json:"project"`
			Account   string `json:"account_context"`
			Revoked   bool   `json:"revoked"`
			Expires   *int64 `json:"expires_at"`
		} `json:"task_grants"`
	}
	if json.Unmarshal(body, &policy) != nil {
		return "", errors.New("launch refused: current grant is not readable")
	}
	if task.Selection.Spend == "pending" || task.Selection.Spend == "denied" {
		return "", errors.New("launch refused: the current grant is not usable")
	}
	if task.Selection.Spend == "paid" || task.Selection.Spend == "saved-reset" {
		if !namedGrant(task.Selection.Grant) {
			return "", errors.New("launch refused: the current grant is not usable")
		}
	}
	if task.Selection.Role == "reviewer" && strings.HasSuffix(req.Profile, "-worker") || task.Selection.Role == "worker" && req.Profile == "grok-4-7-high" {
		return "", errors.New("launch refused: the current grant does not match the role")
	}
	want := task.Selection.Grant
	if !namedGrant(want) {
		return "", nil
	}
	grant, ok := policy.Grants[want]
	if !ok || grant.TaskID != taskKey(task) {
		return "", errors.New("launch refused: the current grant is not usable")
	}
	if grant.Revoked || (grant.Expires != nil && *grant.Expires <= grantSeconds(now)) {
		return "", errors.New("launch refused: the current grant is not usable")
	}
	if grant.Role != "" && task.Selection.Role != "" && grant.Role != task.Selection.Role {
		return "", errors.New("launch refused: the current grant does not match the role")
	}
	if grant.Template != "" && task.Selection.Template != "" && grant.Template != task.Selection.Template {
		return "", errors.New("launch refused: the current grant does not match the template")
	}
	if grant.Operation != "launch" {
		return "", errors.New("launch refused: the current grant does not match the operation")
	}
	if grant.Project != "" && grant.Project != req.Repo {
		return "", errors.New("launch refused: the current grant does not match the project")
	}
	if (task.Selection.Spend == "paid" || task.Selection.Spend == "saved-reset") && grant.Account == "" {
		return "", errors.New("launch refused: the current grant is not usable")
	}
	return grant.Account, nil
}

func grantSeconds(now int64) int64 {
	if now > 1_000_000_000_000 {
		return now / 1000
	}
	return now
}

func readBoundedPolicy(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > 2<<20 {
		return nil, errors.New("policy must be a regular file within 2 MiB")
	}
	body, err := io.ReadAll(io.LimitReader(file, info.Size()))
	if err != nil || int64(len(body)) != info.Size() {
		return nil, errors.New("policy must be a regular file within 2 MiB")
	}
	return body, nil
}

func policyTemplates(path string) []string {
	body, err := readBoundedPolicy(path)
	if err != nil {
		return nil
	}
	var policy struct {
		Templates map[string]json.RawMessage `json:"templates"`
	}
	if json.Unmarshal(body, &policy) != nil {
		return nil
	}
	var names []string
	for name := range policy.Templates {
		names = append(names, name)
	}
	return names
}

type judgmentGrant struct {
	taskID     string
	revision   uint64
	categories []string
	hooks      []string
	allowed    []string
	fallback   []string
	account    *string
	usage      *uint32
}

func (h *Host) judgmentAuthority(task store.WorkTask, useID string) (judgmentGrant, error) {
	var grant judgmentGrant
	if task.Revision <= 0 || useID == "" || task.Lifecycle == "done" || task.Lifecycle == "dropped" || task.ClosedAt != 0 {
		return grant, errors.New("judge needs current task approval")
	}
	if !filepath.IsAbs(h.judgmentGrants) {
		return grant, errors.New("judge needs a current use-bound judgment grant")
	}
	body, err := readBoundedPolicy(h.judgmentGrants)
	if err != nil {
		return grant, errors.New("judge needs a current use-bound judgment grant")
	}
	var present map[string]json.RawMessage
	if json.Unmarshal(body, &present) != nil {
		return grant, errors.New("judge needs a current use-bound judgment grant")
	}
	var document struct {
		Uses map[string]struct {
			TaskID     string          `json:"task_id"`
			Approved   bool            `json:"approved"`
			Revision   uint64          `json:"policy_revision"`
			Categories []string        `json:"permitted_data_categories"`
			Hooks      []string        `json:"qualified_capabilities"`
			Allowed    []string        `json:"allowed_answerers"`
			Fallback   []string        `json:"fallback_order"`
			Account    json.RawMessage `json:"account_context"`
			Usage      json.RawMessage `json:"usage_cap"`
			Expires    *int64          `json:"expires_at"`
			Revoked    bool            `json:"revoked"`
		} `json:"uses"`
	}
	if json.Unmarshal(body, &document) != nil {
		return grant, errors.New("judge needs a current use-bound judgment grant")
	}
	rawUse, ok := presentUses(present, useID)
	use, found := document.Uses[useID]
	if !ok || !found || !useField(rawUse, "qualified_capabilities") || !useField(rawUse, "permitted_data_categories") || !useField(rawUse, "fallback_order") || !useField(rawUse, "account_context") || !useField(rawUse, "usage_cap") {
		return grant, errors.New("judge needs a current use-bound judgment grant")
	}
	if !use.Approved || use.Revoked || use.Revision == 0 || use.TaskID != taskKey(task) || len(use.Allowed) == 0 || len(use.Fallback) == 0 || (use.Expires != nil && *use.Expires <= time.Now().Unix()) {
		return grant, errors.New("judge needs a current use-bound judgment grant")
	}
	hooks := use.Hooks
	if hooks == nil {
		hooks = []string{}
	}
	for _, hook := range hooks {
		if !hookInstalled(h.judgeHooks, hook) {
			return grant, errors.New("judge grant hook is not installed")
		}
	}
	account, err := optionalString(use.Account)
	if err != nil {
		return grant, errors.New("judge needs a current use-bound judgment grant")
	}
	usage, err := optionalUint(use.Usage)
	if err != nil {
		return grant, errors.New("judge needs a current use-bound judgment grant")
	}
	return judgmentGrant{taskID: use.TaskID, revision: use.Revision, categories: use.Categories, hooks: hooks, allowed: use.Allowed, fallback: use.Fallback, account: account, usage: usage}, nil
}

func optionalString(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return nil, errors.New("judge needs a current use-bound judgment grant")
	}
	return &value, nil
}

func optionalUint(raw json.RawMessage) (*uint32, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var value uint32
	if json.Unmarshal(raw, &value) != nil {
		return nil, errors.New("judge needs a current use-bound judgment grant")
	}
	return &value, nil
}

func presentUses(document map[string]json.RawMessage, useID string) (json.RawMessage, bool) {
	raw, ok := document["uses"]
	if !ok {
		return nil, false
	}
	var uses map[string]json.RawMessage
	if json.Unmarshal(raw, &uses) != nil {
		return nil, false
	}
	use, ok := uses[useID]
	return use, ok
}

func useField(raw json.RawMessage, name string) bool {
	var fields map[string]json.RawMessage
	return json.Unmarshal(raw, &fields) == nil && fields[name] != nil
}

func hookInstalled(installed []string, hook string) bool {
	for _, item := range installed {
		if item == hook {
			return true
		}
	}
	return false
}

func sameStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func sameOptional(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func sameOptionalUint(left, right *uint32) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func accountEvidenceAllowed(configured, supplied []string) bool {
	for _, item := range supplied {
		if item == "" {
			return false
		}
		matched := false
		for _, trusted := range configured {
			if item == trusted {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func hostAccountAllows(evidence []string, account *string) bool {
	if account == nil || *account == "" {
		return true
	}
	for _, item := range evidence {
		if item == *account {
			return true
		}
	}
	return false
}

func (h *Host) guardCustody(ctx context.Context, checkout, coordination string, settling bool) error {
	root, err := comparableCheckout(checkout)
	if err != nil {
		return err
	}
	enrolled, err := h.store.EnrolledCoordination(ctx, root)
	if err != nil {
		return err
	}
	if enrolled != "" && coordination != "" && coordination != enrolled {
		return errors.New("admission namespace does not match the saved reservation")
	}
	holding, err := h.store.CheckoutHolding(ctx, root)
	if err != nil {
		return err
	}
	writer, err := h.store.UnresolvedWriter(ctx, root)
	if err != nil {
		return err
	}
	if writer && !settling {
		return errors.New("launch refused: settle the claimed writer first")
	}
	if holding && enrolled == "" && coordination != "" && !settling {
		return errors.New("launch refused: settle the claimed writer first")
	}
	return nil
}

func namedGrant(value string) bool {
	switch value {
	case "", "standing-policy", "user-pin", "helpers-pin", "task-grant", "none", "policy", "UserPin", "HelpersPin", "Policy", "None":
		return false
	default:
		return true
	}
}

func judgmentAuthorityKeys() []string {
	return []string{"explicitly_authorized_persistence", "exact_grant_matches", "same_task", "same_account", "same_connection", "same_action_family", "qualified_hook_observed", "account_standing_grant", "deduplicated_reconciled", "execution_time_authority_recheck"}
}

func verifiedJudgmentSubject(raw, useID, space string, evidence []string, grant judgmentGrant, installed []string) (json.RawMessage, error) {
	if raw == "" || !json.Valid([]byte(raw)) {
		return json.RawMessage(raw), nil
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &doc) != nil || doc == nil {
		return nil, errors.New("judge request asserts an unverified authority flag")
	}
	verified := verifiedJudgmentFlags(useID, space, evidence, grant, installed)
	if assertedUnverified(doc, verified) {
		return nil, errors.New("judge request asserts an unverified authority flag")
	}
	applyVerifiedFlags(doc, useID, verified)
	if nested, ok := doc["input"]; ok {
		var inner map[string]json.RawMessage
		if json.Unmarshal(nested, &inner) == nil {
			if assertedUnverified(inner, verified) {
				return nil, errors.New("judge request asserts an unverified authority flag")
			}
			applyVerifiedFlags(inner, useID, verified)
			if encoded, err := json.Marshal(inner); err == nil {
				doc["input"] = encoded
			}
		}
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, errors.New("judge request asserts an unverified authority flag")
	}
	return encoded, nil
}

func verifiedJudgmentFlags(useID, space string, evidence []string, grant judgmentGrant, installed []string) map[string]bool {
	_, _, _, _, _ = useID, space, evidence, grant, installed
	return map[string]bool{}
}

func hostVerifiedFlags(taskKey string, evidence []string, grant judgmentGrant) map[string]bool {
	flags := map[string]bool{}
	if grant.taskID != "" && grant.taskID == taskKey {
		flags["same_task"] = true
	}
	if grant.account != nil && hostAccountAllows(evidence, grant.account) {
		flags["same_account"] = true
		flags["account_standing_grant"] = true
	}
	if grant.revision > 0 && flags["same_task"] && flags["account_standing_grant"] {
		flags["execution_time_authority_recheck"] = true
	}
	return flags
}

func keyedStartAllowed(useID string, verified map[string]bool) bool {
	switch useID {
	case "inside_approved_job":
		for _, key := range []string{"same_task", "same_account", "same_connection", "same_action_family", "qualified_hook_observed"} {
			if !verified[key] {
				return false
			}
		}
		return true
	case "saved_reset":
		for _, key := range []string{"account_standing_grant", "execution_time_authority_recheck", "deduplicated_reconciled", "fresh_provider_inventory", "waiting_work"} {
			if !verified[key] {
				return false
			}
		}
		return true
	default:
		return true
	}
}

func hooksInstalled(required, installed []string) bool {
	for _, hook := range required {
		if !hookInstalled(installed, hook) {
			return false
		}
	}
	return true
}

func assertedUnverified(doc map[string]json.RawMessage, verified map[string]bool) bool {
	for _, key := range judgmentAuthorityKeys() {
		raw, ok := doc[key]
		if !ok {
			continue
		}
		var value bool
		if json.Unmarshal(raw, &value) != nil || !value || verified[key] {
			continue
		}
		return true
	}
	return false
}

func applyVerifiedFlags(doc map[string]json.RawMessage, useID string, verified map[string]bool) {
	for _, key := range judgmentAuthorityKeys() {
		delete(doc, key)
	}
	allowed := map[string]bool{}
	switch useID {
	case "inside_approved_job":
		for _, key := range []string{"same_task", "same_account", "same_connection", "same_action_family", "qualified_hook_observed"} {
			allowed[key] = true
		}
	case "saved_reset":
		for _, key := range []string{"account_standing_grant", "execution_time_authority_recheck"} {
			allowed[key] = true
		}
	}
	for key, value := range verified {
		if !allowed[key] || !value {
			continue
		}
		if encoded, err := json.Marshal(true); err == nil {
			doc[key] = encoded
		}
	}
}

func configuredLimitRecord(policyPath, template, repository string) json.RawMessage {
	record := map[string]any{}
	if repository != "" && repository != "unknown" {
		record["repository"] = repository
	}
	body, err := readBoundedPolicy(policyPath)
	var policy struct {
		Templates map[string]struct {
			Max *int `json:"max_concurrent"`
		} `json:"templates"`
	}
	if err == nil && json.Unmarshal(body, &policy) == nil {
		if item, ok := policy.Templates[template]; ok && item.Max != nil {
			record["template"] = *item.Max
		}
	}
	encoded, encodeErr := json.Marshal(record)
	if encodeErr != nil {
		return []byte(`{}`)
	}
	return encoded
}

func launchHost(raw json.RawMessage) string {
	var facts struct {
		Host string `json:"host"`
	}
	if json.Unmarshal(raw, &facts) != nil {
		return ""
	}
	return facts.Host
}

func selectedHost(launch, decision json.RawMessage) string {
	if host := launchHost(launch); host != "" {
		return host
	}
	var facts struct {
		Machine string `json:"machine"`
	}
	if json.Unmarshal(decision, &facts) != nil {
		return ""
	}
	return facts.Machine
}

func fixedCommand(selection *store.Selection) bool {
	if selection == nil {
		return false
	}
	var facts struct {
		Executable *string  `json:"executable"`
		Command    []string `json:"command_argv"`
		Digest     string   `json:"launch_digest"`
	}
	return json.Unmarshal(selection.Launch, &facts) == nil && facts.Digest != "" && ((facts.Executable != nil && *facts.Executable != "") || len(facts.Command) > 0)
}

func (h *Host) clearRefusedReserveEffect(ctx context.Context, space string, taskID, selectionID int64, key string) error {
	if err := h.store.EndAdmissionEffect(ctx, space, taskID, selectionID, "", key); err != nil {
		return err
	}
	return h.store.NoteReservation(ctx, space, taskID, selectionID, "", "")
}

func (h *Host) reserveFixedCommand(ctx context.Context, req protocol.Request, task *store.WorkTask, namespace, checkout, assignment string) error {
	if task == nil || task.Selection == nil || namespace == "" {
		return errors.New("reserve needs the selected template and helper revisions")
	}
	var facts struct {
		Digest string `json:"launch_digest"`
	}
	if json.Unmarshal(task.Selection.Launch, &facts) != nil || facts.Digest == "" {
		return errors.New("reserve needs the selected template and helper revisions")
	}
	policyRevision := task.Selection.PolicyRevision
	if task.Selection.PolicyPath != "" {
		body, readErr := readBoundedPolicy(task.Selection.PolicyPath)
		if readErr != nil {
			return errors.New("reserve needs the selected template and helper revisions")
		}
		sum := sha256.Sum256(body)
		policyRevision = "sha256:" + hex.EncodeToString(sum[:])
	}
	if policyRevision == "" {
		policyRevision = facts.Digest
	}
	args := []string{"reserve", "--coordination-dir", namespace, "--task-id", taskKey(*task), "--assignment-id", assignment, "--role", task.Selection.Role, "--policy-revision", policyRevision, "--template-revision", facts.Digest, "--checkout", checkout, "--fixed-command"}
	if task.Selection.PolicyPath != "" {
		args = append(args, "--policy", task.Selection.PolicyPath)
	}
	if err := refuseUnverifiedScope(task.Selection.Limits, storedPoolKeys(task.Selection.PoolKeys)); err != nil {
		return err
	}
	args = append(args, poolArgs(task.Selection.PoolKeys)...)
	args = append(args, fixedCommandLimitArgs(task.Selection.Limits)...)
	attempt, err := json.Marshal(withFrozenScope(map[string]string{"operation": "reserve", "namespace": namespace, "checkout": checkout, "assignment": assignment, "role": task.Selection.Role, "template": reservationTemplate(task.Selection), "task": taskKey(*task), "policy_path": task.Selection.PolicyPath, "policy_revision": policyRevision, "template_revision": facts.Digest, "project": req.Repo}, task.Selection.AdmissionAttempt))
	if err != nil {
		return err
	}
	if err = h.store.NoteAdmissionAttempt(ctx, req.Space, task.ID, task.Selection.ID, "", admission.Uncertain, string(attempt), namespace); err != nil {
		return err
	}
	effect := store.AdmissionEffect{Operation: "reserve", Assignment: assignment, Namespace: namespace, Checkout: checkout, Task: taskKey(*task), Role: task.Selection.Role, Template: reservationTemplate(task.Selection), PolicyRevision: policyRevision, TemplateRevision: facts.Digest, Expected: admission.Reserved}
	effectID, err := h.store.BeginAdmissionEffect(ctx, req.Space, task.ID, task.Selection.ID, "", effect)
	if err != nil {
		return err
	}
	envelope, err := h.routesOf().Invoke(ctx, h.helperCheckout, checkout, 5*time.Second, args)
	if refusal := refusalDiagnostic(envelope); err == nil && refusal != "" && !containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		if clearErr := h.clearRefusedReserveEffect(ctx, req.Space, task.ID, task.Selection.ID, effectID); clearErr != nil {
			return clearErr
		}
		return errors.New(refusal)
	}
	if err != nil || envelope.State != "completed" {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	id, state, claim := readReservation(envelope.Output)
	if id == "" || state != admission.Reserved || claim != "" {
		return errors.New("admission effect is uncertain and must be reconciled")
	}
	if err = h.store.NoteReservation(ctx, req.Space, task.ID, task.Selection.ID, id, state); err != nil {
		return err
	}
	if err = h.store.EndAdmissionEffect(ctx, req.Space, task.ID, task.Selection.ID, "", effectID); err != nil {
		return err
	}
	task.Selection.AdmissionAttempt = string(attempt)
	task.Selection.ReservationID = id
	task.Selection.ReservationState = state
	task.Selection.Coordination = namespace
	return nil
}

func (h *Host) confirmedIsolated(ctx context.Context, checkout, policy, role, helpersPath string, exceptIntent int64, exceptReservation string) (bool, error) {
	root, err := comparableCheckout(checkout)
	if err != nil {
		return false, err
	}
	enrolled, err := h.store.EnrolledCoordination(ctx, root)
	if err != nil || enrolled != "" {
		return false, err
	}
	holding, err := h.store.ForeignHold(ctx, root, exceptReservation, exceptIntent)
	if err != nil || holding {
		return false, err
	}
	if h.helperCheckout == "" {
		return false, nil
	}
	absent, err := routeArtifactAbsent(h.helperCheckout)
	if err != nil {
		return false, err
	}
	if absent {
		return true, nil
	}
	if policy != "" {
		disabled, disabledErr := policyFileDisabled(policy)
		if disabledErr != nil || disabled {
			return false, disabledErr
		}
	}
	return h.roleExplicitlyDisabled(role, helpersPath)
}

func ownerIntentID(task store.WorkTask) int64 {
	var id int64
	reservation := ""
	if task.Selection != nil {
		reservation = task.Selection.ReservationID
	}
	for _, item := range task.Intents {
		if reservation != "" && item.ReservationID == reservation && item.ID > id {
			id = item.ID
		}
	}
	if id == 0 {
		return launchingIntentID(task)
	}
	return id
}

func reservationTemplate(selection *store.Selection) string {
	if selection == nil {
		return ""
	}
	return selection.Template
}

func templateLimitArgs(policyPath, template string) []string {
	limit, ok := configuredTemplateLimit(policyPath, template)
	if !ok {
		return nil
	}
	return []string{"--template-limit", strconv.Itoa(limit)}
}

func configuredTemplateLimit(policyPath, template string) (int, bool) {
	if policyPath == "" || template == "" {
		return 0, false
	}
	body, err := readBoundedPolicy(policyPath)
	if err != nil {
		return 0, false
	}
	var policy struct {
		Templates map[string]struct {
			Max *int `json:"max_concurrent"`
		} `json:"templates"`
	}
	if json.Unmarshal(body, &policy) != nil || policy.Templates[template].Max == nil {
		return 0, false
	}
	return *policy.Templates[template].Max, true
}

func templateOccupancyAllows(policyPath, template string, receipts []admission.Receipt) error {
	if policyPath == "" || template == "" {
		return nil
	}
	body, err := readBoundedPolicy(policyPath)
	if err != nil {
		return errors.New("launch refused: current grant is not readable")
	}
	var policy struct {
		Templates map[string]struct {
			Max *int `json:"max_concurrent"`
		} `json:"templates"`
	}
	if json.Unmarshal(body, &policy) != nil {
		return errors.New("launch refused: current grant is not readable")
	}
	limit := policy.Templates[template].Max
	if limit == nil {
		return nil
	}
	count := 0
	for _, receipt := range receipts {
		if receipt.Template == template && admissionHolding(receipt.State) {
			count++
		}
	}
	if count >= *limit {
		return errors.New("template occupancy is full")
	}
	return nil
}

func terminalReceiptOwned(receipt admission.Receipt, task store.WorkTask, checkout, namespace string) bool {
	if !terminalReservation(receipt.State) || !dispatchReceiptAgrees(receipt, task, checkout, namespace) {
		return false
	}
	return claimMatchesIntent(receipt, observedIntentID(task))
}

func explicitClaimAgrees(kind, expected, returned string) bool {
	if kind == "release" || expected == "" {
		return returned == ""
	}
	return returned == expected
}

func readReservation(output json.RawMessage) (string, string, string) {
	var one struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(output, &one) == nil && one.ID != "" {
		return one.ID, one.State, one.Claim
	}
	var many []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(output, &many) == nil && len(many) == 1 {
		return many[0].ID, many[0].State, many[0].Claim
	}
	return "", "", ""
}
