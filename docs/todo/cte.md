# Common table expressions

**Agreed** with Markus on 2026-12-23, not built. Markus asked "Should we maybe tackle CTEs after?" and, shown the research's order with recursive CTEs as its fourth step, said: "Maybe leave out recursive CTEs for now." So `with ... as (...)` is to be built, and `with recursive` stays refused for now. Trees and hierarchies have no single-statement rewrite, so that refusal names none.

**The order,** decided by the lead from the research:

1. [`coalesce` and `case`](expressions.md#case-coalesce-ifnull-nullif-and-iif), built on 2026-12-23. A `left join` to a grouped CTE needs `coalesce`, since a missing group gives NULL.
2. A CTE or a subquery alone in `from`.
3. A CTE as a join's first table, after joins of three or more tables have landed.
4. A CTE as a later table of a join, or used twice. This needs a spool with a lookup, and is the open case of an inner table without a key in [joins.md](joins.md).

**Details** decided by the lead from the research, for the builder to confirm against SQLite:

- An `order by` in a CTE without `limit` is refused, since SQLite keeps it only sometimes.
- The first step only reads.
- SQLite inlines a plain CTE even when it is used twice, so `randomblob` in a CTE's body can show two values. Such bodies are refused.

**Research:** [cte-2026-12-23.md](../research/cte-2026-12-23.md).
- **Several CTEs in one `with`,** `with a as (...), b as (...) select ...`, where a later one may name an earlier one, are part of this work. Markus on 2026-12-23: "Add multiple CTEs to the list?" A chain in which each CTE reads the one before it comes with the step of a CTE alone in `from`; a statement that joins two CTEs comes with the steps for CTEs in joins.
