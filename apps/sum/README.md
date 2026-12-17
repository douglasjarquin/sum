# Optional Sum Thread application

This application is experimental and separate from native Sum startup.
The Pi engine and the macOS and Linux user-service journeys remain subject to live qualification.

Build with the repository's pinned Go and Node versions:

```sh
mise run app:deps
mise run app:build
```

The output directory contains the executable, its private Pi sidecar, Node, and the sidecar's pinned dependencies.
Keep the directory together.
Stop an installed host before rebuilding its output directory.

To opt into the isolated Pi-managed sign-in, run `.artifacts/sum/sum engine login [MODEL]` in an interactive terminal.
The default model is `gpt-6.1-terra`; the provider must make the selected model available to the account.
Pi starts an OAuth flow and stores its credential in the private engine profile; the Go host does not read or copy the credential.
Stop the host before running `sum engine logout`; logout removes the local credential but does not revoke it with the provider.
Restart a running host after login.

## Release packages

`apps/sum/scripts/package-release.sh OUT_DIR [VERSION]` builds the four supported release archives: `darwin/arm64`, `darwin/amd64`, `linux/amd64`, and `linux/arm64`.
The script requires the exact Go toolchain pinned by `apps/sum/go.mod` and the sidecar dependencies installed by `mise run app:deps`.
It does not require Rust or Cargo to build or run the Go application.
Each archive contains `bin/sum`, a pinned private `bin/node` runtime, the pinned sidecar bundle, `install.sh`, `uninstall.sh`, `manifest.json`, and `manifest.sha256`.
The Go binary is cross-compiled with `CGO_ENABLED=0`, `-trimpath`, and link-time version/commit metadata; SQLite uses the pure-Go `modernc.org/sqlite` driver.
Node `22.23.4` is downloaded once per target from the pinned upstream distribution URL and accepted only when its SHA-256 matches the pin in `apps/sum/internal/release/node.go`.
The output directory contains one `sha256` checksum line per archive in `SHA256SUMS`.
Verify it with `shasum -a 256 -c SHA256SUMS` on macOS or `sha256sum -c SHA256SUMS` on Linux before installation.
The archives use sorted regular-file entries, fixed ownership and timestamps, and no symlinks, which makes packaging byte-reproducible for the same source, toolchain, version, and commit metadata.
`sum version` prints the linked application version and commit metadata.
Unlinked development builds report `dev` and `unknown` until release metadata is supplied at build time.

Install an archive for the current user with commands like:

```sh
tar -xzf sum-VERSION-darwin-arm64.tar.gz -C /tmp
sh /tmp/sum-VERSION-darwin-arm64/install.sh "$HOME/.local"
```

The installer refuses to overwrite an existing installation or an unrelated `bin/sum` link.
It installs the private runtime under `PREFIX/lib/sum` and links `PREFIX/bin/sum` to it.
Stop the host before replacing or removing an installation.
`PREFIX/lib/sum/uninstall.sh` removes only that installation and link; it retains service definitions, application state, credentials, and diagnostic exports.

## Host lifecycle, supervisors, logout, and reboot

Run `.artifacts/sum/sum host run` in the foreground for direct operation, or opt into the user service with `sum host setup`; setup installs and starts the service.
Use `sum host start` after a stop or supervisor interruption; it is a no-op when a compatible host is already reachable.
`sum host setup` refuses to install a duplicate supervised host while a compatible foreground or supervised host is running.
Set `SUM_HELPER_CHECKOUT` to the helper checkout, `SUM_JUDGE_PIN` to the judge artifact digest, `SUM_JUDGE_HOOKS` to the comma-separated qualified hooks, and `SUM_JUDGMENT_GRANTS` to the absolute path of the use-bound judgment-grant file before either start.
`SUM_JEV_ENDPOINT` is an optional TypeSafe endpoint override read by a foreground host for bounded judgment integration and loopback tests.
`sum host setup` does not copy that endpoint override into a service definition.
The grant file is not a key store and is not a launch `task_grants` entry.
It is a regular file of at most 2 MiB, readable only by the host user, outside the helper checkout.
Each use names the current task, an unexpired approved revision, permitted data categories, a typed hook list, allowed answerers, fallback order, account context, and usage cap.
An empty hook list authorizes no hooks.
A foreground start reads the file from the process environment.
`sum host setup` copies that path into the service definition; the service does not inherit a later shell change, and a dollar sign in the path stays a dollar sign.
A supervised service does not inherit a shell.
`sum host setup` copies `SUM_HELPER_CHECKOUT`, `SUM_JUDGE_PIN`, `SUM_JUDGE_HOOKS`, `SUM_JUDGMENT_GRANTS`, and `SUM_ACCOUNT_EVIDENCE` from the environment that runs setup into a new service definition.
`SUM_ACCOUNT_EVIDENCE` is a comma-separated list of account names, not a key.
If that definition already exists, setup refuses to replace it.
Stop the service, remove the definition, and run setup again so the current helper settings are copied.
Selection passes the installed template directory from `XDG_CONFIG_HOME` or the home directory as `--templates-dir` and does not forward credentials to the helper.
Set `SUM_STATE_DIR` to an absolute, short path to isolate application state or avoid Unix socket path limits.
Set `SUM_SERVICE_LABEL` to a distinct alphanumeric, dot, underscore, or hyphen label to use a separate user service; use the same values for setup, start, stop, and terminal attachment.
The service definition carries its configured state directory into the host process.
`sum host stop` first stops a configured supervised service when one exists and then closes admission on a reachable foreground host.
`sum host status` reports the service definition, loaded/running/enabled state, Linux linger state when applicable, the session prerequisite, and host socket reachability separately.
`sum host uninstall` removes the user-service definition after stopping it and explicitly retains application state.
The direct `sum host run` path remains supported independently of either supervisor.
A detached shell process, `nohup`, or `&` is not a supported supervisor and must not be expected to survive logout or reboot.

On macOS the supported supervisor is a per-user launchd LaunchAgent.
The plist runs the foreground `sum host run` command with `RunAtLoad`, `KeepAlive`, `ProcessType=Background`, owner-only permissions, and host stdout/stderr files under the private state directory.
A LaunchAgent runs only after the owning user logs in to a graphical Aqua session.
After any reboot, including a FileVault reboot, the user must log in before the agent can start.
Logging out removes that GUI session; log back in and let `RunAtLoad` start the agent or run `sum host start` again.

On Linux the supported supervisor is a `systemd --user` service.
The unit runs the foreground `sum host run` command with `Restart=on-failure`, journal output, owner-only umask, the copied runtime environment, and `WantedBy=default.target`.
The user manager normally stops at the last logout unless lingering is enabled.
Run `loginctl enable-linger USER` when the service must start at boot before login or remain running after logout.
Without linger, log in again and start the user manager before using `sum host start`.
`sum host status` reads the unit's load and active states plus `loginctl show-user USER -p Linger --value` instead of guessing those prerequisites.

## Model-free diagnostics

`sum doctor` and `sum diagnostics` are aliases for the same local health report.
Use `sum doctor --json` for structured output and `sum doctor --export PATH` to write an owner-only `0600` JSON export.
The probe is strictly model-free: it never invokes Pi, an LLM, a paid provider, Google, Notion, GitHub, TypeSafe, or any external network API.
It uses only local executable probes, local Unix sockets, owner-only file metadata, and read-only SQLite inspection.
The report covers host and supervisor state, protocol compatibility, store integrity and schema version, HC, configured executables, the structured-engine bundle and login state, connection credential custody, provider questions, uncertain actions, recovery runs, continuity gaps, and the Remainder JSON-v2 contract.
Statuses are `ok`, `degraded`, `unavailable`, `locked`, `reauth_required`, `unknown`, or `incompatible`, with an actionable summary for operator repair.
A newer unsupported SQLite `user_version` is reported as `incompatible` without opening the database for migration or otherwise mutating it.
HC socket probing is attempted only when `HC_SOCKET` explicitly names an intended isolated socket; diagnostics never attach to or mutate the shared default HC session.
Correlation IDs for spaces, connections, account epochs, tasks, attempts, worker intents, action intents, action idempotency keys, provider questions, provider request IDs, routines, runs, and HC core identity are retained, while bearer tokens, OAuth codes, client secrets, access tokens, refresh tokens, relay secrets, TypeSafe keys, custody contents, and `auth.json` contents are never emitted.

## Backup and restore

`sum backup [--json] [--runtime DIR] DEST` writes a new owner-only portable backup directory for the default runtime; use `--runtime DIR` to select another runtime.
The destination must not already exist.
The SQLite database is captured with the SQLite online backup API, so a live WAL database is copied as one consistent database snapshot rather than as torn database and WAL files.
Regular files under the runtime's `artifacts/` tree are copied with count and size limits, symlink rejection, owner-only permissions, and change detection while copying.
`manifest.json` records the backup schema, application and protocol metadata, durable schema version, snapshot timestamp, snapshot correlation IDs, source runtime artifact root and artifact-host identity, database SHA-256, artifact relative paths, sizes, modes, and SHA-256 checksums.
`SHA256SUMS` covers the database, every archived artifact, and the manifest itself.
Portable backups intentionally exclude provider credential custody records, `custody.key`, engine `auth.json`, live sockets, locks, worker worktrees, and external project files.
Artifacts outside the runtime `artifacts/` tree, including project-checkout files, remain owned by their original locations and are not made portable by this backup.

`sum restore [--json] [--runtime DIR] BACKUP` restores into the default runtime; use `--runtime DIR` to select another runtime.
Stop the host first.
Restore refuses to continue when a live host holds the runtime lock, when the manifest or checksum set is missing or inconsistent, when any payload file fails validation, when a payload path is unsafe, or when the backup database is corrupt or newer than the binary's supported schema.
A database with unsupported `user_version` fails closed before mutation with an upgrade message.
The validated payload is staged beside the target, reconciled, and then installed with a directory swap and rollback path rather than file-by-file clobbering.
The staged database is opened for artifact rebinding and custody reconciliation, inspected again, and checkpointed before its hash and the replacement runtime are accepted.
Because portable backups intentionally exclude credential custody, restore never reconstructs it from the backup payload.
During an in-place restore, existing encrypted custody records are authenticated by decrypting them locally in memory; plaintext is never exported or rewritten, and the verified encrypted custody files are copied into the replacement runtime tree.
Host-local runtime artifact references in durable result and worker-report rows are rebound exactly from the backup's recorded runtime artifact root to the restored runtime root, and rebound rows use the portable `local` artifact-host marker because the files now belong to the restore host.
Remote artifact references and project-checkout paths are not rewritten.

When restoring in place over a runtime whose encrypted custody record is ready, the matching connection can remain active.
When restoring after custody loss or onto a fresh runtime, restore marks affected connections `reauth_required`; reauthenticate those providers before relying on provider writes.
The structured-engine `auth.json` lives in the sibling private engine profile rather than the runtime backup payload.
It can remain available when restoring in place under the same profile, but a fresh host or profile requires `sum engine login` because that file is never exported.
Restore does not blindly replay active workers, pending provider questions, or uncertain external writes.
It preserves their IDs and correlation links, marks interrupted work honestly, and leaves uncertain writes for explicit reconciliation through `sum doctor` or the normal host commands.
Review the restore summary and then start the host with `sum host run` or the configured user service.

## Native Sum distro independence

The ordinary Sum distro path remains `Herdr -> cd sum -> native agent`.
It requires no `sum` executable, no application database, no host service, no Pi installation, and no engine login.
The optional application in this directory is additive and must not become a prerequisite for native Sum startup.

Use `sum tui` to select a space, or `sum tui --space NAME` to attach directly.
The host retains messages before acknowledging them and shows uncertain attempts rather than replaying them.
Later work in the same space waits until matching completion evidence or an explicit continuation resolves uncertainty.
A completed continuation can allow later work; canceling it does not resolve the original uncertainty.

## Interactive terminal client

`sum tui` uses Bubble Tea v2's alternate screen and bracketed paste mode with ordinary keyboard input.
The header always shows the selected space, host socket identity, connection state, active project, explicit reply target, composer or body focus, current surface, and update sequence.
The composer is one persistent multiline draft across Thread, Tasks, Routines, Connections, Usage, Results, Memory, Skills, Views, and the command palette.
Draft text, the focused record identity, and the reply target survive host refreshes, surface changes, and terminal resizing.
Host projection context can appear in Thread as compatibility context ahead of the transcript; the dedicated surfaces are the primary interface, and slash read commands switch to those surfaces.

The surface order is Thread, Tasks, Routines, Connections, Usage, Results, Memory, Skills, and Views.
`Ctrl+O` moves to the next surface.
`Ctrl+P` opens or closes the command palette, and typing `:` while the body is focused also opens it.
In the palette, type to filter, use Up/Down or `Ctrl+K`/`Ctrl+J` to move, Enter to run, and Escape or `Ctrl+P` to close.
The palette can open surfaces, refresh the host projection, select a configured project, open the draft in an external editor, and run the same keyboard actions available on the current surface.
`Tab` or `Shift+Tab` switches focus between the composer and the body.
With body focus, `j`/Down and `k`/Up move the durable selection for the current surface, and `PgUp`/`PgDn` scroll the body.
`Ctrl+R` retries the same saved unacknowledged host request when one exists and otherwise refreshes the snapshot and current surface.
`Ctrl+C` detaches the client, Escape closes the palette when it is open and otherwise detaches the client, and neither key stops the host or a worker.

In the composer, Enter or `Ctrl+S` submits to the exact reply target shown in the header.
`Ctrl+J` or Alt+Enter inserts a newline without submitting.
Bracketed paste inserts multiline and Unicode text into the draft without submitting partial lines.
`Ctrl+E` writes the draft to an owner-only temporary file and opens `$VISUAL` or `$EDITOR` through Bubble Tea's `ExecProcess` handoff.
The editor command is parsed as command arguments without a shell, so flags and quoted binary paths are supported.
A successful exit loads UTF-8 editor content back into the draft; a missing binary, nonzero exit, cancellation, unreadable result, or unchanged file preserves the prior draft and host connection.
If an unresolved uncertain Thread attempt exists, `Ctrl+E` instead requests its explicit continuation; uncertainty is never canceled away or hidden.
`Ctrl+X` can cancel a pending or dispatching attempt only when no decision, unresolved uncertainty, or still-unacknowledged host request blocks that action.
Memory and Skill external edits use the recorded expected revision and, for skills, content version; revision and content conflicts are shown as host refusals and are not overwritten.
Pending Memory decisions use `Ctrl+Y` to accept and `Ctrl+N` to reject, or `d` in Thread to set an explicit decision reply target before typing an answer.

At 80x24 and other narrow widths, Tasks shows one focused group at a time with a bounded window around the selected task and its detail.
Use `h` or `[` for the previous group and `l` or `]` for the next group in the order Waiting on you, Backlog, Queued, Working, Done/Dropped.
At 120 columns or wider, Tasks shows Waiting on you separately, Backlog/Queued/Working side by side, Done/Dropped, and the selected-task detail; bounded list ranges are labeled when more records exist.
Both layouts expose the same records and actions.
Task keys are Enter inspect, `q` queue, `s` start, `p` park, `u` resume, `x` cancel, `a` attach a verified live writer, `c` prepare a guarded `/task-close` command in the composer, `t` reply to the task, and `d` reply to its pending decision.
Attach is offered only for an actual claimed or started writer and runs `hc attach` with the verified absolute socket; unstarted work has no fictional worker.
`c` replaces the current composer text with the close-command template so the operator can add evidence before Enter; the host still enforces every closure guard.

Results keys are Enter inspect and `e` export.
The inspector and export show evidence class, task, thread-attempt, worker-intent, checks, source references, provenance, artifact host/path, artifact size or preview errors, and whether an artifact is host-local, remote, or unknown.
Memory keys are Enter inspect and `e` edit externally.
Skills keys are Enter read and `e` edit externally.
Memory and Skills surfaces filter project-scoped sources to the active project while retaining space-scoped sources, and they display revision, hash, hash status, provenance, and location; `/served-attempt` and `/served-worker` load immutable served revisions into the Memory surface.
On Views, `h`/`l` or Left/Right selects a saved view, and Enter evaluates it.
After evaluation, `j`/`k` or Down/Up moves the evaluated-row cursor, `[`/`]` cycles among all declared actions, and `v` invokes the selected action against the focused evaluated row.
The evaluated-row cursor keeps the same row identity across evaluation refreshes and terminal resizing, including when display columns hide that identity from the rendered cells.
Task, decision, provider-question, result, and routine actions are valid only on rows from their matching source.
A mismatch refuses with an explicit notice instead of aliasing another numeric identity.
Decision and provider-question view actions never settle from the single `v` keypress.
They focus the composer on an exact reply target, and the operator must type the decision answer or the explicit provider operation and choice before Enter.
Provider replies started from a view must begin with `allow` or `decline`, and any supplied choice must exactly match the provider choices.
Other view actions are dispatched through `invoke-view-action` and the same guarded built-in host authority rather than a renderer shortcut.
`/view-action` `answer_decision` payloads must declare `"kind":"task"` or `"kind":"memory"` explicitly, and mismatched or missing kind/task identity fails closed without touching either decision table.
Connections keys are Enter inspect, `p` pause, `u` resume, `[`/`]` select a provider question, `y` allow, `n` decline, and `t` target a provider-question reply.
Quick provider answers use an exact matching provider choice.
`y` may use the sole declared choice.
`n` uses an exact `decline` choice when declared.
When the sole declared choice is `allow`, `n` records the explicit refusal choice `decline`.
Otherwise `n` refuses rather than guessing or reusing a non-decline choice.
In a targeted provider reply, type `allow` or `decline` optionally followed by the exact provider choice.
A custom choice alone defaults to an allow operation outside view-started replies, so use `decline CHOICE` to decline with that choice.
A bare `decline` uses the declared `decline` choice or the sole-allow synthetic refusal; otherwise use `decline CHOICE`.
Routines keys are Enter inspect, `r` run, `p` pause, and `u` resume.
Usage has no mutation keys and labels remainder evidence as active, exhausted, or unknown; unknown capacity is never rendered as zero or unlimited.

A disconnected transport shows an explicit `OFFLINE` banner and never presents a detached mutation as host-committed.
Eligible mutations are written to the private outbox before the host call, remain unacknowledged after a transport failure or restart, and are retried with the exact same request ID by `Ctrl+R`.
Reconnects resynchronize from the authoritative host snapshot, including after missed update-sequence gaps, without discarding a saved unacknowledged request or redirecting the operator's reply target.

`sum tui` also accepts task commands such as `/board`, `/task-add`, `/task-start`, `/task-select`, `/task-admit`, `/task-launch`, `/task-observe`, `/task-send`, `/task-read`, `/task-reconcile`, `/task-attach`, and `/task-cancel`.
`sum tui` also accepts connection commands `/connections`, `/connection-pause CONNECTION`, `/connection-resume CONNECTION`, `/questions [CONNECTION]`, `/question-answer QUESTION PROVIDER_REQUEST VERSION allow|decline CHOICE`, and `/action-reconcile ACTION_CALL`.
Memory and Skills are scoped host-owned sources with revision and provenance inspection.
`sum tui` accepts `/memory`, `/memory-inspect`, `/memory-edit`, `/skill-edit`, and `/served-attempt` or `/served-worker` for the immutable source revisions recorded for later attempts.
Rich results accept `/result-inspect ID` and `/result-export ID`; artifact output always distinguishes host-local paths from remote-owned paths instead of treating a remote filesystem as the caller's laptop.
Custom views accept `/views`, `/view-inspect`, `/view-evaluate`, `/view-custom-save`, and `/view-action`, and every invoked action is routed through the same guarded built-in host command authority.
Shared connections are host-owned provider identities separate from engine sign-in accounts and HC machines.
The host keeps OAuth credentials in encrypted owner-only file custody under its runtime state directory; task-scoped capability tokens carry no credential material.
Relay-mode OAuth callbacks require an HMAC-SHA256 signature over the exact attempt, state, connection, code, and millisecond relay timestamp, and provider or token-endpoint redirects are not followed with credentials.
Mutating provider writes use durable idempotent action intents, preserve uncertain outcomes across restart or identity replacement, and require explicit reconciliation instead of blind replay.
Provider-required questions are provider operations rather than Sum permission grants, and reconnecting clients restore their exact pending or settled state from the host snapshot.
The typed catalog is deliberately narrow: Notion search, page read, page update, and brief append; Google Drive search and Docs read; and GitHub repository, CI-run, and pull-request reads.
Only GitHub declares the CI-failure event capability (`github.ci.failure`); connected read/write actions or MCP tool availability never imply a durable provider event stream, and no other provider event source is qualified.
Routines are durable host-owned schedules over those typed connection actions.
An event routine carries a typed trigger bound to the exact connection, account epoch, grant, repository, and optional workflow or branch filter, and the host owns the bounded polling cadence independently of any attached client.
First enablement establishes a baseline high-water cursor without flooding prior failures; pausing the rule skips intervening events on resume, while pausing the connection retains the cursor and catches up only within the source's retained history.
Durable dedup keyed by repository, workflow run, and run attempt prevents duplicate occurrences across re-polls, restarts, retries, and overlapping polls, and a late poll result that crosses any lifecycle change is discarded without advancing the cursor.
Lost cursors, truncated retained history, and HTTP 410 responses record an explicit continuity gap in the cursor state instead of pretending history is intact.
Optional Jev relevance screening can suppress only an optional event positively classified as unrelated by the pinned `sum-judge` artifact; required operational events bypass screening entirely, and any judge unavailability, abstention, or failure preserves the event with an honest durable disposition.
Typed recovery classes transport, rate limit, quota wait, and auth failure carry persisted deadlines across restart, honor provider `Retry-After` within bounded clamps, never busy-loop a locked or revoked credential, and pause event polling fail closed when authentication requires operator attention.
`sum tui` accepts `/routines`, `/routine-create JSON`, `/routine-revise`, `/routine-preview`, `/routine-enable`, `/routine-run ROUTINE [REQUEST]`, `/routine-pause`, `/routine-resume`, `/routine-pause-all`, `/routine-delete`, `/routine-inspect`, `/routine-history`, `/routine-run-inspect`, and `/routine-run-cancel`.
For routines, a configured Thread can use typed tools to list current standing connection grants, save a typed draft, preview fire times, inspect evidence, and explicitly enable, resume, or pause an exact revision.
The host controls the thread-originated routine authority instead of trusting model-supplied provenance.
A routine revision is immutable and records its IANA timezone schedule, typed steps, exact connection/account-epoch/grant bindings, and spend boundary before enablement.
The host owns timer firing after clients detach, keeps delivery state separate from downstream completion, serializes each routine to one active run, coalesces overlapping schedule or manual requests into at most one queued occurrence, keeps distinct event occurrences separately queued in admission order, and journals each provider step before external effects.
Manual `/routine-run` retries use stable request IDs, observe the same overlap cap, and leave `next_fire_at` unchanged so a manual run never skips the next scheduled fire.
Provider-required questions pause the same run across host restart; allowing the exact provider question resumes the waiting step without replaying already confirmed writes, while declining never bypasses the provider.
`/routine-run-cancel` cancels only a run stopped at a provider-question or recovery boundary, invalidates a still-pending question, and preserves the run, occurrence, task, receipt, and uncertain-write evidence.
Time schedules support once, fixed intervals, daily wall-clock times, and selected weekdays, with previewed UTC and local fire times.
A nonexistent spring-forward wall time fires once at the first valid instant after the gap, and a repeated fall-back wall time fires only at its first occurrence.
Selection and admission call the checkout-scoped route helper when it is qualified.
A reserve keeps that helper's policy and template revisions and refuses a selection that has neither.
A missing helper stays absent.
Manual or pinned fallback requires settled custody, confirmed isolation, and current launch authority.
Production HC launch authority is local and fail-closed: the app verifies a fresh generation-1 identity handshake with the configured local HC socket, requires any selected host or machine evidence to match the local `os.Hostname` value, and binds a non-secret account name from `SUM_ACCOUNT_EVIDENCE`.
A named launch grant supplies its account context, and conflicting selected account evidence refuses launch.
Otherwise exactly one configured account may stand in when the task carries no selected account, while multiple configured accounts require explicit task account evidence.
The account must appear exactly in `SUM_ACCOUNT_EVIDENCE`; empty, ambiguous, mismatched, unreadable, remote, stale, or foreign authority refuses launch before `terminal.run`, and authority is rechecked before dispatch and before writer publication.
`SUM_ACCOUNT_EVIDENCE` never contains credentials, and the verifier does not infer an account from a provider or fabricate a default.
The app does not run Cargo or load a Rust library to build or start.
When Cargo is available, the repository test and verification tasks build the optional `sum-route` and `sum-judge` release artifacts before app checks so conditional disposable integration coverage can run.
Those conditional tests use disposable checkouts, sockets, loopback provider fixtures, and isolated HC sessions; they do not sign in to or call live provider accounts.
Those commands keep lifecycle, activity, start policy, dependencies, holds, decisions and closure separate, and the board groups are derived from those facts.
A worker turn report does not close a task.
A launch intent is stored before HC is asked to start a worker, and an unresolved launch is reconciled before a replacement.
Before upgrading an existing installation, finish its known workers and reconcile their shared reservations while the previous version can still identify them.
After upgrade, an unresolved worker without a trusted original core binding cannot qualify terminal evidence, including workers with older store-local names; the app keeps its writer and reservation unresolved.
Do not clear a writer or reservation merely to bypass that hold; later observations cannot supply missing original identity.
`/task-attach` first revalidates the claimed writer on its original HC core and requires the canonical absolute socket used by that verified connection.
It returns the verified generated terminal name as the attach selector and runs `hc attach` only with the verified socket exported and inherited terminal scope cleared; a missing, empty, or relative socket refuses the attach.
The generated name and pinned socket narrow accidental short-address collisions, but the interactive HC handoff is still best-effort because `hc attach` cannot enforce the expected core id, generation, or labels or close the replacement gap inside the external process.

Without an engine sign-in the host can retain and display Thread state, but it does not generate assistant responses.
The engine currently restores completed text turns from the same space, not incomplete turns or hidden provider history.
An interrupted provider turn cannot yet be reconciled from a backend session; the host marks it uncertain.
