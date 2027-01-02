---
title: A gate with no named read withholds everything, and a CLI's help is not the forge's schema
date: 2027-01-02
category: logic-errors
module: sum-instructions
problem_type: logic_error
component: documentation
symptoms:
  - "Finish's standing merge rule said the base branch must require no merge queue \"as the forge reports it\" but named no command, so every merge on GitHub was withheld"
  - "The builder concluded no merge-queue read existed because neither `gh pr view --json` nor `gh pr merge --help` lists one"
  - "The plan claimed GitHub exposes no repository default merge method, although `gh repo view --help` lists `viewerDefaultMergeMethod`"
  - "The reads that gated the merge ran before a question to the user, so a later merge could act on stale state"
  - "After the first fix, the reads of the base branch's tip still ran before the question, and the deploy trigger was read only at the reviewed head, not at the base tip whose push workflows the merge commit also runs"
root_cause: missing_validation
resolution_type: documentation_update
severity: medium
tags: [github, gh-cli, graphql, merge-queue, merge-authority, check-then-act, instructions]
---

# A gate with no named read withholds everything, and a CLI's help is not the forge's schema

## Problem

Independent review 1 of PR 480 (standing merge authority, pending) found that Finish withheld a merge at any step that "cannot be read", and its merge-queue step named no read.
A lead following the text literally could never establish "no merge queue", so the feature did nothing in the ordinary case.
The builder had looked only at the installed `gh` help, found no merge-queue field in `gh pr view --json`, and recorded that no read existed.
The same reasoning produced a false claim that GitHub has no repository default merge method.
Separately, the step that could ask the user which merge method to use sat after the registry and PR reads, so an answer given much later would be followed by a merge on stale reads; `--match-head-commit` protects only the head.

## Root cause

Two assumptions.
First, that a field missing from a CLI's curated JSON list is missing from the service.
`gh` exposes a subset of GitHub's GraphQL schema; the schema itself is the authority, and it can be read without changing anything.
Second, that a gate's reads stay valid until the guarded action, even across a wait.

## Solution

Introspect the schema read-only before concluding that a condition cannot be read:

```sh
gh api graphql -f query='{__type(name:"PullRequest"){fields{name description}}}'
```

That shows `isMergeQueueEnabled` ("Indicates whether the pull request's base ref has a merge queue enabled") and `isInMergeQueue` on `PullRequest`, and `viewerDefaultMergeMethod` ("The last used merge method by the viewer or the default for the repository") on `Repository`.
Finish now names one read by the PR's URL through `resource(url:)`, and merges only when both queue fields are false:

```sh
gh api graphql --hostname <host> -f url=<url> -f query='query($url:URI!){resource(url:$url){... on PullRequest{url baseRefName isMergeQueueEnabled isInMergeQueue baseRepository{url defaultBranchRef{name} mergeCommitAllowed squashMergeAllowed rebaseMergeAllowed}}}}'
```

A URL that names no PR returns `{"data":{"resource":null}}` with exit status 0, so a null resource, an error, or a missing field counts as a failed read, never as "no queue".
`viewerDefaultMergeMethod` cannot tell the user's last choice from a forge default, so Finish does not treat it as the user's answer.

Repair 1 moved the registry, grant record, PR, and forge reads after the method question, but independent review 2 found that the reads of the base branch's tip, the deploy trigger and the target repository's instructions, still ran before it, and that the deploy trigger was read only at the reviewed head.
A merge commit carries the base tip's workflow files as well as the head's, so a deploy-on-push workflow added to the base after the PR branched runs on the merge even though the reviewed head lacks it.
Repair 2 makes the method question the first step that can wait on the user; every read of the base tip or of live state runs after it, one after another, and any delay once they begin restarts every step.
The deploy and instruction reads use one base tip commit, recorded in the task note, and the final forge read confirms the base branch still points at it (`baseRef{target{oid}}`), which covers the lead's own reading time as well.
The readback after the merge checks the PR's URL and base branch as well as its state and head, because the forge enforces only the head.

The contract test in `tests/test_instruction_package.py` compares Finish's merge subsection whole, so the named read cannot be dropped silently.

## Prevention

Before writing "no read exists" or "the forge exposes no X" into an instruction, a plan, or a report, check the service's schema read-only, and quote the field and its description.
Every gate that withholds on "cannot be read" must name the exact read, what value passes, and what an empty or null answer means.
Put the reads that gate an irreversible action immediately before it, after every question, and restart them after any wait.
Read every input the action combines, not only the one under review: a merge also takes the base branch's tip, so a gate on what the merge will run reads the base tip too, and binds that read to the tip commit the action will use.
