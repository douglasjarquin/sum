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

## Clean-install operator walkthrough

This walkthrough starts from an installed release archive and empty application state.
Replace every uppercase placeholder before running a command.
The Google example uses an already-registered OAuth application and redirect URI; Sum does not create that application, write credentials into shell history, or claim live provider access until OAuth and the typed actions succeed.
Google uses the shipped typed Google API connection, while Notion uses the hosted MCP endpoint selected by default, `https://mcp.notion.com/mcp`, which is its own OAuth authorization server.
Keep the exact connection IDs, account epochs, grant IDs, task IDs, intent IDs, routine IDs, and run IDs printed by each command for the next command.

Install the verified archive, start the supervised host, and confirm its state:

```sh
tar -xzf sum-VERSION-OS-ARCH.tar.gz -C /tmp
sh /tmp/sum-VERSION-OS-ARCH/install.sh "$HOME/.local"
export PATH="$HOME/.local/bin:$PATH"
sum version
sum host setup
sum host status
```

Use `sum host run` in a dedicated terminal instead of `sum host setup` when foreground operation is preferred.
If assistant responses or automatic worker launches are needed, run `sum engine login` in an interactive terminal and restart the host after the isolated sign-in completes.

Two Notion limits apply before you register anything.
Sum's hosted MCP sign-in has not been validated against live Notion: it is tested only against a local fake built from Notion's published discovery metadata and documentation, and no sign-in at `mcp.notion.com` has been recorded.
The shipped Notion actions also cannot yet run against live Notion.
They call tools named `notion_search`, `notion_read_page`, `notion_update_page`, and `notion_append_brief`, while Notion documents other names, such as `notion-search` and `notion-fetch`, and no append tool.
Sum checks each tool against the server's `tools/list` before calling it, so every live Notion action, including the Notion step of the routine below, fails closed before anything is written.
The Notion half of this walkthrough is therefore proven only against Sum's local fakes, not accepted live.

Register the Google and Notion connections before OAuth so the later browser identity is checked against the intended account:

```sh
sum connections add --provider google \
  --account-id GOOGLE_ACCOUNT_EMAIL_OR_SUBJECT \
  --account-label "Operations Google" \
  --action google.drive.search \
  --action google.docs.read \
  --json

sum connections add --provider notion \
  --account-label "Operations Notion" \
  --workspace-label "Operations" \
  --action notion.search \
  --action notion.read_page \
  --action notion.update_page \
  --action notion.append_brief \
  --json
```

A Notion connection does not need its member and workspace IDs up front.
The first successful `oauth complete` shows the member user ID, workspace ID, and workspace name Notion returned with the token, and binds the connection to the two IDs only after you confirm.
A sign-in that does not return both IDs, nonempty, stores nothing; an ID returned as an empty string or `null` counts as not returned.
The workspace name only helps you recognize the workspace: two workspaces, or two members, can share a name, so the IDs are what you are confirming.
On a terminal it asks you to type `yes`; elsewhere, check the identity another way and pass `--accept-identity`; with neither, it refuses and stores nothing.
The host holds the returned sign-in in memory for five minutes while it waits for your answer; if that time passes or the host restarts, nothing was stored, and you run `oauth start` again.
If you need certainty about which member and workspace the connection serves, supply both IDs yourself: add `--account-id NOTION_USER_ID --workspace-id NOTION_WORKSPACE_ID` (both or neither) when you register it, or give an existing connection them with `sum connections replace`.
Supplied IDs are checked strictly from the first sign-in, and a sign-in that returns other IDs stores nothing.
After binding, either way, every later sign-in must return both IDs, and they must match the bound member and workspace.
A refresh checks only the IDs it returns: each ID the refresh response returns must match the bound one, an ID it does not return (absent, an empty string, or `null`) is accepted, and any mismatch stores nothing and asks for authorization again.
Notion documents both IDs in the sign-in's token response but not in its refresh response, so whether a live refresh carries them is unverified until Sum is qualified against live Notion.
Notion grants hosted MCP access only to workspace members, not guests, and a workspace admin can restrict which MCP clients members may connect.

The Google connection's default server is Google's API root `https://www.googleapis.com`, which serves Drive search and the OAuth userinfo identity check.
Every sign-in and refresh checks the returned credential's account there.
An answer whose subject (`sub`) or email is the connection's account ID verifies the credential, even when it omits the other field.
A different account means a response that names both the subject and email and neither is the connection's account ID; a sign-in then stores nothing, and a refresh asks for authorization again.
Custody then keeps the credential it holds, unusable: the previous one when the mismatch answers the check right after the token response, or the renewed one, already stored, when it answers a later check after one that did not decide.
A refresh stores the renewed credential as `unverified` as soon as Google answers, before the check, since Google may already have retired the refresh token it replaced.
Sum reports health from custody: every surface that shows a connection's health shows a recorded `ready` only while custody holds the credential ready, and otherwise shows the state custody holds.
So the connection shows health `unverified` during the check and after a host restart, even if recording that health failed.
The recorded health is a cache that only a sign-in, a refresh, or a status change writes, when it settles the credential; nothing writes the health shown from custody back into it, so once a ready credential is put back in custody, the next read of a connection whose recorded health is `ready` shows `ready` again.
By the same rule an `active` connection whose access token has expired shows health `expired` until a renewal settles it.
`sum connections list`, `sum connections inspect`, and `sum doctor` read custody on each call, so they are the authoritative view of whether a credential is usable.
`connections inspect` reads custody once, for the account epoch of the connection it prints, and prints both the credential state and the health from that one read.
`connections list` checks custody only for a connection whose recorded health is `ready`, and shows any other recorded health as recorded.
An open TUI can show a health that is no longer true; see the TUI limits below.
If the check cannot decide, for example because the userinfo request fails or times out, or its answer omits the subject or email and names the connection's account in neither, the credential stays `unverified`.
An unverified credential is never used for a provider request, but the connection keeps its status, so pending provider questions and action intents are untouched; `connections list` and the TUI show health `unverified` beside the status, `connections inspect` shows the credential as `unverified` and the connection's health as `unverified` with the reason, and `sum doctor` reports the connection degraded.
The next renewal or `sum connections oauth refresh` checks it again, sending no new token request while its access token is still valid.
If userinfo refuses that access token, the refresh renews it with its refresh token, and the following renewal or `oauth refresh` checks the new one; each refresh sends at most one token request and one userinfo request.
If that renewal fails without a definite answer, for example because the token endpoint is down, the credential stays `unverified` and the status stays while the refused access token is still valid, and the next renewal or `oauth refresh` tries the renewal again; a definite `invalid_grant` still asks for authorization again.
Once the refused access token expires, a renewal that fails is an ordinary failed refresh: the connection becomes `expired`, which invalidates its pending provider questions and marks its pending action intents uncertain.
If userinfo also refuses the access token renewed after a refusal, with no accepted check in between, the connection requires `sum connections oauth start`, and Sum sends no further token or userinfo request for it; this takes at most three of each when those renewals succeed and no undecided check comes between the refusals.
If the check keeps failing for another reason, run `sum connections oauth start` to authorize the connection again.
Two limits follow from these rules.
Three refusing userinfo answers within about two minutes require `oauth start` even for a healthy grant, so a userinfo incident that answers 401 for a few minutes requires it for each connection that renews in that window, and invalidates that connection's pending provider questions.
A userinfo endpoint that never decides, for example one that names only another account's subject, keeps the credential `unverified` with no time bound: the credential is never used, each attempted check sends one userinfo request, and `sum doctor` reports the connection degraded.
A renewal tick shares one deadline across all connections, so a tick need not reach a given connection.
If custody cannot record a refresh's outcome, the connection keeps its status, and its health gives the state custody still holds, never `ready`, with a reason saying the next renewal tries again.
A restore that preserves an unverified credential keeps an active connection active with health `unverified` and the general identity-pending reason, which replaces a more specific one, and renewal checks it.
`google.docs.read` sends its requests to the Docs API's published service endpoint `https://docs.googleapis.com` instead.

TUI limits: an open `sum tui` shows the connection state it last read, so it can show `ready` for a credential that is no longer usable; `sum connections list`, `sum connections inspect`, and `sum doctor` read custody on each call, so use them to decide.
The TUI takes a snapshot when it starts, when a poll reports a store update, when it reconnects or is told to resynchronize, after each change, decision, or message the host accepts, when the host rejects a task change as stale, when you open the thread, and on `Ctrl+R` or the palette's refresh (`Ctrl+R` retries a waiting saved request instead); a poll also takes one when a recovery snapshot it asked for was dropped unsent, after a failed Results list left rows that are not the newest results, or while a confirmation is owed (below).
A snapshot no older than the one shown replaces what the TUI shows, apart from a notice an answer set, and the focused task group and decision page you changed, while it waited to be sent, with the exceptions below, and any board or list another answer wrote after it was sent (below); one that cannot reach the host shows it offline.
A change to custody alone, such as an access token expiring, sends no store update, so it shows with the next snapshot or connection list the TUI applies, or a successful inspection of that connection.
A minute after the last applied snapshot or list was sent, the next answered poll that takes no snapshot reads the connection list, unless a snapshot or list is already wanted or in flight.
A connection read the TUI sends on its own that has been wanted for a minute is overdue, and that list is overdue as soon as it is wanted, since the rows it refreshes are a minute old: it goes before any snapshot or read you ask for that is not yet sent, and once sent it is not abandoned.
So however steadily you read, while the host accepts snapshots or no confirmation is owed (below), a custody-only change shows within a minute of the last applied snapshot or list, a poll, the read in flight, at most two other overdue reads, and the list itself, each read bounded by its 5-second request timeout; an inspection or grant read the TUI repeats on its own is sent within a minute of being wanted plus the same.
That list, the same list read after a failed snapshot or list (below), and the inspection and grant reads repeated after each applied snapshot or list or after a grant change you make, change only connection rows, custody, and grants, never the update position, results, views, the task board, the selection, the focused group, notices, the busy indicator, the header's connectivity, or `mutation acknowledgment unknown`.
Apart from the snapshots a poll, a reconnection, a resynchronization, or a failed Results list (below) takes, those connection reads and the read of a saved view you chose that a snapshot or an overlapping read wants (below) are the only reads the TUI sends without you asking.
The TUI counts one connection read at a time as in flight and applies only that one eligible answer, so an older answer never replaces a newer one; a background read it abandoned still runs on the host, but its answer is ignored.
A snapshot, or a connection read you ask for, is sent as soon as it is asked for unless another of these or an overdue read is in flight; then it waits for the read in flight, at most one overdue read of each of the three kinds the TUI sends on its own, and, since the kinds you ask for take turns that overdue reads do not move, at most one waiting read of each other kind.
So it is sent within seven request timeouts, 35 seconds, of which the overdue reads add at most 15; an inspection in flight and its waiting grant list can both go before the snapshot of a refresh asked for meanwhile.
Any other background read in flight is abandoned for it, its answer ignored, and read again afterwards; it counts as wanted since it was first wanted, so it becomes overdue in its turn.
When a read that waited is answered, it applies as if it had been sent when it was asked for only for the notice, the focused task group, and the decision page: a notice an answer set, the TUI's own read of a saved view that ended your choice included (below), and a group or page you changed while it waited stay as they were, with the exceptions below, and every board and list it carries replaces one written before it was sent, even while it waited, apart from the results while you have a saved view chosen (below).
Any answer but the TUI's own read of a saved view (below) replaces the notice, and a successful one the focused task group; a snapshot no older than the one shown also replaces the decision page, routines, provider questions, and memory, and the board, skills, projects, and saved views it carries, and the results unless you chose a saved view (below), apart from any of those another answer wrote after the snapshot was sent (below).
So a task group you focused while any read waited stays, and so does a decision page you turned while a snapshot waited.
Every board and list a snapshot carries, apart from the results while you have a saved view chosen (below), replaces what is shown, even one another answer wrote while the snapshot waited to be sent: the host read the snapshot after that answer, so from the same store it is at least as new, and from a store that replaced that one it is the one to show.
So a routine you inspected or a provider question you answered while a snapshot waited shows as the snapshot read it, and a routine deleted meanwhile stays gone.
A notice another answer set stays, though a message the TUI shows on its own while it waited, such as `No memory is focused`, is not an answer's and is replaced, and a rejection of the read that waited replaces an empty notice, and a read that waited and then cannot reach the host shows that loss instead.
The selection in the results, the task board, routines, provider questions, saved views, memory, skills, and projects is checked once, against what ends up shown, names a row shown whenever that list shows any, including when a read of a saved view ends your choice (below), and stays while it is shown, so one you made in a board or list a snapshot leaves stays as you made it.
An answer that writes a board, a list, or one routine or provider question and arrives while a snapshot is in flight may have been read by the host before or after that snapshot, from its store or one that replaced it, and no poll would tell.
So when that snapshot applies it leaves that board or list, and every selection in it, as shown, replaces the others it carries, and owes a confirmation: another snapshot, sent after that answer, which the host reads after both.
The confirmation is owed until one applies, not merely until one is sent: each answered poll asks for it while no snapshot is waiting or in flight, so never more than one is in flight and nothing is owed twice, and any snapshot sent after that answer, such as one waiting, confirms it when it applies.
Until one applies, a board or list the host has since changed, or one read before the snapshot from a store that replaced it, stays shown; when nothing changed, the confirmation shows what is already shown and costs one more snapshot request.
If the host keeps rejecting snapshots, the TUI asks for one each answered poll until one applies; the notice shows the rejection unless the confirmation waited for the slot and an answer that arrived meanwhile, such as a refused connection list, left a notice of its own, which then stays instead, as for a recovery snapshot (below).
A rejected recovery snapshot is not asked for again (below), but a confirmation stands for rows the TUI shows on its own word, so it is, ahead of the connection list a failed snapshot otherwise reads again: while the host keeps rejecting, each answered poll takes a rejected snapshot instead, the rows stay marked `Connections as last read`, and a custody-only change shows only once a snapshot applies or you read the connections yourself.
A snapshot that starts a new store history (below) leaves those boards and lists too, with their selections, since the host may have read them from the new store as well, and owes the confirmation, which shows the new store's.
Your own reads of a saved view (below) never cost one.
A store's update numbers never go back, so a snapshot numbered below the updates the TUI had seen reported when it sent it was read from a store that replaced that one, even if no poll said so: the TUI takes it as if the host had told it to resynchronize, so its position becomes the TUI's and nothing read before it was sent stays over it, apart from a saved view's rows while you have it chosen (below).
Likewise a poll that reports no update while the TUI's position is below the updates it had seen reported was answered from a store that replaced that one: the TUI takes it as if the host had told it to resynchronize, so it takes a snapshot of the new store.
A snapshot read from a store replaced at its own update number, or at one no lower than any the TUI had seen reported of the new store, looks like the new store's, so it can stay until the store changes, as it could before connection reads were ordered.
So a snapshot that applies moves the update position to its own and settles `mutation acknowledgment unknown`, as any snapshot that applies does, and leaves the boards and lists another answer wrote after it was sent until the confirmation applies, and the results of a saved view you chose until the TUI has read the view again (below).
The results the Results surface and the thread show are the ones you chose: opening Results or typing `/results` chooses the newest results, and `/view-open NAME` chooses that saved view, whatever the host answers.
An answer changes them only if it read what you chose now: a Results list while the newest results are chosen, unless a list sent after it already applied, and a read of the chosen view unless a read of a view sent after it was already answered while that view was chosen, whichever choice either was sent under.
So a late, failed, or refused answer that read other results never changes the results shown; as any answer, it still sets the notice and the header's connectivity.
When the Results list fails, as when the host refuses it over its 100-result or 2 MiB limit, the rows stay; if they are not the newest results the TUI last received, a view's or older ones a chosen view left, they are marked as last read and the next answered poll takes one snapshot, even if another answer reached the host meanwhile, which shows the newest results with their truncation.
Only a snapshot already sent spares that one: a snapshot only waiting to be sent, which a loss can drop, does not, and the one owed is sent once, by the next answered poll or as that waiting snapshot.
`Ctrl+R` and the palette's refresh keep your choice, and inspecting or evaluating a view never changes it.
Both surfaces head a view's results with `View NAME (revision N) · filter KIND`, the view, revision, and filter their rows were read with, whatever view you inspect or evaluate since; the newest results have no heading.
While a view is chosen, a snapshot that applies leaves its results and their selection as they were, and the TUI reads the view once more on its own, so the view keeps showing the store's matching results as it changes; before connection reads were ordered, such a snapshot replaced them with its newest results and the view was gone.
That is the only read of the view the TUI sends on its own: one after any number of snapshots that apply while a view is chosen, and after a read of the view whose answer cannot say whether it is gone (below), sent only once no read of a view, yours or its own, is unanswered; `Ctrl+R` reads it again through the snapshot it takes.
That read touches nothing but the results and their selection: it never changes the header's connectivity, the notice, the busy indicator, `read pending`, the dropped-reads row, any other read, or any other selection, such as the focused task group, so a poll takes no recovery snapshot for it; the one exception is an answer that ends your choice (below), which shows that notice in place of any other, kept as an answer's notice is by a read that waited (above), and needs no more read of the view.
Reads of the chosen view apply in the order they were sent, yours and the TUI's, so one sent before a read already answered replaces neither the rows nor their marker, even after you choose that view again or choose another and then it; but if it is answered that the view you have chosen now is not saved, the TUI still sends its one read alone (below), whose answer can mark the rows or end your choice.
A successful read shows the view's results in full, untruncated, at the view's current revision and filter, and keeps the selection while it is still shown.
Unless it ends your choice (below) or was sent before a read already answered (above), a failed read, refused, unable to reach the host, or answered that the view is not saved, leaves the rows and shows `Chosen results not read · rows as last read · Ctrl+R reads them again` under the heading on both surfaces, a line of its own that fits 80 columns, until a read of the view succeeds or you choose other results; choosing the same view again keeps it until its rows show, even if that read fails too, and the next snapshot that applies, or `Ctrl+R`, reads it again.
The same line marks rows a failed Results list left (above) until a snapshot or list shows the newest results; opening Results or typing `/results` again keeps it until then.
A loss does not discard a read of the view already sent: if its answer arrives, it applies as any read of the view does, so a success shows the rows the host read unless a read sent after it was already answered, even after a rejected recovery snapshot, and it changes nothing else, unless it ends your choice (below), which replaces the notice, the rejection's included.
Nor does a loss drop the one more read wanted meanwhile: it is sent once no read of a view is unanswered, even after a rejected recovery snapshot, unless an answer ended your choice, and if it fails the rows are marked as last read, unless a read of the view sent after it, such as `/view-open` typed while it was out, was already answered, or that failure ends your choice (below).
The TUI cannot know in which order the host read a snapshot and reads of the view that overlapped it, so no snapshot ends your choice, whatever saved views it lists: one that lists them without the view only leads to the TUI's own read, as every snapshot that applies does.
Only a read of the view that was alone, sent while no other read of a view was unanswered and answered before another was sent, says whether the view is still saved: when the host answers that it is not, your choice ends, the newest results the TUI last received show, and the notice says `View NAME is not saved; showing the newest results`.
Any read of the chosen view that succeeds shows its rows and keeps your choice, and any other failure only marks the rows, unless a read sent after it was already answered, when neither changes the rows or the marker; a read that overlapped another, such as `/view-open` typed again while the TUI's own read was out, and is answered that the view is not saved, also leaves your choice in doubt, even when a read sent after it was already answered, so once no read of a view is out the TUI sends its own, alone, and that answer decides: it shows the rows, marks them, or ends your choice.
So a view removed while you have it chosen ends one read later than it did when snapshots ended the choice: after the TUI's own read that follows the snapshot showing the removal, or the reads that overlapped it, never at that snapshot, and a view removed briefly and saved again stays chosen however its reads and snapshots overlapped, unless a read alone found it gone in between.
The TUI never sends its own read while another read of a view is out, so only typing `/view-open` while one is out makes reads overlap, and each doubt costs at most one more read; a refused or lost read is not repeated (below), so a removed view whose reads keep failing that way stays chosen with its rows marked until a read of it alone is answered, after the next snapshot that applies or on `Ctrl+R`.
A read of a view sent before you last chose it, such as the TUI's own read sent before you typed `/view-open` again, can still show its rows, but it was not alone, so it never ends your new choice.
A snapshot the TUI sent before it was told to resynchronize still applies, as any discarded snapshot does, but leaves the update position where the resynchronization put it, so the new store's snapshot and updates follow.
An answer to a surface read the host read before a newer snapshot and delivered after that snapshot applied, such as a slow Results or Tasks read, replaces what the snapshot showed, as it did before connection reads were ordered, and stays until a later snapshot replaces it: after the next update a poll reports, or on `Ctrl+R`.
When it loses the host, reconnects, or is told to resynchronize, it discards the answer to the read in flight as a failed read without resending it and drops every custody state; a discarded answer's own rows, custody, and grants are never applied, and a discarded snapshot applies the rest as any snapshot does.
When it loses the host, it also drops, as failed reads, the snapshot and connection reads asked for and not yet sent, so nothing asked for before a loss is sent after it.
Every answer from the host except those background reads and the TUI's own reads of a saved view (above), whether applied or discarded, shows the host connected, or offline if it could not reach the host, so after a loss the poll that finds the host asks for the recovery snapshot only if no answer reached the host first.
If one did, such as a board, results, or connection list answer, that poll asks for no recovery snapshot, though it still takes one for an update it reports or a resynchronization, so `mutation acknowledgment unknown` can stay until the TUI applies a snapshot: wait for the next update or press `Ctrl+R`.
The TUI owes a recovery snapshot until it sends one, not until one applies: one it asked for and dropped unsent at a later loss is asked for again by the next answered poll, even if another answer reached the host meanwhile, unless a snapshot is already wanted or in flight and not discarded, and the notice, focused task group, and decision page changed since the first ask stay as for a read that waited.
A recovery snapshot that was sent is never asked for again this way, whether the host rejected it or it was lost.
If the host rejects the recovery snapshot while it stays reachable, the TUI asks for no other snapshot until a poll reports an update or tells it to resynchronize, which takes a snapshot even with no update, it loses the host again, you do something above that takes one, or a Results list fails while the rows are not the newest results, including a list you asked for before the recovery: the next answered poll then takes the one snapshot that list owes (above), which shows the newest results and replaces the notice.
The exception is a confirmation still owed (above): each answered poll asks for it, even after the rejected recovery, until one applies.
Until then nothing the TUI does on its own changes anything but connection rows, custody, and grants, apart from the reads of a saved view (above), the one already sent and the one more wanted, which change only the results unless one ends your choice, which also replaces the rejection's notice with its own, that owed snapshot, and the confirmations; a connection read that waited behind the rejected snapshot keeps the rejection's notice, but the answer to anything else you asked for and the TUI already sent, such as a board or results request, can still change what is shown and replace the notice.
A rejected recovery snapshot that waited for the slot shows its rejection unless an answer that arrived while it waited left a notice of its own, which then stays instead.
So once nothing you asked for and no read of a saved view you chose is outstanding and no snapshot or confirmation is owed, the rejection's notice, or that other notice, and `mutation acknowledgment unknown` stay: wait for the next update or press `Ctrl+R`.
If the recovery snapshot cannot reach the host, the TUI shows the host offline again, and the next poll that finds it asks for another snapshot, unless another answer reaches the host first.
A typed `/connections` or `/connection-grants CONNECTION` shows `read pending` in the header, without holding the busy indicator, until it is answered, fails, is superseded, or is dropped.
Asking for another connection's grants supersedes a typed grant read.
One not yet sent is replaced by the newer read, which shows `read pending` and is named if a loss drops it only if you typed it too, so `Enter` on another connection's row leaves nothing pending or named.
One already sent stops showing `read pending` at once, since its answer is not shown for the other connection.
A typed read is dropped when it is discarded in flight, whose answer still sets the notice as any answer does while its rows or grants are marked as last read or unknown, or when the TUI loses the host before sending it; a dropped read is not resent, so type it again.
The typed reads a loss drops unsent are named, by command, on a row of their own above the key hints, such as `/connections and /connection-grants dropped: the host was lost; type them again`, so the notice above it still shows a change's failure, the loss, or a later answer's outcome.
At 80 columns the row fits in full; a narrower terminal drops the advice, then names only the first read and counts the rest, then only counts them.
Every later loss that drops a typed read, even one already named, adds it to the row and restarts the wait: the row stays until the host answers, with success or a rejection, something you sent after that loss, such as a change, a message, an action, a surface other than Thread or Connections you open or refresh, or a typed read such as `/connections` or `/questions`.
A request that cannot reach the host answers nothing, and snapshots, including the reconnection's, connection reads other than a typed `/connections` or `/connection-grants`, such as `Enter` on a row, and everything opening or refreshing Connections sends, its provider questions included, never remove it.
A failed snapshot or list shows `Connections as last read` on the Connections surface, and above the rows the thread shows, until a snapshot or list is applied; meanwhile each answered poll that takes no snapshot reads the connection list again, unless a snapshot or list is already wanted or in flight, and apart from the snapshot a reconnection takes, a recovery snapshot dropped unsent, the snapshot a failed Results list owes, and a confirmation still owed, this list is the only read the TUI sends again after one failed or was dropped.
A confirmation goes first: while one is owed and the host keeps rejecting snapshots, each answered poll takes a rejected snapshot instead of this list, so the rows stay marked until a snapshot applies or you read the connections.
So after a failure the list is read again only while the rows stay failed and no confirmation is owed, and once one applies it reads the inspection and grant targets below again.
An inspection that fails, or describes another account epoch than the one shown, removes that connection's custody state, and a failed grant list of the connection whose grants you asked for shows `Grants unknown` until you ask for another connection's grants or a grant list is applied, which the TUI reads after the next snapshot or list it applies.
After each snapshot or list it applies, the TUI reads again the last connection you inspected and the last whose grants you asked for, forgetting one only when a snapshot or list sent after you asked lacks it and no read of it you asked for is still waiting; such a read is sent and its answer applies as any answer does, so an inspection of a removed connection is refused and its grant list comes back empty, and the next snapshot or list forgets it.
Grant lines, which say `live` or `revoked` first, appear only on that connection at the account epoch shown; a grant or revocation you make discards an earlier grant list of its connection still in flight, and on the connection whose grants you asked for it reads the list again: if that list is shown, the change updates or adds its line at once and the other lines stay until that read applies or fails, and if `Grants unknown` is shown instead, that stays until the read applies, with no line to update; one made elsewhere shows only after a later grant read succeeds.
At 80 columns a connection row with a full-length ID shows its health but can cut off its provider and the end of a long status such as `reauth_required`; widen the terminal or use `sum connections list` to see them.
Renewal is a timed attempt the running host starts on each tick; neither when a renewal settles nor when the TUI shows its result is bounded by the tick.
The host checks only a recorded `ready` health against custody; any other recorded health is shown as recorded until a sign-in, refresh, or status change writes a new one.
These limits affect only what the TUI displays.

Start Google OAuth with the registered application's exact endpoints and redirect URI.
The endpoint values below are the normal Google values, but the registered application remains authoritative.
Add `--client-secret-stdin` only when the registered client is confidential, and type or pipe the secret privately rather than placing it in argv:

```sh
sum connections oauth start GOOGLE_CONNECTION_ID \
  --client-id GOOGLE_OAUTH_CLIENT_ID \
  --auth-endpoint https://accounts.google.com/o/oauth2/v2/auth \
  --token-endpoint https://oauth2.googleapis.com/token \
  --redirect-uri http://127.0.0.1:8765/callback \
  --scope openid \
  --scope email \
  --scope https://www.googleapis.com/auth/documents.readonly \
  --scope https://www.googleapis.com/auth/drive.readonly \
  --json
```

Start Notion OAuth with only a loopback redirect URI.
Sum asks the hosted MCP endpoint which authorization server protects it, checks that server's published metadata, and registers Sum as a public OAuth client there; the first start therefore creates a client registration at Notion, and the output reports `client_registration: registered`.
Later starts on the same connection reuse that client and report `reused`, so keep the same redirect URI.
A start changes nothing the current credential refreshes with: a new client or endpoint set takes effect only when its authorization completes, so an abandoned start leaves the connection refreshing as before, and the next start reuses the client it registered.
Each credential records the client and authorization server that issued it, and a refresh never sends its refresh token anywhere else; a credential whose record does not match the connection's configuration asks for authorization again instead.
The authorization request, code exchange, and every refresh name the MCP endpoint as the token's resource, and the access token is sent only to that endpoint:

```sh
sum connections oauth start NOTION_CONNECTION_ID \
  --redirect-uri http://127.0.0.1:8766/callback \
  --json
```

If Notion later rejects the registered client, the connection reports that reauthorization is required and Sum does not register a new client on its own; rerun the start with `--register-client` to register a replacement.
Replacing or reconnecting the connection starts a new account epoch, so its next start registers a new client.
A Notion connection authorized by an earlier release, with an operator-configured client, is marked as requiring reauthorization when the host starts, before it serves anything and without any request, so its old token is never sent again; run the start above to move it onto the hosted server's own OAuth.

Open each printed authorization URL in the correct browser account and approve.
With a loopback redirect the host receives the browser's return and completes the sign-in itself, so when the browser says `Sum connection authorization is complete` you are done: that attempt is used, and running `oauth complete` for it afterwards fails.
Run `oauth complete` only in two cases.
First, a Notion connection still waiting for its identity: the loopback callback does not complete that sign-in, and the browser page names the `oauth complete` command to run, which shows the returned identity for confirmation.
Second, a return that never reached the host, for example because the browser ran on another machine or the page could not load: copy the full redirect URL from the browser's address bar and paste it at the private prompt, never in shell arguments.
A Notion connection completes only from the redirect URL, because Sum must check the `iss` it carries; `--code` and `--state` are refused before anything is submitted.

```sh
# only when the browser page asks for it, or the return never reached the host
sum connections oauth complete GOOGLE_CONNECTION_ID --attempt-id GOOGLE_ATTEMPT_ID --redirect-url-stdin --json
sum connections oauth complete NOTION_CONNECTION_ID --attempt-id NOTION_ATTEMPT_ID --redirect-url-stdin --json
```

Then check both connections:

```sh
sum connections list --json
sum connections inspect GOOGLE_CONNECTION_ID --json
sum connections inspect NOTION_CONNECTION_ID --json
```

A connection reports `unavailable` when a refresh could not read its credential from the host's encrypted custody, for example because a custody file could not be read at that moment.
It recovers on its own: the host's renewal check, a health check, or `sum connections oauth refresh CONNECTION_ID` reads custody again, and once it reads cleanly the connection returns to `active`, `expired`, or `reauth_required`, whichever its credential supports, with a health reason starting `credential custody recovered`.
If the credential is gone or custody stays unreadable, run `sum connections oauth start` again to authorize the connection; you do not need to replace or remove it.
Entering `unavailable` invalidates the connection's pending provider questions and marks its pending action intents uncertain, as `expired` does, and recovery does not restore them.
A routine run that was waiting on such a question stays waiting after the connection recovers: cancel it with `/routine-run-cancel` in `sum tui` and start the routine again with `sum routines run`.

Grant only the document and page scopes the first routine needs:

```sh
sum connections grant add GOOGLE_CONNECTION_ID \
  --action google.docs.read \
  --doc-id GOOGLE_DOC_ID \
  --json

sum connections grant add NOTION_CONNECTION_ID \
  --action notion.append_brief \
  --page-id NOTION_PAGE_ID \
  --json

sum connections grant list GOOGLE_CONNECTION_ID --json
sum connections grant list NOTION_CONNECTION_ID --json
```

Copy the exact account epoch and grant IDs from that output into a routine spec such as `/tmp/operations-routine.json`:

```json
{
  "name": "operations-brief-clean-install",
  "schedule_kind": "interval",
  "schedule": {
    "timezone": "UTC",
    "weekdays": [],
    "hour": 0,
    "minute": 0,
    "interval_seconds": 3600,
    "once_at": 0,
    "anchor_at": 0
  },
  "originating_authority": "thread:clean-install",
  "created_by": "operator",
  "prompt": "Write the operations brief.",
  "steps": [
    {
      "step_id": "read_source",
      "kind": "gateway_call",
      "connection_id": "GOOGLE_CONNECTION_ID",
      "action_id": "google.docs.read",
      "input": {"doc_id": "GOOGLE_DOC_ID"}
    },
    {
      "step_id": "format_brief",
      "kind": "format",
      "template": "# Operations brief\n\n{{steps.read_source.text}}"
    },
    {
      "step_id": "append_brief",
      "kind": "gateway_call",
      "connection_id": "NOTION_CONNECTION_ID",
      "action_id": "notion.append_brief",
      "input": {"page_id": "NOTION_PAGE_ID", "content": "{{steps.format_brief.text}}"}
    }
  ],
  "permitted_connections": [
    {
      "connection_id": "GOOGLE_CONNECTION_ID",
      "account_epoch": "GOOGLE_ACCOUNT_EPOCH",
      "action_id": "google.docs.read",
      "target_scope": {"document_id": "GOOGLE_DOC_ID"},
      "grant_id": "GOOGLE_GRANT_ID"
    },
    {
      "connection_id": "NOTION_CONNECTION_ID",
      "account_epoch": "NOTION_ACCOUNT_EPOCH",
      "action_id": "notion.append_brief",
      "target_scope": {"page_id": "NOTION_PAGE_ID"},
      "grant_id": "NOTION_GRANT_ID"
    }
  ],
  "spend_policy": {
    "route": "none",
    "paid_fallback": "denied",
    "max_engine_steps": 0,
    "max_output_bytes": 65536
  }
}
```

`google.docs.read` returns a typed output with `document_id`, `title`, `revision_id`, and `text`, so the format step refers to `{{steps.read_source.text}}`.
The text is every text run in the document as it reads with pending suggestions rejected: each tab followed by its child tabs, including tables and tables of contents.
People, dates, rich links, and images are not text runs and are left out.
`revision_id` is empty when Google omits it, which its reference says happens for a reader without edit access.
`max_output_bytes` bounds each step's output, including the read's JSON-encoded text and the formatted brief.
The 65536-byte bound above, the host default, holds roughly 60,000 characters of plain document text; raise it up to 262144 for longer sources.
A document whose text exceeds the bound fails the read step before anything is written to Notion, and a Docs response larger than 256 KiB is refused whatever the bound.
A response for another document, with no tabs, or with a missing or malformed tab, body, paragraph, table, or table of contents anywhere in the tree also fails the read step before anything is written to Notion.
So does an element carrying two kinds that Google's Docs reference marks as mutually exclusive, such as a section break and a paragraph.
Element kinds the reference does not list are ignored, so any text a future kind carries would be left out until the read learns it.
A well-formed document with no text runs is a successful read with empty `text`, and the routine above then writes a brief holding only its `# Operations brief` heading.
Live qualification against Google is still open: the endpoint, query, field mask, and response shape follow Google's published Docs API reference, not a recorded live response.
The routine's Notion append is proven end to end only against Sum's local Notion MCP fake; against live Notion it fails closed at the tool check described before registration, so this routine is not yet a live acceptance.

Create, preview, enable, manually run, and inspect that exact immutable routine revision:

```sh
sum routines create --spec-file /tmp/operations-routine.json --request-id clean-install-routine-create-1 --json
sum routines preview ROUTINE_ID 3 --json
sum routines enable ROUTINE_ID 1 --json
sum routines run ROUTINE_ID --request-id clean-install-routine-run-1 --json
sum routines run-inspect RUN_ID --json
sum routines inspect ROUTINE_ID --json
```

The manual run is optional and does not change the next scheduled fire.
A provider-required question, unavailable credential, rate limit, or shared-admission wait is preserved as an explicit run state rather than retried as a hidden duplicate.

Create and inspect operator-visible work from the CLI:

```sh
sum tasks create --policy on-request --request-id clean-install-task-create-1 "Review the operations brief" --json
sum tasks board --json
sum tasks inspect TASK_ID --json
```

Actual worker delegation requires a qualified routing policy, shared-admission coordination directory, non-secret account evidence, a local HC socket, and an approved worker template.
When those prerequisites are intentionally configured, `sum tui --space work` exposes the exact guarded sequence as slash commands:

```text
/task-start TASK_ID
/task-select TASK_ID worker /absolute/checkout /absolute/admission-policy.json coordination /absolute/admission operation review
/task-admit TASK_ID reserve /absolute/checkout /absolute/admission
/task-launch TASK_ID auto HARNESS no_parent /absolute/checkout
/task-observe TASK_ID
/task-inspect TASK_ID
```

Do not invent those paths or the harness name.
Use the approved policy, template, checkout, coordination directory, and account evidence for the local installation.
Selection records usage evidence only when the host collects it live through a configured Remainder executable or an operator supplies captured evidence with `/task-select ... remainder FILE`; see [Usage evidence for automatic selection](#usage-evidence-for-automatic-selection).
A worker or operator can submit immutable evidence with the standalone CLI once the real task and worker-intent IDs are known:

```sh
cat <<'JSON' | sum results add --input-stdin --request-id clean-install-result-1 --json
{
  "kind": "markdown",
  "content": "# Clean-install check\nThe delegated review completed.",
  "origin": "worker:clean-install",
  "evidence_class": "worker_report",
  "task_id": 1,
  "work_intent_id": 1,
  "checks": [],
  "source_refs": []
}
JSON

sum results list --json
sum results inspect RESULT_ID --json
sum results export RESULT_ID --json
```

Replace the example task and intent IDs with the authoritative values because worker-attempt ownership is fail-closed.
Verify local health, create a portable backup, restore it while the host is stopped, and restart:

```sh
sum doctor --json
sum host stop
sum backup "$HOME/sum-clean-install-backup"
sum restore "$HOME/sum-clean-install-backup"
sum host start
sum host status
sum doctor
```

The backup destination must not already exist.
Restore does not export provider credential custody or the engine `auth.json`; a fresh host or profile can require provider reauthentication and `sum engine login`.
Review the restore summary before relying on provider writes or interrupted workers.
When using foreground operation, start `sum host run` in its dedicated terminal instead of `sum host start`.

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
`sum host setup` copies `SUM_HELPER_CHECKOUT`, `SUM_JUDGE_PIN`, `SUM_JUDGE_HOOKS`, `SUM_JUDGMENT_GRANTS`, `SUM_ACCOUNT_EVIDENCE`, and `SUM_REMAINDER_BIN` from the environment that runs setup into a new service definition.
`SUM_ACCOUNT_EVIDENCE` is a comma-separated list of account names, not a key.
Worker route selection runs the helper checkout's `tools/route/discover.py`, which requires Python 3.11 or newer.
A foreground host runs it with `SUM_ROUTE_PYTHON` when that is set to an absolute interpreter path, otherwise with the `python3` found on its `PATH`.
When `SUM_HELPER_CHECKOUT` is set, `sum host setup` resolves the interpreter the same way, runs it once, and records the absolute executable path that interpreter reports as `SUM_ROUTE_PYTHON` in the service definition.
A version-manager shim is therefore recorded as the interpreter it selected, and the service never falls back to its own default `PATH`, where macOS finds Python 3.9.
Setup refuses to write a definition when that interpreter is missing, older than 3.11, or reports anything other than an exact `major.minor.micro` version of decimal digits; set `SUM_ROUTE_PYTHON` to an absolute Python 3.11+ interpreter, such as the output of `mise which python3`, and run setup again.
`sum doctor` runs the interpreter the host currently uses and reports its path and version, so it shows a removed interpreter or one now older than 3.11.
It keeps no record of the interpreter setup chose, so a replacement at the same path that still qualifies is not flagged.
To record a different interpreter, remove the definition and run setup again.
When the resolver exits without output, the selection reasons include its last stderr line, redacted and capped at 240 bytes, including the trailing `…` when it is cut, after `resolver stderr:`.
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

### Usage evidence for automatic selection

Worker selection consumes usage (Remainder) evidence only through the qualified `sum-route` helper, and the host collects it only when the operator opts in.
Set `SUM_REMAINDER_BIN` to the absolute path of an installed Remainder executable that supports the JSON-v2 contract before `sum host run` or `sum host setup`.
With it set, every host selection asks the helper for bounded one-shot live collection: the TUI `/task-select` command (the protocol's `select-worker` request; the `sum` CLI has no select subcommand), Thread `delegate_task` delegation, routine synthesis admission, and the fixed-helper pre-launch recheck.
The helper collects only for approved launch contexts whose harness is a candidate for that selection (Codex, Grok, or Devin), as described in [template routing](../../docs/routing.md#allowance-evidence-and-capacity-facts).
Contexts are collected one after another, and each Remainder child has a ten-second deadline.
A host selection has one 40-second deadline covering its preparation, the helper, and saving the outcome; it is derived from the 45 seconds that a protocol client such as the TUI waits for the answer.
The helper gets what remains of that deadline after 3 seconds are kept back to save the outcome, so a live selection gives it at most 37 seconds instead of the usual five.
The routing contract allows a helper deadline shorter than the sum of the per-context deadlines, and when it is reached the whole selection ends as `timed-out` with no worker chosen, not as missing evidence for some contexts.
That budget fits at most three contexts that each reach the ten-second meter deadline; more slow contexts, or a slow preparation, end the selection as `timed-out`, so retry once the meter recovers or unset `SUM_REMAINDER_BIN`.
The host honors its deadline until it starts committing the outcome: a selection that reaches the deadline before then saves nothing and returns a `selection_timed_out` error.
A commit that has already started is not cancelled, so a stalled store can still save the outcome after the deadline has passed.
If the outcome was saved and the deadline then passes, or reading it back fails, the request returns a `selection_readback_failed` error that says the outcome was saved; inspect the task to see it.
A saved refusal is returned as the refusal itself.
A client that disconnects or stops waiting does not undo a saved outcome, so after a lost or late reply, inspect the task's saved selection before retrying.
Remainder may refresh its own cache and query the provider's usage meter under its own contract; selection never invokes a model.
The host forwards only `PATH`, `HOME`, and `XDG_DATA_HOME` to that helper so Remainder can resolve the default credential context itself; Sum never reads or forwards credential values.
A template whose launch wrapper binds its own credential context is collected with that bound context instead.
Account-bound grants still need fresh, verified, same-context live evidence, which only this live collection can supply.
Without `SUM_REMAINDER_BIN`, selection collects nothing live; with no operator-supplied evidence either, the task and Usage surfaces show `unknown (no remainder evidence)`.
A relative path refuses selection instead of searching `PATH`.
A missing, failing, or malformed Remainder, or one that reaches its ten-second deadline, is missing evidence: the usage shows unknown, never zero or unlimited, and the policy's `unknown_quota` rule decides eligibility.
Operator-captured evidence passed with `/task-select ... remainder FILE` is still accepted and merged with live evidence, but captured files cannot satisfy account-bound grants.
`sum doctor` reports this setting in its `remainder_selection` row and runs its cache-only JSON-v2 probe against the configured executable.
Like `SUM_HELPER_CHECKOUT`, doctor reads the setting from its own environment, so run it with the same environment used for `sum host run` or `sum host setup`.

## Model-free diagnostics

`sum doctor` and `sum diagnostics` are aliases for the same local health report.
Use `sum doctor --json` for structured output and `sum doctor --export PATH` to write an owner-only `0600` JSON export.
The probe is strictly model-free: it never invokes Pi, an LLM, a paid provider, Google, Notion, GitHub, TypeSafe, or any external network API.
It uses only local executable probes, local Unix sockets, owner-only file metadata, and read-only SQLite inspection.
The report covers host and supervisor state, protocol compatibility, store integrity and schema version, HC, configured executables, the route resolver interpreter, the structured-engine bundle and login state, connection credential custody, provider questions, uncertain actions, recovery runs, continuity gaps, the Remainder JSON-v2 contract, and whether host selection collects Remainder usage evidence.
Statuses are `ok`, `degraded`, `unavailable`, `locked`, `reauth_required`, `unknown`, or `incompatible`, with an actionable summary for operator repair.
The `route_interpreter` check names the interpreter that route selection runs with and the version it reports, and it is `incompatible` below Python 3.11.
When a host is reachable, the check qualifies the interpreter that host reports, because a supervised host does not share the doctor shell's environment; otherwise it resolves `SUM_ROUTE_PYTHON` or `python3` from the doctor's own environment and says so.
A reachable host that sends no interpreter report, such as one still running an older binary, is `unknown` with an action to restart it; doctor does not guess whether that host has a helper checkout.
Qualification runs the interpreter once with `-I` to print its executable and version; it does not run the resolver.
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
`Ctrl+C` detaches the client, including while the palette is open, Escape closes the palette when it is open and otherwise detaches the client, and neither key stops the host or a worker.

In the composer, Enter or `Ctrl+S` submits to the exact reply target shown in the header.
After Enter selects a palette action, whether the action succeeds or refuses, Enter does not submit the composer until another key is pressed, so holding or repeating that Enter cannot send the draft; `Ctrl+S` submits at once and the footer shows `Ctrl+S send` until then.
`Ctrl+J` or Alt+Enter inserts a newline without submitting.
Bracketed paste inserts multiline and Unicode text into the draft without submitting partial lines.
Only bracketed paste is protected: text a terminal delivers without paste brackets arrives as typed keys, so a carriage return in it is Enter and submits.
`Ctrl+E` writes the draft to an owner-only temporary file and opens `$VISUAL` or `$EDITOR` through Bubble Tea's `ExecProcess` handoff from either focus; it never continues an attempt.
While the palette is open `Ctrl+E` does nothing.
The editor command is parsed as command arguments without a shell, so flags and quoted binary paths are supported.
A successful exit loads UTF-8 editor content back into the draft; a missing binary, nonzero exit, cancellation, unreadable result, or unchanged file preserves the prior draft and host connection.
Continuing an unresolved uncertain Thread attempt starts a new attempt that can repeat external effects, so it runs only from the composer command `/attempt-continue N`, submitted with Enter or `Ctrl+S` like the other slash commands.
Thread shows the uncertain attempt with the repeat-effects warning and the exact command, for example `Send /attempt-continue 7 to continue it`, and `/help`, which switches to Thread, names the same command with the real attempt number.
No key, key repeat, or palette action sends a continuation by itself; typing the command and the attempt number is the deliberate act.
On submit, `N` must name the attempt awaiting continuation at that moment.
A malformed command, another attempt number, an attempt that has already been continued or resolved, a waiting Memory decision, an unacknowledged host request, or a terminal too small to show the warning refuses with a specific notice and leaves the typed command in the composer.
A mistyped verb in the reserved `/attempt-` namespace, such as `/attempt-cont 7`, is refused with the usage and kept rather than sent as a message, as are unknown `/view-`, `/skill-`, and `/project-` verbs alongside the namespaces that already refused them (`/task-`, `/connection-`, `/question-`, `/routine-`, `/memory`, `/result-`, `/served-`).
The command uses the single composer, so an unsent draft must be sent, cleared, or saved through the editor first.
A successful submit clears the composer like any submitted command and switches to Thread; uncertainty is never canceled away or hidden.
A command typed ahead with its Enter is checked against the state at the moment that Enter is handled, and a command inserted by bracketed paste, even with a trailing newline, is not submitted.
`Ctrl+X` can cancel a pending or dispatching attempt only when no decision, unresolved uncertainty, or still-unacknowledged host request blocks that action.
Only submitting the composer clears the draft and only a successful editor exit replaces it; cancellation and other keyboard or palette actions leave it untouched, and the Tasks `c` close preparation refuses to replace a nonempty draft.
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
Evidence appears there only when the host collects it live or an operator supplied it; see [Usage evidence for automatic selection](#usage-evidence-for-automatic-selection).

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
Hosted MCP connections discover their authorization server from the endpoint's `WWW-Authenticate` challenge, its protected-resource metadata (RFC 9728), and the authorization server's metadata (RFC 8414); discovery fails closed on a resource or issuer mismatch, a non-HTTPS endpoint, missing PKCE S256, missing dynamic client registration, or oversized, malformed, or redirected metadata.
They register a public client (RFC 7591) at the first start of an account epoch and reuse it, bind every token request to the MCP resource (RFC 8707), check the authorization response issuer when the server advertises it (RFC 9207), and take the account identity from the token response rather than an identity endpoint.
A new registration or endpoint set waits on its authorization attempt and replaces what refreshes use only when that authorization completes.
Refreshes store each rotated refresh token, treat `invalid_grant` as terminal, and are serialized within the single host process, which holds the exclusive runtime lock.
Mutating provider writes use durable idempotent action intents, preserve uncertain outcomes across restart or identity replacement, and require explicit reconciliation instead of blind replay.
Provider-required questions are provider operations rather than Sum permission grants, and reconnecting clients restore their exact pending or settled state from the host snapshot.
The typed catalog is deliberately narrow: Notion search, page read, page update, and brief append; Google Drive search and Docs read; and GitHub repository, CI-run, and pull-request reads.
The Notion actions' tool names do not match Notion's documented hosted catalog yet, so they fail closed against live Notion.
Docs read returns the bounded typed document output described in the routine walkthrough rather than the raw Docs resource.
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
