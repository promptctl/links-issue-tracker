---
id: phase-review
name: Record when the merge is under way
states: [review]
---
<id> is in review. Reviewers cast a wide net. As the implementer, you own the design. Weigh the problem separately from the proposed fix. Push back on mistaken premises, unnecessary complexity and requests outside the ticket. Look at the fixes together. How easy will the next change be? A minor defect in one module can cost less than coupling several modules to handle it.

When review is complete and the merge is under way, run `lit move <id> --to merge`.
