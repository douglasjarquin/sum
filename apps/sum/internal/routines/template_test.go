package routines

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
)

func templateDataForTest() map[string]any {
	return map[string]any{
		"routine": map[string]any{"id": "rt_test", "name": "brief"},
		"run":     map[string]any{"id": int64(7)},
		"occurrence": map[string]any{
			"id":              "ro_test",
			"planned_at":      int64(1000),
			"missed_count":    int64(2),
			"coalesced_count": int64(1),
			"trigger_kind":    "schedule",
		},
		"steps": map[string]any{
			"read_source": map[string]any{
				"text":   "source text",
				"nested": map[string]any{"value": float64(42)},
				"items":  []any{"a", "b"},
				"ok":     true,
			},
		},
	}
}

func TestRenderJSONInputPreservesWholePlaceholderTypes(t *testing.T) {
	rendered, err := renderJSONInput(jsontext.Value(`{
		"embedded":"prefix {{steps.read_source.text}} suffix",
		"object":"{{steps.read_source.nested}}",
		"array":"{{ steps.read_source.items }}",
		"bool":"{{steps.read_source.ok}}",
		"static":{"inner":"{{steps.read_source.text}}"}
	}`), templateDataForTest())
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rendered, &decoded); err != nil {
		t.Fatal(err)
	}
	object, ok := decoded["object"].(map[string]any)
	if !ok || object["value"] != float64(42) {
		t.Fatalf("object placeholder was not type-preserved: %#v", decoded["object"])
	}
	items, ok := decoded["array"].([]any)
	if !ok || len(items) != 2 || items[0] != "a" {
		t.Fatalf("array placeholder was not type-preserved: %#v", decoded["array"])
	}
	if decoded["bool"] != true {
		t.Fatalf("bool placeholder was not type-preserved: %#v", decoded["bool"])
	}
	if decoded["embedded"] != "prefix source text suffix" || decoded["static"].(map[string]any)["inner"] != "source text" {
		t.Fatalf("embedded placeholders rendered incorrectly: %#v", decoded)
	}
	if strings.Contains(rendered.String(), `"object":"`) {
		t.Fatalf("object placeholder was string-encoded: %s", rendered.String())
	}
}

func TestRenderJSONInputRejectsMissingNullAndMalformedPlaceholders(t *testing.T) {
	data := templateDataForTest()
	data["steps"].(map[string]any)["read_source"].(map[string]any)["nothing"] = nil
	for _, input := range []string{
		`{"value":"{{steps.read_source.missing}}"}`,
		`{"value":"{{steps.read_source.nothing}}"}`,
		`{"value":"{{steps.read_source.text"}`,
		`{"value":"{{bad placeholder}}"}`,
	} {
		if _, err := renderJSONInput(jsontext.Value(input), data); err == nil {
			t.Fatalf("%s unexpectedly rendered", input)
		}
	}
}

func TestRenderJSONInputCanonicalizesOutput(t *testing.T) {
	rendered, err := renderJSONInput(jsontext.Value(`{"z":"{{steps.read_source.text}}","a":{"b":2,"a":1}}`), templateDataForTest())
	if err != nil {
		t.Fatal(err)
	}
	if rendered.String() != `{"a":{"a":1,"b":2},"z":"source text"}` {
		t.Fatalf("noncanonical rendered input: %s", rendered.String())
	}
}

func TestRenderTemplateRejectsNullAndPreservesScalarsAsText(t *testing.T) {
	text, err := renderTemplate("count={{occurrence.missed_count}} ok={{steps.read_source.ok}}", templateDataForTest())
	if err != nil || text != "count=2 ok=true" {
		t.Fatalf("scalar template=%q err=%v", text, err)
	}
	data := templateDataForTest()
	data["steps"].(map[string]any)["read_source"].(map[string]any)["nothing"] = nil
	if _, err = renderTemplate("{{steps.read_source.nothing}}", data); err == nil {
		t.Fatal("null template value unexpectedly rendered")
	}
}
