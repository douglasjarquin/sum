package host

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// changingCustody is the host's credential custody with armed changes: each
// state read made through it after arm first runs the next armed change, so
// custody changes in the middle of the request that reads it.
type changingCustody struct {
	auth.Custody
	mu      sync.Mutex
	reads   int
	changes []func()
}

func (c *changingCustody) arm(changes ...func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads, c.changes = 0, changes
}

func (c *changingCustody) readCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

func (c *changingCustody) State(ctx context.Context, key string) string {
	c.mu.Lock()
	c.reads++
	var change func()
	if len(c.changes) > 0 {
		change, c.changes = c.changes[0], c.changes[1:]
	}
	c.mu.Unlock()
	if change != nil {
		change()
	}
	return c.Custody.State(ctx, key)
}

// startChangingCustodyHost starts a host whose own custody reads go through a
// changingCustody over its file custody.
func startChangingCustodyHost(t *testing.T, dir string) (*Host, chan error, *changingCustody) {
	t.Helper()
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	custody := &changingCustody{Custody: h.custody}
	h.custody = custody
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	return h, done, custody
}

// An inspection or health check reports one custody observation: when the
// credential's access token expires in the middle of the request, the custody
// state and the health it reports both describe the one custody read it made,
// never a ready custody state beside an expired health or the reverse.
func TestConnectionInspectionReportsOneCustodyObservation(t *testing.T) {
	dir := hostDir(t)
	h, done, custody := startChangingCustodyHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	for _, command := range []string{"inspect-connection", "connection-health"} {
		connection := seedReportedHealthConnection(t, h, socket, "acct-"+command)
		key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
		custody.arm(func() {
			record, err := custody.Custody.Get(ctx, key)
			if err != nil {
				t.Error(err)
				return
			}
			record.Credential.ExpiresAt = time.Now().Add(-time.Minute).UnixMilli()
			if err = custody.Custody.Put(ctx, key, record.Credential); err != nil {
				t.Error(err)
			}
		})
		response, err := protocol.Call(ctx, socket, protocol.Request{Command: command, ConnectionID: connection.ConnectionID})
		if err != nil || response.Connection == nil {
			t.Fatalf("%s: %+v %v", command, response, err)
		}
		if response.CredentialState != auth.StateExpired || response.Connection.HealthState != auth.StateExpired {
			t.Errorf("%s reported custody %s beside health %s, want both from one read: expired", command, response.CredentialState, response.Connection.HealthState)
		}
		if reads := custody.readCount(); reads != 1 {
			t.Errorf("%s read credential custody %d times, want once", command, reads)
		}
	}
}

// An account replacement that lands in the middle of an inspection or health
// check never yields a response that names the replaced account epoch beside
// the new one's custody, or the reverse: the response reports the newer row
// and that row's own custody and health.
func TestConnectionInspectionNeverMixesAReplacedAccountEpoch(t *testing.T) {
	dir := hostDir(t)
	h, done, custody := startChangingCustodyHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	for _, command := range []string{"inspect-connection", "connection-health"} {
		prior := seedReportedHealthConnection(t, h, socket, "acct-prior-"+command)
		replacement := make(chan store.Connection, 1)
		custody.arm(func() {
			spec := hostConnectionSpec("https://mcp.example.test/mcp")
			spec.AccountID = "acct-replacement-" + command
			replaced, err := h.replaceConnectionAccount(ctx, prior.ConnectionID, *spec, time.Now().UnixMilli())
			replacement <- replaced
			if err != nil {
				t.Error(err)
				return
			}
			key := auth.CredentialKey(replaced.ConnectionID, replaced.AccountEpoch)
			if err = custody.Custody.Put(ctx, key, auth.Credential{AccessToken: "access-replacement", RefreshToken: "refresh-replacement", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
				t.Error(err)
				return
			}
			if err = h.store.ActivateConnectionForEpoch(ctx, replaced.ConnectionID, replaced.AccountEpoch, "oauth credential identity verified", time.Now().UnixMilli()); err != nil {
				t.Error(err)
			}
		})
		response, err := protocol.Call(ctx, socket, protocol.Request{Command: command, ConnectionID: prior.ConnectionID})
		if err != nil || response.Connection == nil {
			t.Fatalf("%s: %+v %v", command, response, err)
		}
		var replaced store.Connection
		select {
		case replaced = <-replacement:
		default:
			t.Fatalf("%s: the replacement did not run during the request", command)
		}
		if replaced.AccountEpoch == "" || replaced.AccountEpoch == prior.AccountEpoch {
			t.Fatalf("%s: the replacement did not land: epoch %q", command, replaced.AccountEpoch)
		}
		got := response.Connection
		if got.AccountEpoch != replaced.AccountEpoch || got.AccountID != replaced.AccountID {
			t.Errorf("%s reported account %s epoch %s, want the replacement's %s epoch %s", command, got.AccountID, got.AccountEpoch, replaced.AccountID, replaced.AccountEpoch)
		}
		if response.CredentialState != auth.StateReady || got.HealthState != auth.StateReady {
			t.Errorf("%s reported custody %s beside health %s, want the replacement's own: ready", command, response.CredentialState, got.HealthState)
		}
		if reads := custody.readCount(); reads != 2 {
			t.Errorf("%s read credential custody %d times, want once for each account epoch it saw", command, reads)
		}
	}
}

// A connection whose account is replaced again before every custody read is
// never reported from a mix of epochs: once the bounded number of
// observations is spent, the request fails and reports no connection.
func TestConnectionInspectionRefusesAConnectionWhoseAccountKeepsChanging(t *testing.T) {
	dir := hostDir(t)
	h, done, custody := startChangingCustodyHost(t, dir)
	defer func() { stopTestHost(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	prior := seedReportedHealthConnection(t, h, socket, "acct-prior")
	replace := func(account string) func() {
		return func() {
			spec := hostConnectionSpec("https://mcp.example.test/mcp")
			spec.AccountID = account
			if _, err := h.replaceConnectionAccount(ctx, prior.ConnectionID, *spec, time.Now().UnixMilli()); err != nil {
				t.Error(err)
			}
		}
	}
	custody.arm(replace("acct-first"), replace("acct-second"), replace("acct-third"))
	response, err := protocol.Call(ctx, socket, protocol.Request{Command: "inspect-connection", ConnectionID: prior.ConnectionID})
	if err == nil || !strings.Contains(err.Error(), "kept changing") || response.Connection != nil || response.CredentialState != "" {
		t.Fatalf("inspect-connection of a connection that kept changing: %+v %v", response, err)
	}
	if reads := custody.readCount(); reads != 3 {
		t.Errorf("inspect-connection read credential custody %d times, want 3", reads)
	}
}
