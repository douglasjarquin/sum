package auth

import (
	"context"
	"errors"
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
			if err = custody.ValidateRecordBody(body); !errors.Is(err, errCustodyRecordCorrupt) {
				t.Fatalf("malformed custody validation error=%v, want typed corruption", err)
			}
		})
	}
}
