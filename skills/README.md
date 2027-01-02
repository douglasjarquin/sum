# Sum skills

Start here to find a procedure and check what it needs to run.
Codex discovers project skills through `.agents/skills/` and Claude Code through `.claude/skills/`.
Sum uses symlinks in both directories to the source files linked below.

## Requires native HC

- [sum-work](sum-work/SKILL.md) briefs and launches workers in Herdr and steers their work through native HC messages.
- [sum-project-factory](sum-project-factory/SKILL.md) coordinates work from an enrolled GitHub Projects board and maintains its open pull requests.
  See [factory verification](../docs/verification/project-factory.md) for runtime qualification.

## Maintenance and shared procedures

- [sum-develop](sum-develop/SKILL.md) maintains Sum in the current coding environment.
- [sum-update](sum-update/SKILL.md) fast-forwards a clean instruction checkout between sessions and refreshes optional helpers that are already installed or explicitly requested.
- [sum-review](sum-review/SKILL.md) uses Compound Engineering's `ce-code-review` to independently review a stable candidate and report findings.
- [sum-finish](sum-finish/SKILL.md) accounts for checks, findings, authorized delivery, and cleanup.
- [sum-resume](sum-resume/SKILL.md) reconciles task state after an interruption.
- [sum-projects](sum-projects/SKILL.md) keeps the operator's optional private registry of registered projects, registers an existing checkout in place, clones or creates a repository under the Sum checkout's `projects/` directory, and unregisters a project or, after a read-only preflight, deletes a clone it made there; the lead alone reads the registry, at intake.

Review, Finish, and Resume use the current harness during maintenance.
They use HC to inspect and communicate with native assignments when operating in Herdr.

## Portable verification

- [verify](../tools/verify/skills/verify/SKILL.md) runs and reports repository checks.
- [evidence](../tools/verify/skills/evidence/SKILL.md) captures before-and-after evidence.
- [create-verification](../tools/verify/skills/create-verification/SKILL.md) creates a repository verification contract.
- [maintain-verification](../tools/verify/skills/maintain-verification/SKILL.md) updates an existing verification contract.

These tools run without Herdr or HC.
See [Verification](../VERIFY.md) for the tool requirements.

## Factory settings

The [factory catalog](sum-factory/factories/) contains settings files that point to their workflows.

- [Copy](sum-factory/factories/copy.md) uses the Grok Bot directive workflow with Notion as its floor and Spiral for writing.
- [Software](sum-factory/factories/software.md) requires the [preserved legacy installation](../docs/legacy.md).
- [Project](sum-factory/factories/project.md) uses native HC and an enrolled GitHub Projects board.
