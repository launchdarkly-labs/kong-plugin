---
name: evidence-ledger
description: Use when recording where a recovered Gherkin scenario comes from in the code.
---

# Evidence ledger

Every scenario must be traceable to code at a pinned commit. Keep one ledger per domain at `specs/<domain>/evidence.md`.

## Row format

| ID | Scenario | File | Lines | Commit | Confidence |
|---|---|---|---|---|---|
| E-<slice>-01 | <scenario title> | `path/to/File.java` | 120-148 | `<short sha>` | high |

## Rules

- **ID** matches the `# evidence:` comment above the scenario.
- **Lines** point at the code that decides the behaviour, not just where it's called.
- **Commit** is the SHA pinned by `spec-recovery`. Never cite a working-tree change.
- **Confidence**: `high` when the code path is direct; `medium` when it depends on configuration or data; `low` when inferred. Low-confidence rows need a matching gap.
- One row per scenario. A scenario with several sources gets several rows with the same ID.
