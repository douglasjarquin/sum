package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"syscall"
)

// Credential binding for admitted synthesis execution. The binding is the
// SHA-256 digest of the canonical serialization of the stable, non-secret
// identity projection of the active provider credential in auth.json. Volatile
// token material (access, refresh, expires) is deliberately excluded: pi-ai
// rotates those fields in place on every OAuth token refresh, while the
// ChatGPT account claim stays constant for one account and changes exactly
// when the user signs into a different account. The projection contains no
// secret material, so its digest is safe to store in execution.json, pass on
// the sidecar request, and compare in logs. Both the Go backend and the
// TypeScript sidecar compute the identical digest; any replacement of
// auth.json with another account's credential fails closed before inference.

// escapeJSONString appends the exact ECMAScript JSON.stringify escaping of
// value, without the surrounding quotes: quotation mark and reverse solidus
// are escaped, the five short control escapes are used, every other control
// character below 0x20 becomes a lowercase \u00xx sequence, and all remaining
// characters are emitted as raw UTF-8. Both sides of the engine boundary must
// agree byte-for-byte or the digest comparison fails closed.
func escapeJSONString(buf *bytes.Buffer, value string) {
	for _, r := range value {
		switch r {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\b':
			buf.WriteString(`\b`)
		case '\f':
			buf.WriteString(`\f`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		default:
			if r < 0x20 {
				const digits = "0123456789abcdef"
				buf.WriteString(`\u00`)
				buf.WriteByte(digits[byte(r)>>4])
				buf.WriteByte(digits[byte(r)&0xf])
			} else {
				buf.WriteRune(r)
			}
		}
	}
}

// canonicalCredentialBinding serializes the credential identity projection
// exactly as the sidecar does: keys in UTF-8 byte order, no whitespace, the
// fixed two-member shape of one OAuth account claim.
func canonicalCredentialBinding(accountID string) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"accountId":"`)
	escapeJSONString(&buf, accountID)
	buf.WriteString(`","type":"oauth"}`)
	return buf.Bytes()
}

// CredentialBindingSHA256 computes the non-secret binding digest of one OAuth
// account claim. Exported so the engine configuration and its tests can derive
// the exact value a sidecar verifies at dispatch time.
func CredentialBindingSHA256(accountID string) string {
	digest := sha256.Sum256(canonicalCredentialBinding(accountID))
	return hex.EncodeToString(digest[:])
}

// validCredentialSHA256 reports whether value is exactly a lowercase hex
// SHA-256 digest as carried by execution.json and the sidecar binding.
func validCredentialSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// openAICodexAccountID extracts the account claim exactly where pi-ai reads
// it when constructing a Codex request: the base64url-decoded payload of the
// OAuth access JWT, at payload["https://api.openai.com/auth"].chatgpt_account_id.
// The stored auth.json accountId field is only corroborating evidence; the
// token itself is authoritative because it is what reaches the provider.
func openAICodexAccountID(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", errors.New("OAuth access token is not a three-segment JWT")
	}
	encoded := parts[1]
	var payloadBytes []byte
	var err error
	if strings.Contains(encoded, "=") {
		payloadBytes, err = base64.URLEncoding.DecodeString(encoded)
	} else {
		payloadBytes, err = base64.RawURLEncoding.DecodeString(encoded)
	}
	if err != nil {
		return "", errors.New("OAuth access token payload is not valid base64url")
	}
	var payload any
	if err = json.Unmarshal(payloadBytes, &payload); err != nil {
		return "", errors.New("OAuth access token payload is not valid JSON")
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return "", errors.New("OAuth access token payload is not an object")
	}
	auth, ok := object["https://api.openai.com/auth"].(map[string]any)
	if !ok {
		return "", errors.New("OAuth access token does not carry the OpenAI auth claim")
	}
	account, ok := auth["chatgpt_account_id"].(string)
	if !ok || account == "" {
		return "", errors.New("OAuth access token does not carry its account claim")
	}
	return account, nil
}

// credentialEntryBinding validates the complete OAuth credential shape and
// derives the stable account claim from the access JWT itself. A stored
// accountId is accepted only as exact corroboration of that token claim, so a
// stale field cannot admit a token belonging to another account. Volatile
// access, refresh, and expires values stay outside the digest, but they are
// required evidence of a usable OAuth credential.
func credentialEntryBinding(entry any) (string, error) {
	object, ok := entry.(map[string]any)
	if !ok {
		return "", errors.New("credential entry is not an object")
	}
	if object["type"] != "oauth" {
		return "", errors.New("credential entry is not an OAuth credential")
	}
	access, ok := object["access"].(string)
	if !ok || access == "" {
		return "", errors.New("credential entry has no OAuth access token")
	}
	refresh, ok := object["refresh"].(string)
	if !ok || refresh == "" {
		return "", errors.New("credential entry has no OAuth refresh token")
	}
	expires, ok := object["expires"].(float64)
	if !ok || math.IsNaN(expires) || math.IsInf(expires, 0) {
		return "", errors.New("credential entry has no finite OAuth expiry")
	}
	account, err := openAICodexAccountID(access)
	if err != nil {
		return "", err
	}
	if stored, present := object["accountId"]; present {
		storedAccount, ok := stored.(string)
		if !ok || storedAccount != account {
			return "", errors.New("stored account claim does not match the OAuth access token")
		}
	}
	return CredentialBindingSHA256(account), nil
}

const credentialFileLimit = 256 * 1024

// CredentialBindingSHA256ForFile reads the active credential for provider from
// the auth.json at path and returns its non-secret binding digest. Every
// failure — missing, unreadable, oversized, malformed, or a credential without
// a resolvable account claim — is an error so callers fail closed.
func CredentialBindingSHA256ForFile(path, provider string) (string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Getuid()) {
		return "", errors.New("engine credential file must be a regular file owned by the current user and private")
	}
	body, err := io.ReadAll(io.LimitReader(file, credentialFileLimit+1))
	if err != nil {
		return "", err
	}
	if len(body) > credentialFileLimit {
		return "", errors.New("engine credential file is too large")
	}
	var document any
	if err = json.Unmarshal(body, &document); err != nil {
		return "", errors.New("engine credential file is not valid JSON")
	}
	object, ok := document.(map[string]any)
	if !ok {
		return "", errors.New("engine credential file is not a provider map")
	}
	entry, ok := object[provider]
	if !ok {
		return "", errors.New("engine credential file has no credential for the admitted provider")
	}
	return credentialEntryBinding(entry)
}
