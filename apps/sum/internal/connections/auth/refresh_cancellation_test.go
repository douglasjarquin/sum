package auth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin that a refresh whose own context ends before it sends the
// token request records nothing, while a real custody failure and the outcome
// of a request already sent are still recorded. The first is the token
// review's demonstration with its expectation inverted.

// firingDeadline is a context whose deadline passes when fire is called, so a
// timeout lands at an exact point of a refresh without waiting for a clock.
type firingDeadline struct {
	context.Context
	done  chan struct{}
	once  sync.Once
	fired atomic.Bool
}

func newFiringDeadline(parent context.Context) *firingDeadline {
	return &firingDeadline{Context: parent, done: make(chan struct{})}
}

func (c *firingDeadline) fire() {
	c.once.Do(func() {
		c.fired.Store(true)
		close(c.done)
	})
}

func (c *firingDeadline) Done() <-chan struct{} { return c.done }

func (c *firingDeadline) Err() error {
	if c.fired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

const (
	beforeCredentialRead = "before the credential read"
	afterCredentialRead  = "after the credential read"
	beforeTokenRequest   = "after the credential state check, before the token request"
)

// endAtCredentialRead ends the refresh's context once, at one point around
// its custody reads, and waits until the refresh's own context reports it, as
// a timeout, disconnect, or shutdown landing there would.
type endAtCredentialRead struct {
	Custody
	key   string
	point string
	end   func()
	read  atomic.Bool
	armed atomic.Bool
}

func (c *endAtCredentialRead) fire(ctx context.Context) {
	if c.armed.CompareAndSwap(true, false) {
		c.end()
		<-ctx.Done()
	}
}

func (c *endAtCredentialRead) Get(ctx context.Context, key string) (Record, error) {
	if key == c.key && c.point == beforeCredentialRead {
		c.fire(ctx)
	}
	record, err := c.Custody.Get(ctx, key)
	if key == c.key {
		c.read.Store(true)
		if c.point == afterCredentialRead {
			c.fire(ctx)
		}
	}
	return record, err
}

func (c *endAtCredentialRead) State(ctx context.Context, key string) string {
	state := c.Custody.State(ctx, key)
	if key == c.key && c.point == beforeTokenRequest && c.read.Load() {
		c.fire(ctx)
	}
	return state
}

func TestRefreshEndedBeforeItsTokenRequestRecordsNothing(t *testing.T) {
	state := newHostedState(t)
	type ending struct {
		name string
		want error
		run  func(manager *Manager, connectionID string, wrapper *endAtCredentialRead) error
	}
	endings := []ending{
		{"client disconnect cancels the request", context.Canceled, func(manager *Manager, connectionID string, wrapper *endAtCredentialRead) error {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			wrapper.end = cancel
			_, err := manager.Refresh(ctx, connectionID)
			return err
		}},
		{"the host's refresh timeout passes", context.DeadlineExceeded, func(manager *Manager, connectionID string, wrapper *endAtCredentialRead) error {
			// The host refreshes, for refresh-connection-auth and the health
			// check, under a 15-second timeout of the request context.
			request := newFiringDeadline(t.Context())
			wrapper.end = request.fire
			ctx, cancel := context.WithTimeout(request, 15*time.Second)
			defer cancel()
			_, err := manager.Refresh(ctx, connectionID)
			return err
		}},
		{"the renewal loop's timeout passes", context.DeadlineExceeded, func(manager *Manager, connectionID string, wrapper *endAtCredentialRead) error {
			// The renewal loop renews under a 30-second timeout, and each
			// refresh under a 10-second one.
			tick := newFiringDeadline(t.Context())
			wrapper.end = tick.fire
			ctx, cancel := context.WithTimeout(tick, 30*time.Second)
			defer cancel()
			return manager.RenewExpired(ctx)
		}},
		{"host shutdown cancels renewal", context.Canceled, func(manager *Manager, connectionID string, wrapper *endAtCredentialRead) error {
			shutdown, cancel := context.WithCancel(t.Context())
			defer cancel()
			wrapper.end = cancel
			return manager.RenewExpired(shutdown)
		}},
	}
	for _, ending := range endings {
		for _, point := range []string{beforeCredentialRead, afterCredentialRead, beforeTokenRequest} {
			t.Run(ending.name+"/"+point, func(t *testing.T) {
				fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) { f.ExpiresIn = 60 }, nil)
				fixture.connect(t)
				// Later subtests' renewal must not reach this connection.
				t.Cleanup(func() {
					_, _ = fixture.store.RemoveConnection(context.Background(), fixture.connection.ConnectionID, fixture.clock.Now().UnixMilli())
				})
				fixture.clock.Add(2 * time.Minute)
				key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
				before := fixture.inspectConnection(t)
				custodyBefore, err := fixture.custody.Get(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				if before.Status != store.ConnectionActive || fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID) != StateExpired {
					t.Fatalf("before the refresh: connection %s, credential %s", before.Status, fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID))
				}
				wrapper := &endAtCredentialRead{Custody: fixture.custody, key: key, point: point}
				wrapper.armed.Store(true)
				manager := NewManager(fixture.store, wrapper, fixture.client, fixture.clock.Now)
				t.Cleanup(func() { _ = manager.Close() })
				requests := len(fixture.fakeRequests("/token"))

				err = ending.run(manager, fixture.connection.ConnectionID, wrapper)

				if wrapper.armed.Load() {
					t.Fatal("the refresh never reached the point where its context ends")
				}
				if !errors.Is(err, ending.want) {
					t.Fatalf("error %v, want one wrapping %v", err, ending.want)
				}
				if sent := len(fixture.fakeRequests("/token")) - requests; sent != 0 {
					t.Fatalf("%d token requests were sent", sent)
				}
				if after := fixture.inspectConnection(t); !reflect.DeepEqual(after, before) {
					t.Fatalf("the ended refresh changed the connection from %s (%s) to %s (%s)", before.Status, before.HealthReason, after.Status, after.HealthReason)
				}
				custodyAfter, err := fixture.custody.Get(t.Context(), key)
				if err != nil || custodyAfter.Credential != custodyBefore.Credential || custodyAfter.State != custodyBefore.State {
					t.Fatalf("the ended refresh changed custody: %v, state %s to %s", err, custodyBefore.State, custodyAfter.State)
				}

				// Nothing is left to recover from: the next refresh renews.
				if refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); refreshed != StateReady || err != nil {
					t.Fatalf("the next refresh: %s %v", refreshed, err)
				}
				if connection := fixture.inspectConnection(t); connection.Status != store.ConnectionActive {
					t.Fatalf("after the next refresh: %s (%s)", connection.Status, connection.HealthReason)
				}
			})
		}
	}
}

// failingCredentialRead is custody whose read of one credential fails on its
// own, while the refresh's context is still live.
type failingCredentialRead struct {
	Custody
	key string
}

func (c failingCredentialRead) Get(ctx context.Context, key string) (Record, error) {
	if key == c.key {
		return Record{}, errors.New("custody record could not be decrypted")
	}
	return c.Custody.Get(ctx, key)
}

// A real custody failure, with the refresh's context live, is still recorded.
func TestRefreshRecordsARealCustodyFailure(t *testing.T) {
	fixture := newHostedFixture(t, func(f *mcpauthtest.Fake) { f.ExpiresIn = 60 }, nil)
	fixture.connect(t)
	fixture.clock.Add(2 * time.Minute)
	manager := NewManager(fixture.store, failingCredentialRead{Custody: fixture.custody, key: CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)}, fixture.client, fixture.clock.Now)
	t.Cleanup(func() { _ = manager.Close() })
	refreshed, err := manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	connection := fixture.inspectConnection(t)
	if refreshed != StateUnavailable || err == nil || connection.Status != store.ConnectionUnavailable || connection.HealthReason != "credential custody is unavailable" {
		t.Fatalf("a failed custody read: %s %v; connection %s (%s)", refreshed, err, connection.Status, connection.HealthReason)
	}
	if len(fixture.fakeRequests("/token")) != 1 {
		t.Fatal("a refresh with unreadable custody sent a token request")
	}
}

// The outcome of a token request already sent is recorded even when the
// refresh's context ends while the response is read: the rotated refresh
// token is stored and the previous one, already spent, is not kept.
func TestRefreshRecordsTheOutcomeOfASentRequestAfterItsContextEnds(t *testing.T) {
	fixture := newHostedFixture(t, func(f *mcpauthtest.Fake) { f.ExpiresIn = 60 }, nil)
	fixture.connect(t)
	before := fixture.credential(t)
	fixture.clock.Add(2 * time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	base := fixture.manager.client.Transport
	fixture.manager.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/token" {
			return base.RoundTrip(request)
		}
		response, err := base.RoundTrip(request.WithContext(context.WithoutCancel(request.Context())))
		cancel()
		return response, err
	})
	refreshed, err := fixture.manager.Refresh(ctx, fixture.connection.ConnectionID)
	fixture.manager.client.Transport = base
	after := fixture.credential(t)
	connection := fixture.inspectConnection(t)
	if ctx.Err() == nil {
		t.Fatal("the refresh's context did not end")
	}
	if refreshed != StateReady || err != nil || after.RefreshToken == before.RefreshToken || connection.Status != store.ConnectionActive {
		t.Fatalf("a sent refresh whose context ended: %s %v; rotated token stored=%v; connection %s", refreshed, err, after.RefreshToken != before.RefreshToken, connection.Status)
	}
}

// refreshSubject is one connection with an expired credential, hosted MCP or
// operator-configured OAuth, whose refresh a test drives through its own
// transport.
type refreshSubject struct {
	store      *store.Store
	custody    Custody
	manager    *Manager
	connection store.Connection
	clock      *mutableClock
	// transport reaches the provider without recording requests on the way.
	transport     http.RoundTripper
	tokenRequests func() int
}

func expiredHostedSubject(t *testing.T, state hostedState) refreshSubject {
	t.Helper()
	fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) { f.ExpiresIn = 60 }, func(spec *store.ConnectionSpec) {
		spec.SupportedActions = append(spec.SupportedActions, "notion.update_page")
	})
	fixture.connect(t)
	fixture.clock.Add(2 * time.Minute)
	return refreshSubject{store: fixture.store, custody: fixture.custody, manager: fixture.manager, connection: fixture.connection, clock: fixture.clock, transport: fixture.wire.base, tokenRequests: func() int { return len(fixture.fakeRequests("/token")) }}
}

func expiredOperatorSubject(t *testing.T, state hostedState) refreshSubject {
	t.Helper()
	fixture := newOAuthFixtureIn(t, state, "google")
	started, oauthState := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: oauthState, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	fixture.clock.Add(2 * time.Hour)
	return refreshSubject{store: fixture.store, custody: fixture.custody, manager: fixture.manager, connection: fixture.connection, clock: fixture.clock, transport: fixture.manager.client.Transport, tokenRequests: func() int { return int(fixture.tokenCalls.Load()) }}
}

// pendingRows are a pending provider question and a pending action intent on
// the subject's connection. Recording a failed refresh invalidates the first
// and marks the second uncertain.
type pendingRows struct {
	questionID   string
	actionCallID string
}

func seedPendingRows(t *testing.T, subject refreshSubject) pendingRows {
	t.Helper()
	connection := subject.connection
	now := subject.clock.Now().UnixMilli()
	question, created, err := subject.store.RaiseProviderQuestion(t.Context(), store.ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "request-" + connection.ConnectionID, ProviderRequestVersion: 1, ProviderAction: "provider.confirm", Target: []byte(`{}`), Choices: []string{"allow", "decline"}, PriorCompletedStepReceipts: []byte(`[]`)}, now)
	if err != nil || !created || question.State != "pending" {
		t.Fatalf("raise a pending provider question: %+v created=%v %v", question, created, err)
	}
	action := connection.SupportedActions[len(connection.SupportedActions)-1]
	if _, err = subject.store.GrantConnection(t.Context(), store.GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: action, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}, now); err != nil {
		t.Fatal(err)
	}
	intent, execute, err := subject.store.BeginActionIntent(t.Context(), store.ActionIntentInput{ConnectionID: connection.ConnectionID, ActionID: action, IdempotencyKey: "write-" + connection.ConnectionID, RequestDigest: strings.Repeat("a", 64), Now: now})
	if err != nil || !execute || intent.State != "pending" {
		t.Fatalf("begin a pending action intent: %+v execute=%v %v", intent, execute, err)
	}
	return pendingRows{questionID: question.QuestionID, actionCallID: intent.ActionCallID}
}

func (r pendingRows) states(t *testing.T, st *store.Store) (string, string) {
	t.Helper()
	question, err := st.InspectProviderQuestion(t.Context(), r.questionID)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := st.InspectActionIntent(t.Context(), r.actionCallID)
	if err != nil {
		t.Fatal(err)
	}
	return question.State, intent.State
}

// cancelWhileDialing ends the refresh's context while its transport is still
// obtaining a connection, so no byte of the request is ever written. It is
// the C1 review's reproduction.
func cancelWhileDialing(t *testing.T, _ http.RoundTripper, cancel context.CancelFunc) http.RoundTripper {
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		cancel()
		return nil, context.Canceled
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

// refuseTheDial fails the dial on its own while the refresh's context stays
// live, as a refused connection, a DNS failure, or a TLS failure does.
func refuseTheDial(t *testing.T, _ http.RoundTripper, _ context.CancelFunc) http.RoundTripper {
	transport := &http.Transport{DialContext: func(_ context.Context, network, address string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

// cancelOnceHeadersAreWritten ends the refresh's context when the transport
// reports the token request's headers written, and returns that cancellation
// instead of the response, as a transport does when its caller gives up
// first. The provider received the whole request.
func cancelOnceHeadersAreWritten(_ *testing.T, base http.RoundTripper, cancel context.CancelFunc) http.RoundTripper {
	return roundTripFunc(func(request *http.Request) (*http.Response, error) {
		ctx := request.Context()
		traced := request.WithContext(httptrace.WithClientTrace(context.WithoutCancel(ctx), &httptrace.ClientTrace{WroteHeaders: cancel}))
		response, err := base.RoundTrip(traced)
		if err != nil {
			return nil, err
		}
		_ = response.Body.Close()
		if ctx.Err() == nil {
			return nil, errors.New("the refresh's context did not end when the headers were written")
		}
		return nil, context.Cause(ctx)
	})
}

// cancelAfterTheResponse lets the token request finish, then ends the
// refresh's context before the refresh reads the response.
func cancelAfterTheResponse(_ *testing.T, base http.RoundTripper, cancel context.CancelFunc) http.RoundTripper {
	return roundTripFunc(func(request *http.Request) (*http.Response, error) {
		response, err := base.RoundTrip(request.WithContext(context.WithoutCancel(request.Context())))
		cancel()
		return response, err
	})
}

// A refresh records nothing only when its own context ended and its token
// request cannot have reached the provider. Once the transport has a
// connection to write it on, the failure is recorded as before; a failure
// before then with a live context is a real failed refresh.
func TestRefreshRecordsNothingOnlyWhenItsRequestCannotHaveReachedTheProvider(t *testing.T) {
	state := newHostedState(t)
	subjects := []struct {
		name    string
		make    func(*testing.T, hostedState) refreshSubject
		rotates bool
	}{
		{"hosted MCP", expiredHostedSubject, true},
		{"operator OAuth", expiredOperatorSubject, false},
	}
	cases := []struct {
		name      string
		transport func(*testing.T, http.RoundTripper, context.CancelFunc) http.RoundTripper
		// outcome: "nothing", "failed", or "renewed".
		outcome string
	}{
		{"cancelled while dialing", cancelWhileDialing, "nothing"},
		{"the dial fails with its context live", refuseTheDial, "failed"},
		{"cancelled once its headers are written", cancelOnceHeadersAreWritten, "failed"},
		{"cancelled after the response arrives", cancelAfterTheResponse, "renewed"},
	}
	for _, subjectCase := range subjects {
		for _, tc := range cases {
			if tc.outcome == "renewed" && !subjectCase.rotates {
				// Operator OAuth then verifies identity under the ended
				// context, and that request's failure records nothing, as
				// it always has; its fixture does not rotate either.
				continue
			}
			t.Run(subjectCase.name+"/"+tc.name, func(t *testing.T) {
				subject := subjectCase.make(t, state)
				rows := seedPendingRows(t, subject)
				key := CredentialKey(subject.connection.ConnectionID, subject.connection.AccountEpoch)
				custodyBefore, err := subject.custody.Get(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				before, err := subject.store.InspectConnection(t.Context(), subject.connection.ConnectionID)
				if err != nil || before.Status != store.ConnectionActive || subject.manager.CredentialState(t.Context(), subject.connection.ConnectionID) != StateExpired {
					t.Fatalf("before the refresh: %+v %v", before, err)
				}
				requests := subject.tokenRequests()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				live := subject.manager.client.Transport
				subject.manager.client.Transport = tc.transport(t, subject.transport, cancel)
				refreshed, err := subject.manager.Refresh(ctx, subject.connection.ConnectionID)
				subject.manager.client.Transport = live
				after, inspectErr := subject.store.InspectConnection(t.Context(), subject.connection.ConnectionID)
				if inspectErr != nil {
					t.Fatal(inspectErr)
				}
				custodyAfter, custodyErr := subject.custody.Get(t.Context(), key)
				if custodyErr != nil {
					t.Fatal(custodyErr)
				}
				question, intent := rows.states(t, subject.store)

				switch tc.outcome {
				case "nothing":
					if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "recorded nothing") {
						t.Fatalf("refresh error %v, want one saying it recorded nothing and wrapping %v", err, context.Canceled)
					}
					if refreshed != StateExpired {
						t.Fatalf("refresh returned %s, want the unchanged %s", refreshed, StateExpired)
					}
					if sent := subject.tokenRequests() - requests; sent != 0 {
						t.Fatalf("%d token requests reached the provider", sent)
					}
					if !reflect.DeepEqual(after, before) {
						t.Fatalf("the connection changed from %s (%s) to %s (%s)", before.Status, before.HealthReason, after.Status, after.HealthReason)
					}
					if custodyAfter.Credential != custodyBefore.Credential || custodyAfter.State != custodyBefore.State {
						t.Fatalf("custody changed: state %s to %s", custodyBefore.State, custodyAfter.State)
					}
					if question != "pending" || intent != "pending" {
						t.Fatalf("the provider question is %s and the action intent %s, want both still pending", question, intent)
					}
					// Nothing is left to recover from: the next refresh renews.
					if renewed, err := subject.manager.Refresh(t.Context(), subject.connection.ConnectionID); renewed != StateReady || err != nil {
						t.Fatalf("the next refresh: %s %v", renewed, err)
					}
				case "failed":
					if err == nil || strings.Contains(err.Error(), "recorded nothing") || refreshed != StateExpired {
						t.Fatalf("refresh returned %s %v, want a recorded failure", refreshed, err)
					}
					if after.Status != store.ConnectionExpired || after.HealthReason != "oauth token refresh failed" {
						t.Fatalf("the connection is %s (%s), want %s (oauth token refresh failed)", after.Status, after.HealthReason, store.ConnectionExpired)
					}
					if question != "invalidated" || intent != "uncertain" {
						t.Fatalf("the provider question is %s and the action intent %s, want invalidated and uncertain", question, intent)
					}
				case "renewed":
					if ctx.Err() == nil {
						t.Fatal("the refresh's context did not end")
					}
					if refreshed != StateReady || err != nil || after.Status != store.ConnectionActive {
						t.Fatalf("refresh returned %s %v; connection %s (%s)", refreshed, err, after.Status, after.HealthReason)
					}
					if custodyAfter.Credential.RefreshToken == custodyBefore.Credential.RefreshToken {
						t.Fatal("the rotated refresh token was not stored")
					}
					if question != "pending" || intent != "pending" {
						t.Fatalf("the provider question is %s and the action intent %s, want both still pending", question, intent)
					}
				}
			})
		}
	}
}
