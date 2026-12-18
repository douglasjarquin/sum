package host

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
