---
title: Hosted MCP servers are their own OAuth authorization server
date: 2026-12-20
category: architecture-patterns
module: sum-connections
problem_type: integration_issue
component: authentication
symptoms:
  - "A Notion connection onboarded by following the README could never become ready"
  - "The hosted authorization server refused the README's client ID (a Notion REST integration) as an unknown client"
  - "A hand-registered client was refused with invalid_target because Sum sent no resource indicator"
  - "Sum would have sent the MCP access token to a default identity URL that does not exist on the MCP host"
root_cause: wrong_api
resolution_type: code_fix
severity: high
tags: [oauth, mcp, notion, rfc9728, rfc8414, rfc7591, rfc8707, rfc9207, pkce, discovery, dynamic-client-registration, fakes]
---

# Hosted MCP servers are their own OAuth authorization server

## Problem

Sum onboarded Notion's hosted MCP endpoint (`https://mcp.notion.com/mcp`) with the operator-configured OAuth flow it uses for REST providers.
The README told the operator to pass a Notion REST integration's client ID, secret, and `api.notion.com/v1/oauth` endpoints, plus an identity endpoint.
That client is unknown to the MCP endpoint's authorization server.
Tokens from the REST OAuth endpoints are not accepted by the MCP endpoint.
Without `--identity-endpoint`, Sum would also have called a URL derived from the MCP server address, which does not exist, and sent the MCP access token there.

## Symptoms

- Reproduced at base `a0bc4d2` with a fake built from the captured public metadata: the README client was refused (`400 unknown client`).
- A client registered by hand at the hosted server was refused (`400 invalid_target`) because no `resource` was sent.
- The credential stayed `unavailable` after following the README.

## What Didn't Work

- Treating the hosted MCP endpoint as another REST provider with configurable endpoints.
  Its authorization server, client registry, and token audience belong to the MCP resource, not to the provider's REST API.
- Keeping an HTTP identity call.
  An MCP access token is only meaningful to the MCP resource; any other host that receives it is a leak.
- Saving a new registration into the connection's OAuth config when `oauth start` ran.
  Refresh reads that config, so an abandoned `--register-client` start swapped the live client and stranded the grant, and a start against a newly advertised issuer sent the old refresh token to that issuer's token endpoint.
  Operator-configured OAuth had the same shape with the operator's endpoints and client secret.
- Requiring the operator to supply the provider's member and workspace IDs before the first sign-in.
  Nothing in the browser flow shows them, so an operator either guesses or looks them up elsewhere.

## Solution

Implement the MCP authorization flow as the standard sequence, keyed by "is this provider a hosted MCP server", not by provider name:

1. An unauthenticated MCP request returns 401 with `WWW-Authenticate: Bearer resource_metadata=...`.
2. Fetch the protected-resource metadata (RFC 9728) and require its `resource` to equal the connection's MCP URL and to name exactly one authorization server.
3. Fetch the authorization-server metadata (RFC 8414, path-inserted well-known URL) and require an exact issuer match, HTTPS endpoints, PKCE S256, a registration endpoint, the `code` response type, and public-client support.
   Bound every metadata body, decode it with a typed decoder, and never follow redirects.
4. Register a public client once (RFC 7591) and record it on the authorization attempt, never in the config a refresh reads.
   Promote the attempt's client and endpoints into the connection's OAuth config in the same store transaction that activates the credential its completion produced.
   The next start reuses the newest attempt's client, so an abandoned registration is reused rather than registered again; re-register only when the operator asks (`--register-client`).
   Refuse a registration response that does not list the requested redirect URI, and refuse one that is not a public client.
   A stored client rejected with `invalid_client` sets `reauth_required` with that hint instead of registering silently.
5. Send `resource` (RFC 8707) on authorize, code exchange, and every refresh; check the callback `iss` (RFC 9207) when the server advertises it.
6. Take identity from the token response (`user_id`, `workspace_id`) and compare it with the connection; never call an identity endpoint.
   A connection added without them binds at its first completion, only after the operator confirms the returned identity on a terminal or with an explicit flag; before that nothing is stored, and afterwards the match is strict.
   Show both ids as what is bound: a workspace name cannot tell apart workspaces or members that share it, so an operator who needs certainty supplies the ids up front.
   Every code exchange must return both ids nonempty; an id returned as an empty string or JSON null counts as not returned.
   On refresh each id is optional, because the provider documents them only on the code exchange: an id returned must match, an id not returned is accepted, and a mismatch stores nothing.
   This checks returned identifier values, not which JSON keys are present.
   Whether the live refresh response carries them stays unverified until live qualification.
7. Retire a hosted connection whose config names no discovered issuer when the host starts, without a request: it was authorized with an operator-configured client before discovery, so it needs a new authorization, not a refresh.
   Retiring it at its next refresh was not enough, because a credential without an expiry is never refreshed and its access token stays in use.
8. Record on each credential the client, token endpoint, issuer, and resource it was issued under, and refuse a refresh when they differ from the config.
   The credential reaches custody before the store transaction that promotes its config, so a crash between the two otherwise pairs a new credential with the old config.
   A credential an earlier release stored without that record is refreshed under the current config, as that release did, and stamped; a hosted one is asked to authorize again.

Refresh-token rotation needs no concurrent refresh across processes.
That is enforced by construction: only the host constructs the OAuth manager, the host holds an exclusive `flock` on its runtime state directory, and the manager serializes refreshes in-process.
A guard test fails if another package constructs the manager.
A refresh that completes after its connection was paused still stores the rotated refresh token, because the server has already spent the old one; activation waits for resume.
Every state change a refresh makes, failures included, goes through one step under the connection lock that requires the same epoch, config, and credential the refresh read, and never moves a connection out of paused or locked.
It moves a connection out of `unavailable` only when the refresh read the credential from custody, which shows custody is readable again; see [a held status needs a way out](../logic-errors/a-held-status-needs-a-way-out.md).
Guarding only the success path let a failed refresh revive a paused connection and overwrite an authorization that completed while it ran.
A completion that finds its attempt expired discards the attempt's verifier and client secret itself, because the expiry sweep returns only attempts still pending.

## Testing approach

Build a local fake authorization server and protected resource from the provider's real public discovery documents, captured once and committed with their capture date (they are server-wide metadata, so there is nothing to scrub).
Rewrite only the origins so the fake serves on loopback.
Make the fake strict where the real server is strict: unknown clients, missing or wrong `resource`, PKCE failures, rotated-refresh replay revoking the grant.
Give it knobs to mutate each document so every fail-closed case is one table row.
Record every request the client sends through a wrapping `RoundTripper` and assert the access token reaches only the resource host.
Gate the existing MCP fake with the authorization fake so the end-to-end CLI test exercises the real bearer check.
Prove a schema migration with a database the previous release wrote: generate it with that release's code, check it in as a SQL dump, and drive the operator's next steps through the real host and CLI with a transport that refuses every non-loopback host.
That test found the pre-discovery refresh defect in step 7.

## Prevention

- When a provider's product is an MCP server, start from its `.well-known` documents, not its REST API documentation.
- Persist registration with the identity epoch, and make every replacement of it an explicit operator action.
- Keep anything an unfinished authorization creates on the attempt; change what refresh reads only when a credential issued under it is activated.
- Guard a background operation's failure outcomes exactly as its success outcome; a race test that covers only success proves half the guard.
- When durable state is written in two steps, make the second step's reader able to tell the first step's leftovers apart, rather than trusting their order.
- Reproduce the defect against a fake built from captured public metadata before writing the flow; it shows which assumption fails first.
