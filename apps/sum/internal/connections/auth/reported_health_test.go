package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin the third functional review's F2: a connection's reported
// health never reads ready over a credential custody does not offer, even
// when the health write that would have said so failed.

// A stored ready health is reported only over a ready credential; any other
// stored health is reported as stored.
func TestReportedHealthNeverReadsReadyOverACredentialCustodyDoesNotOffer(t *testing.T) {
	cases := []struct {
		storedState, storedReason, custody string
		wantState, wantReason              string
	}{
		{StateReady, "oauth credential identity verified", StateReady, StateReady, "oauth credential identity verified"},
		{StateReady, "oauth credential identity verified", StateUnverified, StateUnverified, IdentityUnverifiedReason},
		{StateReady, "oauth credential identity verified", StateExpired, StateExpired, custodyExpiredReason},
		{StateReady, "oauth credential identity verified", StateReauthRequired, StateReauthRequired, custodyReauthRequiredReason},
		{StateReady, "oauth credential identity verified", StateLocked, StateLocked, custodyLockedReason},
		{StateReady, "oauth credential identity verified", StateUnavailable, StateUnavailable, custodyUnavailableReason},
		{StateUnverified, identityTokenRejectedReason, StateUnverified, StateUnverified, identityTokenRejectedReason},
		{StateUnverified, identityTokenRejectedReason, StateReady, StateUnverified, identityTokenRejectedReason},
		{StateLocked, "credential custody is not ready", StateReady, StateLocked, "credential custody is not ready"},
		{store.ConnectionPaused, "paused by local authority", StateUnverified, store.ConnectionPaused, "paused by local authority"},
		{store.ConnectionRemoved, "removed by local authority", StateUnavailable, store.ConnectionRemoved, "removed by local authority"},
	}
	for _, tc := range cases {
		state, reason := ReportedHealth(tc.storedState, tc.storedReason, tc.custody)
		if state != tc.wantState || reason != tc.wantReason {
			t.Errorf("stored %s over custody %s reported %s (%s), want %s (%s)", tc.storedState, tc.custody, state, reason, tc.wantState, tc.wantReason)
		}
	}
}

// healthWriteRefusal makes the store refuse every health write that records
// state, as a store that cannot write would. store.Open refuses a schema with
// a trigger it does not know, so a test lifts the refusal while it opens a
// store and puts it back after.
type healthWriteRefusal struct {
	t     *testing.T
	db    *sql.DB
	state string
}

func refuseHealthWrites(t *testing.T, storePath, state string) healthWriteRefusal {
	t.Helper()
	refusal := healthWriteRefusal{t: t, db: openRawStore(t, storePath), state: state}
	refusal.refuse()
	return refusal
}

func (r healthWriteRefusal) refuse() {
	r.t.Helper()
	if _, err := r.db.Exec(`CREATE TRIGGER refuse_health_write BEFORE UPDATE OF health_state ON connections WHEN NEW.health_state='` + r.state + `' BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		r.t.Fatal(err)
	}
}

func (r healthWriteRefusal) accept() {
	r.t.Helper()
	if _, err := r.db.Exec(`DROP TRIGGER refuse_health_write`); err != nil {
		r.t.Fatal(err)
	}
}

func openRawStore(t *testing.T, storePath string) *sql.DB {
	t.Helper()
	dsn := url.URL{Scheme: "file", Path: storePath, RawQuery: "_pragma=busy_timeout%285000%29"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// otherProcessReads reads the connection as a separate process would: a store
// and a custody opened anew over the same files. It returns the stored row and
// the row as a surface reports it.
func otherProcessReads(t *testing.T, fixture oauthFixture) (stored, reported store.Connection) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	custody, err := OpenFileCustodyAt(filepath.Join(filepath.Dir(fixture.storePath), "custody"), fixture.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := st.ListConnections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, connection := range listed {
		if connection.ConnectionID == fixture.connection.ConnectionID {
			return connection, ReportConnection(ctx, custody, connection)
		}
	}
	t.Fatal("connection not listed")
	return store.Connection{}, store.Connection{}
}

// The functional review's reproduction: the health write that says the
// renewed credential is unverified fails, so the stored health still reads
// ready while custody holds the credential unverified. A reader in another
// process during the identity request, and one after a restart, both report
// it unverified; the rotated credential is kept.
func TestAFailedUnverifiedHealthWriteStillReportsTheCredentialUnverified(t *testing.T) {
	fixture := expiredRotatingOperator(t, newHostedState(t))
	if connection := fixture.inspect(t); connection.Status != store.ConnectionActive || connection.HealthState != StateReady {
		t.Fatalf("setup: connection %s health %s", connection.Status, connection.HealthState)
	}
	refusal := refuseHealthWrites(t, fixture.storePath, StateUnverified)
	base := fixture.manager.client.Transport
	var duringStored, duringReported store.Connection
	fixture.manager.client.Transport = identityFails(base, func(request *http.Request) (*http.Response, error) {
		refusal.accept()
		duringStored, duringReported = otherProcessReads(t, fixture)
		refusal.refuse()
		return syntheticTokenFailure(request, http.StatusServiceUnavailable, `{}`), nil
	})
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); state != StateUnverified || err == nil {
		t.Fatalf("refresh %s %v, want the credential unverified and the failed health write", state, err)
	}
	if duringStored.HealthState != StateReady {
		t.Fatalf("setup: the unverified health write was not refused: stored health %s during the identity request", duringStored.HealthState)
	}
	if duringReported.Status != store.ConnectionActive || duringReported.HealthState != StateUnverified || duringReported.HealthReason != IdentityUnverifiedReason {
		t.Fatalf("during the identity request a reader saw %s health %s (%s)", duringReported.Status, duringReported.HealthState, duringReported.HealthReason)
	}
	if got := fixture.record(t); got.State != StateUnverified || got.Credential.RefreshToken != "refresh-token-rotated-1" {
		t.Fatalf("custody holds %s with refresh token %q, want the rotated credential kept unverified", got.State, got.Credential.RefreshToken)
	}
	refusal.accept()
	stored, reported := otherProcessReads(t, fixture)
	refusal.refuse()
	if stored.HealthState != StateReady || reported.HealthState != StateUnverified || reported.HealthReason != IdentityUnverifiedReason {
		t.Fatalf("after a restart the stored health is %s and a reader saw %s (%s)", stored.HealthState, reported.HealthState, reported.HealthReason)
	}

}

// The fifth review's reconciliation finding, kept as a regression of the
// read-time rule: a ready credential whose custody comes to hold it
// unverified, reauth_required, or expired is reported so while the stored
// health still reads ready, and once the identical ready credential is put
// back it reports ready again, because nothing wrote the derived health into
// the stored row. The renewal ticks between refresh nothing here (the
// connection has no OAuth config), so they show that a tick writes no health
// a settlement did not decide.
func TestARestoredReadyCredentialReportsReadyBecauseNothingStoredTheDerivedHealth(t *testing.T) {
	cases := []struct {
		name       string
		contradict func(t *testing.T, custody *FileCustody, key string, saved Credential, now time.Time)
		reported   string
	}{
		{"an unverified credential", func(t *testing.T, custody *FileCustody, key string, saved Credential, _ time.Time) {
			if err := custody.PutState(t.Context(), key, saved, StateUnverified); err != nil {
				t.Fatal(err)
			}
		}, StateUnverified},
		{"a credential that needs a new authorization", func(t *testing.T, custody *FileCustody, key string, _ Credential, _ time.Time) {
			if err := custody.MarkState(t.Context(), key, StateReauthRequired); err != nil {
				t.Fatal(err)
			}
		}, StateReauthRequired},
		{"an expired copy of the credential", func(t *testing.T, custody *FileCustody, key string, saved Credential, now time.Time) {
			saved.ExpiresAt = now.UnixMilli() - 1
			if err := custody.PutState(t.Context(), key, saved, StateReady); err != nil {
				t.Fatal(err)
			}
		}, StateExpired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := newHostedState(t)
			connection, err := state.store.RegisterConnection(t.Context(), store.ConnectionSpec{Provider: "google", AccountID: "acct", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "https://google.example.test", SupportedActions: []string{"google.docs.read"}, EventCapabilities: []string{}}, state.clock.Now().UnixMilli())
			if err != nil {
				t.Fatal(err)
			}
			key := CredentialKey(connection.ConnectionID, connection.AccountEpoch)
			saved := Credential{AccessToken: "access-token-synthetic", RefreshToken: "refresh-token-synthetic", TokenType: "Bearer"}
			if err = state.custody.PutState(t.Context(), key, saved, StateReady); err != nil {
				t.Fatal(err)
			}
			if err = state.store.ActivateConnectionForEpoch(t.Context(), connection.ConnectionID, connection.AccountEpoch, "oauth credential identity verified", state.clock.Now().UnixMilli()); err != nil {
				t.Fatal(err)
			}
			fixture := oauthFixture{store: state.store, custody: state.custody, clock: state.clock, connection: connection}
			before := fixture.inspect(t)
			if before.Status != store.ConnectionActive || before.HealthState != StateReady {
				t.Fatalf("setup: connection %s health %s", before.Status, before.HealthState)
			}
			refuse := roundTripFunc(func(request *http.Request) (*http.Response, error) {
				t.Errorf("a renewal tick sent a request to %s", request.URL.Path)
				return nil, errors.New("the renewal tick sends no request here")
			})

			tc.contradict(t, state.custody, key, saved, state.clock.Now())
			if reported := ReportConnection(t.Context(), state.custody, fixture.inspect(t)); reported.HealthState != tc.reported {
				t.Fatalf("over the contradicting custody the connection reported health %s, want %s", reported.HealthState, tc.reported)
			}
			tickAfterRestart(t, fixture, refuse, time.Minute)
			if err = state.custody.PutState(t.Context(), key, saved, StateReady); err != nil {
				t.Fatal(err)
			}
			tickAfterRestart(t, fixture, refuse, time.Minute)

			after := fixture.inspect(t)
			if reported := ReportConnection(t.Context(), state.custody, after); reported.HealthState != StateReady {
				t.Fatalf("once the identical ready credential is back the connection reports health %s (%s), with stored health %s", reported.HealthState, reported.HealthReason, after.HealthState)
			}
			if after.Status != before.Status || after.HealthState != before.HealthState || after.HealthReason != before.HealthReason || after.CheckedAt != before.CheckedAt || after.UpdatedAt != before.UpdatedAt {
				t.Fatalf("a renewal tick rewrote the stored row: %s health %s (%s), checked %d -> %d, updated %d -> %d", after.Status, after.HealthState, after.HealthReason, before.CheckedAt, after.CheckedAt, before.UpdatedAt, after.UpdatedAt)
			}
			if got := state.custody.State(t.Context(), key); got != StateReady {
				t.Fatalf("custody holds the credential %s", got)
			}
		})
	}
}
