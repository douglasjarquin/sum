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

## Solution

Implement the MCP authorization flow as the standard sequence, keyed by "is this provider a hosted MCP server", not by provider name:

1. An unauthenticated MCP request returns 401 with `WWW-Authenticate: Bearer resource_metadata=...`.
2. Fetch the protected-resource metadata (RFC 9728) and require its `resource` to equal the connection's MCP URL and to name exactly one authorization server.
3. Fetch the authorization-server metadata (RFC 8414, path-inserted well-known URL) and require an exact issuer match, HTTPS endpoints, PKCE S256, a registration endpoint, the `code` response type, and public-client support.
   Bound every metadata body, decode it with a typed decoder, and never follow redirects.
4. Register a public client once (RFC 7591) and persist it with the connection's account epoch.
   Reuse it on every later authorization; re-register only when the operator asks (`--register-client`).
   A stored client rejected with `invalid_client` sets `reauth_required` with that hint instead of registering silently.
5. Send `resource` (RFC 8707) on authorize, code exchange, and every refresh; check the callback `iss` (RFC 9207) when the server advertises it.
6. Take identity from the token response (`user_id`, `workspace_id`) and compare it with the connection; never call an identity endpoint.

Refresh-token rotation needs no concurrent refresh across processes.
That is enforced by construction: only the host constructs the OAuth manager, the host holds an exclusive `flock` on its runtime state directory, and the manager serializes refreshes in-process.
A guard test fails if another package constructs the manager.

## Testing approach

Build a local fake authorization server and protected resource from the provider's real public discovery documents, captured once and committed with their capture date (they are server-wide metadata, so there is nothing to scrub).
Rewrite only the origins so the fake serves on loopback.
Make the fake strict where the real server is strict: unknown clients, missing or wrong `resource`, PKCE failures, rotated-refresh replay revoking the grant.
Give it knobs to mutate each document so every fail-closed case is one table row.
Record every request the client sends through a wrapping `RoundTripper` and assert the access token reaches only the resource host.
Gate the existing MCP fake with the authorization fake so the end-to-end CLI test exercises the real bearer check.

## Prevention

- When a provider's product is an MCP server, start from its `.well-known` documents, not its REST API documentation.
- Persist registration with the identity epoch, and make every replacement of it an explicit operator action.
- Reproduce the defect against a fake built from captured public metadata before writing the flow; it shows which assumption fails first.
