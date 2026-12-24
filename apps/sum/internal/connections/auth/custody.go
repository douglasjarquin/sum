// Package auth owns OAuth attempts, token custody, and renewal for shared connections.
package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"uuid"
)

const (
	StateReady          = "ready"
	StateLocked         = "locked"
	StateExpired        = "expired"
	StateUnavailable    = "unavailable"
	StateReauthRequired = "reauth_required"
	// StateUnverified is an OAuth credential a refresh received whose
	// account identity has not been verified yet. It is never used for a
	// provider request; a later refresh verifies it or asks for a new
	// authorization.
	StateUnverified = "unverified"
)

func knownCustodyState(state string) bool {
	switch state {
	case StateReady, StateLocked, StateExpired, StateUnavailable, StateReauthRequired, StateUnverified:
		return true
	default:
		return false
	}
}

var errCustodyRecordCorrupt = errors.New("custody record is corrupt")
var errCustodyRecordUnbound = errors.New("custody record is not identity-bound")

// IsCustodyRecordUnbound reports whether validation authenticated a legacy
// record whose ciphertext cannot be bound to a canonical record identity.
func IsCustodyRecordUnbound(err error) bool {
	return errors.Is(err, errCustodyRecordUnbound)
}

type Credential struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	// IssuedUnder names the OAuth client and authorization server that
	// issued an OAuth credential. It is empty for other custody records and
	// for credentials an earlier release stored.
	IssuedUnder IssuedUnder `json:"issued_under,omitzero"`
	// IdentityRefusal records, for an operator OAuth credential awaiting
	// its identity check, that the identity endpoint refused an access token
	// of this grant since it last accepted one: identityRefused or
	// identityRenewedAfterRefusal (see Refresh). It is stored with the
	// credential, so it survives a host restart. A successful identity check
	// clears it, and a new authorization stores a credential without it.
	IdentityRefusal string `json:"identity_refusal,omitempty"`
}

// IssuedUnder binds an OAuth credential to what issued it. A refresh sends the
// credential's refresh token only when the connection's OAuth config names the
// same client, token endpoint, issuer, and resource, so a credential stored
// before its config was promoted, as a crash between the two would leave it,
// never reaches another authorization server.
type IssuedUnder struct {
	Issuer        string `json:"issuer,omitempty"`
	Resource      string `json:"resource,omitempty"`
	ClientID      string `json:"client_id"`
	TokenEndpoint string `json:"token_endpoint"`
}

type Record struct {
	Credential Credential `json:"credential"`
	State      string     `json:"state"`
}

type Custody interface {
	Put(ctx context.Context, key string, credential Credential) error
	// PutState stores a credential already in the given state, in one
	// write, so no reader ever sees it in another state.
	PutState(ctx context.Context, key string, credential Credential, state string) error
	Get(ctx context.Context, key string) (Record, error)
	Delete(ctx context.Context, key string) error
	State(ctx context.Context, key string) string
	MarkState(ctx context.Context, key, state string) error
}

type FileCustody struct {
	dir string
	now func() time.Time
}

type envelope struct {
	Version    int    `json:"version"`
	State      string `json:"state"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

type plaintextRecord struct {
	RecordName   string     `json:"record_name"`
	RecordKey    string     `json:"record_key"`
	ConnectionID string     `json:"connection_id,omitempty"`
	AccountEpoch string     `json:"account_epoch,omitempty"`
	Credential   Credential `json:"credential"`
}

func OpenFileCustody(dir string) (*FileCustody, error) {
	return OpenFileCustodyAt(dir, time.Now)
}

func OpenFileCustodyAt(dir string, now func() time.Time) (*FileCustody, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0700 || stat.Uid != uint32(os.Getuid()) {
		return nil, errors.New("custody directory must be owned by the current user and have mode 0700")
	}
	return &FileCustody{dir: dir, now: now}, nil
}

func custodyName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]) + ".sec"
}

func custodyAAD(recordName string) []byte {
	return []byte("sum-custody-v2:" + recordName)
}

func connectionIdentityFromKey(key string) (string, string) {
	for _, prefix := range []string{"connection/", "oauth-client-secret/", "oauth-relay-secret/"} {
		remainder, found := strings.CutPrefix(key, prefix)
		if !found {
			continue
		}
		separator := strings.LastIndex(remainder, "/")
		if separator <= 0 || separator == len(remainder)-1 {
			return "", ""
		}
		return remainder[:separator], remainder[separator+1:]
	}
	return "", ""
}

func (c *FileCustody) keyPath() string { return filepath.Join(c.dir, "custody.key") }
func (c *FileCustody) recordPath(key string) string {
	return filepath.Join(c.dir, custodyName(key))
}

func ownerOnlyRegular(path string, perm os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != perm || stat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%s must be an owner-only regular file", filepath.Base(path))
	}
	return nil
}

func (c *FileCustody) encryptionKey(create bool) ([]byte, error) {
	path := c.keyPath()
	if err := ownerOnlyRegular(path, 0600); err == nil {
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		key, decodeErr := hex.DecodeString(string(body))
		if decodeErr != nil || len(key) != 32 {
			return nil, errors.New("custody key is invalid")
		}
		return key, nil
	} else if !create || !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	text := []byte(hex.EncodeToString(key))
	if err := atomicWrite(c.dir, "custody.key", text, 0600); err != nil {
		return nil, err
	}
	return key, nil
}

func atomicWrite(dir, name string, body []byte, perm os.FileMode) error {
	tempName := ".tmp-" + uuid.NewV7().String()
	tempPath := filepath.Join(dir, tempName)
	file, err := os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err = file.Write(body); err != nil {
		file.Close()
		os.Remove(tempPath)
		return err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		os.Remove(tempPath)
		return err
	}
	if err = file.Close(); err != nil {
		os.Remove(tempPath)
		return err
	}
	if err = os.Chmod(tempPath, perm); err != nil {
		os.Remove(tempPath)
		return err
	}
	if err = os.Rename(tempPath, filepath.Join(dir, name)); err != nil {
		os.Remove(tempPath)
		return err
	}
	syncDir, err := os.Open(dir)
	if err == nil {
		_ = syncDir.Sync()
		_ = syncDir.Close()
	}
	return nil
}

func (c *FileCustody) encrypt(key string, credential Credential, state string) ([]byte, error) {
	encryptionKey, err := c.encryptionKey(true)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(encryptionKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	recordName := custodyName(key)
	connectionID, accountEpoch := connectionIdentityFromKey(key)
	plain, err := json.Marshal(plaintextRecord{RecordName: recordName, RecordKey: key, ConnectionID: connectionID, AccountEpoch: accountEpoch, Credential: credential})
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	wrapped := envelope{Version: 2, State: state, Nonce: hex.EncodeToString(nonce), Ciphertext: hex.EncodeToString(gcm.Seal(nil, nonce, plain, custodyAAD(recordName)))}
	return json.Marshal(wrapped)
}

func custodyCorruptionError(message string) error {
	return fmt.Errorf("%w: %s", errCustodyRecordCorrupt, message)
}

func (c *FileCustody) decrypt(body []byte, recordName string) (Record, envelope, error) {
	var wrapped envelope
	var record Record
	if err := json.Unmarshal(body, &wrapped); err != nil || (wrapped.Version != 1 && wrapped.Version != 2) {
		return record, wrapped, errCustodyRecordCorrupt
	}
	key, err := c.encryptionKey(false)
	if err != nil {
		return record, wrapped, err
	}
	nonce, err := hex.DecodeString(wrapped.Nonce)
	if err != nil {
		return record, wrapped, custodyCorruptionError("custody nonce is invalid")
	}
	ciphertext, err := hex.DecodeString(wrapped.Ciphertext)
	if err != nil {
		return record, wrapped, custodyCorruptionError("custody ciphertext is invalid")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return record, wrapped, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return record, wrapped, err
	}
	if len(nonce) != gcm.NonceSize() || len(ciphertext) < gcm.Overhead() {
		return record, wrapped, errCustodyRecordCorrupt
	}
	var aad []byte
	if wrapped.Version == 2 {
		if recordName == "" {
			return record, wrapped, errCustodyRecordCorrupt
		}
		aad = custodyAAD(recordName)
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return record, wrapped, custodyCorruptionError("custody record cannot be decrypted")
	}
	if wrapped.Version == 1 {
		var legacy Credential
		if err = json.Unmarshal(plain, &legacy); err != nil {
			return record, wrapped, custodyCorruptionError("custody credential is corrupt")
		}
		record.State = wrapped.State
		if record.State == "" {
			record.State = StateReady
		}
		return record, wrapped, errCustodyRecordUnbound
	}
	var bound plaintextRecord
	if err = json.Unmarshal(plain, &bound); err != nil {
		return record, wrapped, custodyCorruptionError("custody credential identity is corrupt")
	}
	if bound.RecordName != recordName || bound.RecordKey == "" || custodyName(bound.RecordKey) != recordName {
		return record, wrapped, custodyCorruptionError("custody credential identity does not match the record name")
	}
	connectionID, accountEpoch := connectionIdentityFromKey(bound.RecordKey)
	if bound.ConnectionID != connectionID || bound.AccountEpoch != accountEpoch {
		return record, wrapped, custodyCorruptionError("custody credential connection identity does not match the record key")
	}
	record.Credential = bound.Credential
	record.State = wrapped.State
	if record.State == "" {
		record.State = StateReady
	}
	return record, wrapped, nil
}

func (c *FileCustody) Put(ctx context.Context, key string, credential Credential) error {
	return c.PutState(ctx, key, credential, StateReady)
}

func (c *FileCustody) PutState(ctx context.Context, key string, credential Credential, state string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if key == "" || credential.AccessToken == "" {
		return errors.New("custody key and access token are required")
	}
	if !knownCustodyState(state) {
		return errors.New("unknown custody state")
	}
	body, err := c.encrypt(key, credential, state)
	if err != nil {
		return err
	}
	return atomicWrite(c.dir, custodyName(key), body, 0600)
}

func (c *FileCustody) Get(ctx context.Context, key string) (Record, error) {
	var record Record
	if err := ctx.Err(); err != nil {
		return record, err
	}
	path := c.recordPath(key)
	if err := ownerOnlyRegular(path, 0600); err != nil {
		return record, err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return record, err
	}
	record, _, err = c.decrypt(body, custodyName(key))
	return record, err
}

func (c *FileCustody) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := os.Remove(c.recordPath(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (c *FileCustody) MarkState(ctx context.Context, key, state string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !knownCustodyState(state) {
		return errors.New("unknown custody state")
	}
	path := c.recordPath(key)
	if err := ownerOnlyRegular(path, 0600); err != nil {
		return err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	_, wrapped, err := c.decrypt(body, custodyName(key))
	if err != nil {
		return err
	}
	wrapped.State = state
	updated, err := json.Marshal(wrapped)
	if err != nil {
		return err
	}
	return atomicWrite(c.dir, custodyName(key), updated, 0600)
}

// ValidateRecordBody authenticates and decrypts a custody record without
// exposing or mutating its plaintext. The record name is the canonical
// filename identity bound into version-2 ciphertext. It is used before a
// restore preserves an existing custody tree.
func (c *FileCustody) ValidateRecordBody(recordName string, body []byte) error {
	_, _, err := c.decrypt(body, recordName)
	return err
}

func (c *FileCustody) State(ctx context.Context, key string) string {
	if err := ctx.Err(); err != nil {
		return StateUnavailable
	}
	if _, err := os.Lstat(c.recordPath(key)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return StateUnavailable
		}
		return StateLocked
	}
	if _, err := os.Lstat(c.keyPath()); err != nil {
		return StateLocked
	}
	record, err := c.Get(ctx, key)
	if err != nil {
		if errors.Is(err, errCustodyRecordUnbound) {
			return StateReauthRequired
		}
		return StateLocked
	}
	if record.State == StateReauthRequired || record.State == StateLocked || record.State == StateUnavailable || record.State == StateUnverified {
		return record.State
	}
	if record.Credential.ExpiresAt != 0 && record.Credential.ExpiresAt <= c.now().UnixMilli() {
		return StateExpired
	}
	return StateReady
}
