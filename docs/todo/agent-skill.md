# An agent skill for s4ql's dialect

## A skill for agents that write SQL

**Agreed** with Markus on 2026-12-22, not built, and to be built later: a skill for coding agents that write SQL for s4ql. It says which forms s4ql supports and how to rewrite the ones it refuses, so that an agent writes a query that runs the first time. Markus, when the lead proposed a dialect guide for AI authors: "Sound more like a s4ql agent skill. We'll build that later".

The background is his remark of the same day that s4ql does not need to run every query, only the ones used most, and that AIs will write most queries for applications, so rewriting is easy for them if they are pointed in the right direction.

It would draw on the refusals of the statement pass and the engine with their advice ([refusals.md](refusals.md), [roadmap.md](../roadmap.md)), which are the interface an agent sees when the skill missed something.

[docs/dialect.md](../dialect.md), built on 2026-12-25, holds the content: what runs, by clause, and what to write for each refused form. Its lists are generated from `stmt.Refusals`, and tests run every statement in it ([refusals.md](refusals.md#rewrites-in-the-messages)). The skill can be that page with a description in front.

**Open**, to decide when it is built:

- Where the skill lives, and how it is distributed.
- Whether refusal messages get a stable, machine-readable form.
