package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
)

type Selection struct {
	ID                int64           `json:"id"`
	Role              string          `json:"role"`
	State             string          `json:"state"`
	Source            string          `json:"source,omitempty"`
	Template          string          `json:"template,omitempty"`
	RequestedPin      string          `json:"requested_pin,omitempty"`
	Harness           string          `json:"harness,omitempty"`
	Preference        string          `json:"preference,omitempty"`
	Reasons           []string        `json:"reasons"`
	Exclusions        json.RawMessage `json:"exclusions,omitempty"`
	Remainder         json.RawMessage `json:"remainder,omitempty"`
	Spend             string          `json:"spend,omitempty"`
	Grant             string          `json:"grant,omitempty"`
	Review            string          `json:"review,omitempty"`
	PolicyRevision    string          `json:"policy_revision,omitempty"`
	TemplateRevision  string          `json:"template_revision,omitempty"`
	PolicyPath        string          `json:"policy_path,omitempty"`
	PoolKeys          json.RawMessage `json:"pool_keys,omitempty"`
	Limits            json.RawMessage `json:"limits,omitempty"`
	Launch            json.RawMessage `json:"launch,omitempty"`
	PreferenceApplied bool            `json:"preference_applied,omitempty"`
	AdmissionAttempt  string          `json:"admission_attempt,omitempty"`
	HelperState       string          `json:"helper_state"`
	Coordination      string          `json:"coordination,omitempty"`
	ReservationID     string          `json:"reservation_id,omitempty"`
	ReservationState  string          `json:"reservation_state,omitempty"`
	Text              string          `json:"text"`
}

func (s *Store) SaveSelection(ctx context.Context, space string, taskID int64, selection Selection) (Selection, error) {
	if selection.Role == "" || selection.HelperState == "" || selection.Text == "" {
		return Selection{}, errors.New("selection role, helper state and reason are required")
	}
	reasons, err := json.Marshal(selection.Reasons)
	if err != nil {
		return Selection{}, err
	}
	if len(selection.Exclusions) == 0 {
		selection.Exclusions = []byte("[]")
	}
	if len(selection.Remainder) == 0 {
		selection.Remainder = []byte("[]")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Selection{}, err
	}
	defer tx.Rollback()
	if _, err = readTask(ctx, tx, space, taskID, 0); err != nil {
		return Selection{}, err
	}
	var previousSelectionID int64
	var previousID, previousState, previousCoordination, previousRole, previousTemplate, previousAttempt string
	err = tx.QueryRowContext(ctx, `SELECT work_selections.id, reservation_id, reservation_state, coordination, role, template, admission_attempt FROM work_selections JOIN work_selection_latest ON work_selection_latest.selection_id=work_selections.id WHERE work_selection_latest.task_id=?`, taskID).Scan(&previousSelectionID, &previousID, &previousState, &previousCoordination, &previousRole, &previousTemplate, &previousAttempt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Selection{}, err
	}
	if err == nil && (previousState == "reserved" || previousState == "active" || previousState == "uncertain") {
		if selection.Coordination != "" && previousCoordination != "" && selection.Coordination != previousCoordination {
			return Selection{}, errors.New("settle the reservation before changing its namespace")
		}
		if selection.Role != previousRole || (selection.Template != "" && previousTemplate != "" && selection.Template != previousTemplate) {
			return Selection{}, errors.New("settle the reservation before changing its scope")
		}
		var incoming struct {
			ReservationID string `json:"reservation_id"`
		}
		_ = json.Unmarshal([]byte(selection.AdmissionAttempt), &incoming)
		incomingReservation := incoming.ReservationID
		if incomingReservation == "" || incomingReservation != previousID {
			return Selection{}, errors.New("settle the reservation before selecting again")
		}
	}
	applied := 0
	if selection.PreferenceApplied {
		applied = 1
	}
	if len(selection.PoolKeys) == 0 {
		selection.PoolKeys = []byte("[]")
	}
	if len(selection.Limits) == 0 {
		selection.Limits = []byte("{}")
	}
	if len(selection.Launch) == 0 {
		selection.Launch = []byte("{}")
	}
	if err = refuseConflictingEnrollment(ctx, tx, selection.Coordination, selection.AdmissionAttempt); err != nil {
		return Selection{}, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO work_selections(task_id,role,state,source,template,requested_pin,harness,preference,reasons_json,exclusions_json,remainder_json,spend,grant_source,review,policy_revision,template_revision,policy_path,pool_keys_json,limits_json,launch_json,preference_applied,admission_attempt,helper_state,coordination,reservation_id,reservation_state,reason_text) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		taskID, selection.Role, selection.State, selection.Source, selection.Template, selection.RequestedPin, selection.Harness, selection.Preference, string(reasons), string(selection.Exclusions), string(selection.Remainder), selection.Spend, selection.Grant, selection.Review, selection.PolicyRevision, selection.TemplateRevision, selection.PolicyPath, string(selection.PoolKeys), string(selection.Limits), string(selection.Launch), applied, selection.AdmissionAttempt, selection.HelperState, selection.Coordination, selection.ReservationID, selection.ReservationState, selection.Text)
	if err != nil {
		return Selection{}, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return Selection{}, err
	}
	holding := previousState == "reserved" || previousState == "active" || previousState == "uncertain"
	if holding {
		selection.ReservationID = ""
		selection.ReservationState = ""
		if _, err = tx.ExecContext(ctx, `UPDATE work_selections SET reservation_id='', reservation_state='' WHERE id=? AND task_id=?`, id, taskID); err != nil {
			return Selection{}, err
		}
	}
	if !holding {
		if _, err = tx.ExecContext(ctx, `INSERT INTO work_selection_latest(task_id, selection_id) VALUES(?,?) ON CONFLICT(task_id) DO UPDATE SET selection_id=excluded.selection_id`, taskID, id); err != nil {
			return Selection{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Selection{}, err
	}
	selection.ID = id
	return selection, nil
}

func (s *Store) EnrolledCoordination(ctx context.Context, checkout string) (string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT coordination, admission_attempt FROM work_selections WHERE coordination != ''`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	found := ""
	for rows.Next() {
		var coordination, attempt string
		if err = rows.Scan(&coordination, &attempt); err != nil {
			return "", err
		}
		var saved struct {
			Checkout string `json:"checkout"`
		}
		if json.Unmarshal([]byte(attempt), &saved) != nil || saved.Checkout == "" || !sameCheckoutPath(saved.Checkout, checkout) {
			continue
		}
		if found != "" && found != coordination {
			return "", errors.New("admission namespace does not match the saved reservation")
		}
		found = coordination
	}
	return found, rows.Err()
}

func pendingCheckout(attempt, checkout string) (bool, error) {
	if attempt == "" {
		return false, nil
	}
	fields := map[string]string{}
	if json.Unmarshal([]byte(attempt), &fields) != nil {
		return false, errors.New("admission journal is unreadable")
	}
	if fields["pending_effect"] != "" {
		if fields["checkout"] == "" {
			return false, errors.New("pending admission effect has no checkout")
		}
		if sameCheckoutPath(fields["checkout"], checkout) {
			return true, nil
		}
	}
	for key, value := range fields {
		if !strings.HasPrefix(key, "effect:") {
			continue
		}
		var effect AdmissionEffect
		if json.Unmarshal([]byte(value), &effect) != nil || effect.Checkout == "" {
			return false, errors.New("admission effect is unreadable")
		}
		if sameCheckoutPath(effect.Checkout, checkout) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) CheckoutHolding(ctx context.Context, checkout string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT admission_attempt, reservation_state FROM work_selections`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var attempt, state string
		if err = rows.Scan(&attempt, &state); err != nil {
			return false, err
		}
		pending, pendingErr := pendingCheckout(attempt, checkout)
		if pendingErr != nil || pending {
			return pending, pendingErr
		}
		if state != "reserved" && state != "active" && state != "uncertain" {
			continue
		}
		var saved struct {
			Checkout string `json:"checkout"`
		}
		if json.Unmarshal([]byte(attempt), &saved) != nil || !sameCheckoutPath(saved.Checkout, checkout) {
			continue
		}
		return true, nil
	}
	if err = rows.Err(); err != nil {
		return false, err
	}
	return s.UnresolvedWriter(ctx, checkout)
}

func (s *Store) ForeignHold(ctx context.Context, checkout, exceptReservation string, exceptIntent int64) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT reservation_id, admission_attempt, reservation_state FROM work_selections`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var reservationID, attempt, state string
		if err = rows.Scan(&reservationID, &attempt, &state); err != nil {
			return false, err
		}
		pending, pendingErr := pendingCheckout(attempt, checkout)
		if pendingErr != nil || pending {
			return pending, pendingErr
		}
		if state != "reserved" && state != "active" && state != "uncertain" {
			continue
		}
		if exceptReservation != "" && reservationID == exceptReservation {
			continue
		}
		var saved struct {
			Checkout string `json:"checkout"`
		}
		if json.Unmarshal([]byte(attempt), &saved) != nil || !sameCheckoutPath(saved.Checkout, checkout) {
			continue
		}
		return true, nil
	}
	if err = rows.Err(); err != nil {
		return false, err
	}
	intentRows, err := s.db.QueryContext(ctx, `SELECT id, cwd, state, outcome FROM work_intents`)
	if err != nil {
		return false, err
	}
	defer intentRows.Close()
	for intentRows.Next() {
		var id int64
		var cwd, state, outcome string
		if err = intentRows.Scan(&id, &cwd, &state, &outcome); err != nil {
			return false, err
		}
		if id == exceptIntent {
			continue
		}
		if unresolvedIntent(state, outcome) && pathWithin(cwd, checkout) {
			return true, nil
		}
	}
	return false, intentRows.Err()
}

func (s *Store) UnresolvedWriter(ctx context.Context, checkout string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT cwd, state, outcome FROM work_intents`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cwd, state, outcome string
		if err = rows.Scan(&cwd, &state, &outcome); err != nil {
			return false, err
		}
		if unresolvedIntent(state, outcome) && pathWithin(cwd, checkout) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func unresolvedIntent(state, outcome string) bool {
	switch state {
	case "dispatching", "ambiguous":
		return true
	case "started":
		return outcome != "finished" && outcome != "nonstart" && outcome != "lost"
	default:
		return false
	}
}

func pathWithin(cwd, checkout string) bool {
	if cwd == "" || checkout == "" {
		return false
	}
	cwd = canonicalCheckoutPath(cwd)
	checkout = canonicalCheckoutPath(checkout)
	if cwd == "" || checkout == "" || cwd == "." || checkout == "." {
		return false
	}
	if cwd == checkout {
		return true
	}
	rel, err := filepath.Rel(checkout, cwd)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func sameCheckoutPath(left, right string) bool {
	left = canonicalCheckoutPath(left)
	right = canonicalCheckoutPath(right)
	return left != "" && right != "" && left == right
}

func canonicalCheckoutPath(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	resolved, elements := checkoutPathResolutionRoot(path)
	unresolved := make([]string, 0)
	for _, element := range elements {
		switch element {
		case "", ".":
			continue
		case "..":
			if len(unresolved) > 0 {
				unresolved = unresolved[:len(unresolved)-1]
				continue
			}
			resolved = filepath.Join(resolved, element)
			if next, err := filepath.EvalSymlinks(resolved); err == nil {
				resolved = filepath.Clean(next)
			}
		default:
			if len(unresolved) > 0 {
				unresolved = append(unresolved, element)
				continue
			}
			candidate := filepath.Join(resolved, element)
			next, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				unresolved = append(unresolved, element)
				continue
			}
			resolved = filepath.Clean(next)
		}
	}
	return joinUnresolvedCheckoutSuffix(resolved, unresolved)
}

func checkoutPathResolutionRoot(path string) (string, []string) {
	volume := filepath.VolumeName(path)
	rest := strings.TrimPrefix(path, volume)
	root := volume
	if len(rest) > 0 && checkoutPathSeparator(rest[0]) {
		root += string(filepath.Separator)
	}
	if root == "" {
		root = "."
	}
	elements := make([]string, 0)
	start := 0
	for index := 0; index <= len(rest); index++ {
		if index != len(rest) && !checkoutPathSeparator(rest[index]) {
			continue
		}
		element := rest[start:index]
		if element != "" && element != "." {
			elements = append(elements, element)
		}
		start = index + 1
	}
	return root, elements
}

func checkoutPathSeparator(char byte) bool {
	return char == '/' || (char == '\\' && filepath.Separator == '\\')
}

func joinUnresolvedCheckoutSuffix(prefix string, suffix []string) string {
	parts := append([]string{prefix}, suffix...)
	return filepath.Clean(filepath.Join(parts...))
}

func refuseConflictingEnrollment(ctx context.Context, tx *sql.Tx, coordination, attempt string) error {
	if coordination == "" {
		return nil
	}
	var saved struct {
		Checkout string `json:"checkout"`
	}
	if json.Unmarshal([]byte(attempt), &saved) != nil || saved.Checkout == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT coordination, admission_attempt FROM work_selections WHERE coordination != ''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var existing, raw string
		if err = rows.Scan(&existing, &raw); err != nil {
			return err
		}
		var prior struct {
			Checkout string `json:"checkout"`
		}
		if json.Unmarshal([]byte(raw), &prior) != nil || !sameCheckoutPath(prior.Checkout, saved.Checkout) {
			continue
		}
		if existing != coordination {
			return errors.New("admission namespace does not match the saved reservation")
		}
	}
	return rows.Err()
}

func (s *Store) NoteReservation(ctx context.Context, space string, taskID, selectionID int64, reservationID, state string) error {
	return s.NoteAdmissionAttempt(ctx, space, taskID, selectionID, reservationID, state, "", "")
}

func (s *Store) NotePendingEffect(ctx context.Context, space string, taskID, selectionID int64, reservationID string) error {
	return s.noteAttemptFlag(ctx, space, taskID, selectionID, reservationID, "pending_effect", "uncertain")
}

func (s *Store) ClearPendingEffect(ctx context.Context, space string, taskID, selectionID int64, reservationID string) error {
	return s.clearAttemptFlag(ctx, space, taskID, selectionID, reservationID, "pending_effect")
}

type AdmissionEffect struct {
	Operation        string `json:"operation"`
	Reservation      string `json:"reservation"`
	Assignment       string `json:"assignment"`
	Namespace        string `json:"namespace"`
	Checkout         string `json:"checkout"`
	Task             string `json:"task"`
	Role             string `json:"role"`
	Template         string `json:"template"`
	PolicyRevision   string `json:"policy_revision"`
	TemplateRevision string `json:"template_revision"`
	Expected         string `json:"expected"`
	Claim            string `json:"claim"`
}

func (s *Store) BeginAdmissionEffect(ctx context.Context, space string, taskID, selectionID int64, reservationID string, effect AdmissionEffect) (string, error) {
	if effect.Operation == "" || effect.Assignment == "" || effect.Namespace == "" || effect.Checkout == "" || effect.Task == "" || effect.Role == "" || effect.Expected == "" || effect.Reservation != reservationID {
		return "", errors.New("admission effect has incomplete identity")
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	key := "effect:" + hex.EncodeToString(random[:])
	value, err := json.Marshal(effect)
	if err != nil {
		return "", err
	}
	if err = s.noteAttemptFlagWithExclusivity(ctx, space, taskID, selectionID, reservationID, key, string(value), true); err != nil {
		return "", err
	}
	return key, nil
}

func (s *Store) EndAdmissionEffect(ctx context.Context, space string, taskID, selectionID int64, reservationID, key string) error {
	if !strings.HasPrefix(key, "effect:") || len(key) != len("effect:")+32 {
		return errors.New("invalid admission effect identity")
	}
	return s.clearAttemptFlag(ctx, space, taskID, selectionID, reservationID, key)
}

func (s *Store) MatchAdmissionEvidence(ctx context.Context, space string, taskID, selectionID int64, evidence AdmissionEffect) (bool, error) {
	if evidence.Reservation == "" || evidence.Assignment == "" || evidence.Namespace == "" || evidence.Checkout == "" || evidence.Task == "" || evidence.Role == "" || evidence.Expected == "" {
		return false, errors.New("admission evidence has incomplete identity")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = readTask(ctx, tx, space, taskID, 0); err != nil {
		return false, err
	}
	var attempt string
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(admission_attempt,'') FROM work_selections WHERE id=? AND task_id=?`, selectionID, taskID).Scan(&attempt); err != nil {
		return false, err
	}
	fields := map[string]string{}
	if attempt != "" && json.Unmarshal([]byte(attempt), &fields) != nil {
		return false, errors.New("admission journal is unreadable")
	}
	matched := ""
	for key, value := range fields {
		if !strings.HasPrefix(key, "effect:") {
			continue
		}
		var pending AdmissionEffect
		if json.Unmarshal([]byte(value), &pending) != nil {
			return false, errors.New("admission effect is unreadable")
		}
		if (evidence.Operation == "" || pending.Operation == evidence.Operation) && (pending.Reservation == "" || pending.Reservation == evidence.Reservation) && pending.Assignment == evidence.Assignment && pending.Namespace == evidence.Namespace && sameCheckoutPath(pending.Checkout, evidence.Checkout) && pending.Task == evidence.Task && pending.Role == evidence.Role && pending.Template == evidence.Template && pending.PolicyRevision == evidence.PolicyRevision && pending.TemplateRevision == evidence.TemplateRevision && pending.Expected == evidence.Expected && pending.Claim == evidence.Claim {
			if matched != "" {
				return false, errors.New("admission evidence matches more than one operation")
			}
			matched = key
		}
	}
	if matched == "" {
		return false, nil
	}
	delete(fields, matched)
	encoded, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE work_selections SET admission_attempt=? WHERE id=? AND task_id=?`, string(encoded), selectionID, taskID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return false, errors.New("admission evidence was not recorded")
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) noteAttemptFlag(ctx context.Context, space string, taskID, selectionID int64, reservationID, key, value string) error {
	return s.noteAttemptFlagWithExclusivity(ctx, space, taskID, selectionID, reservationID, key, value, false)
}

func (s *Store) noteAttemptFlagWithExclusivity(ctx context.Context, space string, taskID, selectionID int64, reservationID, key, value string, exclusive bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = readTask(ctx, tx, space, taskID, 0); err != nil {
		return err
	}
	var current, attempt string
	var id int64
	if reservationID != "" {
		err = tx.QueryRowContext(ctx, `SELECT id,reservation_state,COALESCE(admission_attempt,'') FROM work_selections WHERE task_id=? AND reservation_id=? AND (?<=0 OR id=?)`, taskID, reservationID, selectionID, selectionID).Scan(&id, &current, &attempt)
	} else if selectionID > 0 {
		err = tx.QueryRowContext(ctx, `SELECT id,reservation_state,COALESCE(admission_attempt,'') FROM work_selections WHERE id=? AND task_id=?`, selectionID, taskID).Scan(&id, &current, &attempt)
	} else {
		return errors.New("admission note was not written")
	}
	if err != nil {
		return err
	}
	fields := map[string]string{}
	if attempt != "" && json.Unmarshal([]byte(attempt), &fields) != nil {
		return errors.New("admission note was not written")
	}
	if strings.HasPrefix(key, "effect:") && fields[key] != "" {
		return errors.New("admission effect identity already exists")
	}
	if exclusive {
		for existing, pending := range fields {
			if strings.HasPrefix(existing, "effect:") || (existing == "pending_effect" && pending != "") {
				return errors.New("admission effect is uncertain and must be reconciled")
			}
		}
	}
	fields[key] = value
	encoded, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE work_selections SET admission_attempt=? WHERE id=? AND task_id=?`, string(encoded), id, taskID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("admission note was not written")
	}
	if (key == "pending_effect" || strings.HasPrefix(key, "effect:")) && !terminalSelectionState(current) {
		if _, err = tx.ExecContext(ctx, `UPDATE work_selections SET reservation_state='uncertain' WHERE id=? AND task_id=? AND reservation_state NOT IN ('failed','released','settled')`, id, taskID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) clearAttemptFlag(ctx context.Context, space string, taskID, selectionID int64, reservationID, key string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = readTask(ctx, tx, space, taskID, 0); err != nil {
		return err
	}
	var attempt string
	var id int64
	if reservationID != "" {
		err = tx.QueryRowContext(ctx, `SELECT id,COALESCE(admission_attempt,'') FROM work_selections WHERE task_id=? AND reservation_id=? AND (?<=0 OR id=?)`, taskID, reservationID, selectionID, selectionID).Scan(&id, &attempt)
	} else if selectionID > 0 {
		err = tx.QueryRowContext(ctx, `SELECT id,COALESCE(admission_attempt,'') FROM work_selections WHERE id=? AND task_id=?`, selectionID, taskID).Scan(&id, &attempt)
	} else {
		return errors.New("admission note was not written")
	}
	if err != nil {
		return err
	}
	fields := map[string]string{}
	if attempt != "" && json.Unmarshal([]byte(attempt), &fields) != nil {
		return errors.New("admission note was not written")
	}
	delete(fields, key)
	encoded, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE work_selections SET admission_attempt=? WHERE id=? AND task_id=?`, string(encoded), id, taskID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("admission note was not written")
	}
	return tx.Commit()
}

func (s *Store) NoteUncertainIfOpen(ctx context.Context, space string, taskID, selectionID int64, reservationID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = readTask(ctx, tx, space, taskID, 0); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE work_selections SET reservation_state='uncertain' WHERE task_id=? AND reservation_id=? AND (?<=0 OR id=?) AND reservation_state NOT IN ('failed','released','settled')`, taskID, reservationID, selectionID, selectionID)
	if err != nil {
		return err
	}
	if _, err = result.RowsAffected(); err != nil {
		return err
	}
	return tx.Commit()
}

func terminalSelectionState(state string) bool {
	return state == "failed" || state == "released" || state == "settled"
}

func selectionIsTerminal(ctx context.Context, tx *sql.Tx, taskID, selectionID int64, reservationID string) (bool, error) {
	var current string
	var err error
	if reservationID != "" {
		err = tx.QueryRowContext(ctx, `SELECT reservation_state FROM work_selections WHERE task_id=? AND reservation_id=?`, taskID, reservationID).Scan(&current)
	} else if selectionID > 0 {
		err = tx.QueryRowContext(ctx, `SELECT reservation_state FROM work_selections WHERE id=? AND task_id=?`, selectionID, taskID).Scan(&current)
	} else {
		return false, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return terminalSelectionState(current), nil
}

func (s *Store) NoteAdmissionAttempt(ctx context.Context, space string, taskID, selectionID int64, reservationID, state, attempt, coordination string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = readTask(ctx, tx, space, taskID, 0); err != nil {
		return err
	}
	if err = refuseConflictingEnrollment(ctx, tx, coordination, attempt); err != nil {
		return err
	}
	if attempt != "" && selectionID > 0 {
		var previous string
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(admission_attempt,'') FROM work_selections WHERE id=? AND task_id=?`, selectionID, taskID).Scan(&previous); err != nil {
			return err
		}
		current, next := map[string]string{}, map[string]string{}
		if (previous != "" && json.Unmarshal([]byte(previous), &current) != nil) || json.Unmarshal([]byte(attempt), &next) != nil {
			return errors.New("admission journal was not written")
		}
		for key := range next {
			if key == "pending_effect" || strings.HasPrefix(key, "effect:") {
				delete(next, key)
			}
		}
		for key, value := range current {
			if key == "pending_effect" || strings.HasPrefix(key, "effect:") {
				next[key] = value
			}
		}
		encoded, err := json.Marshal(next)
		if err != nil {
			return err
		}
		attempt = string(encoded)
	}
	if !terminalSelectionState(state) {
		terminal, err := selectionIsTerminal(ctx, tx, taskID, selectionID, reservationID)
		if err != nil {
			return err
		}
		if terminal {
			if attempt != "" {
				return errors.New("admission journal was not written")
			}
			return errors.New("admission note was not written")
		}
	}
	if reservationID != "" {
		result, err := tx.ExecContext(ctx, `UPDATE work_selections SET reservation_state=?, admission_attempt=CASE WHEN ?='' THEN admission_attempt ELSE ? END, coordination=CASE WHEN ?='' THEN coordination ELSE ? END WHERE task_id=? AND reservation_id=?`, state, attempt, attempt, coordination, coordination, taskID, reservationID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 1 {
			return tx.Commit()
		}
		if count > 1 || selectionID <= 0 {
			return errors.New("selection not found")
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE work_selections SET reservation_id=?, reservation_state=?, admission_attempt=CASE WHEN ?='' THEN admission_attempt ELSE ? END, coordination=CASE WHEN ?='' THEN coordination ELSE ? END WHERE id=? AND task_id=? AND (reservation_id='' OR reservation_id=?)`, reservationID, state, attempt, attempt, coordination, coordination, selectionID, taskID, reservationID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("selection not found")
	}
	return tx.Commit()
}

func attemptOperation(raw string) string {
	var attempt struct {
		Operation string `json:"operation"`
	}
	if json.Unmarshal([]byte(raw), &attempt) != nil {
		return ""
	}
	return attempt.Operation
}

func (s *Store) SelectionByReservation(ctx context.Context, taskID int64, reservationID string) (*Selection, error) {
	if reservationID == "" {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var selection Selection
	var reasons, exclusions, remainder string
	var applied int
	var poolKeys, limits, launch string
	err = tx.QueryRowContext(ctx, `SELECT id,role,state,source,template,requested_pin,harness,preference,reasons_json,exclusions_json,remainder_json,spend,grant_source,review,policy_revision,template_revision,policy_path,pool_keys_json,limits_json,launch_json,preference_applied,admission_attempt,helper_state,coordination,reservation_id,reservation_state,reason_text FROM work_selections WHERE task_id=? AND reservation_id=?`, taskID, reservationID).Scan(
		&selection.ID, &selection.Role, &selection.State, &selection.Source, &selection.Template, &selection.RequestedPin, &selection.Harness, &selection.Preference, &reasons, &exclusions, &remainder, &selection.Spend, &selection.Grant, &selection.Review, &selection.PolicyRevision, &selection.TemplateRevision, &selection.PolicyPath, &poolKeys, &limits, &launch, &applied, &selection.AdmissionAttempt, &selection.HelperState, &selection.Coordination, &selection.ReservationID, &selection.ReservationState, &selection.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(reasons), &selection.Reasons); err != nil {
		return nil, err
	}
	selection.Exclusions = json.RawMessage(exclusions)
	selection.Remainder = json.RawMessage(remainder)
	selection.PoolKeys = json.RawMessage(poolKeys)
	selection.Limits = json.RawMessage(limits)
	selection.Launch = json.RawMessage(launch)
	selection.PreferenceApplied = applied == 1
	return &selection, nil
}

func loadSelection(ctx context.Context, tx *sql.Tx, taskID int64) (*Selection, error) {
	var selection Selection
	var reasons, exclusions, remainder string
	var applied int
	var poolKeys, limits, launch string
	err := tx.QueryRowContext(ctx, `SELECT work_selections.id,role,state,source,template,requested_pin,harness,preference,reasons_json,exclusions_json,remainder_json,spend,grant_source,review,policy_revision,template_revision,policy_path,pool_keys_json,limits_json,launch_json,preference_applied,admission_attempt,helper_state,coordination,reservation_id,reservation_state,reason_text FROM work_selections JOIN work_selection_latest ON work_selection_latest.selection_id=work_selections.id WHERE work_selection_latest.task_id=?`, taskID).Scan(
		&selection.ID, &selection.Role, &selection.State, &selection.Source, &selection.Template, &selection.RequestedPin, &selection.Harness, &selection.Preference, &reasons, &exclusions, &remainder, &selection.Spend, &selection.Grant, &selection.Review, &selection.PolicyRevision, &selection.TemplateRevision, &selection.PolicyPath, &poolKeys, &limits, &launch, &applied, &selection.AdmissionAttempt, &selection.HelperState, &selection.Coordination, &selection.ReservationID, &selection.ReservationState, &selection.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(reasons), &selection.Reasons); err != nil {
		return nil, err
	}
	selection.Exclusions = json.RawMessage(exclusions)
	selection.Remainder = json.RawMessage(remainder)
	selection.PoolKeys = json.RawMessage(poolKeys)
	selection.Limits = json.RawMessage(limits)
	selection.Launch = json.RawMessage(launch)
	selection.PreferenceApplied = applied == 1
	return &selection, nil
}
