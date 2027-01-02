---
title: A rejected limit must not fall through to no limit
date: 2027-01-02
category: logic-errors
module: sum-projects
problem_type: logic_error
component: data_model
severity: medium
symptoms:
  - "A registry line with max=0, max=02, or two max tokens was not an entry, so intake resolved its repository as unregistered"
  - "An unregistered repository has no writer ceiling, so the user who wrote a cap got none while the plan said such a line launched nothing"
root_cause: logic_error
resolution_type: code_fix
tags: [registry, parsing, fail-closed, capacity, max-token, defaults]
---

# A rejected limit must not fall through to no limit

## Problem

Layer L6 of `sum-projects` (PR 482) added an optional `max=N` token to a registered project's line: the user's ceiling on concurrent writers.
The format rule said a line whose `max` token is not a whole number from 1 up does not follow the format, so it is not an entry.
Work stopped launches when a line that had been an entry stopped being one, and the plan described the choice as "launch nothing" instead of "no ceiling".
Independent review 1 found that a line already malformed at intake took a different path: intake resolution treated a non-entry like any unknown repository, so the project resolved as unregistered, and an unregistered repository has no ceiling.

## Root Cause

Rejecting a record is only safe when the fallback a rejected record lands in is at least as strict as what the record asked for.
For a grant, such as the `+merge=` token, the fallback of "not registered" means no grant, the safe side.
For a limit, the same fallback means no limit, the unsafe side.
One "not an entry" rule served both tokens, and the limit's direction was checked on only one of the two paths that reach it (a line that changed after intake), not the one that starts from nothing (a line malformed from the start).

## Solution

Work's "Capacity of a registered project" now treats any non-entry line whose square brackets hold a token starting with `max`, in any letter case, as an unreadable ceiling, never as no ceiling.
When its name or path would resolve the request the way an entry would, the lead resolves nothing, even where intake resolution would find the repository unregistered: it launches no writer, tells the user the ceiling cannot be read, and asks them to correct the line.
Projects' "Capacity" says the same, and the plan records the cost: a typo in the token stops that project's writers until the user fixes it.
The whole-line contract test compares the new sentences, and an in-memory mutation check that rewrites them (for example "resolves nothing" to "resolves it as unregistered") fails the test.

## Prevention

When a parser rejects a record that can carry a restriction, trace every path that reaches the record, including "never valid" as well as "became invalid", and confirm each lands in a state at least as strict as the restriction, never in the default for an unknown record.

## Related

- `skills/sum-work/SKILL.md`, "Capacity of a registered project".
- `skills/sum-projects/SKILL.md`, "Capacity".
- `absent-optional-protocol-field-is-not-a-negative-answer.md`: a missing field read as a negative answer, the same shape on the wire.
