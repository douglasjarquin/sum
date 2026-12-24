package auth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin the second independent reviews' findings: a refusal is
// decided by its status alone, health never reads ready over a credential
// custody does not offer, and a renewal that fails after a refusal decides
// nothing.

// failingBody yields a little of a body and then fails, as a connection
// reset mid-response does.
type failingBody struct{ sent bool }

func (b *failingBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, `{"error":`), nil
	}
	return 0, errors.New("connection reset by peer")
}

func (b *failingBody) Close() error { return nil }

// A 401 or 403 from the identity endpoint is a refusal whatever its body: a
// body over the read limit, or one that fails mid-read, does not turn it into
// an inconclusive answer. The refused unverified credential is renewed, as
// for any refusal.
func TestIdentityRefusalIsDecidedByItsStatusBeforeItsBody(t *testing.T) {
	bodies := map[string]func() io.ReadCloser{
		"an oversized body":          func() io.ReadCloser { return io.NopCloser(strings.NewReader(strings.Repeat("x", 64*1024+1))) },
		"a body that fails mid-read": func() io.ReadCloser { return &failingBody{} },
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		for name, body := range bodies {
			t.Run(http.StatusText(status)+" with "+name, func(t *testing.T) {
				fixture, stale := unverifiedWithoutExpiry(t)
				var identityCalls atomic.Int64
				fixture.manager.client.Transport = identityByToken(fixture.manager.client.Transport, &identityCalls, func(request *http.Request, _ string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{}, Body: body(), Request: request}, nil
				})
				tokens := fixture.tokenCalls.Load()
				state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
				renewed := fixture.record(t)
				connection := fixture.inspect(t)
				if state != StateUnverified || err == nil || identityCalls.Load() != 1 || fixture.tokenCalls.Load()-tokens != 1 {
					t.Fatalf("refresh %s (%v) after %d identity and %d token requests; want the refused credential renewed", state, err, identityCalls.Load(), fixture.tokenCalls.Load()-tokens)
				}
				if renewed.Credential.AccessToken == stale.Credential.AccessToken || renewed.Credential.IdentityRefusal != identityRenewedAfterRefusal || connection.HealthReason != identityTokenRejectedReason {
					t.Fatalf("custody holds the renewed credential %v marked %q; health reason %q", renewed.Credential.AccessToken != stale.Credential.AccessToken, renewed.Credential.IdentityRefusal, connection.HealthReason)
				}
			})
		}
	}
}

// tokenEndpointFails fails every token request with answer and passes
// everything else to base. It counts the token requests it fails.
func tokenEndpointFails(base http.RoundTripper, calls *atomic.Int64, answer func(*http.Request) (*http.Response, error)) http.RoundTripper {
	return roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/token" {
			return base.RoundTrip(request)
		}
		calls.Add(1)
		return answer(request)
	})
}

// The token review's F1 demonstration, inverted. When the identity endpoint
// refuses an unverified credential's access token and the renewal that
// follows fails without a definite answer, nothing about the grant was
// decided and the access token has not expired: the status stays, the
// pending question and intent stay pending, and the credential stays as it
// was, unverified. Retries that change nothing write nothing, and once the
// token endpoint answers again the renewal and its check complete. A
// definite answer keeps its meaning.
func TestARenewalThatFailsAfterARefusalLeavesTheStatusAlone(t *testing.T) {
	failures := map[string]func(*http.Request) (*http.Response, error){
		"a 503": func(r *http.Request) (*http.Response, error) {
			return syntheticTokenFailure(r, http.StatusServiceUnavailable, `{}`), nil
		},
		"a network error": func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset by peer") },
		"another error code": func(r *http.Request) (*http.Response, error) {
			return syntheticTokenFailure(r, http.StatusBadRequest, `{"error":"temporarily_unavailable"}`), nil
		},
	}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			fixture, stale := unverifiedWithoutExpiry(t)
			rows := seedPendingRows(t, fixture.subject())
			base := fixture.manager.client.Transport
			var identityCalls, failedTokens atomic.Int64
			var accept atomic.Bool
			identity := identityByToken(base, &identityCalls, func(request *http.Request, accessToken string) (*http.Response, error) {
				if accept.Load() && accessToken != stale.Credential.AccessToken {
					return syntheticTokenFailure(request, http.StatusOK, `{"sub":"acct","email":"acct@example.test"}`), nil
				}
				return syntheticTokenFailure(request, http.StatusUnauthorized, `{"error":"invalid_token"}`), nil
			})
			down := tokenEndpointFails(identity, &failedTokens, fail)

			tickAfterRestart(t, fixture, down, time.Minute)
			first := fixture.inspect(t)
			if first.Status != store.ConnectionActive || first.HealthState != StateUnverified || first.HealthReason != identityRenewalAfterRefusalFailedReason || !strings.Contains(first.HealthReason, "oauth start") {
				t.Fatalf("after a failed renewal following a refusal the connection is %s, health %s (%s)", first.Status, first.HealthState, first.HealthReason)
			}
			for range 9 {
				tickAfterRestart(t, fixture, down, time.Minute)
			}
			after := fixture.inspect(t)
			if got := fixture.record(t); got.State != StateUnverified || got.Credential != stale.Credential {
				t.Fatalf("custody is %s with mark %q, want the stored credential unchanged and unverified", got.State, got.Credential.IdentityRefusal)
			}
			if after.UpdatedAt != first.UpdatedAt || after.Status != store.ConnectionActive {
				t.Fatalf("retries that changed nothing rewrote the connection: updated %d -> %d, %s", first.UpdatedAt, after.UpdatedAt, after.Status)
			}
			if identityCalls.Load() != 10 || failedTokens.Load() != 10 {
				t.Fatalf("ten ticks sent %d identity and %d token requests, want 10 of each", identityCalls.Load(), failedTokens.Load())
			}
			if question, intent := rows.states(t, fixture.store); question != "pending" || intent != "pending" {
				t.Fatalf("question %s, intent %s; a failed renewal decided nothing", question, intent)
			}

			// The token endpoint answers again: the renewal completes, and the
			// next tick verifies the renewed credential.
			accept.Store(true)
			tickAfterRestart(t, fixture, identity, time.Minute)
			if got := fixture.record(t); got.State != StateUnverified || got.Credential.IdentityRefusal != identityRenewedAfterRefusal {
				t.Fatalf("after the token endpoint recovered custody is %s with mark %q", got.State, got.Credential.IdentityRefusal)
			}
			tickAfterRestart(t, fixture, identity, time.Minute)
			if got, connection := fixture.record(t), fixture.inspect(t); got.State != StateReady || connection.Status != store.ConnectionActive || connection.HealthState != StateReady {
				t.Fatalf("after recovery custody %s, connection %s health %s", got.State, connection.Status, connection.HealthState)
			}
			if question, intent := rows.states(t, fixture.store); question != "pending" || intent != "pending" {
				t.Fatalf("question %s, intent %s after recovery", question, intent)
			}
		})
	}

	// A definite token-endpoint answer after a refusal keeps its meaning:
	// invalid_grant requires a new authorization, and invalid_client from
	// an operator-configured provider is a failed refresh, as without a
	// refusal.
	definite := []struct {
		body, status, reason string
	}{
		{`{"error":"invalid_grant"}`, store.ConnectionReauthRequired, "provider revoked the refresh grant"},
		{`{"error":"invalid_client"}`, store.ConnectionExpired, "oauth token refresh failed"},
	}
	for _, tc := range definite {
		t.Run(tc.body, func(t *testing.T) {
			fixture, _ := unverifiedWithoutExpiry(t)
			var identityCalls, tokenCalls atomic.Int64
			identity := identityByToken(fixture.manager.client.Transport, &identityCalls, func(request *http.Request, _ string) (*http.Response, error) {
				return syntheticTokenFailure(request, http.StatusUnauthorized, `{}`), nil
			})
			fixture.manager.client.Transport = tokenEndpointFails(identity, &tokenCalls, func(request *http.Request) (*http.Response, error) {
				return syntheticTokenFailure(request, http.StatusBadRequest, tc.body), nil
			})
			_, _ = fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
			if connection := fixture.inspect(t); connection.Status != tc.status || connection.HealthReason != tc.reason || tokenCalls.Load() != 1 {
				t.Fatalf("connection %s (%s) after %d token requests, want %s (%s)", connection.Status, connection.HealthReason, tokenCalls.Load(), tc.status, tc.reason)
			}
		})
	}
}

// healthWatchingCustody records the connection's health whenever a credential
// is stored as unverified, and can fail those writes.
type healthWatchingCustody struct {
	*FileCustody
	inspect func() store.Connection
	seen    *[]string
	fail    *atomic.Bool
}

func (c healthWatchingCustody) PutState(ctx context.Context, key string, credential Credential, state string) error {
	if state == StateUnverified {
		*c.seen = append(*c.seen, c.inspect().HealthState)
		if c.fail.Load() {
			return errors.New("no space left on device")
		}
	}
	return c.FileCustody.PutState(ctx, key, credential, state)
}

// The functional review's F2, for a connection whose health reads ready:
// health says unverified before custody stores the renewed credential as
// unverified, and stays so through the identity request, so a reader, or a
// host that restarts during that request, never sees ready health over it.
// The check then settles it ready.
func TestHealthIsUnverifiedWhileTheRenewedCredentialAwaitsItsCheck(t *testing.T) {
	fixture := expiredRotatingOperator(t, newHostedState(t))
	if connection := fixture.inspect(t); connection.Status != store.ConnectionActive || connection.HealthState != StateReady {
		t.Fatalf("setup: connection %s health %s", connection.Status, connection.HealthState)
	}
	var seen []string
	fixture.manager.custody = healthWatchingCustody{FileCustody: fixture.custody, inspect: func() store.Connection { return fixture.inspect(t) }, seen: &seen, fail: &atomic.Bool{}}
	base := fixture.manager.client.Transport
	var during store.Connection
	var duringCustody string
	fixture.manager.client.Transport = identityFails(base, func(request *http.Request) (*http.Response, error) {
		during = fixture.inspect(t)
		duringCustody = fixture.custody.State(context.WithoutCancel(request.Context()), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch))
		return base.RoundTrip(request)
	})
	state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if state != StateReady || err != nil {
		t.Fatalf("refresh %s %v", state, err)
	}
	if len(seen) != 1 || seen[0] != StateUnverified {
		t.Fatalf("custody stored the renewed credential as unverified under health %v, want unverified first", seen)
	}
	if duringCustody != StateUnverified || during.Status != store.ConnectionActive || during.HealthState != StateUnverified || during.HealthReason != IdentityUnverifiedReason {
		t.Fatalf("during the identity request custody %s, connection %s health %s (%s)", duringCustody, during.Status, during.HealthState, during.HealthReason)
	}
	if connection := fixture.inspect(t); connection.Status != store.ConnectionActive || connection.HealthState != StateReady {
		t.Fatalf("after the check the connection is %s, health %s", connection.Status, connection.HealthState)
	}
}

// The token review's advice A3 and the functional review's F2: when custody
// cannot store the renewed credential, an active connection keeps its status,
// its health gives the expired credential custody still holds, never ready,
// and the refresh reports that state rather than unavailable. Once custody
// accepts writes, renewal recovers it.
func TestAFailedKeepWriteReportsTheStateCustodyHolds(t *testing.T) {
	fixture := newOAuthFixtureIn(t, newHostedState(t), "google")
	fixture.connect(t)
	fixture.clock.Add(2 * time.Hour)
	var seen []string
	fail := &atomic.Bool{}
	fail.Store(true)
	fixture.manager.custody = healthWatchingCustody{FileCustody: fixture.custody, inspect: func() store.Connection { return fixture.inspect(t) }, seen: &seen, fail: fail}
	state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	connection := fixture.inspect(t)
	if state != StateExpired || !errors.Is(err, errCustodyWrite) {
		t.Fatalf("refresh %s %v, want the expired state custody holds and the write failure", state, err)
	}
	if got := fixture.custody.State(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)); got != StateExpired || len(seen) != 1 {
		t.Fatalf("custody %s after %d unverified writes", got, len(seen))
	}
	if connection.Status != store.ConnectionActive || connection.HealthState != StateExpired || connection.HealthReason != custodyWriteFailedReason {
		t.Fatalf("connection %s, health %s (%s)", connection.Status, connection.HealthState, connection.HealthReason)
	}

	fail.Store(false)
	if err = fixture.manager.RenewExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	connection = fixture.inspect(t)
	if got := fixture.record(t); got.State != StateReady || connection.Status != store.ConnectionActive || connection.HealthState != StateReady {
		t.Fatalf("after custody recovered: custody %s, connection %s health %s", got.State, connection.Status, connection.HealthState)
	}
}
