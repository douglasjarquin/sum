---
title: Seed store test databases from one migrated copy, without a production seam
date: 2026-12-21
category: test-failures
module: sum-app
problem_type: test_failure
component: testing_framework
symptoms:
  - "go test -race ./internal/store/... took about 360 seconds alone and about 368 seconds in a module-wide run, against Go's 600 second package timeout"
  - "One test took 217 seconds while asserting nothing time-dependent"
  - "Most other store tests each took 0.85 to 1 second, whatever they checked"
root_cause: test_isolation
resolution_type: test_fix
severity: medium
tags: [go-test, race-detector, sqlite, migrations, fixtures, timeouts]
---

# Seed store test databases from one migrated copy, without a production seam

## Problem

Under the race detector, the `apps/sum/internal/store` test package took 359 seconds on its own.
That left little headroom below Go's default 600 second package timeout, and a loaded machine or `-count=5` would cross it.

## Symptoms

- `go test -json -race -count=1 ./internal/store/...` showed `TestApprovedShortEventSequencesKeepOneWriterAndAnOpenTurn` at 217 seconds.
  It replays all 258 event sequences of length one to three, and each sequence opens a fresh database.
- Nearly every other test took 0.85 to 1 second.
- No store test used `time.Sleep`, and none ran in parallel.

## Root cause

Each `store.Open` on a new path runs every schema migration, which costs about 0.85 seconds under `-race`.
Reopening a database that is already at `SchemaVersion` only validates schema ownership and costs a few milliseconds.
The sequence test paid the migration cost 258 times, and the other tests paid it once each.

## Solution

`apps/sum/internal/store/seed_test.go` builds one seed per test process: it migrates a database through the real `store.Open`, closes it, refuses a non-empty `-wal` or `-journal` sidecar, and checks that the header's `user_version` equals `SchemaVersion`.
`seedMigratedDatabase(t, path)` writes those bytes to a new file with `O_EXCL`, and the test then calls the ordinary `Open(path)`.
Opening an existing current-version file is already a production path, so the store package needed no test hook in production code.
The host package fix needed one, because the host creates its database file itself.

Tests are split by subject:

- Tests whose subject is migration, schema creation, or schema validation keep opening new paths and their own historical fixtures.
  These are all tests in `migration_test.go`, `schema_ownership_test.go`, `version_guard_test.go`, `foreign_database_test.go`, and `foreign_schema_test.go`, the `TestDomainMigration*` tests, `TestEventMigrationFromVersionSevenPreservesData`, `TestApprovedVersion1DatabaseGainsWorkTables`, and `TestLaunchSchemaOmitsTheCommandScalar`.
- Every other test that opens a store uses a seeded copy.

A copy is only equivalent to a fresh database if migration writes schema and no rows.
If a migration ever wrote a per-database identity, every seeded copy would share it, and tests such as `TestOriginalWorkerNameDistinguishesSeparateStoresAfterReopen` would stop meaning what they say.
`TestMigratedSeedMatchesFreshlyCreatedDatabase` fails if the seed's schema differs from a freshly created database or if any table holds a row after migration.

The package dropped from 359 seconds to about 42 seconds, with no test removed, gated, or run in parallel.

## Prevention

- Before speeding up a database-heavy Go suite, rank `go test -json` elapsed times and look for a per-test fixture cost before looking for sleeps.
- When a seed replaces fresh creation, keep at least one test on the real creation path, and add a test that compares the seed with a fresh database.
- Check whether the code under test already accepts a pre-built file before adding a production hook.
