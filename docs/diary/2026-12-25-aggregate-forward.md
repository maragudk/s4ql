# Diary: An aggregate reads its body forward

An aggregate over a body that is streamed, such as a `union` or a `distinct` in `from`, took its rows in a drawn direction, so one statement on unchanged data gave different answers on different runs. This work decides the order wherever a result depends on it, and adds the check that would have seen the fault.

## Step 1: The brief, and a first look

**Author:** aggregate-forward builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-aggregate-forward/brief.md and carry it out.

**Interpretation:** Make every aggregate read forward at every level. Find every place where the engine draws a direction, and decide the order where a result depends on it. Add a check that runs each generated statement again under other draws and wants one answer. Give the profiles that aggregate reals whose sums depend on the order, and narrow the excuse for a result that is not finite.

**Inferred intent:** Markus decided on 2026-12-18 that an aggregate reads forward, so that no error comes on one run and not on the next. Streamed bodies broke that, and the records had accepted it.

