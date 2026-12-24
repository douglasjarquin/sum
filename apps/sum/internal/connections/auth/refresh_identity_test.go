package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin what an operator-configured OAuth refresh stores when the
// identity check that follows its token response does not succeed. The
// provider rotates refresh tokens, so the response's refresh token is the only
// live one once the response arrives.

// expiredRotatingOperator is a connected operator-configured OAuth connection
// whose provider rotates refresh tokens and whose access token has expired.
func expiredRotatingOperator(t *testing.T, state hostedState) oauthFixture {
	t.Helper()
	fixture := newOAuthFixtureIn(t, state, "google")
	fixture.rotate.Store(true)
	fixture.connect(t)
	fixture.clock.Add(2 * time.Hour)
	return fixture
}

func (f oauthFixture) record(t *testing.T) Record {
	t.Helper()
	record, err := f.custody.Get(t.Context(), CredentialKey(f.connection.ConnectionID, f.connection.AccountEpoch))
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// identityFails lets the token request through and fails every identity
// request with fail.
func identityFails(base http.RoundTripper, fail func(*http.Request) (*http.Response, error)) http.RoundTripper {
	return roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/token" {
			return base.RoundTrip(request)
		}
		return fail(request)
	})
}

// subject gives the fixture's connection to the shared refresh test helpers.
func (f oauthFixture) subject() refreshSubject {
	return refreshSubject{store: f.store, custody: f.custody, manager: f.manager, connection: f.connection, clock: f.clock, transport: f.manager.client.Transport, tokenRequests: func() int { return int(f.tokenCalls.Load()) }}
}

// A rotated credential whose identity could not be verified is stored, but
// never as usable: custody reports it unverified, so no provider request uses
// it. The connection keeps its status, so its pending provider question and
// action intent are untouched, and only its health says the credential is
// unverified. A later renewal verifies it with the stored access token and
// sends no second token request.
func TestRefreshKeepsARotatedCredentialWhoseIdentityCouldNotBeVerified(t *testing.T) {
	cases := []struct {
		name string
		// transport wraps the provider's transport for the refresh; cancel
		// ends the refresh's context.
		transport func(base http.RoundTripper, cancel context.CancelFunc) http.RoundTripper
	}{
		{"the identity request fails on the network", func(base http.RoundTripper, _ context.CancelFunc) http.RoundTripper {
			return identityFails(base, func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset by peer") })
		}},
		{"the identity endpoint answers 503", func(base http.RoundTripper, _ context.CancelFunc) http.RoundTripper {
			return identityFails(base, func(request *http.Request) (*http.Response, error) {
				return syntheticTokenFailure(request, http.StatusServiceUnavailable, `{}`), nil
			})
		}},
		{"the refresh's context ends after the token response", func(base http.RoundTripper, cancel context.CancelFunc) http.RoundTripper {
			// The identity request then goes out under the ended context.
			return roundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.URL.Path != "/token" {
					return base.RoundTrip(request)
				}
				response, err := base.RoundTrip(request.WithContext(context.WithoutCancel(request.Context())))
				cancel()
				return response, err
			})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Its own state, so renewal reaches only this connection.
			fixture := expiredRotatingOperator(t, newHostedState(t))
			rows := seedPendingRows(t, fixture.subject())
			before := fixture.record(t)
			tokens := fixture.tokenCalls.Load()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			base := fixture.manager.client.Transport
			fixture.manager.client.Transport = tc.transport(base, cancel)
			refreshed, err := fixture.manager.Refresh(ctx, fixture.connection.ConnectionID)
			fixture.manager.client.Transport = base
			stored := fixture.record(t)
			connection := fixture.inspect(t)
			if sent := fixture.tokenCalls.Load() - tokens; sent != 1 {
				t.Fatalf("the refresh sent %d token requests, want 1", sent)
			}
			if stored.Credential.RefreshToken == before.Credential.RefreshToken || !strings.HasPrefix(stored.Credential.RefreshToken, "refresh-token-rotated-") {
				t.Fatal("the rotated refresh token was dropped; the previous one is already spent")
			}
			if refreshed != StateUnverified || err == nil {
				t.Fatalf("refresh returned %s %v, want %s with the identity failure", refreshed, err, StateUnverified)
			}
			if stored.State != StateUnverified || fixture.custody.State(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)) != StateUnverified || fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID) != StateUnverified {
				t.Fatalf("the unverified credential is stored as %s, want %s", stored.State, StateUnverified)
			}
			if connection.Status != store.ConnectionActive || connection.HealthState != StateUnverified || connection.HealthReason != IdentityUnverifiedReason {
				t.Fatalf("the connection is %s, health %s (%s), want it still %s with health %s (%s)", connection.Status, connection.HealthState, connection.HealthReason, store.ConnectionActive, StateUnverified, IdentityUnverifiedReason)
			}
			if question, intent := rows.states(t, fixture.store); question != "pending" || intent != "pending" {
				t.Fatalf("an identity check that did not complete moved the question to %s and the intent to %s", question, intent)
			}

			// The identity endpoint answers again: renewal verifies the stored
			// credential without another token request.
			if err = fixture.manager.RenewExpired(t.Context()); err != nil {
				t.Fatal(err)
			}
			verified := fixture.record(t)
			connection = fixture.inspect(t)
			if sent := fixture.tokenCalls.Load() - tokens; sent != 1 {
				t.Fatalf("verifying the stored credential sent %d more token requests", sent-1)
			}
			if verified.Credential != stored.Credential || verified.State != StateReady {
				t.Fatalf("after verification the credential changed or is %s, want the stored one %s", verified.State, StateReady)
			}
			if connection.Status != store.ConnectionActive || connection.HealthState != "ready" || connection.HealthReason != "oauth credential identity verified" {
				t.Fatalf("after verification the connection is %s, health %s (%s)", connection.Status, connection.HealthState, connection.HealthReason)
			}
			if question, intent := rows.states(t, fixture.store); question != "pending" || intent != "pending" {
				t.Fatalf("verification moved the question to %s and the intent to %s", question, intent)
			}
		})
	}
}

// When the unverified credential's access token has expired too, the next
// refresh renews it with the rotated refresh token it stored, and verifies
// the identity of that response.
func TestRefreshRenewsAnUnverifiedCredentialWithItsRotatedRefreshToken(t *testing.T) {
	fixture := expiredRotatingOperator(t, newHostedState(t))
	base := fixture.manager.client.Transport
	fixture.manager.client.Transport = identityFails(base, func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset by peer") })
	if refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); refreshed != StateUnverified || err == nil {
		t.Fatalf("refresh returned %s %v", refreshed, err)
	}
	fixture.manager.client.Transport = base
	stored := fixture.record(t)
	fixture.clock.Add(2 * time.Hour)
	tokens := fixture.tokenCalls.Load()
	refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	renewed := fixture.record(t)
	connection := fixture.inspect(t)
	if refreshed != StateReady || err != nil || fixture.tokenCalls.Load()-tokens != 1 {
		t.Fatalf("refresh returned %s %v after %d token requests", refreshed, err, fixture.tokenCalls.Load()-tokens)
	}
	if renewed.State != StateReady || renewed.Credential.RefreshToken == stored.Credential.RefreshToken || connection.Status != store.ConnectionActive || connection.HealthReason != "oauth credential renewed" {
		t.Fatalf("renewed credential %s, rotated=%v; connection %s (%s)", renewed.State, renewed.Credential.RefreshToken != stored.Credential.RefreshToken, connection.Status, connection.HealthReason)
	}
}

// A definite identity mismatch stores nothing usable and requires a new
// authorization, whether it comes with the token response or with the later
// check of an unverified credential. Neither sends a token request afterwards.
func TestRefreshIdentityMismatchRequiresReauthorization(t *testing.T) {
	const otherAccount = `{"sub":"different-account","email":"different@example.test","id":"different-account","workspace_id":"ws-1"}`
	t.Run("with the token response", func(t *testing.T) {
		fixture := expiredRotatingOperator(t, newHostedState(t))
		before := fixture.record(t)
		fixture.identity.Store(otherAccount)
		refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
		after := fixture.record(t)
		connection := fixture.inspect(t)
		if refreshed != StateReauthRequired || err == nil || !strings.Contains(err.Error(), "browser account does not match") {
			t.Fatalf("refresh returned %s %v", refreshed, err)
		}
		if after.Credential != before.Credential || after.State != StateReauthRequired {
			t.Fatalf("a mismatched refresh stored its credential or left custody %s", after.State)
		}
		if connection.Status != store.ConnectionReauthRequired {
			t.Fatalf("the connection is %s (%s), want %s", connection.Status, connection.HealthReason, store.ConnectionReauthRequired)
		}
		tokens := fixture.tokenCalls.Load()
		if err = fixture.manager.RenewExpired(t.Context()); err != nil || fixture.tokenCalls.Load() != tokens {
			t.Fatalf("renewal after a mismatch: %v, %d token requests", err, fixture.tokenCalls.Load()-tokens)
		}
	})
	t.Run("when an unverified credential is checked again", func(t *testing.T) {
		fixture := expiredRotatingOperator(t, newHostedState(t))
		base := fixture.manager.client.Transport
		fixture.manager.client.Transport = identityFails(base, func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset by peer") })
		if refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); refreshed != StateUnverified || err == nil {
			t.Fatalf("refresh returned %s %v", refreshed, err)
		}
		fixture.manager.client.Transport = base
		tokens := fixture.tokenCalls.Load()
		fixture.identity.Store(otherAccount)
		refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
		after := fixture.record(t)
		connection := fixture.inspect(t)
		if refreshed != StateReauthRequired || err == nil || !strings.Contains(err.Error(), "browser account does not match") {
			t.Fatalf("refresh returned %s %v", refreshed, err)
		}
		if after.State != StateReauthRequired || connection.Status != store.ConnectionReauthRequired || fixture.tokenCalls.Load() != tokens {
			t.Fatalf("custody %s, connection %s, %d token requests", after.State, connection.Status, fixture.tokenCalls.Load()-tokens)
		}
	})
}

// A refresh whose identity check fails while the operator pauses the
// connection stores the rotated credential unverified and leaves the
// connection paused; after resume it is verified before any provider request
// can use it.
func TestPausedConnectionKeepsAnUnverifiedCredentialUntilItIsVerified(t *testing.T) {
	fixture := expiredRotatingOperator(t, newHostedState(t))
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	base := fixture.manager.client.Transport
	fixture.manager.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/token" {
			return base.RoundTrip(request)
		}
		unlock := fixture.store.LockConnection(fixture.connection.ConnectionID)
		_, _ = fixture.store.PauseConnection(t.Context(), fixture.connection.ConnectionID, fixture.clock.Now().UnixMilli())
		unlock()
		return nil, errors.New("connection reset by peer")
	})
	refreshed, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	fixture.manager.client.Transport = base
	if refreshed != StateUnverified || err == nil {
		t.Fatalf("refresh returned %s %v", refreshed, err)
	}
	if connection := fixture.inspect(t); connection.Status != store.ConnectionPaused {
		t.Fatalf("the connection is %s, want it still paused", connection.Status)
	}
	if _, err = fixture.store.ResumeConnection(t.Context(), fixture.connection.ConnectionID, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if got := fixture.custody.State(t.Context(), key); got != StateUnverified {
		t.Fatalf("after resume custody reports %s, want %s so no provider request uses it", got, StateUnverified)
	}
	tokens := fixture.tokenCalls.Load()
	if err = fixture.manager.RenewExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, connection := fixture.custody.State(t.Context(), key), fixture.inspect(t); got != StateReady || connection.Status != store.ConnectionActive || fixture.tokenCalls.Load() != tokens {
		t.Fatalf("after renewal custody %s, connection %s, %d token requests", got, connection.Status, fixture.tokenCalls.Load()-tokens)
	}
}
