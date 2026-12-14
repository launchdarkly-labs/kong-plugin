---
name: gap-analysis
description: Use when recording a gap found while recovering a spec, or when summarising a domain's gaps.
---

# Gap analysis

Record gaps in `specs/<domain>/gaps.md`. Every gap gets exactly one class:

| Class | Meaning |
|---|---|
| `missing-behaviour` | The business expects something the code doesn't do. |
| `ambiguous` | The code allows more than one reading; a domain owner must decide. |
| `contradicts-code` | Existing documentation or tickets say something the code doesn't do. |
| `untestable` | The behaviour depends on something a scenario can't set up (time, external system, data). |

## Gap format

```
### G-<slice>-NN: <short title>
class: ambiguous
evidence: E-<slice>-NN (or file:lines)
question for domain owner: <one question>
```

## Summary block

Keep this block at the top of `gaps.md`, updated after every slice, so gaps can be counted across teams:

```
<!-- gap-summary
missing-behaviour: 0
ambiguous: 0
contradicts-code: 0
untestable: 0
-->
```
