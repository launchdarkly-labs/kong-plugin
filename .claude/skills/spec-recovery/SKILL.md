---
name: spec-recovery
description: Use when asked to recover, reverse-engineer, or document the behaviour spec of a domain or capability from existing code (for example "recover the spec for Pickup & Delivery").
---

# Spec recovery

The code is the source of truth. A recovered spec describes what the code does today, not what anyone thinks it should do.

## Steps

1. **Pin the commit.** Record `git rev-parse HEAD`. Every finding refers to this SHA.
2. **Map the domain.** List the entry points, services and data the domain owns. Write the map to `specs/<domain>/README.md`.
3. **Slice it.** Split the domain into slices of one business capability each (for example "reserve a pickup slot", "cancel a delivery"). Keep each slice small enough to read fully in one subagent context.
4. **Recover each slice in a subagent.** Give each subagent one slice, the pinned SHA, and these skills:
   - `gherkin-writer` to write `specs/<domain>/<slice>.feature`
   - `evidence-ledger` to record where each scenario comes from
   - `gap-analysis` to record anything the code can't answer
   Run independent slices in parallel. Do not let one subagent read another slice's code.
5. **Review.** Hand the finished domain to `spec-review`. Do not review your own output.
6. **Report.** Summarise slices recovered, scenario count, gap counts by class, and review findings.

## Rules

- Never invent behaviour the code doesn't show. If it's unclear, it's a gap.
- Specs live in the repo next to the code, under `specs/`.
- Use the business's language, not the platform's. Legacy platform names (classes, tables, commands) must not appear in scenarios.
