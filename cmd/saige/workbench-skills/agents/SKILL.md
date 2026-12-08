---
name: agents
description: Manage agents, profiles, and stored conversations.
---

Use `/agent list` and `/agent show NAME` to inspect definitions. Validate changes with `/agent validate PATH` or `/profile validate FILE`.
Use `/agent run NAME "question"` for one turn and add `--session NAME` to resume it. Use `/profile run FILE ENTRYPOINT` for a named profile.
Use `/agent schema` for definition fields. Preview `/tree migrate TARGET` before adding `--write`.
