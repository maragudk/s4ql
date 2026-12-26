# The next forms

The agreed list below is complete; [gaps-2026-12-25.md](../research/gaps-2026-12-25.md) measures what comes next.

**Agreed** with Markus on 2026-12-23. The forms are built in this order as builders are free. The first, second, and fourth started that day. The counts are of the 24 sampled applications in [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md).

1. `in (select ...)` and `not in (select ...)`, uncorrelated. 19 applications, 11 in writes. Built on 2026-12-24 ([in-list.md](in-list.md#step-4-x-in-select--and-x-not-in-select-)).
2. `like` and `not like`, with `escape`. 14. Built on 2026-12-24 ([text-functions.md](text-functions.md#like-and-not-like)).
3. Correlated subqueries: `exists`, `not exists`, `in`, `not in`, and a scalar in the select list or in `set`. About 12. Built on 2026-12-25 ([subqueries.md](subqueries.md#correlated-subqueries-2026-12-24)).
4. Text functions and `cast`: `length` first, then `substr`, `replace`, `trim`, `instr`, and `upper`. About 12. Built on 2026-12-24: see [text-functions.md](text-functions.md#more-functions-and-cast).
5. `union` and `union all`, after [CTEs](cte.md). 11. Built on 2026-12-24 ([union.md](union.md)).
6. Window functions, only `row_number` and `count(*) over ()`. 9. Built on 2026-12-24 ([aggregates.md](aggregates.md#window-functions-2026-12-24)).

**Agreed** with Markus on 2026-12-25: `insert ... select`, which he had left out on 2026-12-23. Built that day ([insert-select.md](insert-select.md)).

**Stay refused,** each with a message that names the rewrite: `offset` (13; the lead noted that page numbers have no clean rewrite), the JSON functions (11; `->` and `->>`, to which their messages lead where they can, run since 2026-12-25, see [json.md](json.md)), `between`, `not`, `collate nocase`, and the rest of what the research's table marks "refuse with rewrite". Named parameters stood in this list. They were built on 2026-12-25, with the numbered ones, by Markus's decision of that day, which replaces that of 2026-12-23 ([params.md](params.md)).

**Also started** that day, decided by the lead as details of agreed work, and since built:

- Expressions in `values`.
- Expressions in `returning`.
- `group by` and `order by` by alias or position, and SQLite's order of name resolution in joins.
