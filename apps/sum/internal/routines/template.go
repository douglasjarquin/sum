package routines

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

var templateToken = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*)\s*\}\}`)

func decodeJSONValue(value jsontext.Value) any {
	if len(value) == 0 {
		return map[string]any{}
	}
	var decoded any
	if err := json.Unmarshal(value, &decoded); err != nil {
		return value.String()
	}
	return decoded
}

func lookupTemplatePath(data map[string]any, path string) (any, bool) {
	var current any = data
	for _, part := range strings.Split(path, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func templateString(value any) (string, error) {
	switch typed := value.(type) {
	case string:
		return typed, nil
	case nil:
		return "", errors.New("template value is null")
	case float64, bool:
		return fmt.Sprint(typed), nil
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return "", err
		}
		return string(encoded), nil
	}
}

func renderTemplate(template string, data map[string]any) (string, error) {
	if strings.Count(template, "{{") != strings.Count(template, "}}") {
		return "", errors.New("routine template has unbalanced placeholders")
	}
	matches := templateToken.FindAllStringSubmatchIndex(template, -1)
	if matches == nil {
		if strings.Contains(template, "{{") || strings.Contains(template, "}}") {
			return "", errors.New("routine template contains a malformed placeholder")
		}
		return template, nil
	}
	if len(matches) == 1 && matches[0][0] == 0 && matches[0][1] == len(template) {
		value, ok := lookupTemplatePath(data, template[matches[0][2]:matches[0][3]])
		if !ok {
			return "", errors.New("routine template references missing data")
		}
		return templateString(value)
	}
	var rendered strings.Builder
	position := 0
	for _, match := range matches {
		rendered.WriteString(template[position:match[0]])
		value, ok := lookupTemplatePath(data, template[match[2]:match[3]])
		if !ok {
			return "", errors.New("routine template references missing data")
		}
		text, err := templateString(value)
		if err != nil {
			return "", err
		}
		rendered.WriteString(text)
		position = match[1]
	}
	rendered.WriteString(template[position:])
	return rendered.String(), nil
}

func wholeTemplatePath(template string) (string, bool) {
	matches := templateToken.FindAllStringSubmatchIndex(template, -1)
	if len(matches) != 1 || matches[0][0] != 0 || matches[0][1] != len(template) {
		return "", false
	}
	return template[matches[0][2]:matches[0][3]], true
}

func renderJSONValue(value any, data map[string]any) (any, error) {
	switch typed := value.(type) {
	case map[string]any:
		rendered := make(map[string]any, len(typed))
		for key, item := range typed {
			next, err := renderJSONValue(item, data)
			if err != nil {
				return nil, err
			}
			rendered[key] = next
		}
		return rendered, nil
	case []any:
		rendered := make([]any, 0, len(typed))
		for _, item := range typed {
			next, err := renderJSONValue(item, data)
			if err != nil {
				return nil, err
			}
			rendered = append(rendered, next)
		}
		return rendered, nil
	case string:
		if path, whole := wholeTemplatePath(typed); whole {
			value, ok := lookupTemplatePath(data, path)
			if !ok {
				return nil, errors.New("routine template references missing data")
			}
			if value == nil {
				return nil, errors.New("template value is null")
			}
			return value, nil
		}
		return renderTemplate(typed, data)
	default:
		return typed, nil
	}
}

func renderJSONInput(input jsontext.Value, data map[string]any) (jsontext.Value, error) {
	var decoded any
	if err := json.Unmarshal(input, &decoded); err != nil {
		return nil, err
	}
	rendered, err := renderJSONValue(decoded, data)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(rendered)
	if err != nil {
		return nil, err
	}
	value := jsontext.Value(encoded)
	if err = value.Canonicalize(); err != nil {
		return nil, err
	}
	return value, nil
}

func runTemplateData(detail store.RoutineRunDetail, completed map[string]jsontext.Value) map[string]any {
	steps := make(map[string]any, len(completed))
	for stepID, output := range completed {
		steps[stepID] = decodeJSONValue(output)
	}
	return map[string]any{
		"routine": map[string]any{"id": detail.Revision.RoutineID, "name": detail.Routine.Name},
		"run":     map[string]any{"id": detail.Run.RunID},
		"occurrence": map[string]any{
			"id":              detail.Occurrence.OccurrenceID,
			"planned_at":      detail.Occurrence.PlannedAt,
			"missed_count":    detail.Occurrence.MissedCount,
			"coalesced_count": detail.Occurrence.CoalescedCount,
			"trigger_kind":    detail.Occurrence.TriggerKind,
		},
		"steps": steps,
	}
}
