# The rows of a `select` come in the order that it states

A `select` that can give more than one row is refused unless its rows have one order. Markus on 2026-12-28: "s4ql is deterministic unless randomness is explicitly desired." Until then the engine drew a direction for each read, so that nobody came to depend on an order that no statement asked for. Built on 2026-12-29 for `select`, and on 2026-12-30 for [the rows of `returning`](#the-rows-of-returning-2026-12-30). [The oracle's notes](oracle.md) have the decision, and what of it is not built.

## What it takes

The rule is about the rows that the statement returns. So it covers a `select` alone and the outermost one of a compound or of common table expressions, and not a subquery, a common table expression, or a subquery in `from`. These need an order for [a `limit`](limit-order.md) alone, and an `order by` in one of them earns the statement nothing.

`build.sequence` in `internal/engine/sequence.go` decides, for this rule and for a `limit`, by the text and the schema. It takes any two rows that tie in the `order by`, where none counts as an empty one, and asks what must be the same in both. It starts with the columns that the `order by` names and those that `=` pins to one value, and goes on until nothing more follows:

- **A key tells the row.** Two rows with equal values in the primary key, in a `unique` set, or in what tells the rows of a body apart are one row, and equal in all its columns.
- **`=` carries equality.** If the two are equal in `x`, and `x = y` stands alone or under `and` in `where` or in the `on` of an inner join, they are equal in `y`.
- **`on` of a left join carries it too,** from tables before the right one to a column of it, once the rows before it are told.

The rows are in one order if the two are then one row of every table, or show the same. That holds as well for the groups of a `group by`, for the rows of a `distinct`, and for a `row_number()` with the terms of its `partition by`.

The rows of a body are judged by the columns that the text of the body names, whatever computes them and however the engine reads it: `select x, x * 2 as y from (select a + 1 as x from t) order by x` runs.

**`order by random()`** is the one way to ask for no order. It is the only term, on a statement that is no compound. The engine gives each row a random integer of the host and sorts by it, so in the simulation the order follows from the seed. A `limit` takes the first of the rows so sorted, and every row is computed before it.

## How many statements it refuses

Counted before the rule was built, over the texts that ran on 2026-12-28, each once. "Before" is the test that an ordered `limit` had, and "after" the wider one that both have now.

| Source | Give rows | Pass before | Pass after | Refused after |
| --- | --- | --- | --- | --- |
| Hand tests of the engine | 41,424 | 20,191 | about 20,500 | about 20,900 |
| Hand tests of the driver | 813 | 611 | 611 | 202 |
| Workloads of `bench/` | 42 | 22 | 22 | 20 |
| Examples of `docs/dialect.md` | 70 | 25 | 25 | 44 |
| Generated, all profiles | 252,395 | 144,829 | 147,270 | 105,125 |

The number after the widening of the hand tests is projected from 26,844 of them, of which 214 newly pass. Of the examples, one was refused before for another reason.

Why they are refused, after the widening for the generated statements and before it for the others:

| Why | Hand tests | Driver | `bench/` | Examples | Generated |
| --- | --- | --- | --- | --- | --- |
| No `order by`, one table | 16,065 | 119 | 15 | 29 | 46,449 |
| No `order by`, `group by` | 1,301 | 2 | 1 | 3 | 16,281 |
| No `order by`, a join | 1,195 | 0 | 1 | 8 | 11,484 |
| No `order by`, a window | 335 | 0 | 0 | 0 | 5,414 |
| No `order by`, `distinct` | 324 | 0 | 0 | 2 | 4,851 |
| No `order by`, a body | 492 | 1 | 0 | 2 | 3,590 |
| No `order by`, a compound | 234 | 1 | 0 | 0 | 2,510 |
| A tie, `group by` | 249 | 5 | 0 | 0 | 4,376 |
| A tie, a join | 321 | 0 | 2 | 0 | 3,496 |
| A tie, one table | 481 | 74 | 1 | 0 | 2,348 |
| A tie, a window | 70 | 0 | 0 | 0 | 1,342 |
| A tie, a body | 112 | 0 | 0 | 0 | 1,335 |
| A tie, a compound | 26 | 0 | 0 | 0 | 1,319 |
| A tie, `distinct` | 28 | 0 | 0 | 0 | 330 |

Of the generated statements, 3,819 pass by the widening alone: 1,657 joins, 1,534 with `group by`, 481 over a body, and 147 others. 1,378 that passed before are refused, for the zeros of a `union all` that [What it refuses](#what-it-refuses) describes.

## The widenings

Each has its proof in a comment of `sequence.go`, and hand tests in `sequence_test.go` against SQLite, over rows that tie in every other column.

- **A `unique` set tells the row,** also one with a column that takes NULL, where a condition of `where` or of an inner join lets no NULL of it pass. Two rows equal in the set, and not NULL there, are one.
- **`=` of two columns,** in `where` or in the `on` of an inner join. Every row that is left passed it, so the value of one side decides that of the other.
- **`on` of a left join,** for a column of the right table that is `=` to an earlier column or to a value. The rows that match are the same for two rows that are one before the join. Either none matches, and both have NULL, or each has the value.
- **What the rows show.** Two rows that tie and are equal in every result column can come in either order, and the result is the same. A term of the `order by` counts where equal values are the same bytes, so not for a `real`.
- **Groups and `distinct`.** Two groups that are equal in the named terms and in what follows from them are equal in every term, and then they are one. So `group by id, name` needs `id` alone, where `id` is the key.
- **`row_number()`** with every term of its `partition by`, also where a body gives the number. No two rows of a partition have one number.

## What it refuses

- **`SELECT of more than one row without ORDER BY`,** at the `select`.
- **`SELECT with an ORDER BY that can tie`,** at the first term of the `order by`.
- **`random()` elsewhere:** beside another term, with `desc`, on a compound, without `from`, in a subquery or a body, and in the `select` of an `insert`.

The commonest forms that stay refused although they may have one order:

- a join of a body that can give several rows for one of the other side, where the `order by` names no key of the body
- an `order by` of a computed value in place of its columns
- groups ordered by an aggregate, or by some of their terms, where no key decides the rest
- a body ordered by a column that is no key of it

These have no order that s4ql takes, but for a random one: a compound, a `distinct`, or a `group by` over values of several types, and `union all` with a `real` that can be `-0.0` as a returned column. The last is new for a `limit` too: `0.0` and `-0.0` tie and are two values, and two plans of SQLite's gave them in two orders. `select z from (select r as z from t union all select 0.0) order by z limit 1` ran before. This goes when [a computed pair of zeros](oracle.md) fails by the data.

A row that a `union all` gives twice is one row for this rule, but two draws of `randomblob`. So a `select` over such a body that calls `randomblob`, in its list, in a condition, or in a subquery that runs for each row, is refused unless its columns show the same: `select k, hex(randomblob(1)) from (select k from t union all select k from t) order by k`.

## The search against SQLite

500,000 random statements over 500 databases of three tables, whose rows repeat values, NULL, and both zeros, not committed: joins of up to three, bodies, groups, `distinct`, windows, and compounds, each with an `order by` that names a key most of the time. 322,545 ran, and gave SQLite's rows in SQLite's order, to the bit. SQLite then ran each that gave more than one row under seven other plans, 1,158,731 runs in all: `indexed by` and `not indexed` for each table, `cross join`, `reverse_unordered_selects`, other indexes, and `analyze`. All gave the same sequence, but for 2,899 where another of two equal zeros stands for a group, a `distinct`, a `union`, or a `row_number()`. The last is [refused since](#the-numbers-of-two-zeros). The others are the [open piece on zeros](oracle.md), and no row moves by them.

The holes that this search and the generated checks found in the test of the rule, which the `limit` had too: a compound that ends in `union all`, ordered by every column, and a `select` over such a body, whose two zeros tie; and a `row_number()` over a `union all`, which gives two equal rows two numbers. All are closed, the last where [the numbers themselves](#the-numbers-of-two-zeros) were open. The review of the change found two more, a random value and a left join on a random condition over a `union all`, closed in the same way, and a `select` over a body that was refused although its order is total. After that, 300,000 more statements over 300 other databases ran under the same plans with no difference but the zeros.

## What the draw left behind

- **Gone:** the direction of a plain read and of tied rows, the scan that reversed a part of a key (`IndexScan.ReverseFrom` and `ReverseTo`), and the models, planted bugs, and floors that existed for them. `unionReadAhead`, `joinedTurned`, and `nestedKeysMerged` went too: with every order total, a `select` no longer shows them. So did `meetsArmsSame`, which only the draw showed, and a hand test holds what it broke (`TestEngine_insertSelectOfArms`).
- **The rows of `order by random()`** are the only ones that the checks sort before they compare.
- **The rules that follow SQLite's order stay:** through ordered bodies, and for the zero that a group shows.
- **A forced direction of the tests stays** (`engine.Path`). Every generated `select` runs again with each scan turned, and must give the same rows in the same order: an answer that depends on the direction is a hole in the rule.
- **The models still hold a list of possible outcomes,** which has one entry now.

## The rows of `returning`, 2026-12-30

Markus on 2026-12-28, asked whether a `returning` of several rows is refused, comes in the order in which the statement names its rows, or keeps varying: "2, clearly". SQLite has no way to state that order ([research](../research/returning-order-2026-12-28.md)).

### Decisions

- **`values`:** as written. A row that `do nothing` or the `where` of `do update` passes over gives none. A row that the statement touches twice comes twice, each time in its place and as it was then.
- **`update` and `delete`:** by the primary key as it was before the statement, also where the statement changes the key. The rows that a cascade changes or removes are not returned. Every table has a primary key, since `without rowid` is required, and none has a descending column in it. [The access](../roadmap.md#order-of-rows-and-expressions) changes nothing about it. `update p set s = 'q' where g = 1 or g = 2` changes its rows in the order of an index on `g`. With `returning`, it collects their keys first, changes the rows in the order of the primary key, and gives them so.
- **`insert ... select`:** in the order of its `select`. A `select` that can give more than one row is refused without an `order by` that leaves no two rows tied, by [the test above](#what-it-takes) and with its two texts, at the same offsets. This holds through `Exec` too, where nobody sees the rows, so that a statement is refused or runs by its text alone.
- **Without `returning`, the order has to be stated only where it shows in what is stored:**

| `insert ... select` | What the order decides | |
| --- | --- | --- |
| No `on conflict` | Nothing that is stored: a row that meets another fails the statement in every order. If rows break several constraints, which one the error names, and which row the event does. | Runs |
| `do nothing`, rows meet each other | Which of them is stored | Refused |
| `do update`, two rows meet one stored row, or each other | Which value stays, or how they add up | Refused |
| Rows meet stored rows alone, each its own | Nothing | Runs |

A `union` and a `union all` under an `on conflict` needed no `order by` before. Their order was that in which SQLite's plan runs the arms, which nothing in the text states, so they are now refused like the others where two rows can meet. An `order by` that leaves no two rows tied always decides.

### SQLite's order

SQLite 3.55.0 gave this order every time. Three things vary its plan in `TestEngine_returningOrder`: no index, each index alone, and all of them; `pragma reverse_unordered_selects` off and on; and the kind of the statement. So the generated checks compare the rows in sequence everywhere, with no exception for SQLite.

**The search.** 200,000 random writes with `returning`, not committed, over three tables with a key of one or two columns, a unique column, and a foreign key with a cascade. Each ran without an index and with each of three sets of indexes, in s4ql and in SQLite, half of the sets with `reverse_unordered_selects`. 111,653 gave more than one row. s4ql's rows were the same with and without the indexes, and the same as SQLite's, in sequence. 9,509 updates and deletes that return their key were compared with the rule itself, by a `select` of the keys before the change. Another 60,000 were mostly inserts of a `select`, of which 11,169 ran without `returning`. They left the same table with every set of indexes, and the same as SQLite's.

Another 25,877 followed when an `or` could be read by the ranges of an index, 23,610 of them with an `or` in the `where`, by a cursor and by a loop. 15,707 gave more than one row and none differed from SQLite, in sequence.

### What went, and what stays

- **Gone:** the draw of a direction for each statement, its option `Options.Directions`, the attribute `statement.direction`, the flag `-directions` of the tests, the ascending merge of a `union` before an `on conflict`, and the models, floors, and planted bugs for them (`returningForward`, `selectedReturningTurned`, `mergedDrawn`, and `mergedDescends`).
- **Seven planted bugs:** `returnedByKey`, `returnedByNewKey`, `returnedByIndex`, `returnedBeside`, `selectedReturningOpen`, `meetsUnion`, and `meetsArms`. `rowsReturnedOnce`, which gives a row that an upsert touches twice once, was there before.

## The numbers of two zeros

Built on 2026-12-29, after the rest. `select z, row_number() over (order by b, z) as n from (select b, r as z from p where b = 1 union all select b, r from p where b = 2) as u order by n` gave `0.0, -0.0, 5.0`, and `-0.0, 0.0, 5.0` once an index existed.

**The hole, in general:** what tells the rows of a `union all` apart is all its columns, compared by `=`. Two rows that are equal so were taken for one row that comes twice, but one can hold `0.0` where the other holds `-0.0`. Nothing else tells equal rows apart: their values are the same bytes but for the sign of a zero, and so is what an expression makes of them, unless it gives a `real`. The rule was used in four places:

- the `order by` of a compound that ends in `union all`, of a `select` over such a body, and of a `limit` on either: closed with the rule itself;
- the `order by` of a window, which the first work left as it was.

The fourth escaped because the numbers do tell the two rows apart. An `order by n` is then total, and so is everything around the `select`, which trusts the number: another `select`, a `limit`, a join, and an `insert` that stores it. But which row has which number was open. `count(*) over ()`, the only other window function, gives every row the same.

**A `row_number()` is refused** where two rows can be equal by every column of the body and a result column of the same `select` can show which has `-0.0`: `row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window`, or `row_number over a join of a CTE or a subquery in FROM ...`, at the `row_number`. This holds at the statement, in a body, in a common table expression, over a join, and in the `select` of an `insert`. No order of the window helps. What runs: the number alone, beside a column that is no `real`, and beside `z + 0.0`, which is never `-0.0`. It goes with the [pair of zeros](oracle.md).

The rule is wider than the rows need, as it is for a `limit`, and `z + 0.0` or the join written without the body gets around it:

- where no value is `-0.0`, and beside an expression that never gives a zero, such as `max(z, 1.0)` and `nullif(z, 0.0)`;
- beside `z + ?`, whatever the argument is, unless it is NULL;
- beside a subquery that gives a `real` and names the column in its `where` alone, such as `(select count(*) + 1.0 from p where p.r = u.z)`;
- for every `real` of a body that joins a table to a `union all`, also one of the table, which is the same in both rows: `select r, row_number() over (order by b, s, k) as n from (select w.b, w.s, p.k, p.r from (... union all ...) as w join p on p.k = w.b) as j order by n`.

**The search.** 770,000 random statements over 3,850 databases of two tables, whose rows repeat and hold both zeros and NULL, not committed: windows over compounds, bodies in bodies, and joins, in common table expressions and in `from`. Each ran without an index and with each of four pairs of indexes. 192,782 ran, 127,187 of them with more than one row, and gave SQLite's rows in SQLite's order. None changed with an index, but for 3,370 answers in which a `distinct`, a `group by`, or a `union` shows another of two equal zeros. In 370,000 of them, the change refuses 34,582 that ran before, and 1,088 of these had changed with an index. The first 620,000 had no `cast` of a column to `real` beside the number, which still ran and was wrong: the check took the column for an integer. The review found it, and the last 150,000 have it.

## What the night's sizes found in the checks

The first full run at the night's sizes, on 2026-12-29, failed in 54 planted bugs, 12 controls, and 8 sequences. None was a fault of the engine, and nothing in the engine changed.

**Three looked like faults, and are answers that the rules allow:**

- **SQLite overflows and s4ql gives rows,** in a `select` beside a window function whose group names a column of its body: `abs(v)` of the smallest integer fails for the first row of the group that SQLite reads, by an index, and s4ql reads another one first, by the primary key. SQLite gives s4ql's rows when told to read by the primary key. [The roadmap](../roadmap.md) states the rule. The checks lacked it, and it is in the register as `group-by-access`. The branch did not change it.
- **Another zero in a `distinct`:** SQLite gives s4ql's when it reads by the index forward and then sorts every row. The checks tried each index, but not that plan (`onPath`).
- **s4ql overflows and SQLite gives a sum,** where the order in the call can tie by the engine's test and not by the wider one of the checks. The sum then fails where any order of the rows overflows, which is the rule of a call without an order. The checks take that error and no other answer (`sumRules.answered`).

**The checks were wrong elsewhere:** a number in `order by`, which most ordered statements now have, was no column for the rules that read the terms by name; two rows of a `union all` with different `row_number()` were taken for one row; an argument without a value reached the rewrite of the sums; and two harnesses expected an error or a name that SQLite did not give.

**The planted bugs** changed in what they show, and not in number:

- Most show in the rows of an `order by random()` too, which are compared as a multiset, or in a refusal, since a bug that hides a key leaves the order open.
- `bodyTurned` moved from `cte`, where 7 of 1,000 seeds still found it, to `bodychains`. There the order of a body decides the zero that a group shows, as in SQLite.
- `armsUnsorted` and `orderFirstNamed` are found by 31 of 1,000 seeds, where it was 86 and 173, and run on 200 seeds in CI in place of 100.
- For 15 others, the violation that a run must see twice is now the most common one of the bug's own.
- The probe of a spare instance reads by `order by random()`. It ordered by the first column, which is not the key in half of the tables, so the statement was refused before the lease was asked.

## Open, and not built here

- **Three forms are refused though their rows have one order.** `select ... where n not in (3) order by n` and `where (n > 3 or n < 2) order by n`, where `n` is `unique` and takes NULL: both conditions let no NULL pass, and only plain comparisons and `is not null` count so far. And `select v.n, v.r from (select n, r from t) as v where v.n > 3 order by v.n`, where the condition stands around the body.
- **A number tells the rows of a `union all` apart further out only beside the whole key.** `select r, n from (select p.r, row_number() over (order by w.b, w.s, p.k) as n from (... union all ...) as w join p on p.k = w.b) as j order by n` is refused though its order is total, and runs once the body lists `w.b`, `w.s`, and `p.k` too (`level.describe`).
- **Which error a statement gives can depend on the access.** `select a from t where 6 / (k - 1) <> 0 order by a desc limit 2` over three rows with one `a` gives two rows with an index on `a`, which ends the read before the row with `k = 1`, and `division by zero` without it. The rows that tie show the same, which is all that `pins.go` asks, and [the oracle's notes](oracle.md) hold it as open.
