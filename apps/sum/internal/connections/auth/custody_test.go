package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovedCustodyStateDistinguishesAbsentFromCorruption(t *testing.T) {
	custody, err := OpenFileCustody(filepath.Join(t.TempDir(), "custody"))
	if err != nil {
		t.Fatal(err)
	}
	key := CredentialKey("cn_corrupt", "ae_corrupt")
	if got := custody.State(context.Background(), key); got != StateUnavailable {
		t.Fatalf("absent custody state=%s, want %s", got, StateUnavailable)
	}
	if err = custody.Put(context.Background(), key, Credential{AccessToken: "access-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(custody.recordPath(key), []byte("corrupt ciphertext"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := custody.State(context.Background(), key); got != StateLocked {
		t.Fatalf("corrupt custody state=%s, want %s rather than %s", got, StateLocked, StateUnavailable)
	}
	if _, err = custody.Get(context.Background(), key); err == nil {
		t.Fatal("corrupt custody ciphertext decrypted successfully")
	}
	if err = os.WriteFile(custody.keyPath(), []byte("malformed key"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := custody.State(context.Background(), key); got != StateLocked {
		t.Fatalf("malformed-key custody state=%s, want %s rather than %s", got, StateLocked, StateUnavailable)
	}
	if err = os.Remove(custody.recordPath(key)); err != nil {
		t.Fatal(err)
	}
	if got := custody.State(context.Background(), key); got != StateUnavailable {
		t.Fatalf("absent record with malformed key state=%s, want absent state %s", got, StateUnavailable)
	}
}

func writeLegacyV1CustodyRecord(t *testing.T, custody *FileCustody, key string, credential Credential) {
	t.Helper()
	keyBytes, err := custody.encryptionKey(true)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := json.Marshal(credential)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		t.Fatal(err)
	}
	wrapped := envelope{Version: 1, State: StateReady, Nonce: hex.EncodeToString(nonce), Ciphertext: hex.EncodeToString(gcm.Seal(nil, nonce, plain, nil))}
	body, err := json.Marshal(wrapped)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(custody.recordPath(key), body, 0600); err != nil {
		t.Fatal(err)
	}
}

func decryptVersion2IdentityForTest(t *testing.T, custody *FileCustody, key string) plaintextRecord {
	t.Helper()
	body, err := os.ReadFile(custody.recordPath(key))
	if err != nil {
		t.Fatal(err)
	}
	var wrapped envelope
	if err = json.Unmarshal(body, &wrapped); err != nil {
		t.Fatal(err)
	}
	if wrapped.Version != 2 {
		t.Fatalf("custody record version=%d, want 2", wrapped.Version)
	}
	keyBytes, err := custody.encryptionKey(false)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hex.DecodeString(wrapped.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := hex.DecodeString(wrapped.Ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, custodyAAD(custodyName(key)))
	if err != nil {
		t.Fatal(err)
	}
	var bound plaintextRecord
	if err = json.Unmarshal(plain, &bound); err != nil {
		t.Fatal(err)
	}
	return bound
}

func TestApprovedCustodyWritesIdentityBoundVersionTwoRecords(t *testing.T) {
	custody, err := OpenFileCustody(filepath.Join(t.TempDir(), "custody"))
	if err != nil {
		t.Fatal(err)
	}
	key := CredentialKey("cn_bound", "ae_bound")
	if err = custody.Put(context.Background(), key, Credential{AccessToken: "bound-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(custody.recordPath(key))
	if err != nil {
		t.Fatal(err)
	}
	var wrapped envelope
	if err = json.Unmarshal(body, &wrapped); err != nil {
		t.Fatal(err)
	}
	if wrapped.Version != 2 {
		t.Fatalf("new custody record version=%d, want identity-bound version 2", wrapped.Version)
	}
	bound := decryptVersion2IdentityForTest(t, custody, key)
	if bound.RecordName != custodyName(key) || bound.RecordKey != key || bound.ConnectionID != "cn_bound" || bound.AccountEpoch != "ae_bound" || bound.Credential.AccessToken != "bound-token" {
		t.Fatalf("identity-bound custody plaintext mismatch: %+v", bound)
	}
	secretKey := clientSecretKey("cn_bound", "ae_bound")
	if err = custody.Put(context.Background(), secretKey, Credential{AccessToken: "client-secret", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	secretBound := decryptVersion2IdentityForTest(t, custody, secretKey)
	if secretBound.RecordKey != secretKey || secretBound.ConnectionID != "cn_bound" || secretBound.AccountEpoch != "ae_bound" {
		t.Fatalf("connection-scoped secret custody plaintext identity mismatch: %+v", secretBound)
	}
	if err = custody.ValidateRecordBody(custodyName(key), body); err != nil {
		t.Fatalf("identity-bound custody record did not validate under its canonical name: %v", err)
	}
	otherName := custodyName(CredentialKey("cn_bound", "ae_other"))
	if err = custody.ValidateRecordBody(otherName, body); !errors.Is(err, errCustodyRecordCorrupt) {
		t.Fatalf("identity-bound custody record validated under the wrong name: %v", err)
	}
	record, err := custody.Get(context.Background(), key)
	if err != nil || record.Credential.AccessToken != "bound-token" {
		t.Fatalf("identity-bound custody record did not reopen under its canonical key: %+v %v", record, err)
	}
}

func TestApprovedCustodyRejectsWrongEpochRecordRename(t *testing.T) {
	custody, err := OpenFileCustody(filepath.Join(t.TempDir(), "custody"))
	if err != nil {
		t.Fatal(err)
	}
	expectedKey := CredentialKey("cn_swap", "ae_expected")
	otherKey := CredentialKey("cn_swap", "ae_other")
	if err = custody.Put(context.Background(), expectedKey, Credential{AccessToken: "expected-epoch-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	expectedPath := custody.recordPath(expectedKey)
	if err = os.Remove(expectedPath); err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), otherKey, Credential{AccessToken: "other-epoch-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(custody.recordPath(otherKey), expectedPath); err != nil {
		t.Fatal(err)
	}
	record, err := custody.Get(context.Background(), expectedKey)
	if err == nil {
		t.Fatalf("wrong-epoch custody record decrypted as %q", record.Credential.AccessToken)
	}
	if strings.Contains(err.Error(), "other-epoch-token") {
		t.Fatalf("wrong-epoch custody error leaked plaintext: %v", err)
	}
	if got := custody.State(context.Background(), expectedKey); got != StateLocked {
		t.Fatalf("wrong-epoch custody state=%s, want %s", got, StateLocked)
	}
}

func TestApprovedCustodyRejectsSwappedRecords(t *testing.T) {
	custody, err := OpenFileCustody(filepath.Join(t.TempDir(), "custody"))
	if err != nil {
		t.Fatal(err)
	}
	firstKey := CredentialKey("cn_first", "ae_first")
	secondKey := CredentialKey("cn_second", "ae_second")
	if err = custody.Put(context.Background(), firstKey, Credential{AccessToken: "first-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(context.Background(), secondKey, Credential{AccessToken: "second-token", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	firstPath := custody.recordPath(firstKey)
	secondPath := custody.recordPath(secondKey)
	temporaryPath := filepath.Join(custody.dir, "temporary-swap.sec")
	if err = os.Rename(firstPath, temporaryPath); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(secondPath, firstPath); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(temporaryPath, secondPath); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{firstKey, secondKey} {
		if _, err = custody.Get(context.Background(), key); err == nil {
			t.Fatalf("swapped custody record for %s decrypted successfully", key)
		}
		if got := custody.State(context.Background(), key); got != StateLocked {
			t.Fatalf("swapped custody state for %s=%s, want %s", key, got, StateLocked)
		}
	}
}

func TestApprovedLegacyUnboundCustodyRecordRequiresReauthentication(t *testing.T) {
	custody, err := OpenFileCustody(filepath.Join(t.TempDir(), "custody"))
	if err != nil {
		t.Fatal(err)
	}
	key := CredentialKey("cn_legacy", "ae_legacy")
	writeLegacyV1CustodyRecord(t, custody, key, Credential{AccessToken: "legacy-token", TokenType: "Bearer"})
	body, err := os.ReadFile(custody.recordPath(key))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.ValidateRecordBody(custodyName(key), body); !IsCustodyRecordUnbound(err) {
		t.Fatalf("legacy unbound custody validation error=%v, want unbound identity classification", err)
	}
	if _, err = custody.Get(context.Background(), key); err == nil {
		t.Fatal("legacy unbound custody record remained usable without reauthentication")
	}
	if got := custody.State(context.Background(), key); got != StateReauthRequired {
		t.Fatalf("legacy unbound custody state=%s, want %s", got, StateReauthRequired)
	}
}

func TestApprovedCustodyMalformedNonceAndCiphertextAreLockedWithoutPanic(t *testing.T) {
	key := CredentialKey("cn_nonce", "ae_nonce")
	for _, fixture := range []struct {
		name       string
		nonce      string
		ciphertext string
	}{
		{name: "short nonce", nonce: "00", ciphertext: "ab"},
		{name: "empty nonce", nonce: "", ciphertext: "ab"},
		{name: "oversized nonce", nonce: strings.Repeat("00", 32), ciphertext: "ab"},
		{name: "short ciphertext", nonce: strings.Repeat("00", 12), ciphertext: "ab"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			custody, err := OpenFileCustody(filepath.Join(t.TempDir(), "custody"))
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(custody.keyPath(), []byte(strings.Repeat("0", 64)), 0600); err != nil {
				t.Fatal(err)
			}
			body := []byte(`{"version":1,"nonce":"` + fixture.nonce + `","ciphertext":"` + fixture.ciphertext + `"}`)
			if err = os.WriteFile(custody.recordPath(key), body, 0600); err != nil {
				t.Fatal(err)
			}
			if got := custody.State(context.Background(), key); got != StateLocked {
				t.Fatalf("malformed custody state=%s, want %s", got, StateLocked)
			}
			if _, err = custody.Get(context.Background(), key); !errors.Is(err, errCustodyRecordCorrupt) {
				t.Fatalf("malformed custody get error=%v, want typed corruption", err)
			}
			if err = custody.ValidateRecordBody(custodyName(key), body); !errors.Is(err, errCustodyRecordCorrupt) {
				t.Fatalf("malformed custody validation error=%v, want typed corruption", err)
			}
		})
	}
}
