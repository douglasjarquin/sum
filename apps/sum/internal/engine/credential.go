package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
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

// credentialEntryBinding extracts the stable account claim from one parsed
// auth.json credential entry. Only an OAuth credential with a nonempty string
// accountId is resolvable; API-key credentials carry no non-secret account
// identity, so they can never satisfy a synthesis binding.
func credentialEntryBinding(entry any) (string, error) {
	object, ok := entry.(map[string]any)
	if !ok {
		return "", errors.New("credential entry is not an object")
	}
	if object["type"] != "oauth" {
		return "", errors.New("credential entry is not an OAuth credential")
	}
	account, ok := object["accountId"].(string)
	if !ok || account == "" {
		return "", errors.New("credential entry does not carry its account claim")
	}
	return CredentialBindingSHA256(account), nil
}

const credentialFileLimit = 256 * 1024

// CredentialBindingSHA256ForFile reads the active credential for provider from
// the auth.json at path and returns its non-secret binding digest. Every
// failure — missing, unreadable, oversized, malformed, or a credential without
// a resolvable account claim — is an error so callers fail closed.
func CredentialBindingSHA256ForFile(path, provider string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Getuid()) {
		return "", errors.New("engine credential file must be a regular file owned by the current user and private")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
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
