# Aggregates

The piece of work aggregates. The research behind it, with SQLite's exact behaviour and the design questions, is in [aggregates-2026-12-08.md](../research/aggregates-2026-12-08.md).

## Decided with Markus

- **Scope (2026-12-16):** the five aggregates of standard SQL, in steps: first `count(*)`, then `count(x)`, `min`, and `max`, then `sum` and `avg`, all without `group by`, and then `group by` on columns with `having`. `total`, `group_concat`, `distinct`, and `filter` come later, by need.
- **No bare columns (2026-12-16):** a column of an aggregate query that is neither inside an aggregate nor in its `group by` is refused, in the select list, in `having`, and in `order by`. This holds also beside a single `min` or `max`, where SQLite takes the column from the row of the minimum or maximum. Markus: "sounds reasonable to be explicit".
- **Groups are streamed, and what needs every group is sorted through a spool (2026-12-16).** The cache gives the rows in the order of the `group by` columns, from an index or from its sort, and the Go operator holds one group. `order by` an aggregate and `group by` an expression are refused at first, and come in a step of their own right after `group by`: what must be sorted goes through a temporary SQLite table that spills to disk, with every aggregate and expression still computed in Go. Markus asked for research on what other engines do ([grouping-in-other-engines-2026-12-16.md](../research/grouping-in-other-engines-2026-12-16.md)) and then said: "I'm out of my depth here, so let's follow your recommendation". So this is the lead's recommendation, which he accepted.

## Decided by the lead

- **`count(*)` is counted in Go (2026-12-16),** over the rows that the scan gives, so that SQLite stays an independent check. Counting in the cache where the access serves the whole `where` changes no answer, and waits for a measurement that asks for it.
- **The details** are those of the section "Details that the lead decides" in the research on aggregates, except where a step here says otherwise.

## Steps

1. `count(*)` as a whole result column of a `select` from one table, with today's `where`.
2. The generated checks and planted bugs of step 1.
3. `count(x)`, `min`, and `max`, several aggregates in one select list, an aggregate inside an expression, and an aggregate as a scalar subquery.
4. `sum` and `avg`.
5. `group by` columns, with `having`, and `order by` and `limit` on those columns.
6. `order by` an aggregate and `group by` an expression, through the spool.

## Open

- **Question 4 of the research,** before step 4: what s4ql does with an aggregate whose result depends on the order of its rows.
- **Before step 6:** whether a read may spool to a temporary file of its own, and whether a full disk during that spool fails the statement or stops the instance.
