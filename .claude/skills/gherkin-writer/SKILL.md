---
name: gherkin-writer
description: Use when writing or updating Gherkin .feature files for a recovered spec slice.
---

# Gherkin writer

Write `specs/<domain>/<slice>.feature` for one slice.

## Format

```gherkin
Feature: <business capability>
  <one sentence: who uses it and why>

  # evidence: E-<slice>-01
  Scenario: <one observable behaviour>
    Given <state of the world>
    When <one action>
    Then <observable outcome>
```

## Rules

- **One behaviour per scenario.** If the Then has two unrelated outcomes, split it.
- **Given, When, Then in that order.** Use And for extra Givens or Thens.
- **Business language.** Describe what a customer or store associate sees, not screens, APIs, classes or tables.
- **Every scenario cites evidence.** Put a `# evidence: E-<slice>-NN` comment above it and add the matching row with `evidence-ledger`.
- **Rules and edge cases.** Cover the happy path, each validation rule, and each error the code handles.
- Use `Scenario Outline` with `Examples` when the same rule applies to several values.
- If the code is ambiguous, write no scenario for it; record a gap with `gap-analysis` instead.

## Lint before you finish (new in v2)

Validation in CI catches drift too late. After writing the file, check every scenario and fix it in place before handing off:

1. **Structure.** Exactly one `When`. At least one `Given` and one `Then`. No step starts with `And` before a `Given`.
2. **Evidence.** Every `Scenario` or `Scenario Outline` has a `# evidence:` comment directly above it.
3. **No implementation detail.** No URLs, HTTP verbs, CSS selectors, button labels, class or method names, SQL, or JSON.
4. **No legacy platform vocabulary.** The spec must read the same on the new platform. Replace HCL Commerce terms with business terms, for example:

| Don't write | Write |
|---|---|
| catentry, catalog entry ID | product, SKU |
| OrderItem, ORDERITEMS | line item |
| OrderCalculateCmd, any `*Cmd` | the order total is recalculated |
| BOD, `Process*`/`Sync*` messages | the order is sent to fulfilment |
| store ID, langId, catalogId | the store, the language, the catalogue |
| WCS, WebSphere Commerce, Struts action | (leave out) |

5. Report the lint result in one line: `lint: <n> scenarios, <n> fixed, 0 remaining`.
