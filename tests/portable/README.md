# Optional portable-tool tests

These stdlib-only Go tests build `sum-verify` from `tools/verify/` once and exercise its verification, scaffold, audit, and evidence commands against disposable repositories.
They build no Sum runtime and are not required for ordinary instruction use.
Run through the root verification task, or use `python3 ../../mise-tasks/fixture-git-env -- go test ./...` here.
