---
title: Checkpoint SQLite WAL before hashing or swapping a restored database
date: 2026-12-17
category: database-issues
module: sum-app
problem_type: database_issue
component: database
symptoms:
  - "The backup restore CLI regression found state.sqlite-wal still present after restore completed"
  - "Post-restore artifact rebinding and custody reconciliation could have lived only in the WAL while the report hashed state.sqlite alone"
root_cause: data_integrity
resolution_type: code_fix
severity: high
tags: [sqlite, wal, checkpoint, backup-restore, data-integrity]
---

# Checkpoint SQLite WAL before hashing or swapping a restored database

## Problem

Restore staging opened the restored database through `store.Open`, rebound host-local artifact paths, reconciled connection custody state, closed the store, and then hashed `state.sqlite` before swapping the staged runtime into place.
`store.Open` switches the database to WAL mode, but closing the Go `sql.DB` did not prove that the WAL had been checkpointed back into the main database file.

## Symptoms

- The CLI restore regression found `state.sqlite-wal` after the restore path completed.
- A nonzero WAL at that point would mean post-restore reconciliation bytes were not represented by the `state.sqlite` hash carried in the restore report.
- Losing or omitting that sidecar after the directory swap could silently discard the reconciliation mutations even though validation had succeeded.

## What Didn't Work

- Treating `database.Close()` as a durability or checkpoint boundary was insufficient for this handoff.
- Hashing only the main SQLite file did not describe the logical database while committed frames could still reside in the WAL.
- Testing only the rows through a new SQLite connection could not catch the handoff defect because SQLite transparently reads the WAL sidecar.

## Solution

Expose `Store.Checkpoint` and use it before closing the staged restore database:

```go
if err = database.Checkpoint(); err != nil {
    database.Close()
    return nil, nil, 0, fmt.Errorf("checkpoint restored database reconciliation: %w", err)
}
if err = database.Close(); err != nil {
    return nil, nil, 0, err
}
```

The checkpoint executes `PRAGMA wal_checkpoint(TRUNCATE)` and fails when SQLite reports a busy or incomplete checkpoint.
The restore matrix now requires the post-restore database hash to reflect artifact reconciliation and rejects a nonzero WAL before the real host starts.
The CLI regression independently rejects an uncheckpointed WAL in the restored runtime.

## Why This Works

`wal_checkpoint(TRUNCATE)` is SQLite's explicit operation for moving committed WAL frames into the main database and truncating the WAL.
Making the checkpoint part of the staged-database handoff means the hash, post-restore inspection, directory swap, and any later file-level movement all describe the same logical database.
Assertions that inspect the sidecar after the restoring connection closes catch the file-level failure mode rather than being hidden by SQLite's automatic WAL recovery.

## Prevention

- Before hashing, copying outside SQLite, archiving, or swapping a database that was opened in WAL mode, explicitly checkpoint it or use SQLite's online backup API as the logical copy boundary.
- Never treat the main database file alone as the logical database while a WAL sidecar can contain committed frames.
- In handoff tests, inspect sidecar size after the owning connection closes; row-level reads alone cannot prove that the main file is self-contained.
- When a report carries a database hash, define whether it hashes a checkpointed file or a logical backup snapshot and test that definition against a mutation.

## Related Issues

- Issue #434 Slice D3 backup/restore reconciliation.
