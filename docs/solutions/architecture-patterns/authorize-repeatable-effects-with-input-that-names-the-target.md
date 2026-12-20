---
title: Authorize repeatable effects with input that names the target, not a one-key confirmation
date: 2026-12-20
category: architecture-patterns
module: sum-tui
problem_type: ui_bug
component: frontend
symptoms:
  - "Ctrl+G followed by a typed-ahead y continued an uncertain attempt whose question was never drawn"
  - "An armed continuation question stayed answerable after a failed snapshot response, or while its warning was clipped and matching text sat elsewhere on screen"
root_cause: incorrect_invariant
resolution_type: code_fix
severity: medium
framework_version: bubbletea v2.0.0
tags: [tui, bubbletea, confirmation, type-ahead, key-repeat, external-effects, authorization]
---

# Authorize repeatable effects with input that names the target, not a one-key confirmation

## Problem

Continuing an uncertain Sum attempt starts a new attempt that may repeat external effects, so the TUI must not start it from input the user did not deliberately give.
The first fixes on the `fix/issue-430-tui-continue-keeps-draft` branch (pending, not merged at the time of writing) used a modal prompt, `Continue attempt #N? y confirms`, armed by `Ctrl+G` or a palette action.
Two independent review rounds each found new ways for that one key to confirm a question the user had not seen.

## Symptoms

- Round 1: a key-repeat `y`, or a `y` queued behind `Ctrl+G`, confirmed; the armed state outlived its prompt when `/help`, a disconnect notice, blur, or paste replaced what was on screen.
- Round 2, after a repair added a command-delivered "shown" message, `IsRepeat` rejection, close-on-any-other-event, and a rendered-view post-condition:
  - Through a real `tea.NewProgram`, a `y` still in the input bytes could lose the race to the shown command and then confirm, because the reviewer found that Bubble Tea v2's input and command goroutines compete on one message channel and the renderer writes frames on a ticker, so "shown" never meant "drawn".
  - `IsRepeat` is reported only when the program requests keyboard event types, which this app never did, so held keys arrived as ordinary presses.
  - A failed snapshot response took a path that left the question armed.
  - A view-text post-condition accepted a clipped warning when the same words appeared in the draft.

## What Didn't Work

- Treating the next key after arming as the answer: terminal input is a stream, and a key typed before the prompt reaches `Update` exactly like a deliberate one.
- Adding a "shown" message, a repeat flag, close-on-interruption rules, and a check that the rendered view contains the question.
  Each guard was correct for the hole it closed, and each added modal state and render invariants that the next review found a way around.
  The underlying claim, that the program can prove from its key stream that the user saw the question before one keystroke answered it, is not true in a terminal.
- Keeping a palette action that inserts the full `/attempt-continue N` command for the user to submit.
  Palette selection followed by a held Enter submits it: a throwaway mutant doing that sent `continue-attempt` in 10 of 10 program runs.

## Solution

Remove the modal and make continuation an ordinary composer command that names the attempt: `/attempt-continue N`, submitted with Enter like the other slash commands.

- `parseSlashCommand` routes `/attempt-continue` to `continuationRequest`, which accepts exactly one positive attempt number.
- `continuationRefusal` requires `N` to equal `continuableAttempt()` at submit time and keeps the existing gates: a waiting Memory decision and a compact terminal refuse, and `submitComposer` already refuses while a host request is unacknowledged.
- A refusal returns a specific notice through the normal slash-command path, which leaves the typed text in the composer; success clears the composer like any submitted command.
- The Thread hint and `/help` print the exact command with the real number, for example `Send /attempt-continue 7 to continue it`.
- No key binding and no palette action continues or prepares a continuation.

See `continuationRequest` and `continuationRefusal` in `apps/sum/internal/tui/tui.go`.

## Why This Works

Typing a command and the attempt number is input that names what is being authorized, so no single keystroke, key repeat, or stray `y` can supply it, and nothing has to prove what was on screen.
Validation happens against current state when Enter is handled, so a command typed ahead names its attempt deliberately and is still refused if that attempt has already been continued or resolved.
Bracketed paste inserts text without submitting, so a pasted command still needs its own Enter.

The cost is that the command occupies the composer: a user with an unsent draft must send or clear it before typing the command, which is a choice the user makes rather than an action that silently drops the draft.

## Prevention

- Do not gate an action that can repeat external effects behind a single key after a prompt in a terminal UI.
  Require input that names the target, and validate it against current state at submit time, keeping the typed text on refusal.
- Test authorization through a real `tea.NewProgram` with input already waiting, one byte per read, and a model wrapper that records requests instead of sending them, as `TestNoKeyOrPaletteActionContinuesThroughTheProgram` and `TestTypedAheadCommandContinuesOnlyTheAttemptItNames` in `apps/sum/internal/tui/attempt_continue_test.go` do.
  Set the program's window size, or a size-dependent refusal can mask a continuation.
- A real-host test of continuation needs a genuinely uncertain attempt; continuing a merely pending attempt is answered with `ErrStale`, which can look like a successful acknowledgement if the test only checks that the pending request cleared.
- Never hand a path the test does not own, such as `os.DevNull`, to code that removes the file it is given; use a file under `t.TempDir()`.

## Related Issues

- Sum issue #430 (audit-2 P2-3: Ctrl+E continued attempts and cleared the draft).
- Sum issue #431 section 2: a lost backend response is an uncertain attempt requiring reconciliation, never automatic replay.
