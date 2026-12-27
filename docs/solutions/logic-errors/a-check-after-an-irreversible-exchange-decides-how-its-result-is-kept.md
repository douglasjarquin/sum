---
title: A check after an irreversible exchange decides how its result is kept, not whether
date: 2026-12-23
category: logic-errors
module: sum-connections
problem_type: logic_error
component: authentication
symptoms:
  - "An operator-configured OAuth refresh whose identity request failed returned without storing anything"
  - "A provider that rotates refresh tokens had already retired the previous one, so the connection silently lost its grant"
  - "A network error, a 5xx, a timeout, or the caller's cancellation of the identity request was enough to trigger it"
  - "In the first repair, a 200 identity response with an empty document was treated as another account, and a failed custody write still activated the connection"
root_cause: logic_error
resolution_type: code_fix
severity: medium
tags: [oauth, refresh, rotation, identity, custody, settlement]
---

# A check after an irreversible exchange decides how its result is kept, not whether

## Problem

An operator-configured OAuth refresh (Google-style) in `apps/sum/internal/connections/auth/oauth.go` verifies the renewed credential's account with a separate identity request after the token response arrives.
Any failure of that request returned at once and stored nothing.
A provider that rotates refresh tokens retires the old one when it issues the response, so the only live refresh token was discarded, and the next refresh sent a dead one.
Nothing told the operator; the connection lost its grant on the next renewal.

## Root cause

The identity check ran as a gate on storing the response, but the token exchange it followed cannot be undone.
Once a response has arrived, discarding it is itself an outcome with consequences, not a neutral "do nothing".
The code treated two different results of the check the same: a definite mismatch, which is evidence about the credential, and a failure to complete the check, which is evidence about nothing.

## Solution

The token response is now kept before its check runs, and the check decides the state it ends in.
As soon as the response arrives, the guarded settlement stores the renewed credential as `unverified` in one `PutState` write, before the identity request goes out, so a process that stops during that request still holds the live refresh token.
A connection whose health reads `ready` gets health `unverified` in the same settlement, before that custody write.
That write keeps the cached health fresh, but it is not what keeps a reader honest: the custody write still proceeds when the health write fails, because the renewed credential must be kept.
So health is reported from custody at every read (`auth.ReportedHealth`): a stored `ready` is reported only while custody holds the credential ready, and otherwise the custody state is reported with a reason.
The host's protocol responses (list, inspect, `connection-health`, and the snapshot the CLI and TUI read), the routine catalog, doctor, and backup manifests and restore reports all report it, so neither a reader nor a host restarted during the identity request sees ready health over an unchecked credential.
Nothing writes the reported health back into the stored row.
The stored health is a cache that only the settlements and status changes that decide a credential write.
Two earlier repairs reconciled that cache from custody on each renewal tick, and each version of the write outlived the custody state it was derived from: first a transient read failure, then a ready credential put back in custody, which an `active` connection never refreshes, so nothing cleared the written state.
The write was removed rather than narrowed again.
A one-shot reader reads custody when it runs: `connections list`, `connections inspect`, `connection-health`, doctor, and the routine catalog.
A list reads custody only for a stored-ready row and reports any other stored health as stored, and grant commands read no custody.
A response that reports both a custody state and a health takes them from one observation (`auth.ObserveConnection`): inspect and `connection-health` read the row, read custody once for that row's account epoch, and derive both fields from that one read.
They read the row again only to confirm its account epoch held; if a replacement landed meanwhile, they observe the newer row instead, and after three replacements in a row they fail rather than report a mix.
An earlier version read custody twice, once through a second lookup of the row by ID, so one response could name one epoch beside another's custody, or show custody `ready` beside health `expired` when the token expired between the reads.
Only the TUI keeps what it read, and a custody change that writes no row sends it no update; its limits are below.
The TUI drops every custody state when a snapshot or connection list replaces the rows or it loses the host, and a connection's custody state when an inspection of it fails or describes an account epoch other than the one shown, so it never shows an earlier custody state as current.
How the TUI orders its reads is in [Apply a client's reads in the order the server read them](../architecture-patterns/apply-a-clients-reads-in-the-order-the-server-read-them.md).
The same rule shows an `active` connection whose access token has expired as health `expired` until its renewal.
The identity check then settles it:

| Identity check | Custody | Connection |
| --- | --- | --- |
| Names the connection's account in any field that names an account, even if another such field is missing | The renewed credential, `ready` | `active`, health `ready` |
| Names another account: every field that names an account (`sub` and `email`, or `id` and `login`) is present and none is the bound one | The credential custody holds, `reauth_required`: the previous one put back when this check followed the token response, or the renewed one when it followed an earlier check that did not decide | `reauth_required` |
| Did not decide: network error, non-2xx other than 401 or 403, unreadable or non-JSON 2xx body, an empty document, a partial document that names the account in no field, cancellation | The renewed credential stays `unverified`, with any refusal mark it has | Status unchanged; health `unverified` with the reason |
| Refused the access token (401 or 403, whatever the body), the first refusal since the grant was last accepted | The renewed credential stays `unverified`, marked `refused` | Status unchanged; health `unverified` with the reason |
| Refused a stored unverified credential's access token, and the renewal with its refresh token then failed without `invalid_grant` or `invalid_client` | The stored credential, unchanged and `unverified` | Status unchanged; health `unverified` with a reason saying the renewal is tried again |
| Refused the access token of a credential obtained after an earlier refusal, with no acceptance since | `reauth_required` | `reauth_required`; no further token or identity request |
| Any of these, when custody cannot record the outcome | What custody held before the write | Status unchanged; health gives the state custody holds, never `ready`, with a reason saying the next refresh tries again |

A failure to decide changes no connection status, so it invalidates no pending provider question and marks no action intent uncertain; the gateway already refuses any credential that is not `ready`, whatever the status.
An `unavailable` connection whose credential the refresh read is the exception: custody is readable again, so it leaves `unavailable` for `expired`.
A health that already says the same thing is not written again, and neither is a status and reason the connection already has, so a retry that changes nothing writes no row and appends no update.

The next refresh, from the renewal loop, a health check, or `oauth refresh`, verifies the stored credential with its own access token and sends no token request while that token is valid.
If the identity endpoint refuses that access token (401 or 403), the token is unusable, so the refresh renews it with the stored refresh token, marks the new credential `renewed_after_refusal`, and the refresh after that verifies it; an unverified credential with no refresh token needs `oauth start`.
The status code alone decides a refusal: the identity response's body is read only after a 2xx, so an oversized or failing body cannot turn a refusal into an undecided answer.
If that renewal fails without a definite answer, a 5xx, a network error, or an error code other than `invalid_grant` or `invalid_client`, nothing about the grant was decided and the refused access token has not expired, so the credential stays as it was, the status stays, and the next refresh tries the renewal again; a retry that changes nothing writes nothing.
That holds only while the refused access token is still valid.
Once it expires, the refresh sends no identity request, and a renewal that fails is an ordinary failed refresh that leaves the connection `expired`, invalidating its pending provider questions and marking its pending action intents uncertain.
`invalid_grant` still requires a new authorization, and `invalid_client` from an operator-configured provider is still a failed refresh that leaves the connection `expired`.
Each refresh sends at most one token request and one identity request.

A refusal is conclusive once one fresh token was tried.
The mark is stored with the credential in custody (`Credential.IdentityRefusal`), so it survives a host restart.
A credential renewed after a refusal, in the same refresh or a later one with no acceptance in between, carries `renewed_after_refusal`, and a refusal of its access token requires a new authorization with the reason naming `oauth start`.
A transient failure or an inconclusive answer keeps the mark, a successful check clears it in the same write that marks the credential `ready`, and a new authorization stores a credential without it.
An identity endpoint that refuses every access token therefore costs at most three token requests and three identity requests before `reauth_required`, and nothing after, when the renewals succeed and no undecided check comes between the refusals.
A failed renewal or an undecided check keeps the mark without advancing it, so each adds requests to that count.
The worst case is an expired credential whose renewals expire before the next check: token and identity (refused, marked `refused`), identity (refused) and token (marked `renewed_after_refusal`), then token and identity (refused, conclusive).
One that fails transiently forever costs one identity request per renewal tick, a token request only when the access token expires, and no connection row write once its health says `unverified`.
Once the access token has expired, the refresh uses the stored rotated refresh token and checks the new response the same way.
The settlement's guards still apply: same epoch, unchanged config, the same credential read, and a paused or locked connection keeps its status while the credential is stored.
A custody write that fails, including marking a verified credential `ready`, ends the settlement with an error before any status change, so no connection is activated over a credential custody still holds as `unverified`.
The connection's health then gives the state custody actually holds, with a reason saying the next refresh tries again, and the refresh reports that state rather than `unavailable`.
A restore that preserves an unverified credential keeps an `active` or `expired` connection's status, as the live path does, and gives its health the general identity-pending reason, replacing a more specific one such as a refusal's; renewal verifies it.
An `unavailable` connection stays held until renewal reads the credential, and a `reauth_required` one becomes `expired`, so renewal can verify the preserved credential.

`PutState` is not what keeps the gateway safe.
Every reader that uses a credential for a provider request (`credentialFor`, called from `Invoke`, `ReconcileAction`, `SettleProviderQuestion`, and `ReconcileQuestionSettlement`) holds the same connection lock as the settlement, so it cannot run between two writes of one settlement.
The single write matters for readers that take no lock: `CredentialReady`'s state check and doctor in another process.

`sum connections list` and the TUI's thread summary print the health beside the status, as the Connections surface does, so an `active` connection whose credential is unverified does not read like a healthy one.

Hosted MCP connections read identity from the token response and make no identity request, so only a mismatch can fail their check; they are unchanged.
`CompleteAuth` was left as it is: a failed identity check on a sign-in spends no credential the connection already relied on, and the operator, who is present, sees the error and signs in again.

`TestRefreshKeepsARotatedCredentialWhoseIdentityCouldNotBeVerified` fails the identity request by a network error, a 503, and the refresh's own cancellation after the token response, each with a pending provider question and action intent that stay pending.
`TestRefreshKeepsTheRotatedCredentialWhenTheIdentityResponseIsInconclusive`, `TestRefreshKeepsTheRotatedCredentialOnDiskDuringItsIdentityRequest`, `TestRefreshActivatesNothingWhenCustodyCannotMarkTheCredentialReady`, `TestUnverifiedCredentialWhoseAccessTokenIsRejectedIsRenewed`, and `TestUnverifiedRetryThatChangesNothingWritesNothing` pin the review repairs.
`TestIdentityRefusalIsDecidedByItsStatusBeforeItsBody`, `TestARenewalThatFailsAfterARefusalLeavesTheStatusAlone`, `TestHealthIsUnverifiedWhileTheRenewedCredentialAwaitsItsCheck`, and `TestAFailedKeepWriteReportsTheStateCustodyHolds` pin the second reviews' repairs, with `TestConnectionsListShowsHealthBesideStatus` and `TestD2ThreadConnectionSummaryShowsAnActiveConnectionsUnverifiedCredential` for the summaries.
`TestAFailedUnverifiedHealthWriteStillReportsTheCredentialUnverified` reproduces the third functional review's case, a refused health write with the store reopened during the identity request and after a restart, `TestARestoredReadyCredentialReportsReadyBecauseNothingStoredTheDerivedHealth` pins the fifth review's case, a ready credential put back in custody after a tick, and the `NeverShowsAnEarlierInspectionBesideAFresherSnapshot` and `NeverAppliesAnInspectionOfAnEarlierAccountEpoch` steps of `TestTUIReportsConnectionHealthFromCustody` pin the TUI's inspection custody states; `TestConnectionInspectionReportsOneCustodyObservation`, `TestConnectionInspectionNeverMixesAReplacedAccountEpoch`, and `TestConnectionInspectionRefusesAConnectionWhoseAccountKeepsChanging` pin the single observation with a custody fixture that changes in the middle of the request; `TestHostReportsTheCustodyStateOverAStoredReadyHealth`, `TestConnectionsListAndInspectReportAnUnverifiedCredentialOverReadyHealth`, its `ShowsAnUnverifiedCredentialOverAStoredReadyHealth` step, `TestDoctorReportsTheCustodyStateOverAStoredReadyHealth`, and `TestBackupAndRestoreReportTheCustodyStateOverAStoredReadyHealth` pin each surface.
`TestIdentityEndpointThatRefusesEveryAccessTokenStopsAfterOneFreshAttempt`, `TestATransientIdentityFailureKeepsTheRefusalMark`, and `TestANewAuthorizationClearsTheRefusalMark` pin the refusal bound across host restarts, and `TestApprovedRestoreKeepsAnActiveConnectionWithAnUnverifiedCredentialActive` pins restore.
`TestRefreshIdentityMismatchRequiresReauthorization`, `TestRefreshRenewsAnUnverifiedCredentialWithItsRotatedRefreshToken`, and `TestPausedConnectionKeepsAnUnverifiedCredentialUntilItIsVerified` pin the other rows and the guards; the operator fake rotates refresh tokens and refuses a replayed one.

## Known limits

Two consequences of these rules were accepted, not fixed.
Three refusing identity answers within about two minutes force reauthorization from a healthy grant, at a cost of two token requests: any undecided answer or a refusal, then two refusals.
A provider-side userinfo incident that answers 401 for a few minutes therefore requires `oauth start` for each connection that renews in that window, and invalidates its pending questions.
The bound was chosen over unbounded refresh-token rotation; if it bites, space the fresh attempt in time without changing the count.
An identity endpoint that answers inconclusively forever, for example with only another account's subject, keeps the credential `unverified` with no time bound.
The credential is never used, and each attempted check costs one identity request and each access-token lifetime one token request, with doctor reporting the connection degraded and the reason naming `oauth start`.
A renewal tick shares one deadline across all connections, so a tick need not reach a given connection.
The same holds for a token endpoint that stays down after a refusal, while the refused access token is still valid: one identity and one token request per attempted renewal, no status change.
Once that token expires, a failed renewal is an ordinary failed refresh, and the connection becomes `expired`, invalidating its pending provider questions.

An open TUI shows the connection state it last read, so it can show `ready` for a credential that is no longer usable; the CLI's `connections list` and `connections inspect` and doctor read custody on each call and are the authoritative view.
A custody change under a stored-ready connection, such as an expired access token, a failed health write, or a custody read that failed and later succeeded, writes no row and sends the TUI no update.
The TUI shows it with the next snapshot or connection list it applies, which an answered poll that takes no snapshot reads once a minute has passed since the last one was sent, unless a snapshot or list is already wanted or in flight, or with a successful inspection of that connection.
That list refreshes rows a minute old, so it is overdue when wanted: it goes before any read the operator asks for that is not yet sent and is not abandoned, so however steadily the operator reads, the change shows within the minute, a poll, the read in flight, at most two other overdue reads, and the list, each bounded by its 5-second timeout.
A failed snapshot or list, including one discarded with the host or dropped unsent when the host is lost, marks the rows as last read until one is applied, on the thread only above rows it shows, and a failed inspection or grant list, or one discarded or dropped with the host, removes what it would have replaced; a grant list discarded by the TUI's own grant change keeps what is shown, the merged list or `Grants unknown`, until the grant read after the change applies or fails.
After the host rejects a snapshot, including the recovery snapshot after a lost host, while the host stays reachable, the TUI reads only connection state again on its own: the connection list at each answered poll that takes no snapshot while the rows stay failed or the minute above has passed, unless a snapshot or list is already wanted or in flight, and after a list applies, the last inspected connection and the last whose grants the operator asked for.
The reads of a chosen saved view, the one already sent and the one more wanted meanwhile, which a loss does not drop, still install the view's rows, unless a read of the view sent after one was already answered, and change nothing else, though one answered that the view is not saved asks for one more read alone, even when it is the earlier.
If the one more fails, the rows are marked as last read, unless it was the only read of the view out and the host answered that the view is not saved, which ends the choice, replaces the rejection's notice with the view's, and wants no more read.
The snapshots it still takes on its own are the one a failed Results list owes when the rows are not the newest results, even for a list the operator sent before the recovery, and the confirmation a snapshot that applies owes when an answer that wrote a board, list, or one routine or provider question arrived while it was in flight; the next answered poll sends the failed list's once, and the confirmation at each answered poll until one applies, and either shows the store as the host reads it and replaces the notice, unless it waited behind an answer that left a notice of its own, such as a refused connection list, which then stays instead, for a confirmation as for a recovery snapshot.
A confirmation still owed takes that poll ahead of the connection list, so while the host keeps rejecting it the rows stay marked and a custody change shows only once a snapshot applies or the operator reads connections; the minute above holds only while the host accepts snapshots or no confirmation is owed.
This describes how the TUI recovers, not a proof that it always ends where the unordered TUI did; the architecture note lists where they differ.
Once nothing the operator asked for and no read of a chosen view is outstanding and no snapshot is owed, everything else it shows, including a mutation whose acknowledgement was lost, waits for the next update or resynchronizing poll or an operator action that takes a snapshot, such as `Ctrl+R`, as it did before the reads were ordered.
A snapshot that cannot reach the host is another loss instead: the next poll that finds the host asks for a new snapshot, as before, unless another answer reaches the host first.
A recovery snapshot is owed until one is sent, not until one applies: one dropped unsent at a later loss stays owed, and the next answered poll asks for it even if another answer reached the host first; one that was sent, rejected or lost, is not asked for again this way.
Renewal is a timed attempt started on each tick, and neither its settlement nor what the TUI shows is bounded by the tick.
A recorded health other than `ready` is shown as recorded until a settlement or status change writes a new one.

## Prevention

When a step follows an exchange the other side cannot take back, make the step choose how the result is kept, never whether.
Keep the result before the next step that can fail or be interrupted, not after it.
Separate a definite negative result from a failure to get one, and quarantine the second instead of discarding it.
Decide on a response's status before reading its body when the status alone is the evidence, so a body that cannot be read never masks it.
A failure after a refusal is still only a failure: do not let it borrow the refusal's weight, or the weight of an expiry that has not happened.
A definite negative needs affirmative evidence: a successful response that is empty or partial is a failure to get a result, not a negative one.
Write the quarantine marker in the same write as the value, and check the error of every write in the settlement before acting on it.
Every surface an operator reads must show the quarantine: derive the displayed health from the record that enforces it at every read, rather than trusting a cached copy whose write can fail after, or before without stopping, the write it describes, and print the health wherever the status is printed.
Do not write a value derived at read time back into the cache it was derived over: it outlives the reading it came from, whether that was a failed read or a state the enforcing record has since left.
Let only the writer that decides a value write it.
A client that caches a derived value must drop it when the data it was derived beside is replaced, and must not apply it to a row of another identity epoch.
A value that can change without an event is stale in any client that refreshes only on events; do not promise a bound the client does not enforce, say what refreshes it, and name the reader that is authoritative.
A response that reports two values derived from one record must derive both from one read of it, keyed by the identity epoch of the row it names, and confirm that epoch still held when it answers.
Before a quarantine changes a shared status, list what that status change does to other records, and prefer a marker the enforcing reader already checks.
Give every retry a way to make progress, and write nothing when a retry changes nothing.
Bound a retry that spends something, such as a rotated refresh token, by durable evidence: count the attempts in the record that survives a restart, not in memory.
