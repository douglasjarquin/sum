// Package engine defines the boundary between the host and a qualified inference backend.
package engine

import (
	"context"
	"errors"
)

var ErrUncertain = errors.New("backend outcome cannot be reconciled")

type Message struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type Attempt struct {
	ID         int64
	Space      string
	ThreadID   string
	BackendRef string
	Message    string
	History    []Message
	Execution  ExecutionIdentity
}

// ExecutionIdentity is the non-secret execution context admitted for one
// inference attempt. Account is the redacted stable account evidence emitted
// by the routing authority, never a credential.
type ExecutionIdentity struct {
	Provider string
	Account  string
	Model    string
	Route    string
	Template string
}

func (identity ExecutionIdentity) Complete() bool {
	return identity.Provider != "" && identity.Account != "" && identity.Model != "" && identity.Route != "" && identity.Template != ""
}

// IdentityBackend declares the one execution identity a backend is allowed to
// use for policy-admitted inference. Implementations must return the same
// non-secret identity for the lifetime of the backend value.
type IdentityBackend interface {
	Backend
	BackendExecutionIdentity() ExecutionIdentity
}
type Event struct {
	Kind       string
	Text       string
	ToolCallID string
	ToolName   string
	ToolInput  []byte
}
type Outcome struct {
	BackendSession string
	Status         string
	Text           string
}

// Backend implementations must not replay an attempt whose prior dispatch is uncertain.
type Backend interface {
	Dispatch(context.Context, Attempt, func(Event) (string, error)) (Outcome, error)
	Cancel(context.Context, Attempt) error
	Reconcile(context.Context, Attempt) (Outcome, error)
}
