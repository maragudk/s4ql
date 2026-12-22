# Joins

The [research on joins](../research/joins-2026-12-22.md) compares the alternatives and shows how to ask SQLite for rows in the order that s4ql reads them.

## Decided with Markus

On 2026-12-22 Markus chose three rules.

- **Read the tables in written order.** In `from a join b`, the engine reads `a` first and looks up rows of `b` for each passing row of `a`. It never swaps the tables.
- **Require a lookup on the inner table.** If the primary key and indexes offer no lookup, refuse the statement. Tell the caller which index would help or suggest reversing the tables.
- **Draw a direction per table.** Without `order by`, draw once for `a`, then once for `b`. Use the same inner direction for every outer row. Aggregates read both tables forward.

## Decided by the lead

On 2026-12-22 the lead chose to support `join`, `inner join`, and `cross join` with `on` between two tables in a top-level `select`. Table aliases and qualified columns also work with one table. Leave `left join` and `using` for later. Exclude `natural join` permanently because adding a column to a table could silently change which rows match.

## Step 1

In `select a.k, b.k from a join b on b.parent = a.k where b.k > ?`, an index on `b(parent, k)` lets each outer row pin `parent` and bound `k`. The lookup visits every matching row. With a key on `a.k` alone and no matching index on `b`, writing `from b join a on a.k = b.parent` makes the query possible. A NULL in either operand of `=` never matches. A comparison that would require conversion between text and an integer fails the type check.

The [roadmap](../roadmap.md#order-of-rows-and-expressions) gives the order of conditions, rows, errors, and groups. A joined row needs both primary keys for a total order. A grouped join orders its inputs through the [read spool](operators.md#spooling-reads), even when it groups by columns alone.

The [statement pass](../../internal/sql/stmt/README.md#select) refuses outer joins, `natural`, `using`, comma joins, a third table, subqueries as tables, and joins inside subqueries or writes. All three join operators require `on`. A bare `cross join` asks for the Cartesian product, which would scan the entire inner table for each outer row. The same syntax rule applies even if a later `where` could supply a lookup. `distinct` remains unsupported.

## Next and open

- **Agreed.** Add generated comparisons and permanent planted bugs for joins in a separate step. Check both accesses and the order of rows before the first error. See [the oracle](../../internal/engine/README.md#inner-joins).
- **Later.** Add `left join` and `using`. A left join must distinguish the match in `on` from the filter in `where`. A join with `using` must also decide which columns a star shows.
- **Open.** How should the engine handle an inner table without an index for the lookup? One option is a spool with a seek by key. The order of further work on joins of more tables and joins in subqueries is open.
