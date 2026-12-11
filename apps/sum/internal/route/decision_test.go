package route

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAcceptDecisionKeepsPinGrantAndReview(t *testing.T) {
	pins := []string{"", "grok-4-7-high-worker"}
	sources := []string{"user-pin", "policy"}
	templates := []string{"grok-4-7-high-worker", "codex-astra-62-med-fast"}
	spends := []string{"included-allowance", "paid"}
	preferences := []string{"", PreferIncluded}
	for _, pin := range pins {
		for _, source := range sources {
			for _, template := range templates {
				for _, spend := range spends {
					for _, preference := range preferences {
						envelope := decisionEnvelope(source, template, pin, spend, "standing-policy")
						got, err := AcceptDecision(pin, "worker", preference, envelope, nil)
						deniedPaid := spend == "paid" && template == "codex-astra-62-med-fast"
						wantErr := !pinKept(pin, source, template) || deniedPaid
						if wantErr != (err != nil) {
							t.Fatalf("pin %q source %q template %q spend %q err %v", pin, source, template, spend, err)
						}
						if err != nil {
							continue
						}
						if pin != "" && (got.RequestedPin != pin || got.Template != pin) {
							t.Fatalf("pin replaced: %+v", got)
						}
						if got.Grant != "standing-policy" || got.Spend != spend || !strings.Contains(got.Review, "independent-review") || got.PolicyRevision != "policy-7c1e" || got.TemplateRevision != "template-7c1e" {
							t.Fatalf("limits dropped: %+v", got)
						}
						if preference != "" && got.Preference != preference {
							t.Fatalf("preference dropped: %+v", got)
						}
						text := ReasonText(got)
						if pin != "" && !strings.Contains(text, "pin "+pin) {
							t.Fatalf("reason lost pin: %s", text)
						}
						if !strings.Contains(text, "grant standing-policy") || !strings.Contains(text, "independent-review") {
							t.Fatalf("reason lost limits: %s", text)
						}
					}
				}
			}
		}
	}
}

func TestUnpinnedReasonIsInspectable(t *testing.T) {
	missing := decisionEnvelope("policy", "grok-4-7-high-worker", "", "included-allowance", "standing-policy")
	var bare map[string]any
	if err := json.Unmarshal(missing.Output, &bare); err != nil {
		t.Fatal(err)
	}
	bare["reasons"] = []string{}
	bare["candidates"] = []any{}
	encoded, err := json.Marshal(bare)
	if err != nil {
		t.Fatal(err)
	}
	missing.Output = encoded
	if _, err = AcceptDecision("", "worker", PreferReset, missing, nil); err == nil {
		t.Fatal("unpinned selection with no reason was accepted")
	}
	kept := decisionEnvelope("policy", "grok-4-7-high-worker", "", "included-allowance", "task-grant")
	got, err := AcceptDecision("", "worker", PreferReset, kept, nil)
	if err != nil {
		t.Fatal(err)
	}
	text := ReasonText(got)
	if !strings.Contains(text, "chosen grok-4-7-high-worker") || !strings.Contains(text, "preference "+PreferReset) || !strings.Contains(text, "excluded codex-astra-62-med-fast") {
		t.Fatalf("inspect text: %s", text)
	}
}

func TestRemainderClassesStayExplicit(t *testing.T) {
	missing := projectAllowance("candidate", json.RawMessage(`{"current_zero":true,"applicability":"unrelated","remaining":0}`))
	if missing.Status != "unknown" || missing.Value != "unknown" || !missing.CurrentZero {
		t.Fatalf("missing assessment was relabeled: %+v", missing)
	}
	if strings.Contains(missing.Status, "exhausted") || strings.Contains(missing.Value, "complete") {
		t.Fatal("a zero remaining value was treated as exhaustion or complete capacity")
	}
	stale := projectAllowance("candidate", json.RawMessage(`{"status":"stale","value":"partial","applicability":"selected","remaining":1,"account_binding":"bound","source_context":"src"}`))
	if stale.Status != "stale" || stale.Value != "partial" || len(stale.Unknowns) != 0 {
		t.Fatalf("selector freshness was rewritten: %+v", stale)
	}
}

func TestWinningRouteOwnsPoolKeys(t *testing.T) {
	body := map[string]any{
		"schema": "sum-route-decision-v1", "outcome": "selected", "source": "policy", "template": "winner",
		"reasons":       []string{"eligible"},
		"authorization": map[string]string{"source": "standing-policy", "policy_revision": "policy-7c1e", "template_revision": "template-7c1e"},
		"candidates": []any{
			map[string]any{"template": "earlier", "eligible": true, "reasons": []string{"eligible"}, "allowance": map[string]any{"pool_keys": []string{"earlier-pool"}, "status": "current", "value": "known", "applicability": "selected"}},
			map[string]any{"template": "winner", "eligible": true, "reasons": []string{"eligible"}, "spend": map[string]any{"route": "included-allowance", "paid_authorization": "standing", "saved_reset_authorization": "denied"}},
		},
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := AcceptDecision("", "worker", "", Envelope{Schema: InvocationSchema, State: "completed", Output: encoded}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(selection.PoolKeys) != 0 {
		t.Fatalf("winner took an earlier candidate pool key: %v", selection.PoolKeys)
	}
}

func pinKept(pin, source, template string) bool {
	if pin == "" {
		return source != "user-pin"
	}
	return source == "user-pin" && template == pin
}

func decisionEnvelope(source, template, pin, spend, grant string) Envelope {
	body := map[string]any{
		"schema":        "sum-route-decision-v1",
		"outcome":       "selected",
		"source":        source,
		"template":      template,
		"reasons":       []string{"eligible-before-ranking"},
		"launch":        map[string]any{"harness": harnessOf(template)},
		"authorization": map[string]any{"source": grant, "policy_revision": "policy-7c1e", "template_revision": "template-7c1e"},
		"candidates": []any{
			map[string]any{"template": template, "eligible": true, "reasons": []string{"eligible"}, "spend": map[string]any{"route": spend, "paid_authorization": "standing", "saved_reset_authorization": "denied"}},
			map[string]any{"template": "codex-astra-62-med-fast", "eligible": false, "reasons": []string{"allowance-preference"}},
		},
	}
	if pin != "" {
		body["requested_pin"] = pin
	}
	if template == "codex-astra-62-med-fast" {
		body["candidates"] = []any{
			map[string]any{"template": template, "eligible": true, "reasons": []string{"eligible"}, "spend": map[string]any{"route": spend, "paid_authorization": "denied", "saved_reset_authorization": "denied"}},
			map[string]any{"template": "grok-4-7-high-worker", "eligible": false, "reasons": []string{"not-pinned"}},
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return Envelope{Schema: InvocationSchema, State: "completed", Output: encoded}
}

func harnessOf(template string) string {
	switch template {
	case "codex-astra-62-med-fast":
		return "codex"
	case "grok-4-7-high", "grok-4-7-high-worker":
		return "grok"
	default:
		return "devin"
	}
}
