package auth

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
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
