package connections

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type CapabilityClaims struct {
	Version      int               `json:"version"`
	GrantID      string            `json:"grant_id"`
	ConnectionID string            `json:"connection_id"`
	AccountEpoch string            `json:"account_epoch"`
	ActionID     string            `json:"action_id"`
	TargetScope  store.TargetScope `json:"target_scope"`
	TaskID       int64             `json:"task_id"`
	AttemptID    int64             `json:"attempt_id"`
	RunID        int64             `json:"run_id,omitempty"`
	StepID       int64             `json:"step_id,omitempty"`
	ExpiresAt    int64             `json:"expires_at"`
}

type CapabilityInput struct {
	ConnectionID string
	GrantID      string
	ActionID     string
	TargetScope  store.TargetScope
	TaskID       int64
	AttemptID    int64
	RunID        int64
	StepID       int64
	ExpiresAt    int64
}

const capabilitySigningKey = "capability-signing-key"

var capabilitySigningMu sync.Mutex

func signingKey(ctx context.Context, custody auth.Custody, create bool) ([]byte, error) {
	capabilitySigningMu.Lock()
	defer capabilitySigningMu.Unlock()
	record, err := custody.Get(ctx, capabilitySigningKey)
	if err == nil && record.Credential.AccessToken != "" {
		key, decodeErr := hex.DecodeString(record.Credential.AccessToken)
		if decodeErr == nil && len(key) == 32 {
			return key, nil
		}
	}
	if !create {
		return nil, errors.New("capability signing key is unavailable")
	}
	key := make([]byte, 32)
	if _, err = io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	encoded := hex.EncodeToString(key)
	if err = custody.Put(ctx, capabilitySigningKey, auth.Credential{AccessToken: encoded}); err != nil {
		return nil, err
	}
	return key, nil
}

func signCapability(key []byte, payload []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func IssueCapability(ctx context.Context, st *store.Store, custody auth.Custody, input CapabilityInput, now time.Time) (string, error) {
	if input.ConnectionID == "" || input.ActionID == "" || input.TaskID <= 0 || input.AttemptID <= 0 || input.ExpiresAt <= now.UnixMilli() {
		return "", errors.New("capability requires connection, action, exact task and attempt, and a future expiration")
	}
	if store.ScopeEmpty(input.TargetScope) {
		return "", errors.New("task capabilities require a concrete target scope")
	}
	connection, grant, err := st.AuthorizeConnectionAction(ctx, store.ActionAuthorization{ConnectionID: input.ConnectionID, ActionID: input.ActionID, TargetScope: input.TargetScope, GrantID: input.GrantID, TaskID: input.TaskID, AttemptID: input.AttemptID, Now: now.UnixMilli()})
	if err != nil {
		return "", err
	}
	claims := CapabilityClaims{Version: 1, GrantID: grant.GrantID, ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: input.ActionID, TargetScope: input.TargetScope, TaskID: input.TaskID, AttemptID: input.AttemptID, RunID: input.RunID, StepID: input.StepID, ExpiresAt: input.ExpiresAt}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	key, err := signingKey(ctx, custody, true)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(payload) + "." + signCapability(key, payload), nil
}

func ValidateCapability(ctx context.Context, st *store.Store, custody auth.Custody, token string, now time.Time) (CapabilityClaims, error) {
	var claims CapabilityClaims
	part, signature, ok := strings.Cut(token, ".")
	if !ok || part == "" || signature == "" || strings.Contains(signature, ".") {
		return claims, errors.New("capability token is malformed")
	}
	payload, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return claims, errors.New("capability token is malformed")
	}
	key, err := signingKey(ctx, custody, false)
	if err != nil {
		return claims, err
	}
	if !hmac.Equal([]byte(signature), []byte(signCapability(key, payload))) {
		return claims, errors.New("capability token signature is invalid")
	}
	if err = json.Unmarshal(payload, &claims); err != nil || claims.Version != 1 {
		return claims, errors.New("capability token payload is invalid")
	}
	if claims.ExpiresAt <= now.UnixMilli() {
		return claims, errors.New("capability token expired")
	}
	if claims.TaskID <= 0 || claims.AttemptID <= 0 {
		return claims, errors.New("capability token is not task scoped")
	}
	_, _, err = st.AuthorizeConnectionAction(ctx, store.ActionAuthorization{ConnectionID: claims.ConnectionID, ActionID: claims.ActionID, TargetScope: claims.TargetScope, GrantID: claims.GrantID, TaskID: claims.TaskID, AttemptID: claims.AttemptID, Now: now.UnixMilli()})
	if err != nil {
		return claims, errors.New("capability grant is no longer valid")
	}
	return claims, nil
}
