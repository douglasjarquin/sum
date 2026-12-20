---
title: Answer TUI confirmations only after the question is shown
date: 2026-12-20
category: architecture-patterns
module: sum-tui
problem_type: ui_bug
component: frontend
symptoms:
  - "Ctrl+G followed by a y queued behind it, or a key-repeat y, continued an uncertain attempt before the question was ever drawn"
  - "An armed continuation question stayed answerable while /help, a disconnect notice, blur, paste, editor return, or a surface change hid the question and its repeat-effects warning"
root_cause: incorrect_invariant
resolution_type: code_fix
severity: medium
framework_version: bubbletea v2.0.0
tags: [tui, bubbletea, confirmation, type-ahead, key-repeat, invariant, external-effects]
---

# Answer TUI confirmations only after the question is shown

## Problem

The Sum TUI asks `Continue attempt #N? y confirms · any other key keeps it uncertain` before continuing an uncertain attempt, because continuing may repeat external effects.
The first version stored the armed attempt in a model field and treated whatever key `Update` saw next as the answer.
Independent review found two P2 defects in that design on the `fix/issue-430-tui-continue-keeps-draft` branch (pending, not merged at the time of writing).

## Symptoms

- A `y` typed ahead of the frame, or delivered as a key repeat, confirmed the continuation without the user seeing the question.
- The armed field outlived the view that explained it: `/help` returned early from the Thread renderer, a disconnect notice replaced the notice row, and blur, paste, editor return, or a surface change left the question armed but off screen.

## What Didn't Work

- Treating "the next key after arming" as "an answer to the shown question".
  Terminal input is a stream; a key typed before the prompt was drawn reaches `Update` exactly like a deliberate one.
- Relying on the notice row alone to show the question: other events overwrite it, and it truncates at narrow widths.
- Alternatives considered and rejected while repairing:
  - Mutating a pointer field from `View` to record "rendered": `View` is a value-receiver render function and Bubble Tea calls it after every `Update` anyway, so it does not separate queued input from fresh input.
  - A terminal round trip (for example a cursor-position query) as proof of drawing: in Bubble Tea v2 the frame ticker flushes queued escape sequences before the frame, so the query can be answered before the frame is drawn, and a terminal that never answers would wedge the question.
  - A minimum delay before accepting `y`: a timer adds flake-prone tests and still guesses at human timing.

## Solution

Hold one invariant instead of special cases: **the question is answerable only while it and its warning are on screen, and only by a fresh `y` typed after the frame that shows them.**

1. Opening the question bumps an ask counter and returns a `tea.Cmd` that yields `continuationShown{ask}`.
   In Bubble Tea v2's event loop (`tea.go`, `eventLoop`), the returned command is handed off and then `p.render(model)` runs before the loop receives its next message, so the shown message can only be processed after the armed `View` reached the renderer.
   A `y` that arrives before that message closes the question with `Continuation canceled: y arrived before the question was shown`.
2. A `KeyPressMsg` with `IsRepeat` closes the question instead of confirming.
3. While armed, `Update` routes every message through one function.
   The answer key, `pollTick`, a successful `pollResponse`, and host `response` messages are the only events that keep it open; anything else (blur, focus, paste, editor or attach return, resize, disconnect) closes the question and is then handled normally, so a paste still reaches the draft and an editor result still loads.
4. After every event that keeps it open, a post-condition closes the question unless the attempt is still continuable, no gate refuses it, and the ANSI-stripped `View` still contains both the question and the warning.
5. The open question owns the body: it renders Thread with the question at the visible end and ignores `/help` and scroll, so ordinary snapshot growth cannot push it away.

See `apps/sum/internal/tui/tui.go` (`updateWhileAskingToContinue`, `confirmContinuation`, `keepContinuationAnswerable`, `answerContinuation`) and the regression tests in `apps/sum/internal/tui/continuation_confirm_test.go`.

## Why This Works

The shown message turns "the question was presented" into an ordered event in the same stream as input, instead of an assumption about timing.
Closing on anything but the answer, plus the rendered-view post-condition, makes "answerable" imply "visible" without enumerating every way a view can change.

Two limits remain.
"Shown" means handed to the renderer, which writes the frame at its next tick (1/fps), so input that arrives in that window is still accepted.
`IsRepeat` is reported only by terminals using the Kitty keyboard protocol event types; elsewhere a held key's repeats are ordinary presses.

## Prevention

- Any new y/n prompt in the TUI that gates external effects should reuse this shape: arm, wait for a command-delivered shown message, close on any other event, and re-check visibility after each kept event.
- Test it the way `continuation_confirm_test.go` does: send the answer before delivering the opening command's message, send a repeat, send each interruption, and assert the question and warning are in `View` whenever an answer could be accepted.

## Related Issues

- Sum issue #430 (audit-2 P2-3: Ctrl+E continued attempts and cleared the draft), whose first fix introduced the confirmation.
