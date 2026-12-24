package host

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func connectionCommand(command string) bool {
	switch command {
	case "register-connection", "list-connections", "inspect-connection", "connection-health", "pause-connection", "resume-connection", "replace-connection-account", "reconnect-connection", "remove-connection", "grant-connection", "revoke-connection-grant", "list-connection-grants", "start-connection-auth", "complete-connection-auth", "confirm-connection-identity", "refresh-connection-auth", "invoke-action", "reconcile-action", "issue-capability", "list-provider-questions", "inspect-provider-question", "settle-provider-question", "reconcile-provider-question":
		return true
	default:
		return false
	}
}

func connectionNow(h *Host) int64 {
	if h != nil {
		return h.currentTime().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func scrubSensitive(message string, req protocol.Request) string {
	for _, secret := range []string{req.ClientSecret, req.RelaySecret, req.OAuthCode} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	return message
}

func (h *Host) pauseConnection(ctx context.Context, connectionID string, now int64) (store.Connection, error) {
	unlock := h.store.LockConnection(connectionID)
	defer unlock()
	return h.store.PauseConnection(ctx, connectionID, now)
}

func (h *Host) resumeConnection(ctx context.Context, connectionID string, now int64) (store.Connection, error) {
	unlock := h.store.LockConnection(connectionID)
	defer unlock()
	return h.store.ResumeConnection(ctx, connectionID, now)
}

func (h *Host) replaceConnectionAccount(ctx context.Context, connectionID string, spec store.ConnectionSpec, now int64) (store.Connection, error) {
	unlock := h.store.LockConnection(connectionID)
	defer unlock()
	prior, err := h.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return store.Connection{}, err
	}
	connection, err := h.store.ReplaceConnectionAccount(ctx, connectionID, spec, now)
	if err != nil {
		return connection, err
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	cleanupErr := h.oauth.DiscardEpoch(cleanupCtx, connectionID, prior.AccountEpoch)
	cancel()
	if cleanupErr != nil {
		return connection, errors.New("account replaced, but prior credential custody cleanup failed")
	}
	return connection, nil
}

func (h *Host) removeConnection(ctx context.Context, connectionID string, now int64) (store.Connection, error) {
	unlock := h.store.LockConnection(connectionID)
	defer unlock()
	prior, err := h.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return store.Connection{}, err
	}
	connection, err := h.store.RemoveConnection(ctx, connectionID, now)
	if err != nil {
		return connection, err
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	cleanupErr := h.oauth.DiscardConnection(cleanupCtx, connectionID, prior.AccountEpoch)
	cancel()
	if cleanupErr != nil {
		return connection, errors.New("connection removed, but credential custody cleanup failed")
	}
	return connection, nil
}

func (h *Host) handleConnectionCommand(req protocol.Request) protocol.Response {
	response := emptyProtocolResponse(false)
	now := connectionNow(h)
	ctx := h.requestContext()
	var err error
	// observed is set by a command whose response already reports its
	// connection from one custody observation (observeConnection), so its
	// health is not read from custody a second time.
	observed := false
	switch req.Command {
	case "register-connection":
		if req.ConnectionSpec == nil {
			err = errors.New("connection spec is required")
			break
		}
		var connection store.Connection
		connection, err = h.store.RegisterConnection(ctx, *req.ConnectionSpec, now)
		if err == nil {
			response.Connection = &connection
		}
	case "list-connections":
		var connections []store.Connection
		connections, err = h.store.ListConnections(ctx)
		response.Connections = connections
	case "inspect-connection":
		observed = true
		var connection store.Connection
		var state string
		connection, state, err = h.observeConnection(ctx, req.ConnectionID)
		if err == nil {
			response.Connection = &connection
			response.CredentialState = state
		}
	case "connection-health":
		observed = true
		err = h.connectionHealth(ctx, req.ConnectionID, &response)
	case "pause-connection":
		var connection store.Connection
		connection, err = h.pauseConnection(ctx, req.ConnectionID, now)
		if err == nil {
			response.Connection = &connection
		}
	case "resume-connection":
		var connection store.Connection
		connection, err = h.resumeConnection(ctx, req.ConnectionID, now)
		if err == nil {
			response.Connection = &connection
		}
	case "replace-connection-account", "reconnect-connection":
		if req.ConnectionSpec == nil {
			err = errors.New("replacement connection spec is required")
			break
		}
		var connection store.Connection
		connection, err = h.replaceConnectionAccount(ctx, req.ConnectionID, *req.ConnectionSpec, now)
		if err == nil {
			response.Connection = &connection
		}
	case "remove-connection":
		var connection store.Connection
		connection, err = h.removeConnection(ctx, req.ConnectionID, now)
		if err == nil {
			response.Connection = &connection
		}
	case "grant-connection":
		if req.GrantSpec == nil {
			err = errors.New("connection grant spec is required")
			break
		}
		var grant store.ConnectionGrant
		grant, err = h.store.GrantConnection(ctx, *req.GrantSpec, now)
		if err == nil {
			response.ConnectionGrant = &grant
		}
	case "revoke-connection-grant":
		var grant store.ConnectionGrant
		grant, err = h.store.RevokeConnectionGrant(ctx, req.GrantID, now)
		if err == nil {
			response.ConnectionGrant = &grant
		}
	case "list-connection-grants":
		var grants []store.ConnectionGrant
		grants, err = h.store.ListConnectionGrants(ctx, req.ConnectionID)
		response.ConnectionGrants = grants
	case "start-connection-auth":
		if req.OAuthConfig == nil {
			err = errors.New("oauth config is required")
			break
		}
		authCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var started auth.StartResult
		started, err = h.oauth.StartAuth(authCtx, auth.FlowInput{Config: *req.OAuthConfig, ClientSecret: req.ClientSecret, RelaySecret: req.RelaySecret, RegisterClient: req.RegisterOAuthClient})
		cancel()
		if err == nil {
			response.AuthAttemptID = started.AttemptID
			response.AuthorizationURL = started.AuthorizationURL
			response.AuthExpiresAt = started.ExpiresAt
			response.OAuthClientRegistration = started.ClientRegistration
		}
	case "complete-connection-auth":
		authCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var binding *store.IdentityBinding
		binding, err = h.oauth.CompleteAuth(authCtx, auth.CallbackInput{ConnectionID: req.ConnectionID, AttemptID: req.OAuthAttemptID, State: req.OAuthState, Code: req.OAuthCode, Issuer: req.OAuthIssuer, RelayTime: req.RelayTime, RelaySignature: req.RelaySignature, IdentityConfirmation: req.OAuthIdentityConfirmation})
		cancel()
		if err == nil {
			response.OAuthIdentityBinding = binding
			response.CredentialState = h.oauth.CredentialState(ctx, req.ConnectionID)
		}
	case "confirm-connection-identity":
		if req.OAuthIdentityConfirmation != "accept" && req.OAuthIdentityConfirmation != "decline" {
			err = errors.New("identity confirmation must be accept or decline")
			break
		}
		authCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var binding *store.IdentityBinding
		binding, err = h.oauth.ConfirmIdentity(authCtx, req.ConnectionID, req.OAuthAttemptID, req.OAuthIdentityConfirmation == "accept")
		cancel()
		if err == nil {
			response.OAuthIdentityBinding = binding
			response.CredentialState = h.oauth.CredentialState(ctx, req.ConnectionID)
		}
	case "refresh-connection-auth":
		refreshCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var state string
		state, err = h.oauth.Refresh(refreshCtx, req.ConnectionID)
		cancel()
		response.CredentialState = state
	case "invoke-action":
		invokeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		var result connections.InvokeResult
		result, err = h.gateway.Invoke(invokeCtx, connections.InvokeInput{ConnectionID: req.ConnectionID, ActionID: req.ActionID, Input: req.Input, GrantID: req.GrantID, TaskID: req.TaskID, AttemptID: req.AttemptID, RunID: req.RunID, StepID: req.StepID, IdempotencyKey: req.IdempotencyKey, Capability: req.CapabilityToken})
		cancel()
		if result.Intent != nil {
			response.ActionIntent = result.Intent
		}
		if len(result.Receipt) != 0 {
			response.ActionReceipt = result.Receipt.Clone()
		}
		if result.Question != nil {
			response.ProviderQuestion = result.Question
		}
	case "reconcile-action":
		reconcileCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		var intent store.ActionIntent
		intent, err = h.gateway.ReconcileAction(reconcileCtx, req.ActionCallID)
		cancel()
		if err == nil {
			response.ActionIntent = &intent
			if intent.RunID != 0 {
				h.notifyRoutineService()
			}
		}
	case "issue-capability":
		var token string
		token, err = connections.IssueCapability(ctx, h.store, h.custody, connections.CapabilityInput{ConnectionID: req.ConnectionID, GrantID: req.GrantID, ActionID: req.ActionID, TargetScope: req.TargetScope, TaskID: req.TaskID, AttemptID: req.AttemptID, RunID: req.RunID, StepID: req.StepID, ExpiresAt: req.ExpiresAt}, time.UnixMilli(now))
		if err == nil {
			response.CapabilityToken = token
		}
	case "list-provider-questions":
		var questions []store.ProviderQuestion
		questions, err = h.store.ListProviderQuestions(ctx, req.ConnectionID)
		response.ProviderQuestions = questions
	case "inspect-provider-question":
		var question store.ProviderQuestion
		question, err = h.store.InspectProviderQuestion(ctx, req.QuestionID)
		if err == nil {
			response.ProviderQuestion = &question
		}
	case "settle-provider-question":
		settledBy := req.SettledBy
		if settledBy == "" {
			settledBy = "local-user"
		}
		var question store.ProviderQuestion
		question, err = h.gateway.SettleProviderQuestion(ctx, connections.QuestionSettlementInput{QuestionID: req.QuestionID, ProviderRequestID: req.ProviderRequestID, RequestVersion: req.ProviderRequestVersion, Operation: req.QuestionOperation, Choice: req.Choice, SettledBy: settledBy, IdempotencyKey: req.RequestID})
		if question.QuestionID != "" {
			response.ProviderQuestion = &question
		}
		if err == nil || question.State == "allowed" || question.State == "declined" {
			if question.OriginatingRunID != 0 {
				h.notifyRoutineService()
			}
		}
	case "reconcile-provider-question":
		var question store.ProviderQuestion
		question, err = h.gateway.ReconcileQuestionSettlement(ctx, req.QuestionID)
		if question.QuestionID != "" {
			response.ProviderQuestion = &question
		}
		if question.State == "allowed" && question.OriginatingRunID != 0 {
			h.notifyRoutineService()
		}
	default:
		err = errors.New("unknown connection command")
	}
	if err != nil {
		response.Error = scrubSensitive(err.Error(), req)
	}
	if !observed {
		h.reportConnectionHealth(ctx, &response)
	}
	return response
}

// reportConnectionHealth gives every connection a response carries the
// health its credential custody supports (auth.ReportedHealth), never a
// stored ready health over a credential custody does not offer.
func (h *Host) reportConnectionHealth(ctx context.Context, response *protocol.Response) {
	if response.Connection != nil {
		connection := auth.ReportConnection(ctx, h.custody, *response.Connection)
		response.Connection = &connection
	}
	response.Connections = auth.ReportConnections(ctx, h.custody, response.Connections)
}

// observeConnectionAttempts bounds how many account replacements one
// observation waits out before it reports that the connection kept changing.
const observeConnectionAttempts = 3

// observeConnection reads a connection's row and its credential custody as one
// observation: custody is read once, for the account epoch of the row it
// reports, and the reported health is derived from that same custody state.
// The row is read again afterwards only to confirm that its account epoch did
// not change meanwhile; if a replacement landed, the observation is taken
// again from the newer row, so a response never names one account epoch and
// reports another's custody.
func (h *Host) observeConnection(ctx context.Context, connectionID string) (store.Connection, string, error) {
	connection, err := h.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return store.Connection{}, "", err
	}
	for range observeConnectionAttempts {
		observed, state := auth.ObserveConnection(ctx, h.custody, connection)
		current, err := h.store.InspectConnection(ctx, connectionID)
		if err != nil {
			return store.Connection{}, "", err
		}
		if current.AccountEpoch == connection.AccountEpoch {
			return observed, state, nil
		}
		connection = current
	}
	return store.Connection{}, "", errors.New("the connection's account kept changing while it was read; read it again")
}

func (h *Host) connectionHealth(ctx context.Context, connectionID string, response *protocol.Response) error {
	connection, state, err := h.observeConnection(ctx, connectionID)
	if err != nil {
		return err
	}
	response.Connection, response.CredentialState = &connection, state
	if _, err = h.store.LoadOAuthConfig(ctx, connectionID); err != nil {
		return nil
	}
	if state != auth.StateExpired && state != auth.StateUnverified && !auth.RecoveryDue(connection.Status, state) {
		return nil
	}
	refreshCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	_, err = h.oauth.Refresh(refreshCtx, connectionID)
	cancel()
	// A failed refresh can still have settled a status or health reason, so
	// the response reports the connection as it stands now either way, from
	// one new observation.
	refreshed, refreshedState, observeErr := h.observeConnection(ctx, connectionID)
	if observeErr != nil {
		response.Connection, response.CredentialState = nil, ""
		return errors.Join(err, observeErr)
	}
	response.Connection, response.CredentialState = &refreshed, refreshedState
	return err
}

func (h *Host) credentialRenewalLoop() {
	defer h.worker.Done()
	if h == nil || h.oauth == nil {
		return
	}
	_ = h.oauth.RenewExpired(h.shutdownCtx)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-h.shutdownCtx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(h.shutdownCtx, 30*time.Second)
			_ = h.oauth.RenewExpired(ctx)
			cancel()
		}
	}
}

// settlementRecoveryLoop reconciles provider-question settlements that were
// journaled but never remotely confirmed before a restart or a lost response.
// Reconciliation always reads the provider's own settlement state first, so
// recovery never replays a settlement blindly. Runs unblocked by a confirmed
// settlement are woken through the routine service.
func (h *Host) settlementRecoveryLoop() {
	defer h.worker.Done()
	if h == nil || h.gateway == nil {
		return
	}
	recover := func(ctx context.Context) {
		settled, err := h.gateway.RecoverQuestionSettlements(ctx)
		if err != nil {
			return
		}
		for _, question := range settled {
			if question.State == "allowed" && question.OriginatingRunID != 0 {
				h.notifyRoutineService()
				return
			}
		}
	}
	ctx, cancel := context.WithTimeout(h.shutdownCtx, 30*time.Second)
	recover(ctx)
	cancel()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-h.shutdownCtx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(h.shutdownCtx, 30*time.Second)
			recover(ctx)
			cancel()
		}
	}
}
