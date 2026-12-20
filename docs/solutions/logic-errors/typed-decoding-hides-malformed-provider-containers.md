---
title: Typed decoding hides malformed provider containers behind silent empty output
date: 2026-12-20
category: logic-errors
module: sum-connections
problem_type: logic_error
component: data_model
symptoms:
  - "A Google Docs read with tabs [null] or [{}] returned success with empty text"
  - "A malformed child tab beside valid text returned success with partial text, and the routine wrote that brief to Notion"
  - "A request test still passed after a field-mask selection was dropped from the implementation"
  - "A child-tab element carrying both sectionBreak and paragraph returned success, and the routine wrote that brief to Notion"
root_cause: missing_validation
resolution_type: code_fix
severity: high
tags: [go-json, provider-normalization, fail-closed, google-docs, field-mask, fixtures, oneof]
---

# Typed decoding hides malformed provider containers behind silent empty output

## Problem

The first `google.docs.read` normalization decoded the `documents.get` response into Go structs with pointer fields and checked only that `tabs` was non-empty.
A null or empty tab, a null paragraph, a table row without cells, or a malformed child tab decoded to nil or empty values that the text walk skipped.
The read then returned success with empty or partial text, and a routine wrote an incomplete brief to Notion.

## Symptoms

- Of 32 malformed responses, 28 returned success before the fix: 7 with empty text and 21 with partial text.
- At the routine level, all 5 malformed reads completed the run and reached the Notion write.
- Dropping `tableOfContents` from the request's field mask still passed the request test, because the test compared the mask with the implementation's own constant and served the unmasked fixture.
- After the first repair, the exclusivity check counted only the three structural kinds the root mask requests.
  `StructuralElement` also lists `sectionBreak`, and child tabs, tables, and tables of contents are selected whole, so a child element carrying both `sectionBreak` and `paragraph` still succeeded and reached the Notion write.
  `ParagraphElement` was not checked at all: 648 malformed cases across four placements returned success, such as `textRun` beside `person` or a null `dropdown`.

## What Didn't Work

- Checking only `len(tabs)` at the root: emptiness deeper in the tree never surfaced.
- Typed structs with pointer fields: `encoding/json` cannot tell an absent member from an explicit `null`, and a struct cannot tell `{}` from a well-formed object with only optional fields.
- Comparing the sent field mask with the implementation constant: the assertion moves with the code it is meant to check.
- Deriving a union's members from the fields the request selects or the fixture contains: the mask hides members at the root but not where a subtree is selected whole, so the union check must use the provider reference's full member list.

## Solution

`apps/sum/internal/connections/google_docs.go` decodes into `any` and walks every container on the path to a text run, extracting text and validating in the same pass.
Each tab needs `documentTab.body.content`; a paragraph needs `elements`; a text run needs string `content`; a table needs `tableRows` of `tableCells`, each with `content`.
Any member the walk reads that is present but null or of the wrong type fails closed with `google docs response is malformed: <path> ...`.
A `documentId`, `title`, or `revisionId` that is not a string fails as `not a document resource`.
The walk does not validate inside members it does not read, such as a section break's style.
The walk checks each union on the path against the members Google's Document reference lists as mutually exclusive:

| Union | Reference members | Walk |
| --- | --- | --- |
| `Tab` | `documentTab` | Required; a tab without it fails. |
| `StructuralElement` | `paragraph`, `sectionBreak`, `table`, `tableOfContents` | Each present member must be an object; two present members fail; a section break contributes no text. |
| `ParagraphElement` | `textRun`, `autoText`, `pageBreak`, `columnBreak`, `footnoteReference`, `horizontalRule`, `equation`, `inlineObjectElement`, `person`, `richLink`, `dateElement`, `dropdown` | Each present member must be an object; two present members fail; only `textRun` contributes text. |

The reference says "at most one" member is set, so an element with none contributes no text.
That is the `{}` the root field mask leaves for a section break or a non-text paragraph element.
A member the reference does not list, such as a kind Google adds later, is ignored the same way.
The root mask drops unlisted members before Google sends the response, so rejecting them only inside whole-selected subtrees would make the outcome depend on where an element sits.
The cost is that text in a future kind is left out until the walk learns that kind.
A tab is the exception: skipping a tab without `documentTab` would drop the whole tab, so it fails.
Other unions in the reference, such as `Link` or `EmbeddedObject`, sit inside members the walk does not read.

The walk keeps valid empty content valid:

- the `{}` described above;
- an absent `revisionId`, which Google omits for readers without edit access;
- an empty content list;
- a table of contents without entries, since the reference does not promise one has any.

A well-formed document with no text runs therefore succeeds with empty text, and a routine whose template adds a heading writes a heading-only brief.
`TestGoogleDocsWithoutTextWritesHeadingOnlyBrief` holds that outcome, and the README states it.

The test support in `apps/sum/internal/connections/googletest` now serves the fixture projected by the request's `fields` parameter, following Google's field-mask syntax.
The request test states the expected mask as its own literal.
The fixture's internal link uses `link.heading` with `id` and `tabId`, which Google returns when `includeTabsContent=true`.

## Why This Works

Google's reference makes the required containers structural facts: the body "always begins with a section break", a paragraph is "terminated with a newline character", and table cells hold content.
A missing or null container is therefore malformed, not empty, and refusing it keeps a response the walk detects as incomplete or contradictory from becoming a successful step.
The guarantee covers only what the walk can detect: a well-formed empty document still succeeds, and unlisted kinds are ignored rather than refused.
Serving a projected response makes the fixture fail the same way Google would when a selection drifts, and an independent literal catches drifts that leave the output unchanged.

## Prevention

- When a normalized provider output feeds a write, validate each container the extraction depends on, and separate valid empty content from missing or null containers.
  `TestGoogleDocsReadRejectsMalformedTabStructure` and `TestMalformedGoogleDocsTabsFailBeforeNotionWrite` hold this for Google Docs; other provider normalizers need their own equivalents.
- For every union ("oneof") the extraction passes through, copy the full member list from the provider's reference into the test, and test each member alone, null, and beside every other member, in every place the response can carry it.
  `TestGoogleDocsReadEnforcesReferenceUnionMembership` does this for Google Docs.
- Decide how unknown members are treated, and make the decision consistent with what the request's field mask lets the provider send.
- State a fail-closed promise as exactly what the code detects, and name the valid outcomes it still allows, such as an empty document.
- State expected request parameters in tests independently of the implementation's constants.
- Serve fixtures the way the provider filters them, for example projected by the requested field mask, rather than as an unfiltered superset.

## Related Issues

- Issue #430 audit finding P1-1 and its independent reviews 1 and 2 (fix pending on branch `fix/issue-430-google-docs-read-output`).
- [Copying an empty Go slice with a nil destination serializes JSON null](go-nil-slice-copy-serializes-json-null.md) covers the encoding side of the same null-versus-empty distinction.
