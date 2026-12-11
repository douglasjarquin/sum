---
title: Copying an empty Go slice with a nil destination serializes JSON null
date: 2026-12-11
category: logic-errors
module: sum-judge
problem_type: logic_error
component: data_model
symptoms:
  - "An explicitly empty permitted data-category list encoded as JSON null instead of an empty array"
  - "The invocation shape was incompatible with the Rust bounded-judgment helper because the field is a set, not an optional value"
root_cause: logic_error
resolution_type: code_fix
severity: medium
tags: [go-json, nil-slice, serialization, contract-tests, sum-judge]
---

# Copying an empty Go slice with a nil destination serializes JSON null

## Problem

`apps/sum/internal/judge/gate.go` normalized an empty `permitted_data_categories` input and then copied it with `append([]string(nil), categories...)`.
Appending zero elements to a nil slice leaves the copy nil, so Go's JSON encoder emitted `null` even when the caller explicitly supplied an empty list.

## Symptoms

- The invocation document contained `"permitted_data_categories":null` for an explicit empty list.
- The Rust helper models that field as `BTreeSet<String>`, so the present `null` value had the wrong contract type.

## What Didn't Work

- Normalizing the input before the copy did not help because the copy operation replaced the non-nil empty slice with nil again.
- Treating nil and empty as interchangeable was invalid at this contract boundary because the schema distinguishes an absent optional value from a present empty collection.

## Solution

Copy slices that will be serialized into a guaranteed non-nil destination:

```go
categories = append([]string{}, categories...)
```

Apply the same rule to sibling invocation fields such as qualified capabilities, fallback order, and allowed answerers when they can be explicitly empty.
The regression test now marshals an invocation with explicit empty categories, requires the exact empty-array JSON spelling, and validates the same invocation against the real helper artifact.

## Why This Works

In Go, nil slices and empty non-nil slices have different JSON representations: nil encodes as `null`, while an empty non-nil slice encodes as `[]`.
Starting the copy with `[]string{}` preserves the explicit empty collection through the serialization boundary without changing non-empty ordering or contents.

## Prevention

- When a Go slice is part of a JSON contract, copy into a non-nil empty slice unless `null` is an intentional schema value.
- Test the exact JSON spelling for explicit empty collections, especially when the consumer is written in another language with stricter typed models.
- When fixing one occurrence, audit sibling fields in the same invocation document because copy idioms tend to be duplicated.

## Related Issues

- Issue #432 repair round 2 finding P2-3.
