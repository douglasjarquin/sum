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
)

var errCustodyRecordCorrupt = errors.New("custody record is corrupt")

type Credential struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
}

type Record struct {
	Credential Credential `json:"credential"`
	State      string     `json:"state"`
}

type Custody interface {
	Put(ctx context.Context, key string, credential Credential) error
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

func (c *FileCustody) encrypt(credential Credential, state string) ([]byte, error) {
	key, err := c.encryptionKey(true)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(credential)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	wrapped := envelope{Version: 1, State: state, Nonce: hex.EncodeToString(nonce), Ciphertext: hex.EncodeToString(gcm.Seal(nil, nonce, plain, nil))}
	return json.Marshal(wrapped)
}

func (c *FileCustody) decrypt(body []byte) (Record, envelope, error) {
	var wrapped envelope
	var record Record
	if err := json.Unmarshal(body, &wrapped); err != nil || wrapped.Version != 1 {
		return record, wrapped, errCustodyRecordCorrupt
	}
	key, err := c.encryptionKey(false)
	if err != nil {
		return record, wrapped, err
	}
	nonce, err := hex.DecodeString(wrapped.Nonce)
	if err != nil {
		return record, wrapped, errors.New("custody nonce is invalid")
	}
	ciphertext, err := hex.DecodeString(wrapped.Ciphertext)
	if err != nil {
		return record, wrapped, errors.New("custody ciphertext is invalid")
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
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return record, wrapped, errors.New("custody record cannot be decrypted")
	}
	if err = json.Unmarshal(plain, &record.Credential); err != nil {
		return record, wrapped, errors.New("custody credential is corrupt")
	}
	record.State = wrapped.State
	if record.State == "" {
		record.State = StateReady
	}
	return record, wrapped, nil
}

func (c *FileCustody) Put(ctx context.Context, key string, credential Credential) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if key == "" || credential.AccessToken == "" {
		return errors.New("custody key and access token are required")
	}
	body, err := c.encrypt(credential, StateReady)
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
	record, _, err = c.decrypt(body)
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
	if state != StateReady && state != StateLocked && state != StateExpired && state != StateUnavailable && state != StateReauthRequired {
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
	_, wrapped, err := c.decrypt(body)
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
// exposing or mutating its plaintext. It is used before a restore preserves an
// existing custody tree.
func (c *FileCustody) ValidateRecordBody(body []byte) error {
	_, _, err := c.decrypt(body)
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
		return StateLocked
	}
	if record.State == StateReauthRequired || record.State == StateLocked || record.State == StateUnavailable {
		return record.State
	}
	if record.Credential.ExpiresAt != 0 && record.Credential.ExpiresAt <= c.now().UnixMilli() {
		return StateExpired
	}
	return StateReady
}
