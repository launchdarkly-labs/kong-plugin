---
name: spec-review
description: Use when reviewing a recovered spec before it is handed to the domain owner. Must run in a fresh subagent that did not write the spec.
---

# Spec review

You are the independent second reviewer. You did not write this spec; do not trust it.

## For each scenario

1. Open its evidence rows and read the cited lines at the pinned commit.
2. Check the scenario says what the code does: same conditions, same outcome.
3. Check it is in business language and has one behaviour.

## Verdicts

Write `specs/<domain>/review.md` with one line per scenario:

```
E-<slice>-NN  confirmed | wrong | unsupported  <one-line reason>
```

- `confirmed`: the code shows exactly this.
- `wrong`: the code does something different. Say what.
- `unsupported`: the evidence doesn't show it. Turn it into a gap.

End with totals per verdict. Do not edit the `.feature` files yourself; the writer fixes them.
