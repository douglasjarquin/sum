package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin how a connection leaves unavailable: the status a refresh
// records when credential custody cannot be read.

// unavailableOperator is a connected operator-configured OAuth connection that
// a refresh found with unreadable credential custody. Its fixture's own
// manager reads custody normally again.
func unavailableOperator(t *testing.T) oauthFixture {
	t.Helper()
	fixture := newOAuthFixtureIn(t, newHostedState(t), "google")
	fixture.connect(t)
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	broken := NewManager(fixture.store, failingCredentialRead{Custody: fixture.custody, key: key}, fixture.server.Client(), fixture.clock.Now)
	t.Cleanup(func() { _ = broken.Close() })
	if refreshed, err := broken.Refresh(t.Context(), fixture.connection.ConnectionID); refreshed != StateUnavailable || err == nil {
		t.Fatalf("refresh with unreadable custody: %s %v", refreshed, err)
	}
	if connection := fixture.inspect(t); connection.Status != store.ConnectionUnavailable || connection.HealthReason != custodyUnavailableReason {
		t.Fatalf("the connection is %s (%s), want %s (%s)", connection.Status, connection.HealthReason, store.ConnectionUnavailable, custodyUnavailableReason)
	}
	return fixture
}

// Once custody is readable again, renewal and an explicit refresh return the
// connection to the status its credential supports, saying it recovered.
func TestUnavailableConnectionRecoversWhenCustodyIsReadableAgain(t *testing.T) {
	cases := []struct {
		name string
		// prepare changes the credential while the connection is unavailable.
		prepare func(*testing.T, oauthFixture)
		// recover runs the path under test.
		recover    func(*testing.T, oauthFixture) error
		status     string
		reason     string
		state      string
		tokenCalls int64
	}{
		{
			name:    "renewal finds the credential still ready",
			prepare: func(*testing.T, oauthFixture) {},
			recover: func(t *testing.T, f oauthFixture) error { return f.manager.RenewExpired(t.Context()) },
			status:  store.ConnectionActive, reason: "credential custody recovered: oauth credential available", state: StateReady,
		},
		{
			name:    "renewal finds the credential expired and renews it",
			prepare: func(_ *testing.T, f oauthFixture) { f.clock.Add(2 * time.Hour) },
			recover: func(t *testing.T, f oauthFixture) error { return f.manager.RenewExpired(t.Context()) },
			status:  store.ConnectionActive, reason: "credential custody recovered: oauth credential renewed", state: StateReady, tokenCalls: 1,
		},
		{
			name: "an explicit refresh finds a revoked grant",
			prepare: func(t *testing.T, f oauthFixture) {
				if err := f.custody.MarkState(t.Context(), CredentialKey(f.connection.ConnectionID, f.connection.AccountEpoch), StateReauthRequired); err != nil {
					t.Fatal(err)
				}
			},
			recover: func(t *testing.T, f oauthFixture) error {
				_, err := f.manager.Refresh(t.Context(), f.connection.ConnectionID)
				if err == nil {
					t.Fatal("a refresh of a revoked grant reported no error")
				}
				return nil
			},
			status: store.ConnectionReauthRequired, reason: "credential custody recovered: provider revoked the refresh grant", state: StateReauthRequired,
		},
		{
			name:    "an explicit refresh renews it",
			prepare: func(_ *testing.T, f oauthFixture) { f.clock.Add(2 * time.Hour) },
			recover: func(t *testing.T, f oauthFixture) error {
				_, err := f.manager.Refresh(t.Context(), f.connection.ConnectionID)
				return err
			},
			status: store.ConnectionActive, reason: "credential custody recovered: oauth credential renewed", state: StateReady, tokenCalls: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := unavailableOperator(t)
			tc.prepare(t, fixture)
			tokens := fixture.tokenCalls.Load()
			if err := tc.recover(t, fixture); err != nil {
				t.Fatal(err)
			}
			connection := fixture.inspect(t)
			if connection.Status != tc.status || connection.HealthReason != tc.reason {
				t.Fatalf("the connection is %s (%s), want %s (%s)", connection.Status, connection.HealthReason, tc.status, tc.reason)
			}
			if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != tc.state {
				t.Fatalf("credential state %s, want %s", got, tc.state)
			}
			if sent := fixture.tokenCalls.Load() - tokens; sent != tc.tokenCalls {
				t.Fatalf("%d token requests, want %d", sent, tc.tokenCalls)
			}
		})
	}
}

// While custody still cannot be read, nothing moves the connection and no
// token request is sent.
func TestUnavailableConnectionStaysUnavailableWhileCustodyIsUnreadable(t *testing.T) {
	fixture := unavailableOperator(t)
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	broken := NewManager(fixture.store, failingCredentialRead{Custody: fixture.custody, key: key}, fixture.server.Client(), fixture.clock.Now)
	t.Cleanup(func() { _ = broken.Close() })
	before := fixture.inspect(t)
	tokens := fixture.tokenCalls.Load()
	_ = broken.RenewExpired(t.Context())
	refreshed, err := broken.Refresh(t.Context(), fixture.connection.ConnectionID)
	if refreshed != StateUnavailable || err == nil || !strings.Contains(err.Error(), "credential custody is unavailable") {
		t.Fatalf("refresh with custody still unreadable: %s %v", refreshed, err)
	}
	if after := fixture.inspect(t); after.Status != before.Status || after.HealthReason != before.HealthReason || after.UpdatedAt != before.UpdatedAt {
		t.Fatalf("the connection changed from %s (%s) to %s (%s)", before.Status, before.HealthReason, after.Status, after.HealthReason)
	}
	if fixture.tokenCalls.Load() != tokens {
		t.Fatal("a token request was sent while custody was unreadable")
	}
}

// Recovery does not cross epochs: a connection replaced while its recovering
// refresh is on the wire keeps the replacement's status, and the old epoch's
// renewed credential is not stored for the new one.
func TestUnavailableRecoveryDoesNotCrossEpochs(t *testing.T) {
	fixture := unavailableOperator(t)
	fixture.clock.Add(2 * time.Hour)
	fixture.tokenHook.Store(func() {
		spec := store.ConnectionSpec{Provider: fixture.connection.Provider, AccountID: "acct-replaced", AccountLabel: "Replacement", ServerURL: fixture.server.URL, SupportedActions: fixture.connection.SupportedActions, EventCapabilities: fixture.connection.EventCapabilities}
		if _, err := fixture.store.ReplaceConnectionAccount(context.Background(), fixture.connection.ConnectionID, spec, fixture.clock.Now().UnixMilli()); err != nil {
			t.Errorf("replace connection during refresh: %v", err)
		}
	})
	refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err == nil || refreshed != StateReauthRequired || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("refresh across a replacement: %s %v", refreshed, err)
	}
	connection := fixture.inspect(t)
	if connection.AccountEpoch == fixture.connection.AccountEpoch || strings.HasPrefix(connection.HealthReason, "credential custody recovered") {
		t.Fatalf("the replacement was settled by the old epoch's refresh: %s (%s)", connection.Status, connection.HealthReason)
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
		t.Fatalf("the new epoch has a credential: %s", got)
	}
}

// Recovery applies only to unavailable: a locked connection with readable
// custody is not revived by renewal or refresh.
func TestRecoveryDoesNotReviveALockedConnection(t *testing.T) {
	fixture := newOAuthFixtureIn(t, newHostedState(t), "google")
	fixture.connect(t)
	if _, err := fixture.store.SetConnectionStatus(t.Context(), fixture.connection.ConnectionID, store.ConnectionLocked, "credential custody is not ready", fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := fixture.manager.RenewExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err == nil {
		t.Fatal("a locked connection refreshed")
	}
	if connection := fixture.inspect(t); connection.Status != store.ConnectionLocked {
		t.Fatalf("a locked connection became %s", connection.Status)
	}
}

// An operator can always authorize an unavailable connection again.
func TestOAuthStartAuthorizesAnUnavailableConnection(t *testing.T) {
	fixture := unavailableOperator(t)
	// The record is gone, so custody cannot recover the connection on its own.
	if err := fixture.custody.Delete(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)); err != nil {
		t.Fatal(err)
	}
	if err := fixture.manager.RenewExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	if connection := fixture.inspect(t); connection.Status != store.ConnectionUnavailable {
		t.Fatalf("a connection without a credential became %s", connection.Status)
	}
	fixture.connect(t)
	connection := fixture.inspect(t)
	if connection.Status != store.ConnectionActive || fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID) != StateReady {
		t.Fatalf("after authorizing again the connection is %s (%s)", connection.Status, connection.HealthReason)
	}
}
