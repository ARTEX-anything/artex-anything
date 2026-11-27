---
name: Bug report
about: Something the engine does wrong (crash, wrong state, lost work, broken claim)
title: "[bug] "
labels: bug
---

**What happened**

<!-- One paragraph. Include the observed vs expected behavior. -->

**Reproduction**

<!-- Task config / pack.yaml / commands. Transcripts and activity ledgers
     (JSONL under <DataDir>/transcripts/, rows in the pack's sqlite) are the
     fastest path to diagnosis — attach the relevant slice. -->

```
(paste minimal repro here)
```

**Which structural claim does this violate (if any)?**

<!-- Our four pinned claims — see docs/positioning.md:
     1. O(1) planner context in breadth (TestSoakHundredIntents)
     2. Verification-gated termination
     3. Process-death survivability (TestRestartMidCampaign)
     4. Evidence-graph deliverables / pack acceptance gate -->

- [ ] 1 — planner wake size grew unbounded
- [ ] 2 — a goal closed without a passing verdict (check autoProve setting)
- [ ] 3 — work lost / double-executed across a restart
- [ ] 4 — evidence graph or pack gate wrong
- [ ] none / general bug

**Environment**

- OS:
- Go version:
- norma version (go.mod):
- LLM provider/proxy (base URL class, model names):
