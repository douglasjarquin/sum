---
title: An optional field missing from an unchanged protocol version is not a negative answer
date: 2026-12-20
category: logic-errors
module: sum-host
problem_type: logic_error
component: service_layer
symptoms:
  - "sum doctor said the running host had no SUM_HELPER_CHECKOUT when the host had one but predated interpreter reporting"
  - "A status reply from an older host and one from a host without a helper checkout looked identical on the wire"
root_cause: logic_error
resolution_type: code_fix
severity: medium
tags: [protocol, mixed-version, omitempty, sum-doctor, diagnostics, status]
---

# An optional field missing from an unchanged protocol version is not a negative answer

## Problem

The route-interpreter change for issue #430 added two optional `omitempty` strings, `route_interpreter` and `route_interpreter_error`, to the host's `status` reply without changing `protocol.Version` (still 5).
A host without `SUM_HELPER_CHECKOUT` sent neither field, so `sum doctor` read "both fields absent" as "this host has no helper checkout".
A host started from the previous binary also sends neither field, whatever its configuration.
During an upgrade, before the host restarts, doctor would therefore state a false fact about the very configuration it was asked to diagnose.

## Symptoms

- The pre-fix reproduction, a reachable host whose reply had no interpreter fields, produced `unknown` with the summary "the running host reports no route resolver interpreter; it has no SUM_HELPER_CHECKOUT".
- Nothing on the wire distinguished an older peer from a peer that answered "none".

## What Didn't Work

- Reading meaning into two absent fields.
  With `omitempty`, the empty answer and "did not answer" serialize identically, so no client-side logic can separate them.
- Bumping the protocol version just to make one diagnostic field unambiguous.
  Older clients would then reject every request to a newer host, which is far more disruption than one optional field warrants.

## Solution

Have the new peer state its negative answer explicitly, so that absence keeps exactly one meaning: "not supplied".
The fix, pending merge on branch `fix/issue-430-route-python-diagnosis`, replaces the two strings with one report that the host sets on every `status` reply:

```go
// apps/sum/internal/protocol/protocol.go
type RouteInterpreter struct {
	HelperCheckout bool   `json:"helper_checkout"`
	Path           string `json:"path,omitempty"`
	Error          string `json:"error,omitempty"`
}

RouteInterpreter *RouteInterpreter `json:"route_interpreter,omitempty"`
```

`apps/sum/internal/diagnostics/probes.go` then has three distinct outcomes:

- No report means `unknown`, "the running host did not report its route resolver interpreter", with an action to restart the host on the current binary.
  Doctor makes no claim about its helper checkout.
- `HelperCheckout: false` means `unknown`, "the running host has no SUM_HELPER_CHECKOUT, so it runs no route resolver".
- `HelperCheckout: true` means doctor qualifies `Path`, or reports `Error`.

`TestRouteInterpreterDoesNotInferAHelperFromAMissingReport` decodes an older-style reply (`{"ok":true,"spaces":[]}`) and asserts doctor makes no helper claim.
`TestSelectionUsesTheRecordedInterpreterAndShowsItsRefusal` asserts the host sends the explicit report both with and without a helper checkout.

## Why This Works

A pointer field with `omitempty` disappears only when the sender never set it, and the new host always sets it.
Inside the report, `helper_checkout` has no `omitempty`, so "no helper checkout" is a present `false`, not an absent key.
A missing report can then come only from a peer that does not know the field, which is exactly what doctor now says.

## Prevention

- When you add an optional field to a request or reply without changing `protocol.Version`, decide what a missing field means to the reader.
  The only safe reading is "the peer did not supply it".
- If the reader needs a negative answer, have the sender always send it as an explicit value, such as a present `false`, an enum, or a report object, instead of omitting the field.
- Test the reader against a reply that lacks the field entirely, not only against the empty answer the new sender produces.

## Related Issues

- Issue #430 audit 2 P2-4, independent review 1 finding P2 on `apps/sum/internal/diagnostics/probes.go`.
- [Retiring a persisted compatibility field](../architecture-patterns/retiring-persisted-compatibility-fields.md) covers the same mixed-version concern for persisted task records.
