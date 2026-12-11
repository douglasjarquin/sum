package route

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Selection is the inspectable result of one helper decision.
// Ranking stays in the helper. This record does not grant spend permission.
type Selection struct {
	State             string             `json:"state"`
	Source            string             `json:"source,omitempty"`
	Template          string             `json:"template,omitempty"`
	RequestedPin      string             `json:"requested_pin,omitempty"`
	Harness           string             `json:"harness,omitempty"`
	Role              string             `json:"role,omitempty"`
	Preference        string             `json:"preference,omitempty"`
	Reasons           []string           `json:"reasons"`
	Exclusions        []Exclusion        `json:"exclusions"`
	Remainder         []RemainderContext `json:"remainder"`
	Spend             string             `json:"spend,omitempty"`
	Grant             string             `json:"grant,omitempty"`
	Review            string             `json:"review,omitempty"`
	PolicyRevision    string             `json:"policy_revision,omitempty"`
	TemplateRevision  string             `json:"template_revision,omitempty"`
	PreferenceApplied bool               `json:"preference_applied,omitempty"`
	PoolKeys          []string           `json:"pool_keys,omitempty"`
	Limits            json.RawMessage    `json:"limits,omitempty"`
	Launch            json.RawMessage    `json:"launch,omitempty"`
	Decision          json.RawMessage    `json:"decision,omitempty"`
	Allowance         *AllowanceView     `json:"allowance,omitempty"`
}

// AllowanceView is the selector's allowance assessment.
// Freshness and a zero remaining value stay separate. A missing field is unknown.
type AllowanceView struct {
	Template      string   `json:"template,omitempty"`
	Status        string   `json:"status"`
	Value         string   `json:"value"`
	PoolKeys      []string `json:"pool_keys,omitempty"`
	Account       string   `json:"account_binding,omitempty"`
	Source        string   `json:"source_context,omitempty"`
	Remaining     *float64 `json:"remaining,omitempty"`
	Unit          string   `json:"unit,omitempty"`
	CurrentZero   bool     `json:"current_zero,omitempty"`
	Applicability string   `json:"applicability,omitempty"`
	Unknowns      []string `json:"unknowns,omitempty"`
}

type Exclusion struct {
	Template string   `json:"template"`
	Reasons  []string `json:"reasons"`
}

// RemainderContext keeps producer classes and explicit unknowns.
// A missing field is unknown, not zero and not unlimited.
type RemainderContext struct {
	File             string   `json:"file"`
	Schema           string   `json:"schema,omitempty"`
	Outcome          string   `json:"outcome"`
	Value            string   `json:"value,omitempty"`
	Remaining        string   `json:"remaining,omitempty"`
	Unit             string   `json:"unit,omitempty"`
	Applicability    string   `json:"applicability,omitempty"`
	CurrentZero      bool     `json:"current_zero,omitempty"`
	RemainingUnknown bool     `json:"remaining_unknown,omitempty"`
	Account          string   `json:"account_binding,omitempty"`
	Source           string   `json:"source_context,omitempty"`
	Freshness        []string `json:"freshness,omitempty"`
	Unknowns         []string `json:"unknowns,omitempty"`
	Exhausted        bool     `json:"exhausted,omitempty"`
	Incompatible     bool     `json:"incompatible,omitempty"`
}

func AcceptDecision(pin, role, preference string, envelope Envelope, remainder []RemainderContext) (Selection, error) {
	selection := Selection{State: envelope.State, Role: role, Preference: preference, Reasons: []string{}, Remainder: remainder}
	if !KnownPreference(preference) {
		return selection, errors.New("unknown allowance preference")
	}
	if envelope.State != "completed" && envelope.State != "no-eligible" {
		selection.Reasons = append([]string{}, envelope.Diagnostics...)
		if len(selection.Reasons) == 0 {
			selection.Reasons = []string{envelope.State}
		}
		if pin != "" {
			selection.RequestedPin = pin
			selection.Template = pin
			if harness, ok := PreservedHarness(pin); ok {
				selection.Harness = harness
			}
		}
		return selection, nil
	}
	var decision struct {
		Schema         string          `json:"schema"`
		Outcome        string          `json:"outcome"`
		Source         string          `json:"source"`
		Template       *string         `json:"template"`
		RequestedPin   *string         `json:"requested_pin"`
		Reasons        []string        `json:"reasons"`
		PreferTemplate *string         `json:"prefer_template"`
		Launch         json.RawMessage `json:"launch"`
		Candidates     []struct {
			Template string   `json:"template"`
			Eligible bool     `json:"eligible"`
			Reasons  []string `json:"reasons"`
			Spend    *struct {
				Route                   string `json:"route"`
				PaidAuthorization       string `json:"paid_authorization"`
				SavedResetAuthorization string `json:"saved_reset_authorization"`
				PendingAction           string `json:"pending_action"`
			} `json:"spend"`
			Allowance json.RawMessage `json:"allowance"`
		} `json:"candidates"`
		Authorization *struct {
			Source           string `json:"source"`
			PolicyRevision   string `json:"policy_revision"`
			TemplateRevision string `json:"template_revision"`
			TaskScope        *struct {
				GrantID *string `json:"grant_id"`
			} `json:"task_scope"`
		} `json:"authorization"`
	}
	if err := json.Unmarshal(envelope.Output, &decision); err != nil || decision.Schema != "sum-route-decision-v1" {
		return selection, errors.New("route decision is not usable")
	}
	selection.Source = decision.Source
	if decision.Template != nil {
		selection.Template = *decision.Template
	}
	if decision.RequestedPin != nil {
		selection.RequestedPin = *decision.RequestedPin
	}
	if len(decision.Launch) > 0 && string(decision.Launch) != "null" {
		var facts struct {
			Harness string `json:"harness"`
		}
		if json.Unmarshal(decision.Launch, &facts) == nil {
			selection.Harness = facts.Harness
		}
		selection.Launch = append(json.RawMessage(nil), decision.Launch...)
	}
	selection.Reasons = append([]string{}, decision.Reasons...)
	selection.Decision = append(json.RawMessage(nil), envelope.Output...)
	if decision.Authorization != nil {
		selection.Grant = decision.Authorization.Source
		if decision.Authorization.TaskScope != nil && decision.Authorization.TaskScope.GrantID != nil && *decision.Authorization.TaskScope.GrantID != "" {
			selection.Grant = *decision.Authorization.TaskScope.GrantID
		}
		selection.PolicyRevision = decision.Authorization.PolicyRevision
		selection.TemplateRevision = decision.Authorization.TemplateRevision
	}
	for _, candidate := range decision.Candidates {
		selected := decision.Template != nil && candidate.Template == *decision.Template
		if len(candidate.Allowance) > 0 && string(candidate.Allowance) != "null" {
			view := projectAllowance(candidate.Template, candidate.Allowance)
			if selected || selection.Allowance == nil {
				selection.Allowance = view
			}
			remaining := ""
			if view.Remaining != nil {
				remaining = strconv.FormatFloat(*view.Remaining, 'f', -1, 64)
			}
			selection.Remainder = append(selection.Remainder, RemainderContext{File: candidate.Template, Outcome: view.Status, Value: view.Value, Remaining: remaining, Unit: view.Unit, Applicability: view.Applicability, CurrentZero: view.CurrentZero, RemainingUnknown: view.Remaining == nil, Account: view.Account, Source: view.Source, Unknowns: view.Unknowns})
			if selected {
				selection.PoolKeys = append([]string{}, view.PoolKeys...)
			}
		}
		if candidate.Eligible {
			if decision.Template != nil && candidate.Template == *decision.Template && candidate.Spend != nil {
				selection.Spend = candidate.Spend.Route
				if candidate.Spend.PendingAction != "" ||
					(candidate.Spend.Route == "paid" && candidate.Spend.PaidAuthorization == "denied") ||
					(candidate.Spend.Route == "saved-reset" && candidate.Spend.SavedResetAuthorization == "denied") {
					return selection, fmt.Errorf("spend boundary refused %s", candidate.Template)
				}
			}
			continue
		}
		reasons := candidate.Reasons
		if len(reasons) == 0 {
			reasons = []string{"excluded"}
		}
		selection.Exclusions = append(selection.Exclusions, Exclusion{Template: candidate.Template, Reasons: reasons})
	}
	if pin != "" {
		if decision.Source != "user-pin" || selection.RequestedPin != pin || (decision.Outcome == "selected" && selection.Template != pin) {
			return selection, fmt.Errorf("pin %s was not kept", pin)
		}
	} else if decision.Source == "user-pin" {
		return selection, errors.New("unpinned selection returned a pin")
	}
	if err := preserved(role, selection); err != nil {
		return selection, err
	}
	if decision.Outcome == "selected" && pin == "" && len(selection.Reasons) == 0 && len(selection.Exclusions) == 0 {
		return selection, errors.New("unpinned selection has no inspectable reason")
	}
	if preference != "" {
		selection.PreferenceApplied = preferenceApplied(preference, decision.Reasons, decision.PreferTemplate, selection.Template)
		if selection.PreferenceApplied {
			selection.Reasons = append(selection.Reasons, "allowance-preference-applied:"+preference)
		} else {
			selection.Reasons = append(selection.Reasons, "allowance-preference-unused:"+preference)
		}
	}
	selection.Reasons = append(selection.Reasons, "spend-permission-is-separate")
	selection.Review = "independent-review"
	if role == "review" {
		selection.Review = "independent-reviewer"
	}
	return selection, nil
}

func preserved(role string, selection Selection) error {
	if selection.Template == "" {
		return nil
	}
	harness, known := PreservedHarness(selection.Template)
	if known && selection.Harness != "" && selection.Harness != harness {
		return fmt.Errorf("profile %s does not launch harness %s", selection.Template, selection.Harness)
	}
	if role == "review" && selection.Template == WorkerProfile {
		return errors.New("review keeps the reviewer profile")
	}
	if role != "review" && role != "" && selection.Template == ReviewerProfile {
		return errors.New("a worker role does not take the reviewer profile")
	}
	return nil
}

func projectAllowance(template string, raw json.RawMessage) *AllowanceView {
	var present map[string]json.RawMessage
	_ = json.Unmarshal(raw, &present)
	var decoded struct {
		Status        string   `json:"status"`
		Value         string   `json:"value"`
		PoolKeys      []string `json:"pool_keys"`
		Account       string   `json:"account_binding"`
		Source        string   `json:"source_context"`
		Remaining     *float64 `json:"remaining"`
		Unit          string   `json:"unit"`
		CurrentZero   bool     `json:"current_zero"`
		Applicability string   `json:"applicability"`
	}
	_ = json.Unmarshal(raw, &decoded)
	view := &AllowanceView{Template: template, Status: decoded.Status, Value: decoded.Value, PoolKeys: decoded.PoolKeys, Account: decoded.Account, Source: decoded.Source, Remaining: decoded.Remaining, Unit: decoded.Unit, CurrentZero: decoded.CurrentZero, Applicability: decoded.Applicability, Unknowns: []string{}}
	if _, ok := present["status"]; !ok || decoded.Status == "" {
		view.Status = "unknown"
		view.Unknowns = append(view.Unknowns, "status")
	}
	if _, ok := present["value"]; !ok || decoded.Value == "" {
		view.Value = "unknown"
		view.Unknowns = append(view.Unknowns, "value")
	}
	if _, ok := present["applicability"]; !ok {
		view.Unknowns = append(view.Unknowns, "applicability")
	}
	if rawRemaining, ok := present["remaining"]; !ok || string(rawRemaining) == "null" {
		view.Remaining = nil
		view.Unknowns = append(view.Unknowns, "remaining")
	}
	if _, ok := present["account_binding"]; !ok {
		view.Unknowns = append(view.Unknowns, "account_binding")
	}
	if _, ok := present["source_context"]; !ok {
		view.Unknowns = append(view.Unknowns, "source_context")
	}
	return view
}

func preferenceApplied(preference string, reasons []string, hint *string, template string) bool {
	want := ""
	switch preference {
	case PreferIncluded, PreferReset:
		want = "allowance-preference"
	case PreferStanding:
		if hint == nil || *hint == "" || *hint != template {
			return false
		}
		want = "caller-preference"
	default:
		return false
	}
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func ReasonText(selection Selection) string {
	var parts []string
	if selection.RequestedPin != "" {
		parts = append(parts, "pin "+selection.RequestedPin)
	}
	if selection.Template != "" {
		parts = append(parts, "chosen "+selection.Template)
	}
	if selection.Preference != "" {
		applied := "not applied"
		if selection.PreferenceApplied {
			applied = "applied"
		}
		parts = append(parts, "preference "+selection.Preference+" "+applied)
	}
	if selection.Grant != "" {
		parts = append(parts, "grant "+selection.Grant)
	}
	if selection.Review != "" {
		parts = append(parts, selection.Review)
	}
	if len(selection.Reasons) > 0 {
		parts = append(parts, "reasons "+strings.Join(selection.Reasons, ", "))
	}
	for _, exclusion := range selection.Exclusions {
		parts = append(parts, "excluded "+exclusion.Template+" ("+strings.Join(exclusion.Reasons, ", ")+")")
	}
	for _, remainder := range selection.Remainder {
		who := remainder.File
		if who == "" {
			who = "unbound"
		}
		line := "allowance for " + who + " " + remainder.Outcome
		if remainder.Value != "" && remainder.Value != remainder.Outcome {
			line += " " + remainder.Value
		}
		if remainder.Remaining != "" {
			unit := remainder.Unit
			if unit == "" {
				unit = "unknown unit"
			}
			line += " remaining " + remainder.Remaining + " " + unit
		} else if remainder.RemainingUnknown {
			line += " remaining unknown"
		}
		if remainder.Applicability != "" {
			line += " applicability " + remainder.Applicability
		}
		if remainder.CurrentZero {
			line += " current-zero"
		}
		parts = append(parts, line)
		if remainder.Account != "" {
			parts = append(parts, "account "+remainder.Account)
		}
		if remainder.Source != "" {
			parts = append(parts, "source "+remainder.Source)
		}
		if len(remainder.Unknowns) > 0 {
			parts = append(parts, "unknown "+strings.Join(remainder.Unknowns, ", "))
		}
	}
	if selection.Spend != "" {
		parts = append(parts, "spend "+selection.Spend)
	}
	if len(parts) == 0 {
		return selection.State
	}
	return strings.Join(parts, "; ")
}
