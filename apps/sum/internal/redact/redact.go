// Package redact removes credential-shaped values from operational evidence.
package redact

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
)

var (
	bearerPattern        = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	credentialAssign     = regexp.MustCompile(`(?i)\b(([A-Za-z0-9_.-]*[._-])?(access[_-]?token|refresh[_-]?token|receipt[_-]?token|settlement[_-]?receipt[_-]?token|client[_-]?secret|authorization[_-]?code|oauth[_-]?code|api[_-]?key|relay[_-]?secret|typesafe[_-]?api[_-]?key|code|token))("?\s*[:=]\s*"?)([^\s",}]+)`)
	tokenShape           = regexp.MustCompile(`\b(ya29\.[A-Za-z0-9._~-]{8,}|1//[A-Za-z0-9._~-]{8,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{5,}|sk-[A-Za-z0-9_-]{8,}|tsafe_[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9_]{8,}|github_pat_[A-Za-z0-9_]{8,}|ntn_[A-Za-z0-9_]{8,}|secret_[A-Za-z0-9_-]{8,}|xox[baprs]-[A-Za-z0-9-]{8,})`)
	sensitiveKeyReplacer = strings.NewReplacer("_", "", "-", "", ".", "")
	sensitiveKeySuffixes = [...]string{
		"accesstoken",
		"refreshtoken",
		"receipttoken",
		"settlementreceipttoken",
		"continuationtoken",
		"clientsecret",
		"authorizationcode",
		"oauthcode",
		"authcode",
		"apikey",
		"typesafeapikey",
		"relaysecret",
		"bearertoken",
	}
)

func sensitiveKey(key string) bool {
	var normalized string
	if len(key) <= 64 {
		var buf [64]byte
		n := 0
		ascii := true
		for i := range len(key) {
			c := key[i]
			if c >= 0x80 {
				ascii = false
				break
			}
			if c == '_' || c == '-' || c == '.' {
				continue
			}
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			buf[n] = c
			n++
		}
		if ascii {
			normalized = string(buf[:n])
		}
	}
	if normalized == "" && key != "" {
		normalized = strings.ToLower(sensitiveKeyReplacer.Replace(key))
	}
	if normalized == "token" {
		return true
	}
	for _, sensitive := range sensitiveKeySuffixes {
		if strings.HasSuffix(normalized, sensitive) {
			return true
		}
	}
	return false
}

func String(value string) string {
	value = bearerPattern.ReplaceAllString(value, "Bearer [redacted]")
	value = credentialAssign.ReplaceAllString(value, "$1$4[redacted]")
	value = tokenShape.ReplaceAllString(value, "[redacted]")
	return value
}

func Value(value any) any {
	switch typed := value.(type) {
	case string:
		return String(typed)
	case []string:
		out := make([]string, len(typed))
		for index, item := range typed {
			out[index] = String(item)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(typed))
		for index, item := range typed {
			out[index] = Value(item).(map[string]any)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = Value(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			if sensitiveKey(key) {
				out[key] = "[redacted]"
			} else {
				out[key] = Value(item)
			}
		}
		return out
	default:
		if value == nil {
			return nil
		}
		reflected := reflect.ValueOf(value)
		unwrapped := false
		for reflected.IsValid() && (reflected.Kind() == reflect.Pointer || reflected.Kind() == reflect.Interface) {
			if reflected.IsNil() {
				return nil
			}
			reflected = reflected.Elem()
			unwrapped = true
		}
		if reflected.IsValid() && reflected.CanInterface() {
			value = reflected.Interface()
			if unwrapped {
				return Value(value)
			}
		}
		kind := reflect.TypeOf(value).Kind()
		if kind != reflect.Struct && kind != reflect.Slice && kind != reflect.Array && kind != reflect.Map {
			return value
		}
		body, err := json.Marshal(value)
		if err != nil {
			return value
		}
		var decoded any
		if json.Unmarshal(body, &decoded) != nil {
			return value
		}
		return Value(decoded)
	}
}
