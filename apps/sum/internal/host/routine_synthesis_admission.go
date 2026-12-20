package host

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	routineexec "github.com/douglasjarquin/sum/apps/sum/internal/routines"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func validateRoutineSynthesisAdmissionRequest(request routineexec.SynthesisRequest) error {
	spend := request.SpendPolicy
	if request.TaskID <= 0 {
		return errors.New("routine synthesis admission requires the occurrence task")
	}
	if spend.AdmissionRole == "" || len(spend.AdmissionRole) > 128 || strings.ContainsAny(spend.AdmissionRole, "\x00\r\n\t ") {
		return errors.New("routine synthesis admission requires a bounded role")
	}
	if spend.AdmissionPolicyPath == "" || len(spend.AdmissionPolicyPath) > 4096 || !filepath.IsAbs(spend.AdmissionPolicyPath) || strings.ContainsAny(spend.AdmissionPolicyPath, "\x00\r\n") {
		return errors.New("routine synthesis admission requires an absolute policy path")
	}
	if spend.AdmissionCoordination != "" && (!filepath.IsAbs(spend.AdmissionCoordination) || len(spend.AdmissionCoordination) > 4096 || strings.ContainsAny(spend.AdmissionCoordination, "\x00\r\n")) {
		return errors.New("routine synthesis admission coordination must be absolute")
	}
	if request.Checkout == "" || len(request.Checkout) > 4096 || !filepath.IsAbs(request.Checkout) || strings.ContainsAny(request.Checkout, "\x00\r\n") {
		return errors.New("routine synthesis admission requires an absolute execution checkout")
	}
	for _, capability := range spend.AdmissionRequire {
		if capability == "" || len(capability) > 128 || strings.ContainsAny(capability, "\x00\r\n\t ") {
			return errors.New("routine synthesis admission capabilities must be bounded single-line tokens")
		}
	}
	return nil
}

func routineSynthesisAdmissionProtocolRequest(request routineexec.SynthesisRequest) protocol.Request {
	spend := request.SpendPolicy
	return protocol.Request{
		Version:      protocol.Version,
		Space:        request.Space,
		TaskID:       request.TaskID,
		Role:         spend.AdmissionRole,
		Cwd:          request.Checkout,
		Checkout:     request.Checkout,
		Repo:         request.Project,
		PolicyPath:   spend.AdmissionPolicyPath,
		Coordination: spend.AdmissionCoordination,
		Preference:   spend.AdmissionPreference,
		Require:      append([]string(nil), spend.AdmissionRequire...),
		Operation:    "routine-synthesize",
	}
}

func (s hostRoutineSynthesizer) acquireRoutineSynthesisAdmission(ctx context.Context, request routineexec.SynthesisRequest) (protocol.Request, error) {
	req := routineSynthesisAdmissionProtocolRequest(request)
	now := s.host.currentTime().UnixMilli()
	reserved, err := s.recoverRoutineSynthesisAdmission(ctx, request)
	if err != nil {
		return req, err
	}
	if reserved {
		req.Admission = "reserve"
		return req, nil
	}
	task, err := s.host.selectWorker(ctx, req, now)
	if err != nil {
		return req, routineSynthesisAdmissionError(err, task)
	}
	if task.Selection == nil {
		return req, errors.New("routine synthesis admission did not record its selection evidence")
	}
	if task.Selection.Template == "" || task.Selection.PolicyRevision == "" || task.Selection.TemplateRevision == "" {
		err = errors.New("routine synthesis admission did not select an authorized execution context")
		return req, routineSynthesisAdmissionError(err, task)
	}
	req.Admission = "reserve"
	if _, err = s.host.admitWorker(ctx, req, now); err != nil {
		return req, routineSynthesisAdmissionError(err, task)
	}
	return req, nil
}

func (s hostRoutineSynthesizer) recoverRoutineSynthesisAdmission(ctx context.Context, request routineexec.SynthesisRequest) (bool, error) {
	task, err := s.host.store.InspectTask(ctx, request.Space, request.TaskID, s.host.currentTime().UnixMilli())
	if err != nil || task.Selection == nil {
		return false, err
	}
	selection := task.Selection
	needsRecovery := selection.ReservationState == admission.Uncertain || attemptField(selection.AdmissionAttempt, "pending_effect") != "" || hasAdmissionEffects(selection.AdmissionAttempt)
	if !needsRecovery {
		if selection.ReservationID != "" && selection.ReservationState == admission.Reserved {
			return true, nil
		}
		return false, nil
	}
	if err = s.host.recoverReservation(ctx, request.Space, &task, selection.Coordination, request.Checkout); err != nil {
		return false, routineSynthesisAdmissionError(err, task)
	}
	if task.Selection == nil {
		return false, errors.New("routine synthesis admission recovery lost its selection evidence")
	}
	if task.Selection.ReservationID != "" {
		if task.Selection.ReservationState != admission.Reserved {
			return false, fmt.Errorf("routine synthesis admission recovered unexpected receipt state %s", task.Selection.ReservationState)
		}
		return true, nil
	}
	return false, nil
}

func synthesisTemplateRevisionForCommit(ctx context.Context, host *Host, selection *store.Selection, checkout string) (string, error) {
	if selection == nil {
		return "", errors.New("routine synthesis admission lost its selection evidence")
	}
	probe := protocol.Request{Cwd: checkout}
	if savedAccount := attemptField(selection.AdmissionAttempt, "account"); savedAccount != "" {
		probe.AccountEvidence = strings.Split(savedAccount, ",")
	}
	if err := host.bindPrivateCommand(ctx, &probe, selection); err != nil {
		return "", err
	}
	revision := probe.CurrentRevision
	if revision == "" {
		revision = attemptField(selection.AdmissionAttempt, "template_revision")
	}
	if revision == "" {
		revision = selection.TemplateRevision
	}
	if frozen := attemptField(selection.AdmissionAttempt, "template_revision"); frozen != "" && revision != frozen {
		return "", errors.New("admitted synthesis template revision changed before dispatch")
	}
	if revision == "" {
		return "", errors.New("admitted synthesis template revision is unavailable")
	}
	return revision, nil
}

func (s hostRoutineSynthesizer) claimLiveRoutineSynthesisAdmission(ctx context.Context, request routineexec.SynthesisRequest, task store.WorkTask, attemptID int64) (store.WorkTask, error) {
	selection := task.Selection
	if selection == nil {
		return task, errors.New("routine synthesis admission lost its selection evidence")
	}
	frozen := frozenAttempt(selection.AdmissionAttempt)
	checkout := request.Checkout
	if frozen.Checkout != "" {
		checkout = frozen.Checkout
	}
	root, err := comparableCheckout(checkout)
	if err != nil {
		return task, err
	}
	claim := strconv.FormatInt(attemptID, 10)
	req := routineSynthesisAdmissionProtocolRequest(request)
	if err = s.host.holdDispatchReceipt(ctx, req, task, root, claim); err != nil {
		return task, err
	}
	fresh, err := s.host.store.InspectTask(ctx, request.Space, request.TaskID, s.host.currentTime().UnixMilli())
	if err != nil {
		return task, err
	}
	if fresh.Selection == nil || fresh.Selection.ReservationID != selection.ReservationID || fresh.Selection.ReservationState != admission.Uncertain {
		return fresh, errors.New("routine synthesis admission claim was not recorded")
	}
	revision, err := synthesisTemplateRevisionForCommit(ctx, s.host, fresh.Selection, root)
	if err != nil {
		return fresh, err
	}
	if err = s.host.claimReserved(ctx, request.Space, fresh, root, revision, claim); err != nil {
		return fresh, err
	}
	fresh, err = s.host.store.InspectTask(ctx, request.Space, request.TaskID, s.host.currentTime().UnixMilli())
	if err != nil {
		return fresh, err
	}
	if fresh.Selection == nil || fresh.Selection.ReservationID != selection.ReservationID || fresh.Selection.ReservationState != admission.Active {
		return fresh, errors.New("routine synthesis admission commit was not recorded")
	}
	return fresh, nil
}

func (s hostRoutineSynthesizer) settleRoutineSynthesisAdmission(ctx context.Context, request routineexec.SynthesisRequest, attemptID int64, evidence string) error {
	if evidence != admission.Settled && evidence != admission.Failed {
		return errors.New("routine synthesis admission settlement needs explicit evidence")
	}
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	claim := strconv.FormatInt(attemptID, 10)
	task, err := s.host.store.InspectTask(settleCtx, request.Space, request.TaskID, s.host.currentTime().UnixMilli())
	if err != nil {
		return err
	}
	selection := task.Selection
	if selection == nil || selection.ReservationID == "" {
		return errors.New("routine synthesis admission settlement lost its reservation")
	}
	if selection.ReservationState == evidence {
		return nil
	}
	if selection.ReservationState != admission.Active {
		return fmt.Errorf("routine synthesis admission settlement found unexpected receipt state %s", selection.ReservationState)
	}
	frozen := frozenAttempt(selection.AdmissionAttempt)
	checkout := request.Checkout
	if frozen.Checkout != "" {
		checkout = frozen.Checkout
	}
	root, err := comparableCheckout(checkout)
	if err != nil {
		return err
	}
	namespace := selection.Coordination
	if frozen.Namespace != "" {
		namespace = frozen.Namespace
	}
	policy := selection.PolicyPath
	if frozen.PolicyPath != "" {
		policy = frozen.PolicyPath
	}
	receipts, _, err := s.host.reservationView(settleCtx, policy, namespace, root, selection.ReservationID, attemptField(selection.AdmissionAttempt, "assignment"))
	if err != nil {
		return err
	}
	var matched *admission.Receipt
	for index := range receipts {
		receipt := receipts[index]
		if receipt.ID != selection.ReservationID || !dispatchReceiptAgrees(receipt, task, root, namespace) {
			continue
		}
		if receipt.State == evidence && receipt.DispatchClaim == claim {
			return s.host.confirmOwnedReceipt(settleCtx, request.Space, task.ID, selection.ID, receipt.ID, receipt.State, receipt)
		}
		if receipt.State != admission.Active || receipt.DispatchClaim != claim {
			continue
		}
		if matched != nil {
			return errors.New("routine synthesis admission settlement is not unique")
		}
		matched = &receipts[index]
	}
	if matched == nil {
		return errors.New("routine synthesis admission settlement could not prove the active claimed receipt")
	}
	args := []string{"reconcile", "--coordination-dir", namespace, "--reservation-id", matched.ID, "--evidence", evidence, "--expect-assignment-id", matched.Assignment, "--expect-role", matched.Role, "--expect-template", matched.Template, "--expect-task-id", matched.TaskKey, "--expect-dispatch-id", claim}
	effect := store.AdmissionEffect{Operation: "reconcile", Reservation: matched.ID, Assignment: matched.Assignment, Namespace: namespace, Checkout: matched.Checkout, Task: matched.TaskKey, Role: matched.Role, Template: matched.Template, PolicyRevision: matched.PolicyRevision, TemplateRevision: matched.TemplateRevision, Expected: evidence, Claim: claim}
	effectID, err := s.host.store.BeginAdmissionEffect(settleCtx, request.Space, task.ID, selection.ID, selection.ReservationID, effect)
	if err != nil {
		return err
	}
	envelope, err := s.host.routesOf().Invoke(settleCtx, s.host.helperCheckout, root, 5*time.Second, args)
	if refusal := refusalDiagnostic(envelope); err == nil && refusal != "" && !containsDiagnostic(envelope, "reservation-effect-uncertain-reconcile-required") {
		if clearErr := s.host.store.EndAdmissionEffect(settleCtx, request.Space, task.ID, selection.ID, selection.ReservationID, effectID); clearErr != nil {
			return clearErr
		}
		return errors.New(refusal)
	}
	if err != nil || envelope.State != "completed" {
		return errors.New("routine synthesis admission settlement is uncertain and must be reconciled")
	}
	id, state, returnedClaim := readReservation(envelope.Output)
	if id != matched.ID || state != evidence || returnedClaim != claim {
		return errors.New("routine synthesis admission settlement is uncertain and must be reconciled")
	}
	if err = s.host.store.NoteReservation(settleCtx, request.Space, task.ID, selection.ID, id, state); err != nil {
		return err
	}
	return s.host.store.EndAdmissionEffect(settleCtx, request.Space, task.ID, selection.ID, selection.ReservationID, effectID)
}

func synthesisAdmissionLiveWait(err error) error {
	return &routineexec.AdmissionWaitError{Class: store.RoutineRecoveryAdmissionWait, Reason: "live synthesis admission is unavailable: " + err.Error()}
}

func (s hostRoutineSynthesizer) validateLiveRoutineSynthesisAdmission(ctx context.Context, request routineexec.SynthesisRequest) (store.WorkTask, error) {
	task, err := s.host.store.InspectTask(ctx, request.Space, request.TaskID, s.host.currentTime().UnixMilli())
	if err != nil {
		return task, synthesisAdmissionLiveWait(err)
	}
	selection := task.Selection
	if selection == nil || selection.ReservationID == "" || selection.ReservationState != admission.Reserved {
		return task, synthesisAdmissionLiveWait(errors.New("the persisted synthesis reservation is not currently reserved"))
	}
	if attemptField(selection.AdmissionAttempt, "pending_effect") != "" || hasAdmissionEffects(selection.AdmissionAttempt) {
		return task, synthesisAdmissionLiveWait(errors.New("the synthesis reservation has unreconciled admission effects"))
	}
	frozen := frozenAttempt(selection.AdmissionAttempt)
	checkout := request.Checkout
	if frozen.Checkout != "" {
		checkout = frozen.Checkout
	}
	root, err := comparableCheckout(checkout)
	if err != nil {
		return task, synthesisAdmissionLiveWait(err)
	}
	if frozen.Checkout != "" && root != frozen.Checkout {
		return task, synthesisAdmissionLiveWait(errors.New("the synthesis checkout does not match the frozen admission scope"))
	}
	namespace := selection.Coordination
	if frozen.Namespace != "" {
		namespace = frozen.Namespace
	}
	if namespace == "" {
		return task, synthesisAdmissionLiveWait(errors.New("the synthesis reservation has no coordination namespace"))
	}
	policy := selection.PolicyPath
	if frozen.PolicyPath != "" {
		policy = frozen.PolicyPath
	}
	receipts, _, err := s.host.reservationView(ctx, policy, namespace, root, selection.ReservationID, attemptField(selection.AdmissionAttempt, "assignment"))
	if err != nil {
		return task, synthesisAdmissionLiveWait(err)
	}
	matched := 0
	for _, receipt := range receipts {
		if receipt.ID == selection.ReservationID && receipt.State == admission.Reserved && dispatchReceiptAgrees(receipt, task, root, namespace) {
			matched++
		}
	}
	if matched != 1 {
		return task, synthesisAdmissionLiveWait(errors.New("the matching live synthesis reservation receipt is missing, terminal, or uncertain"))
	}
	return task, nil
}

func (s hostRoutineSynthesizer) releaseRoutineSynthesisAdmission(ctx context.Context, req protocol.Request) error {
	if req.Admission != "reserve" {
		return errors.New("routine synthesis admission release requires a reservation request")
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	req.Admission = "release"
	_, err := s.host.admitWorker(releaseCtx, req, s.host.currentTime().UnixMilli())
	if err != nil {
		return fmt.Errorf("routine synthesis admission release did not confirm: %w", err)
	}
	return nil
}

func routineSynthesisAdmissionError(err error, task store.WorkTask) error {
	text := err.Error()
	if task.Selection != nil {
		text += "\n" + task.Selection.Text + "\n" + strings.Join(task.Selection.Reasons, "\n") + "\n" + string(task.Selection.Exclusions)
	}
	lower := strings.ToLower(text)
	for _, marker := range []string{"quota-exhausted", "shared-pool-exhausted-no-reset", "quota-unknown-denied", "allowance-unknown-denied"} {
		if strings.Contains(lower, marker) {
			return &routineexec.AdmissionWaitError{Class: store.RoutineRecoveryQuotaWait, Reason: "qualified synthesis account quota is unavailable: " + text}
		}
	}
	for _, marker := range []string{"total-limit-full", "pool-limit-full", "repository-limit-full", "checkout-limit-full", "checkout-writer-active", "template occupancy is full", "a live or uncertain reservation already holds", "concurrency-full", "concurrency-unknown"} {
		if strings.Contains(lower, marker) {
			return &routineexec.AdmissionWaitError{Class: store.RoutineRecoveryAdmissionWait, Reason: "shared synthesis admission is unavailable: " + text}
		}
	}
	if strings.Contains(lower, "admission effect is uncertain") || strings.Contains(lower, "admission recovery is not unique") {
		return &routineexec.AdmissionWaitError{Class: store.RoutineRecoveryAdmissionWait, Reason: "shared synthesis admission evidence is uncertain: " + text}
	}
	return err
}
