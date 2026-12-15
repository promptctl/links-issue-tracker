---
id: phase-plan
name: Plan the ticket, then record when the code starts
states: [plan]
---
## Order
1. Run the `lit:plan` skill with `/lit:plan <id>`. Favor a design that keeps likely changes local. The skill records the plan on the ticket (`lit show <id>` displays it).
2. Once the plan is recorded, run `lit move <id> --to impl` so the statusline and other sessions see where the work stands.
3. Follow any guidance printed on leaving plan, including plan review, before writing code.
