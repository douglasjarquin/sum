package auth

import (
	"context"
	"os"
	"path/filepath"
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
