---
id: phase-impl
name: Record when the PR is up for review
states: [impl]
---
<id> is in impl. If a special case starts spreading through callers, look for the place that owns the decision.

When the PR opens or you push fixes for another review, run `lit move <id> --to review`.
