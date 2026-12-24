package auth

import (
	"context"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// A connection's stored health is a cached description of its credential,
// written only by the settlement or status change that last decided it.
// Credential custody is the source of truth for whether that credential is
// usable, and a health write can fail after the custody write it describes,
// or before it without stopping it, and an access token expires with no
// write at all. So every surface that reports a connection's health reports
// ReportedHealth, read from custody at that moment, never the stored value
// alone. Nothing writes the derived health back: a derived value written
// into the cache would outlive the custody state it came from.

// Reasons a reported health gives when custody holds the credential in a
// state other than the ready one the stored health claims.
const (
	custodyExpiredReason        = "the oauth credential's access token has expired, so it is not used; the next renewal or oauth refresh renews it, or run oauth start to authorize it again"
	custodyReauthRequiredReason = "credential custody holds a credential that needs a new authorization, so it is not used; run oauth start to authorize it again"
	custodyLockedReason         = "credential custody cannot be read with its key, so the credential is not used; restore the custody key or run oauth start to authorize it again"
)

// ReportedHealth gives the health state and reason to report for a
// connection whose stored health is healthState and healthReason and whose
// credential custody reads custodyState. A stored ready health is reported
// only while custody holds the credential ready: otherwise the custody state
// is reported, with a reason for it. Any other stored health already says the
// credential is not ready, with the reason its writer gave, and is reported
// as stored.
func ReportedHealth(healthState, healthReason, custodyState string) (string, string) {
	if healthState != StateReady || custodyState == StateReady {
		return healthState, healthReason
	}
	switch custodyState {
	case StateUnverified:
		return StateUnverified, IdentityUnverifiedReason
	case StateExpired:
		return StateExpired, custodyExpiredReason
	case StateReauthRequired:
		return StateReauthRequired, custodyReauthRequiredReason
	case StateLocked:
		return StateLocked, custodyLockedReason
	default:
		return StateUnavailable, custodyUnavailableReason
	}
}

// ReportConnection returns connection with the health ReportedHealth derives
// for it. Custody is read only when the stored health reads ready, the one
// stored value custody can contradict.
func ReportConnection(ctx context.Context, custody Custody, connection store.Connection) store.Connection {
	if connection.HealthState != StateReady {
		return connection
	}
	state := custody.State(ctx, CredentialKey(connection.ConnectionID, connection.AccountEpoch))
	connection.HealthState, connection.HealthReason = ReportedHealth(connection.HealthState, connection.HealthReason, state)
	return connection
}

// ObserveConnection reads connection's credential custody once, for the
// connection's own account epoch, and returns the connection with the health
// ReportedHealth derives from that state, together with the state itself. A
// response that reports both a custody state and a health takes them from
// one ObserveConnection, so they describe one observation.
func ObserveConnection(ctx context.Context, custody Custody, connection store.Connection) (store.Connection, string) {
	state := custody.State(ctx, CredentialKey(connection.ConnectionID, connection.AccountEpoch))
	connection.HealthState, connection.HealthReason = ReportedHealth(connection.HealthState, connection.HealthReason, state)
	return connection, state
}

// ReportConnections returns a copy of connections with the health
// ReportConnection gives each.
func ReportConnections(ctx context.Context, custody Custody, connections []store.Connection) []store.Connection {
	if connections == nil {
		return nil
	}
	reported := make([]store.Connection, len(connections))
	for i, connection := range connections {
		reported[i] = ReportConnection(ctx, custody, connection)
	}
	return reported
}
