---
name: approvals
description: Review tool calls held for a person.
---

Start with `/approvals list`. Inspect the exact call and argument digest before a decision.
Use `/approvals approve TOKEN` for the interactive confirmation or `/approvals deny TOKEN --message "reason"` to refuse.
Ask the person to make the decision. Keep the default single-call grant unless they request a wider grant.
