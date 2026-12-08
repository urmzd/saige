---
name: evals
description: Validate, plan, run, and compare evaluations.
---

Validate the manifest and corpus with `/evals validate PATH`. Preview requests with `/evals run --manifest FILE --dry-run`.
Ask the person to confirm the endpoint and expected spend before a live run. Run it with the same manifest.
Use `/evals list`, `/evals show RUN_ID`, and `/evals compare RUN_ID` to inspect results. See `/help evals` for scaffolding, scorers, and online sampling.
