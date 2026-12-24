package auth

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin the bound on an identity endpoint that refuses access
// tokens (401 or 403): a refusal of a token obtained after an earlier refusal,
// with no acceptance since, requires a new authorization.

// refusingIdentity refuses every identity request whose refuse reports true
// and answers the connection's account otherwise; token requests pass
// through. It counts identity requests.
func refusingIdentity(base http.RoundTripper, calls *atomic.Int64, refuse func() bool) http.RoundTripper {
	return identityByToken(base, calls, func(request *http.Request, _ string) (*http.Response, error) {
		if refuse() {
			return syntheticTokenFailure(request, http.StatusUnauthorized, `{"error":"invalid_token"}`), nil
		}
		return syntheticTokenFailure(request, http.StatusOK, `{"sub":"acct","email":"acct@example.test"}`), nil
	})
}

// tickAfterRestart advances the clock and runs one renewal tick in a new
// manager over the same store and custody, as a host restart between ticks
// would, so nothing a tick relies on is kept in memory.
func tickAfterRestart(t *testing.T, fixture oauthFixture, transport http.RoundTripper, advance time.Duration) {
	t.Helper()
	fixture.clock.Add(advance)
	manager := NewManager(fixture.store, fixture.custody, &http.Client{Transport: transport}, fixture.clock.Now)
	defer func() { _ = manager.Close() }()
	_ = manager.RenewExpired(t.Context())
}

// An identity endpoint that refuses every access token gets one fresh token
// after a refusal; a refusal of that one too requires a new authorization,
// and no further token or identity request is sent. The worst case, a
// credential that expires before each check, costs three token and three
// identity requests. Every tick runs in a restarted manager, so the refusal
// mark lives in custody.
func TestIdentityEndpointThatRefusesEveryAccessTokenStopsAfterOneFreshAttempt(t *testing.T) {
	cases := []struct {
		name string
		// setup gives a connection whose next renewal sends the first
		// refused identity request.
		setup func(t *testing.T) oauthFixture
		// advances moves the clock before each tick up to the one that
		// requires reauthorization; an access token lives an hour.
		advances         []time.Duration
		identity, tokens int64
	}{
		{"an unverified credential", func(t *testing.T) oauthFixture { fixture, _ := unverifiedWithoutExpiry(t); return fixture }, []time.Duration{time.Minute, time.Minute}, 2, 1},
		{"an expired credential", func(t *testing.T) oauthFixture { return expiredRotatingOperator(t, newHostedState(t)) }, []time.Duration{time.Minute, time.Minute, time.Minute}, 3, 2},
		{"an expired credential whose renewal expires before the next check", func(t *testing.T) oauthFixture { return expiredRotatingOperator(t, newHostedState(t)) }, []time.Duration{time.Minute, 2 * time.Hour}, 2, 2},
		{"the worst case", func(t *testing.T) oauthFixture { return expiredRotatingOperator(t, newHostedState(t)) }, []time.Duration{time.Minute, time.Minute, 2 * time.Hour}, 3, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := tc.setup(t)
			rows := seedPendingRows(t, fixture.subject())
			var identityCalls atomic.Int64
			transport := refusingIdentity(fixture.manager.client.Transport, &identityCalls, func() bool { return true })
			tokens := fixture.tokenCalls.Load()
			for i, advance := range tc.advances {
				if connection := fixture.inspect(t); connection.Status != store.ConnectionActive {
					t.Fatalf("before tick %d the connection is already %s (%s)", i+1, connection.Status, connection.HealthReason)
				}
				before, beforeTokens := identityCalls.Load(), fixture.tokenCalls.Load()
				tickAfterRestart(t, fixture, transport, advance)
				if identityCalls.Load()-before > 1 || fixture.tokenCalls.Load()-beforeTokens > 1 {
					t.Fatalf("tick %d sent %d identity and %d token requests, want at most one of each", i+1, identityCalls.Load()-before, fixture.tokenCalls.Load()-beforeTokens)
				}
			}
			record := fixture.record(t)
			connection := fixture.inspect(t)
			if record.State != StateReauthRequired || connection.Status != store.ConnectionReauthRequired || connection.HealthReason != identityRefusedAfterRenewalReason || !strings.Contains(connection.HealthReason, "run oauth start") {
				t.Fatalf("after %d ticks: custody %s, connection %s (%s); want reauthorization required", len(tc.advances), record.State, connection.Status, connection.HealthReason)
			}
			if got, sent := identityCalls.Load(), fixture.tokenCalls.Load()-tokens; got != tc.identity || sent != tc.tokens {
				t.Fatalf("%d identity and %d token requests, want %d and %d", got, sent, tc.identity, tc.tokens)
			}
			// Nothing more is sent, whatever triggers a refresh.
			for range 30 {
				tickAfterRestart(t, fixture, transport, time.Minute)
			}
			tickAfterRestart(t, fixture, transport, 2*time.Hour)
			if _, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err == nil {
				t.Fatal("oauth refresh of a connection that requires reauthorization succeeded")
			}
			if got, sent := identityCalls.Load(), fixture.tokenCalls.Load()-tokens; got != tc.identity || sent != tc.tokens {
				t.Fatalf("after reauthorization was required: %d identity and %d token requests, want still %d and %d", got, sent, tc.identity, tc.tokens)
			}
			if question, _ := rows.states(t, fixture.store); question == "pending" {
				t.Fatal("requiring reauthorization left the provider question pending")
			}
		})
	}
}

// A transient identity failure after a refusal keeps the mark: the endpoint
// failing in between does not give the grant another fresh token. Each
// transient tick sends one identity request and no token request, and
// writes the connection row at most once.
func TestATransientIdentityFailureKeepsTheRefusalMark(t *testing.T) {
	fixture, _ := unverifiedWithoutExpiry(t)
	var identityCalls atomic.Int64
	var mode atomic.Value
	mode.Store("refuse")
	transport := identityByToken(fixture.manager.client.Transport, &identityCalls, func(request *http.Request, _ string) (*http.Response, error) {
		if mode.Load() == "refuse" {
			return syntheticTokenFailure(request, http.StatusUnauthorized, `{"error":"invalid_token"}`), nil
		}
		return syntheticTokenFailure(request, http.StatusServiceUnavailable, `{}`), nil
	})
	tickAfterRestart(t, fixture, transport, time.Minute)
	renewed := fixture.record(t)
	if renewed.State != StateUnverified || renewed.Credential.IdentityRefusal != identityRenewedAfterRefusal {
		t.Fatalf("after the first refusal custody is %s with mark %q, want %s marked %s", renewed.State, renewed.Credential.IdentityRefusal, StateUnverified, identityRenewedAfterRefusal)
	}

	mode.Store("transient")
	tickAfterRestart(t, fixture, transport, time.Minute)
	first := fixture.inspect(t)
	identity, tokens := identityCalls.Load(), fixture.tokenCalls.Load()
	for range 5 {
		tickAfterRestart(t, fixture, transport, time.Minute)
	}
	after := fixture.inspect(t)
	if got := fixture.record(t); got.State != StateUnverified || got.Credential != renewed.Credential {
		t.Fatalf("transient failures changed custody to %s with mark %q", got.State, got.Credential.IdentityRefusal)
	}
	if identityCalls.Load()-identity != 5 || fixture.tokenCalls.Load() != tokens {
		t.Fatalf("five transient ticks sent %d identity and %d token requests, want 5 and 0", identityCalls.Load()-identity, fixture.tokenCalls.Load()-tokens)
	}
	if after.UpdatedAt != first.UpdatedAt || after.Status != store.ConnectionActive {
		t.Fatalf("transient retries rewrote the connection: updated %d -> %d, %s", first.UpdatedAt, after.UpdatedAt, after.Status)
	}

	mode.Store("refuse")
	tickAfterRestart(t, fixture, transport, time.Minute)
	connection := fixture.inspect(t)
	if connection.Status != store.ConnectionReauthRequired || connection.HealthReason != identityRefusedAfterRenewalReason || fixture.tokenCalls.Load() != tokens {
		t.Fatalf("a refusal of the renewed credential after transient failures: connection %s (%s), %d token requests", connection.Status, connection.HealthReason, fixture.tokenCalls.Load()-tokens)
	}
}

// A new authorization clears the mark: its credential starts a new count, so
// the grant it issued gets its own fresh attempt after a refusal.
func TestANewAuthorizationClearsTheRefusalMark(t *testing.T) {
	fixture := newOAuthFixtureIn(t, newHostedState(t), "google")
	fixture.connect(t)
	fixture.clock.Add(2 * time.Hour)
	var identityCalls atomic.Int64
	refuse := atomic.Bool{}
	refuse.Store(true)
	transport := refusingIdentity(fixture.manager.client.Transport, &identityCalls, refuse.Load)
	// The first tick's token is refused; the second renews it once more.
	tickAfterRestart(t, fixture, transport, time.Minute)
	tickAfterRestart(t, fixture, transport, time.Minute)
	if got := fixture.record(t); got.Credential.IdentityRefusal != identityRenewedAfterRefusal {
		t.Fatalf("after two refused ticks the credential is marked %q, want %s", got.Credential.IdentityRefusal, identityRenewedAfterRefusal)
	}

	refuse.Store(false)
	fixture.manager.client.Transport = transport
	fixture.connect(t)
	authorized := fixture.record(t)
	if authorized.State != StateReady || authorized.Credential.IdentityRefusal != "" || fixture.inspect(t).Status != store.ConnectionActive {
		t.Fatalf("after a new authorization custody is %s with mark %q", authorized.State, authorized.Credential.IdentityRefusal)
	}

	refuse.Store(true)
	tickAfterRestart(t, fixture, transport, 2*time.Hour)
	record := fixture.record(t)
	connection := fixture.inspect(t)
	if record.State != StateUnverified || record.Credential.IdentityRefusal != identityRefused || connection.Status != store.ConnectionActive || connection.HealthReason != identityTokenRefusedReason {
		t.Fatalf("the new grant's first refusal: custody %s marked %q, connection %s (%s); want it unverified, marked %s, and still active", record.State, record.Credential.IdentityRefusal, connection.Status, connection.HealthReason, identityRefused)
	}
}
