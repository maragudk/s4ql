# Joins

The [research on joins](../research/joins-2026-12-22.md) compares the alternatives and shows how to ask SQLite for rows in the order that s4ql reads them.

## Decided with Markus

On 2026-12-22 Markus chose three rules.

- **Read the tables in written order.** In `from a join b`, the engine reads `a` first and looks up rows of `b` for each passing row of `a`. It never swaps the tables.
- **Require a lookup on the inner table.** If the primary key and indexes offer no lookup, refuse the statement. Tell the caller which index would help or suggest reversing the tables.
- **Draw a direction per table.** Without `order by`, draw once for `a`, then once for `b`. Use the same inner direction for every outer row. Aggregates read both tables forward.

The same day he chose three more for `left join`, after the [research on left joins](../research/left-join-2026-12-22.md).

- **A left join always runs as a left join.** The engine never turns it into an inner join and always reads the right table, even where that could not change the rows.
- **Only `on` finds rows of the right table.** Where only `where` pins its key, refuse the statement and advise moving the condition into `on` or writing `join`.
- **`right join` and `full join` stay refused.** The refusal of a `right join` says to swap the tables and write `left join`.

## Decided by the lead

On 2026-12-22 the lead chose to support `join`, `inner join`, and `cross join` with `on` between two tables in a top-level `select`. Table aliases and qualified columns also work with one table. Leave `using` for later. `left join` followed the same day in [step 3](#step-3-left-joins). Exclude `natural join` permanently because adding a column to a table could silently change which rows match.

## Step 1

In `select a.k, b.k from a join b on b.parent = a.k where b.k > ?`, an index on `b(parent, k)` lets each outer row pin `parent` and bound `k`. The lookup visits every matching row. With a key on `a.k` alone and no matching index on `b`, writing `from b join a on a.k = b.parent` makes the query possible. A NULL in either operand of `=` never matches. A comparison that would require conversion between text and an integer fails the type check.

The [roadmap](../roadmap.md#order-of-rows-and-expressions) gives the order of conditions, rows, errors, and groups. A joined row needs both primary keys for a total order. A grouped join orders its inputs through the [read spool](operators.md#spooling-reads), even when it groups by columns alone.

The [statement pass](../../internal/sql/stmt/README.md#select) refuses `right` and `full` joins, `natural`, `using`, comma joins, a third table, subqueries as tables, and joins inside scalar subqueries, `exists`, or writes. The subquery of [`in`](in-list.md#step-4-x-in-select--and-x-not-in-select-) can join two tables since 2026-12-24. All join operators require `on`. A bare `cross join` asks for the Cartesian product, which would scan the entire inner table for each outer row. The same syntax rule applies even if a later `where` could supply a lookup. [`distinct`](distinct.md) came later.

## Step 2: fixes from the review

- **Orders of an index suffix.** The loops deliver `order by a.k, b.k` through an index only if the key after the pins is exactly the inner primary key, ascending. `TestJoinDelivery` pins which orders are delivered and which are sorted, and `TestJoinRowsRead` pins that the conditions reach the lookup.
- **Advice that gives a lookup.** A join without a lookup suggests the other order of the tables only where the outer column of an equality leads the primary key or an index of its table. `b.k = a.k + 1` is told that an expression of the outer row cannot supply the key. `TestJoinAdvice` follows each advice and runs the statement.
- **Long rows, a known difference.** Where the loops deliver the order, no sort record is built, so the engine gives a joined row longer than SQLite's length limit. A SQLite that sorts answers `string or blob too big`. SQLite gives the row for a plan that reads in the engine's order, as for [one table](slice-13.md). SQLite 3.54.1 reads so for `order by a.k`, but sorts for the last term of `order by a.k, b.k` when it scans `a`. Where the engine itself sorts joined rows, it checks the length as SQLite does. For one table it does not.

## Step 3: left joins

`left join` and `left outer join` take `on` between two tables in a top-level `select`, with everything the inner join has.

- **Conditions.** `where` on the left table filters each left row first. Each pair of the lookup then passes `on`, whole and in the order of the text, before `where` on the right table. An unmatched left row gives a row of NULLs, which the same `where` filters. On a pair, an inner join tests `where` before `on`. SQLite does the same for a join that it runs as written, and `TestLeftJoinErrors` pins the left one by the first error and the rows before it.
- **`where` can fail on the row of NULLs.** The research expected no error there. `hex(b.v) || hex(a.v) <> 'x'` fails for a long `a.v` in SQLite too.
- **Errors where SQLite rewrites, a known difference.** The rows are always SQLite's, but not always the error. SQLite runs the left join as an inner join where `where` cannot be true of NULL, and then tests `where` before `on`. It drops the join where the right table has at most one match and no column of it is used. In `from a left join b on b.g = a.g and b.w <> 'bad' where b.k > 0 and hex(b.v) <> 'x'`, a pair whose `b.w` is `'bad'` and whose `b.v` is too long for `hex` fails in SQLite, and the engine gives the other rows. With `hex(b.v) <> 'x'` in `on` and `b.w <> 'bad'` in `where` the engine fails and SQLite does not. This follows from the first decision above.
- **Advice.** A `where` equality on a key of the right table is told to move into `on`. The other order of the tables is never advised. `TestLeftJoinAdvice` follows each advice.
- **`randomblob` of NULL.** The engine refuses a NULL length everywhere, so `randomblob(b.k)` fails on a row of NULLs, where SQLite gives one byte. This is the known difference of `randomblob`.
- **Conditions between values.** `on b.k = a.k and 1 = 0` gives every left row with NULLs, and `where 1 = 0` gives no row. The two features were built apart, and their merge gave this without a change to the engine: `joinRows` keeps the conditions of `on` out of those that `emptied` reads. The rule for errors is in the [roadmap](../roadmap.md#order-of-rows-and-expressions). `TestLeftJoinValues`, `TestLeftJoinValueErrors`, and `TestLeftJoinValueLookup` pin it. The lookup runs also where the first condition of `on` is false, by the first decision above: skipping it could change no row and no error there, only the work.
- **Errors beside an index of the right table, a known difference.** In `on b.g = a.g and hex(b.v) <> 'x' and 1 = 0`, the engine tests `hex` first and fails for a text that is too long. SQLite tests `1 = 0` first where it looks `b` up by the index on `g`, which holds all that the condition needs, and gives the rows of NULLs. Where it scans `b`, it fails as the engine does. The choice is SQLite's plan, and the oracle of the tests hides it.
- **Telemetry.** `statement.join.kind` says `inner` or `left`, and `statement.join.unmatched` counts the left rows without a match.

## Step 4: generated checks and planted bugs

The profile `joins` of the generator writes inner and left joins of two tables of its own, and of each with itself, among writes to them. Its sequences reach rows with no match, one, and several, NULL keys on both sides, every kind of lookup, both drawn directions of both tables, and each refusal, whose advice the next call follows. `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` run it, each with floors for what it reaches. The [generator's README](../../internal/sql/stmt/stmttest/README.md#joins) has the details.

- **The oracle.** One model, [`stmttest.JoinModel`](../../internal/sql/stmt/stmttest/README.md#the-model-of-joins), judges every generated join by the [roadmap's rules](../roadmap.md#order-of-rows-and-expressions). It writes the join again as the two loops of the engine and compares the refusal, the error, the rows in their order, the rows before an error, and the event's access, order, kind of join, unmatched rows, rows of the spool, and drawn directions. `FuzzSQL` judges its joins by the model too, where it holds the statement.
- **No excuse.** Two differences were known: the error beside an index of the right table, of step 3, and the `exists` in `where` that finds nothing, below. Neither needs an excuse. The model computes constants and subqueries first, as the engine does, and writes a condition between values that counts at its place with the outer key beside it, so SQLite cannot test it ahead of the others. An `exists` that finds nothing becomes a false constant, which empties the statement in the model as in the engine.
- **An inner join beside an empty inner table, a known difference that is new.** SQLite ends an inner join at the first outer row where the inner table is empty. A condition on the outer table that would fail for a later row then never fails. The engine tests it for every outer row, as the roadmap says, and gives the error. The model writes an inner join as a left join without its rows of NULLs, which SQLite runs to the end.
- **Several qualified stars, fixed.** For `select a.*, b.* from t`, the engine named the first missing table and SQLite names the last. A statement with too many columns gives that error first. Fuzzing found the fault, and `TestJoinResultErrors` pins the order.
- **Planted bugs.** Fifteen bugs of the loops are planted for good. The [engine's README](../../internal/engine/README.md#how-it-is-tested) lists them, and [its results](../../internal/engine/README.md#results) say how many of 1,000 seeds find each.

## Step 5: fixes from the second review

- **The errors of a join's select list are SQLite's, with their offsets.** The engine expands the stars, counts the columns, looks up the tables of the subqueries, and then the names of the select list in the order of the text. An ambiguous column of a star fails at its place in that order, as `main.a.k`, and its offset is that of the star. A missing table of a star comes after the table of one subquery only: the first of the text, those of `on` last. A name, an aggregate, or a row value in `on` has no offset (-1), but one inside a subquery of `on` has. `TestJoinResultErrors` compares each with SQLite. A search of 5,280 statements at 1,999, 2,000, and 2,001 columns found no difference.
- **The 49 offsets that the review saw.** Each was an `ambiguous column name`: the engine gave the offset -1, and SQLite gives that of the name or of the star. They are fixed.
- **What the model of joins holds.** It leaves to the direct comparison with SQLite a statement with a subquery that groups, computes, or gives another type than integer, text, or NULL, and one with an expression that it would write with more than 1,000 values, since it writes each operand of an integer operator three or four times. `pair.unmodelled` then also compares the order of the rows under a total `order by`, and refuses an error that nothing in the text can give. The model now computes every element of an `in`, as the engine does. The profile's largest expression in 300 sequences has 8. Twelve `+ 1` in one expression took 2.06 s and take 0.2 ms.
- **Groups of one table.** `PlanGroups` reads names with their table. A grouped select whose `where` computes a value is compared with SQLite directly. An evaluation error in its `where` must be one that a row gives. One after the `where` is only checked against the text.
- **Planted bugs.** `joinInnerBackward` and `joinOuterDirection` accept "with other rows" only in delivered order, where a `limit` cuts the rows. With a fault planted beside them that replaces a row, the old lists took it for the bug in 36 and 37 of 60 seeds, and the new ones fail at the first.

- **A column named twice.** The rules of the generator did not know the refusal of `group by g, a.g` and `order by g, a.g`. `TwiceRule` has it.

## Step 6: joins of three tables or more

A top-level `select` joins up to eight tables, inner and left in any mix, with everything that a join of two tables has. The [rules of 2026-12-22](#decided-with-markus) hold for each table after the first. The [roadmap](../roadmap.md#order-of-rows-and-expressions) has the rule of evaluation, and the [engine's README](../../internal/engine/README.md#three-tables-or-more) how the loops carry it out.

### Decisions

- **At most eight tables.** SQLite takes 64. A join of more than eight is more likely a mistake than a question. Nothing in the design costs more with the number, so the limit can be raised.
- **One loop, repeated.** The rows of each loop are the outer rows of the next. Two tables run the same code as eight, so the checks of steps 1 to 5 test it too.
- **An `on` that names a later table is refused.** SQLite takes it for an inner join as a condition of `where`, and fails for a left one. The message gives the first piece of advice after which the keys and indexes find the rows of both tables, or else the first that needs one more index or two, which it names. The one that moves a condition out of the `on` of a left join comes last, because the condition then decides something else. If no equality finds the rows of the later table, the advice to move a condition asks for one too, unless the next refusal names one that a left join does not use:
  - Move the condition into `where`, for the same rows, where an equality finds the rows of an inner join without the later table. If the `on` keeps no other condition, that equality is repeated in it.
  - Join the later table first.
  - Join the later table first, and sort the conditions of the two `on`s by the tables that they name, for two inner joins next to each other. An equality of `where` that finds the rows of the later table is repeated in its `on` if nothing else goes there.
  - Move the condition into the `on` of the later table, for a left join.
  - Give the table a lookup by an earlier table or a constant. The message says that this can give other rows.
- **Another order of the tables gives the columns of a `*` in another order.** For a `select` with a `*`, the advice above gives the qualified stars that keep them, or asks for the columns where two tables have the same name.
- **The other order of the tables** is advised only for the first two. A later table cannot always move, because the tables between may find their rows by the one before them.
- **Refusals that name a rewrite.** The [vocabulary of the statement pass](../../internal/sql/stmt/README.md#names-of-the-checks) has the messages for more than eight tables, a `right join` after another join, tables in parentheses, a `left join` of several tables in parentheses, and a join in a subquery. The last has one text for a subquery that stands alone and another for one that names a table outside it. That second one reads the keys of the outer rows first, because a join in place of the subquery would multiply the rows that an outer `count(*)` counts, and lose those without a match. Where the rewrite takes two statements, the message says to run them in one transaction. `TestJoinChainRefusals` and `TestJoinChainAdvice` follow each advice.
- **A `limit` needs the primary key of every table** in `order by`.
- **One set of attributes in telemetry.** Each `statement.join.*` text holds the words of all joins, joined by commas, as `statement.subqueries.*` does, and the counts are sums. `statement.join.table_lookups` is new. It gives the lookups of each join, which tells which join multiplies the rows.

### Known differences from SQLite

No kind needs three tables, and in each the rows are SQLite's where both give rows. The first two reach further than with two tables. `TestJoinChainDifferences` pins them.

- **An empty table anywhere ends SQLite's inner joins.** SQLite stops at the first outer row when any table joined with `join` is empty, also the last of three. In `select a.k from a join b on b.v = a.v join empty e on e.k = b.k where hex(a.v) <> 'x'`, with a later `a.v` that is too long for `hex`, s4ql gives the error and SQLite no row.
- **SQLite leaves out a left join in the middle** if nothing reads its columns and it matches at most one row. In `select a.k, c.k from a left join b on b.k = a.k and hex(b.v) <> 'x' left join a c on c.k = a.k`, with a `b.v` that is too long, s4ql gives the error and SQLite the rows.
- **SQLite carries a constant from one table to another.** From `b.k = 1 and b.k = a.k` it also has `a.k = 1`, and then reads one row of `a`. s4ql reads every row of `a`, since no condition on `a` alone finds its rows. In `select a.k, c.k from a join b on b.k = 1 and b.k = a.k left join a c on c.k = b.k where hex(a.v) <> 'x'`, with another `a.v` that is too long, s4ql gives the error and SQLite the row. This holds for two tables too. Writing `a.k = 1` as well gives the row in both.
- **Unchanged with more tables:** the error beside an index of the right table ([step 3](#step-3-left-joins)) and the long row in delivered order ([step 2](#step-2-fixes-from-the-review)).

### Fixed: a bare name that three tables have

The engine resolved a bare name that three tables have to the third, where SQLite says `ambiguous column name`. The fault was in the code for two tables, which could not show it. `TestJoinChainNames` pins the fix.

### Checks

- **A search against SQLite,** not committed: 90,000 statements in 1,500 databases, in 255,894 runs over the drawn directions, found no difference. Another 30,000 on the final code, in 85,299 runs, found none either. An earlier search of 64,490 statements found eight, all faults of the search or of the model.
- **A second search by a second builder,** not committed either, with its own generator and its own evaluator of the rules in Go: 40,000 statements of three and four tables in 1,000 databases, in 93,405 runs, without a difference. On the final code it ran another 200,000 statements in 466,074 runs, without a difference either. It reported each of fourteen planted bugs that it ran with.
- **A search that follows the advice** for an `on` that names a later table, not committed: of 57,342 such joins, 11,376 ran in the end, and the 7,962 that SQLite takes as written gave its rows.
- **The profile `joins3`** writes joins of three to five tables among writes to them, and the refusals, whose advice the next calls follow. The four generated checks of [step 4](#step-4-generated-checks-and-planted-bugs) run it with floors, and `FuzzSQL` has eleven seeds of such joins. The [generator's README](../../internal/sql/stmt/stmttest/README.md#joins-of-three-tables-or-more) has the details.
- **One model for every join.** `stmttest.JoinModel` holds any number of tables, and also compares `statement.join.table_lookups`.
- **The budget of the spools.** `checkChainSpools` in the simulation probes the sorts and groups of three tables under a small limit.
- **Eleven planted bugs,** whose names start with `chain`. The [engine's README](../../internal/engine/README.md#how-it-is-tested) lists them, and [its results](../../internal/engine/README.md#results) say how many of 1,000 seeds find each. `chainOnFilters` runs in the hammer environment, as CI's sanitizer, whose runs have no crashes, found it by its own violation in 1 of the first 100 seeds of the default one, where the test asks for two. `chainOrderCrossed` does so too, since 2026-12-25: without crashes, 27 of 1,000 seeds of the default environment found it by its own violation, and 15 since the profile also writes groups with a column in two spellings, against 89 in the hammer environment.
- **The oracle itself,** checked by three faults that were put in and taken out again: an engine that refuses a third table, a SQLite that fails for every statement with two joins, and a model that reads every table after the second forward. Each of the four generated checks reported all three.

### With `or`, `distinct`, and the current time

These landed on `main` beside this step, for one and two tables. In a join of more tables they follow the same rules, and none needed a new one.

- **An `or` is tested whole at the first loop that has every column it names,** as any other condition. In the `on` of a left join it decides which rows match, and a row that nothing matches stays.
- **An `or` finds no rows of any table.** A table whose rows only an `or` could find is refused, exactly as with two tables. The advice of one join for each side comes where every side alone would find the rows, also by a column of any earlier table. Of a left join, the rows that no pair has then go through the later joins as rows of NULLs.
- **A false condition between values in the `on` of a left join** leaves only the later conditions of that `on` untested. An `or` between values in the `on` of another left join is still tested: in `from a left join b on b.k = a.k and 1 = 0 left join c on c.k = a.k and (1 = 2 or 2 = 2)`, each row of `a` finds its row of `c`. `TestEngine_orChain` pins it.
- **A search against SQLite,** not committed: 24,000 statements of three to five tables with `or` on up to five of them, `distinct`, aggregates, and the time, in 600 databases and 47,000 runs over the drawn directions, each also judged by an evaluator of the rules in Go. No rows differ. In 521 runs s4ql fails where SQLite gives rows, and in 136 SQLite fails where s4ql gives rows, each time as the rules say: SQLite changed the order of the loops or of the sides. The advice of one join for each side was followed 1,799 times and gave the rows of the refused join. The profiles draw no `or` and no `distinct` over three tables.

### With `case`, its functions, and `count(distinct x)`

- **A `case`, `coalesce`, or another of these functions is tested at the first loop that has every column it names,** also those of a branch that is not taken. The NULLs of a left join without a match go through it as any NULL.
- **A search against SQLite,** not committed: 660 statements of three to five tables, 389 of them with these forms in the select list, `where`, and `on`, and 271 with `count(distinct x)`, 166 of those in groups, in 20 databases and 1,980 runs over the drawn directions. No rows differ. In 24 runs s4ql gives a division by zero where SQLite gives rows, each time as the rule of the loops says.

## Step 7: names in SQLite's order, aliases, and positions

Built on 2026-12-23 on branch `names-order`. The [roadmap](../roadmap.md#order-of-names) has the rule.

- **Three older faults, fixed.** (a) The tables and the names of `on` came before those of `where`. In `select x.k from a x join b y on exists (select nope from c) and y.k = x.k where y.nope is null`, SQLite names `y.nope`. (b) After a missing name under `is null`, an `and` or an `or` in parentheses on the right of another ends SQLite's lookup, for one table too: `select k from a where no1 is null and (no2 is null and no3 is null)` gives `no1` or `no2`, never `no3`. `stmt.Condition.Grouped` keeps where such a group begins. (c) Of two aggregates in `where` and `on`, SQLite's plan decides which one it names, so the statement is refused as `second aggregate in WHERE and ON`.
- **Where a name is resolved.** The statement pass resolves what the text alone tells. `engine/names.go` resolves the rest once the tables are known: an alias in `group by`, and a name or a position after a `*`. After that the plan is as for the column or the expression written out, so the access, the order, and the spool are too.
- **No attribute of its own in the event.** A term by position or alias reads as the column or the expression that it stands for does, and `statement.access`, `statement.order`, and `statement.spool_rows` say how. `TestNameEvent` compares the events. In `db.query.text` of the span a position is `?`, since it is a literal, as `TestSpanQueryText` pins.
- **Refused, each with its rewrite.** The [statement pass](../../internal/sql/stmt/README.md) lists the messages. `TestNameRefusals` follows each and compares the rows with SQLite's.
- **A term twice, a known difference.** SQLite takes `select * from a x join b y on y.k = x.k order by x.k, 1`, where the second term orders nothing. s4ql refuses it as `column named twice in ORDER BY; leave out the later one`, as before for two names. The offset is now that of the later term, where that of `order by x.k, k` pointed at the star. So is `group by g, 1`, where the list writes the column as `a.g`: the two are [one term](names.md#one-column-in-two-spellings).
- **A position is one result column.** Of two equal results, `select v*0.0, v*0.0, max(k) from t group by 1` gives the value of the group's first row at that position, and the other from the row of the `max`, which shows in the sign of a zero. For the expression written out and for an alias it is the last equal result, as in SQLite. `stmt.Select.GroupResults` keeps the positions.
- **What a rewrite can change, a known difference.** A grouping term that SQLite sorts by decides which row of the group comes first, also where it is a value or a repetition. Leaving it out, as the messages say, can change the sign of a zero in the result, as in `select v*0.0 as x, max(k) from t group by 1, 1+0 order by 1`. It can also change whether a `sum` overflows, since the rows of the group come in another order. The key itself and the counts stay.
- **Which error comes, where an alias of an aggregate is grouped by.** Inside a larger term, as in `select sum(g) as n from a group by n + 1`, SQLite fails with `misuse of aggregate: sum()`, or with another error if the term is itself a result column. s4ql refuses the alias and does not say which.
- **When the error comes, a known difference.** SQLite gives the errors of positions at prepare, and s4ql when the statement runs, as every error that depends on the tables.
- **Generated checks.** No profile is new. `joins` and `aggregates` draw bare and ambiguous names, aliases that are also columns, positions inside and outside the list, and wrong names in several clauses. `stmttest.Named` resolves names on its own, without the code of the pass, and every model of the generated checks reads the statement through it. A position of GROUP BY, and one of ORDER BY before or without a `*`, comes from the pass, and there the comparisons with SQLite are the check. The kinds begin with `reached: names: ` and `reached: joins: names: `.
- **Planted bugs.** Eleven, whose names begin with `name`, are planted for good; the [engine's README](../../internal/engine/README.md#how-it-is-tested) has them. The four that were found least, `nameOrderColumn`, `nameValuePosition`, `nameGroupRange`, and `nameStarLast`, got statements of their own on 2026-12-24, and are found in 115 to 239 of 1,000 seeds, most by their own violation. Only a fifth of the seeds of `aggregates` draws the statements of names, so no bug there can be found in more.
- **Merged with `count(distinct x)` and `case`, 2026-12-24.** A search of 38,000 statements with both in the select list, in every clause, and in subqueries found no other row, order, or error than SQLite's beside the refusals: 8,827 gave the same rows, 10,855 the same error, and s4ql refused the rest. `FuzzSQL` had failed on `select sum(sec) from d4 group by day*unixepoch()`, also before this step: the engine is right to refuse text in arithmetic, and the rules of the tests looked at the types of the select list and `where` only. `stmttest.SelectListRefusals` now looks at `group by`, `having`, and `order by` too.
- **For joins of three or more tables, 2026-12-24.** SQLite takes each `on` after `where`, in the order of the text, and an `on` with two or more conditions ends the lookup at the missing name of `where` or of an earlier `on`. In `select x.k from a x join b y on n1 is null join c z on n2 is null and n3 is null` it names `n1`, and without `and n3 is null` it names `n2`. Measured with 7,976 statements over four tables: each of five kinds of wrong name in every pair of clauses and in all at once. s4ql names the same one in each. `TestNameOrder_chain` pins it.
- **A search against SQLite over joins, 2026-12-24,** not committed: 40,000 statements, 35,932 of them over two to five tables, with wrong names in none to three clauses, aliases, and positions, some with subqueries, `distinct`, and groups. 14,002 give the same error and 6,599 the same rows, two more differ only in the order of rows that tie, and s4ql refuses the rest. No statement gives rows where SQLite gives an error.
- **`joins3` draws names, 2026-12-24.** One statement in four that is not refused is drawn by `chainDraw.named`, with what `joins` has: aliases and positions, `p` without its table where one table has it, and wrong names in several clauses, also in two `on`. The numbers of seeds that find the bugs `chain*`, in the engine's README, are from before that.

## Next and open

- **Open.** No profile draws an `or`, a `distinct`, a `case` or one of its functions, or a `count(distinct x)` over three tables or more. `TestEngine_orChain` and searches outside the tree cover them.
- **Later.** Add `using`. A join with `using` must also decide which columns a star shows.
- **Open.** Should an expression of the outer row, such as `a.k + 1`, supply the key of a lookup? The [roadmap](../roadmap.md#order-of-rows-and-expressions) says no today. The values would be exact. The rule would need to say when an error in the expression comes, since it would be computed once per outer row, before any pair and also where no row matches.
- **Open.** The advice for an `on` that names a later table looks at two tables only. An order that moves a third one, such as `from a join d on d.k = 0 join b on b.x = d.k join c on ...`, can run where it finds no rewrite. In a search over 56,960 such joins, 191 had one.
- **Open.** The advice to swap the tables, for a `right join` and for the first two tables of a join without a lookup, does not say that the columns of a `*` then come in another order. Where two tables have the same name, no advice names them apart, and none mentions a star of that name, `x.*`, whose columns change places too.
- **Open.** A subquery with a join that names a column of the statement around it without its table is told to run alone, and then fails for that name. The statement pass knows no tables.
- **Open.** An `on` that names two later tables gets advice for the last one first, and the next refusal has the advice for the other. The first step does not look ahead: another table may have to stay after the one that it moves before, and then the condition moves in the end, with a `create index` too many. Likewise, the advice can ask for an equality that the step after it moves into the `on`, or that the index it names makes usable.
- **Open.** A column that the advice for an `order by` writes in place of a `*` can be hidden by an alias of the select list, and then needs its table's name.
- **Open.** The advice for tables in parentheses does not mention an alias of the parentheses, as in `join (b join c on ...) as g`, whose columns then need the names of their own tables.
- **Open.** An equality with a subquery that draws `randomblob`, repeated in an `on` as the advice says, draws twice.
- **Open.** `joins3` draws only two of the kinds of advice for an `on` that names a later table, both without an index. `TestJoinChainRefusals` has the others.
- **Open.** An `exists` in `where` that is not correlated and finds nothing leaves no row to read (`never`), wherever it stands, as [the select list](select-list.md#step-3-comparisons-and-exists-as-values) has it, for one table and for a join. A scalar subquery between values counts at its place in the text. So `where hex(a.v) <> 'x' and exists (select * from e)` gives no row for a text that is too long for `hex`, where SQLite fails for a left join and for a `delete`, and gives no row for a `select` that it turns into a join with `e`. In the `on` of a left join an `exists` counts at its place.
- **Open.** The tables of the profile `joins` have integer and text columns only, no real or blob.
- **Open.** Where no model holds a join of `FuzzSQL`, an evaluation error is excused if the text has an operator that can fail, whether or not a row makes it fail, and so is a `string or blob too big`. The profile draws no such join.
- **Open.** The model does not compare `statement.join.lookups` and `statement.spool_bytes`, and no `statement.spool_rows` of a grouped join. For three tables or more it compares the lookups of each join, in `statement.join.table_lookups`, but not their sum.
- **Open.** Joins in scalar subqueries, in `exists`, and in parentheses stay refused. A `left join` of left joins in parentheses has a form without the parentheses when no `on` inside is true of a row of NULLs. The message does not offer it yet.
- **Open.** The engine never changes the order of the loops. The caller chooses it by the order of the text.
- **Open.** How should the engine handle an inner table without an index for the lookup? One option is a spool with a seek by key. When to work on joins in scalar subqueries and in `exists` is open.
