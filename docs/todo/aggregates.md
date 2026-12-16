# Aggregates

The piece of work aggregates. The research behind it, with SQLite's exact behaviour and the design questions, is in [aggregates-2026-12-08.md](../research/aggregates-2026-12-08.md).

## Decided with Markus

- **Scope (2026-12-16):** the five aggregates of standard SQL, in steps: first `count(*)`, then `count(x)`, `min`, and `max`, then `sum` and `avg`, all without `group by`, and then `group by` on columns with `having`. `total`, `group_concat`, `distinct`, and `filter` come later, by need.

## Open

- Questions 2 to 5 of the research: a column that is neither in an aggregate nor in the `group by`, how the operator holds its groups, aggregates that depend on the order of their rows, and whether the cache may count for `count(*)`.
