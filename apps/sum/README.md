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

Run `.artifacts/sum/sum host run` in the foreground, or opt into the user service with `sum host setup` and `sum host start`.
Set `SUM_STATE_DIR` to an absolute, short path to isolate application state or avoid Unix socket path limits.
Set `SUM_SERVICE_LABEL` to a distinct alphanumeric, dot, underscore, or hyphen label to use a separate user service; use the same values for setup, start, stop, and terminal attachment.
The service definition carries its configured state directory into the host process.
Use `sum tui` to select a space, or `sum tui --space NAME` to attach directly.
The host retains messages before acknowledging them and shows uncertain attempts rather than replaying them.
Later work in the same space waits until matching completion evidence or an explicit continuation resolves uncertainty.
A completed continuation can allow later work; canceling it does not resolve the original uncertainty.

`sum tui` also accepts task commands such as `/board`, `/task-add`, `/task-start`, `/task-launch`, `/task-observe`, `/task-send`, `/task-read`, `/task-reconcile`, `/task-attach`, and `/task-cancel`.
Those commands keep lifecycle, activity, start policy, dependencies, holds, decisions and closure separate, and the board groups are derived from those facts.
A worker turn report does not close a task.
A launch intent is stored before HC is asked to start a worker, and an unresolved launch is reconciled before a replacement.
`/task-attach` runs `hc attach` only when that task has a claimed writer.

Without an engine sign-in the host can retain and display Thread state, but it does not generate assistant responses.
The engine currently restores completed text turns from the same space, not incomplete turns or hidden provider history.
An interrupted provider turn cannot yet be reconciled from a backend session; the host marks it uncertain.
