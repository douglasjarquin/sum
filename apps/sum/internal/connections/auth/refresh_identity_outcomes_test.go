package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin how an operator OAuth refresh settles each identity check
// outcome. Several are the independent reviews' demonstrations with their
// expectations inverted.

// identityByToken answers identity requests with answer, given the access
// token each one carries, and counts them; token requests pass through.
func identityByToken(base http.RoundTripper, calls *atomic.Int64, answer func(request *http.Request, accessToken string) (*http.Response, error)) http.RoundTripper {
	return identityFails(base, func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		return answer(request, strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer "))
	})
}

// A successful identity response that does not name a whole account (no
// identity fields, or only some of them) is no evidence of another account:
// the rotated credential is kept unverified, and a later complete response
// for the connection's account verifies it with no further token request.
func TestRefreshKeepsTheRotatedCredentialWhenTheIdentityResponseIsInconclusive(t *testing.T) {
	for _, body := range []string{`{}`, `{"sub":"different-account"}`, `{"email":"different@example.test"}`, `[]`} {
		t.Run(body, func(t *testing.T) {
			fixture := expiredRotatingOperator(t, newHostedState(t))
			rows := seedPendingRows(t, fixture.subject())
			before := fixture.record(t)
			tokens := fixture.tokenCalls.Load()
			fixture.identity.Store(body)
			refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
			stored := fixture.record(t)
			connection := fixture.inspect(t)
			if refreshed != StateUnverified || !errors.Is(err, errIdentityInconclusive) {
				t.Fatalf("refresh returned %s %v, want %s with an inconclusive identity", refreshed, err, StateUnverified)
			}
			if stored.State != StateUnverified || stored.Credential.RefreshToken == before.Credential.RefreshToken {
				t.Fatalf("custody holds %s, rotated=%v; want the rotated credential unverified", stored.State, stored.Credential.RefreshToken != before.Credential.RefreshToken)
			}
			if connection.Status != store.ConnectionActive || connection.HealthState != StateUnverified {
				t.Fatalf("the connection is %s, health %s", connection.Status, connection.HealthState)
			}

			fixture.identity.Store(`{"sub":"acct","email":"acct@example.test"}`)
			if err = fixture.manager.RenewExpired(t.Context()); err != nil {
				t.Fatal(err)
			}
			verified := fixture.record(t)
			connection = fixture.inspect(t)
			if verified.State != StateReady || verified.Credential != stored.Credential || connection.Status != store.ConnectionActive || connection.HealthState != "ready" {
				t.Fatalf("after a complete matching response custody is %s (same credential %v), connection %s health %s", verified.State, verified.Credential == stored.Credential, connection.Status, connection.HealthState)
			}
			if sent := fixture.tokenCalls.Load() - tokens; sent != 1 {
				t.Fatalf("%d token requests, want only the first refresh's", sent)
			}
			if question, intent := rows.states(t, fixture.store); question != "pending" || intent != "pending" {
				t.Fatalf("question %s, intent %s", question, intent)
			}
		})
	}
}

// failingReadyMark is custody that cannot mark a credential ready while fail
// is set, as when its disk refuses the write.
type failingReadyMark struct {
	*FileCustody
	fail *atomic.Bool
}

func (c failingReadyMark) MarkState(ctx context.Context, key, state string) error {
	if state == StateReady && c.fail.Load() {
		return errors.New("no space left on device")
	}
	return c.FileCustody.MarkState(ctx, key, state)
}

// When custody cannot mark a verified credential ready, the refresh reports
// the failure and the unverified state custody holds, activates nothing, and
// changes no status. The health says the credential is unverified and why,
// never ready, for an active connection as for an expired one. Once custody
// accepts writes again, the next renewal verifies and activates it without
// another token request.
func TestRefreshActivatesNothingWhenCustodyCannotMarkTheCredentialReady(t *testing.T) {
	cases := []struct {
		name string
		// prepare leaves the fixture one refresh away from marking a
		// verified credential ready.
		prepare func(t *testing.T, fixture oauthFixture)
	}{
		{"after the token response", func(*testing.T, oauthFixture) {}},
		{"when an unverified credential is checked again", func(t *testing.T, fixture oauthFixture) {
			base := fixture.manager.client.Transport
			fixture.manager.client.Transport = identityFails(base, func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset by peer") })
			if refreshed, _ := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); refreshed != StateUnverified {
				t.Fatalf("setup refresh returned %s", refreshed)
			}
			fixture.manager.client.Transport = base
		}},
	}
	for _, initial := range []string{store.ConnectionExpired, store.ConnectionActive} {
		for _, tc := range cases {
			t.Run(initial+" "+tc.name, func(t *testing.T) {
				fixture := expiredRotatingOperator(t, newHostedState(t))
				if initial == store.ConnectionExpired {
					// A failed token refresh earlier left the connection expired.
					if _, err := fixture.store.SetConnectionStatus(t.Context(), fixture.connection.ConnectionID, store.ConnectionExpired, "oauth token refresh failed", fixture.clock.Now().UnixMilli()); err != nil {
						t.Fatal(err)
					}
				}
				tc.prepare(t, fixture)
				fail := &atomic.Bool{}
				fail.Store(true)
				fixture.manager.custody = failingReadyMark{FileCustody: fixture.custody, fail: fail}
				tokens := fixture.tokenCalls.Load()
				refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
				connection := fixture.inspect(t)
				stored := fixture.record(t)
				if refreshed != StateUnverified || err == nil || !errors.Is(err, errCustodyWrite) {
					t.Fatalf("refresh returned %s %v, want the custody write failure and the unverified state custody holds", refreshed, err)
				}
				if stored.State != StateUnverified || connection.Status != initial || connection.HealthState != StateUnverified || connection.HealthReason != custodyWriteFailedReason {
					t.Fatalf("custody %s, connection %s health %s (%s); want unverified custody under an unchanged %s connection whose health says so", stored.State, connection.Status, connection.HealthState, connection.HealthReason, initial)
				}

				fail.Store(false)
				if err = fixture.manager.RenewExpired(t.Context()); err != nil {
					t.Fatal(err)
				}
				connection = fixture.inspect(t)
				if got := fixture.record(t); got.State != StateReady || got.Credential != stored.Credential || connection.Status != store.ConnectionActive || connection.HealthState != StateReady {
					t.Fatalf("after custody recovered: custody %s (same credential %v), connection %s health %s", got.State, got.Credential == stored.Credential, connection.Status, connection.HealthState)
				}
				if sent := fixture.tokenCalls.Load() - tokens; sent > 1 {
					t.Fatalf("%d token requests; the retry should only verify", sent)
				}
			})
		}
	}
}

// The token review's R2 demonstration, inverted: while the identity request
// runs, custody already holds the rotated refresh token, unverified. A
// process that dies then keeps the live grant, and the next refresh verifies
// it instead of asking for a new authorization.
func TestRefreshKeepsTheRotatedCredentialOnDiskDuringItsIdentityRequest(t *testing.T) {
	fixture := expiredRotatingOperator(t, newHostedState(t))
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	before := fixture.record(t)
	var during Record
	base := fixture.manager.client.Transport
	fixture.manager.client.Transport = identityFails(base, func(request *http.Request) (*http.Response, error) {
		record, err := fixture.custody.Get(context.WithoutCancel(request.Context()), key)
		if err != nil {
			t.Error(err)
		}
		during = record
		return nil, errors.New("simulated crash: the process dies here")
	})
	_, _ = fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	fixture.manager.client.Transport = base
	if during.Credential.RefreshToken == before.Credential.RefreshToken || during.State != StateUnverified {
		t.Fatalf("during the identity request custody held the pre-refresh refresh token: %v (state %s)", during.Credential.RefreshToken == before.Credential.RefreshToken, during.State)
	}
	// The crash: custody as it stood during the identity request.
	if err := fixture.custody.PutState(t.Context(), key, during.Credential, during.State); err != nil {
		t.Fatal(err)
	}
	tokens := fixture.tokenCalls.Load()
	state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if state != StateReady || err != nil || fixture.inspect(t).Status != store.ConnectionActive || fixture.tokenCalls.Load() != tokens {
		t.Fatalf("refresh after the simulated crash: %s %v; connection %s; %d token requests", state, err, fixture.inspect(t).Status, fixture.tokenCalls.Load()-tokens)
	}
}

// The token review's R3 demonstration, inverted: a transient identity failure
// after a Google refresh that does not rotate changes no connection status,
// so the pending provider question and action intent stay pending.
func TestTransientIdentityFailureLeavesPendingWorkAlone(t *testing.T) {
	fixture := newOAuthFixtureIn(t, newHostedState(t), "google")
	fixture.connect(t)
	rows := seedPendingRows(t, fixture.subject())
	fixture.clock.Add(2 * time.Hour)
	base := fixture.manager.client.Transport
	fixture.manager.client.Transport = identityFails(base, func(request *http.Request) (*http.Response, error) {
		return syntheticTokenFailure(request, http.StatusServiceUnavailable, `{}`), nil
	})
	state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	fixture.manager.client.Transport = base
	connection := fixture.inspect(t)
	if state != StateUnverified || err == nil || connection.Status != store.ConnectionActive || connection.HealthState != StateUnverified {
		t.Fatalf("refresh %s (%v); connection %s health %s", state, err, connection.Status, connection.HealthState)
	}
	if question, intent := rows.states(t, fixture.store); question != "pending" || intent != "pending" {
		t.Fatalf("one transient identity failure moved the question to %s and the intent to %s", question, intent)
	}
}

// A retry that changes nothing writes nothing: while the identity endpoint
// keeps failing, renewal checks again each tick, but the connection row is
// written once, when its health first says the credential is unverified.
func TestUnverifiedRetryThatChangesNothingWritesNothing(t *testing.T) {
	fixture := expiredRotatingOperator(t, newHostedState(t))
	base := fixture.manager.client.Transport
	var identityCalls atomic.Int64
	fixture.manager.client.Transport = identityByToken(base, &identityCalls, func(request *http.Request, _ string) (*http.Response, error) {
		return syntheticTokenFailure(request, http.StatusServiceUnavailable, `{}`), nil
	})
	if refreshed, _ := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); refreshed != StateUnverified {
		t.Fatalf("refresh returned %s", refreshed)
	}
	first := fixture.inspect(t)
	tokens := fixture.tokenCalls.Load()
	for range 5 {
		fixture.clock.Add(time.Minute)
		_ = fixture.manager.RenewExpired(t.Context())
	}
	after := fixture.inspect(t)
	if after.UpdatedAt != first.UpdatedAt || after.CheckedAt != first.CheckedAt || after.HealthReason != first.HealthReason || after.Status != store.ConnectionActive {
		t.Fatalf("retries rewrote the connection: updated %d -> %d, checked %d -> %d, %s", first.UpdatedAt, after.UpdatedAt, first.CheckedAt, after.CheckedAt, after.Status)
	}
	if got := identityCalls.Load(); got != 6 || fixture.tokenCalls.Load() != tokens {
		t.Fatalf("%d identity requests and %d token requests over one refresh and five ticks, want 6 and 0", got, fixture.tokenCalls.Load()-tokens)
	}
}

// unverifiedWithoutExpiry is a connected operator OAuth connection whose
// rotated credential is stored unverified, after a transient identity
// failure, with no known expiry.
func unverifiedWithoutExpiry(t *testing.T) (oauthFixture, Record) {
	t.Helper()
	fixture := expiredRotatingOperator(t, newHostedState(t))
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	base := fixture.manager.client.Transport
	fixture.manager.client.Transport = identityFails(base, func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset by peer") })
	if refreshed, _ := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); refreshed != StateUnverified {
		t.Fatalf("setup refresh returned %s", refreshed)
	}
	fixture.manager.client.Transport = base
	// The token response carried no expires_in.
	stored := fixture.record(t)
	stored.Credential.ExpiresAt = 0
	if err := fixture.custody.PutState(t.Context(), key, stored.Credential, StateUnverified); err != nil {
		t.Fatal(err)
	}
	return fixture, stored
}

// The token review's R1 demonstration, inverted. An unverified credential
// with no known expiry, whose access token the identity endpoint refuses
// (401), is renewed with its refresh token instead of being checked again
// forever, and the next tick verifies the renewed credential.
func TestUnverifiedCredentialWhoseAccessTokenIsRejectedIsRenewed(t *testing.T) {
	setup := unverifiedWithoutExpiry

	t.Run("the renewed credential verifies", func(t *testing.T) {
		fixture, stale := setup(t)
		rows := seedPendingRows(t, fixture.subject())
		var identityCalls atomic.Int64
		fixture.manager.client.Transport = identityByToken(fixture.manager.client.Transport, &identityCalls, func(request *http.Request, accessToken string) (*http.Response, error) {
			if accessToken == stale.Credential.AccessToken {
				return syntheticTokenFailure(request, http.StatusUnauthorized, `{"error":"invalid_token"}`), nil
			}
			return syntheticTokenFailure(request, http.StatusOK, `{"sub":"acct","email":"acct@example.test"}`), nil
		})
		tokens := fixture.tokenCalls.Load()
		fixture.clock.Add(time.Minute)
		_ = fixture.manager.RenewExpired(t.Context())
		renewed := fixture.record(t)
		connection := fixture.inspect(t)
		if renewed.State != StateUnverified || renewed.Credential.RefreshToken == stale.Credential.RefreshToken || renewed.Credential.IdentityRefusal != identityRenewedAfterRefusal || fixture.tokenCalls.Load()-tokens != 1 || identityCalls.Load() != 1 {
			t.Fatalf("first tick: custody %s, renewed=%v, %d token and %d identity requests", renewed.State, renewed.Credential.RefreshToken != stale.Credential.RefreshToken, fixture.tokenCalls.Load()-tokens, identityCalls.Load())
		}
		if connection.Status != store.ConnectionActive || connection.HealthReason != identityTokenRejectedReason || !strings.Contains(connection.HealthReason, "oauth start") {
			t.Fatalf("first tick: connection %s (%s)", connection.Status, connection.HealthReason)
		}
		fixture.clock.Add(time.Minute)
		_ = fixture.manager.RenewExpired(t.Context())
		connection = fixture.inspect(t)
		// Verification clears the refusal mark in the same write.
		accepted := renewed.Credential
		accepted.IdentityRefusal = ""
		if got := fixture.record(t); got.State != StateReady || got.Credential != accepted || connection.Status != store.ConnectionActive || fixture.tokenCalls.Load()-tokens != 1 || identityCalls.Load() != 2 {
			t.Fatalf("second tick: custody %s (mark %q), connection %s, %d token and %d identity requests", got.State, got.Credential.IdentityRefusal, connection.Status, fixture.tokenCalls.Load()-tokens, identityCalls.Load())
		}
		if question, intent := rows.states(t, fixture.store); question != "pending" || intent != "pending" {
			t.Fatalf("question %s, intent %s", question, intent)
		}
	})

	t.Run("a credential with no refresh token needs a new authorization", func(t *testing.T) {
		fixture, stale := setup(t)
		key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
		stale.Credential.RefreshToken = ""
		if err := fixture.custody.PutState(t.Context(), key, stale.Credential, StateUnverified); err != nil {
			t.Fatal(err)
		}
		var identityCalls atomic.Int64
		fixture.manager.client.Transport = identityByToken(fixture.manager.client.Transport, &identityCalls, func(request *http.Request, _ string) (*http.Response, error) {
			return syntheticTokenFailure(request, http.StatusForbidden, `{}`), nil
		})
		tokens := fixture.tokenCalls.Load()
		state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
		connection := fixture.inspect(t)
		if state != StateReauthRequired || err == nil || connection.Status != store.ConnectionReauthRequired || connection.HealthReason != identityTokenRejectedWithoutRefreshReason || fixture.tokenCalls.Load() != tokens {
			t.Fatalf("refresh %s %v; connection %s (%s); %d token requests", state, err, connection.Status, connection.HealthReason, fixture.tokenCalls.Load()-tokens)
		}
	})
}
