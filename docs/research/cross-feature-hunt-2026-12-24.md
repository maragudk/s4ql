# A hunt for faults where features meet

Search of 2026-12-24, from `main` at `a1ecb239`, asked for by Markus: "have an Opus subagent try all kinds of weird queries across all the query features we've built and see if anything breaks unexpectedly. So see if we have overlooked something or have bad cross-feature test coverage."

Every statement ran in s4ql's engine and in SQLite 3.54.1, the version that s4ql pins, through the helpers of the engine's tests. Each `select` ran in four directions of the scan or more. After each write the tables, the indexes, and the count of changes were compared, and after each series of statements the tables after a replay of the log. The statements came from two places: series written by hand for one corner each, and a generator outside the repository that puts three or more features into one statement over tables of all four classes of type. The most telling statements are in `TestHunt` in `internal/engine/hunt_test.go`. A fault that is not fixed is a case there with its number, which fails once the fault is fixed.

Brought over from the branch `hunt` on 2026-12-27. Refusals name a form and no rewrite since 2026-12-26 (#434), so what this page says of advice holds for the engine of its day. Its cases of such advice are not in `TestHunt`: the rewrites of `intersect`, `except`, `not in` of a compound, a window under `distinct`, `group by`, and an expression, `nulls last` in a window, a body beside another table, and a correlated subquery in `having`, an expression, and `select distinct`, and findings 4 and 5.

## Findings

| # | What | Class | Status |
| --- | --- | --- | --- |
| 1 | A whole real of a column through `coalesce` and its kind in `returning` is an integer in SQLite and a real in s4ql | another value, SQLite's quirk | fixed in #401: refused, with a rewrite that gives the real |
| 2 | A grouping column written with its table in one place and without it in another is refused as a column outside `group by` | a refusal that says something false | fixed in #401: it runs |
| 3 | The advice for a common table expression or a subquery in `from` beside another table gives other rows after a `left join`, and cannot be followed where the join compares an aggregate | a refusal whose rewrite is wrong | fixed in #401: the message writes a statement only for a list of forms |
| 4 | The advice for `nulls last` and `nulls first` in a window cannot be followed where the term is a condition | a refusal whose rewrite does not run | closed by #434: the refusal gives no advice |
| 5 | A correlated subquery of the select list in `group by`, by its position or its alias, is refused with advice for another form | a refusal that says something false, and whose rewrite is wrong | the advice is gone since #434, and the refusal still calls it a value |

### 1. A whole real through a function in `returning`

```sql
create table t (k int primary key, r real) strict, without rowid;
insert into t values (1, 3.0) returning r, coalesce(r, 0.5);
```

SQLite gives `3.0` and the integer `3`. s4ql gives `3.0` twice. SQLite stores a whole real as an integer, and turns it back where it reads a column of the row. In `returning` it does so for a column alone and for an operand of arithmetic, and not for the value that `coalesce`, `ifnull`, `nullif`, `iif`, or `case` hands on. `select coalesce(r, 0.5) from t` gives `3.0` in both. The same holds in an `update`, an upsert, and with `case when k = 1 then r end`. The stored row is the same.

s4ql's value is the one that the types promise. The rule "SQLite's answer or an error" still needs a recorded exception, or a refusal.

No generated check draws it: the profile `returningexprs` writes `case` and its functions over its integer and text columns alone, never over its real column.

### 2. `group by n` and `t.n`

```sql
create table t (k int primary key, n int) strict, without rowid;
select t.n, count(*) from t group by n;
```

SQLite gives the groups. s4ql refuses the statement with `column outside GROUP BY`, although `t.n` is the column of the `group by`. The same holds the other way round, in `having`, in `order by`, inside an expression such as `t.n + 1`, and in a join. `select distinct t.n from t order by n` runs. The message names no other form to write, and an agent that reads it looks for the fault in the wrong place.

`group by` and `order by` by alias or position (`d8ad150a`) did not change it. They give two ways around it, `group by 1` and an alias in every clause, and more places where it shows. These are refused, the first two as `ORDER BY other than a GROUP BY column` and the third as `column outside GROUP BY`:

```sql
select t.n as m, count(*) from t group by n order by m;
select t.n, count(*) from t group by 1 order by n;
select n, count(*) from t group by 1 having t.n > 0;
```

The first is a usual query of a report over a join: `select u.name as who, count(*) from u left join p on p.owner = u.id group by name order by who`. One spelling throughout, or a position in both clauses, runs.

No generated check draws it: each profile writes a grouping term with one spelling throughout a statement.

### 3. The advice for a body beside another table

```sql
create table p (id int primary key, title text) strict, without rowid;
create table u (id int primary key) strict, without rowid;
insert into u values (1);
with x as (select id, coalesce(title, '-') as title from p) select u.id, x.title from u left join x on x.id = u.id;
```

SQLite gives `1` and `null`. s4ql refuses the statement: `CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON`. Written so, it is `select u.id, coalesce(x.title, '-') as title from u left join p as x on x.id = u.id`, which runs and gives `1` and `-`, in both. A row without a match has `null` in every column of the body, and an expression over the columns of the table can give another value. So it is for a literal, `coalesce`, `ifnull`, `iif`, `case`, `is null`, and `exists` in the list of the body. A count of such a column, or a test of it for `null`, then differs too. A list of plain columns, and arithmetic over them, keeps its rows.

The advice for a body with `group by` has a gap of its own. In `select x.a, u.p from (select a, count(*) as n from t group by a) as x join u on u.p = x.n` the `on` compares the count. The refusal says to join the table to the other and to group by the key of the other, but no `on` can hold an aggregate. With the count in `having`, no equality is left for the lookup of the join, and s4ql refuses the rewrite. The advice of the neighbouring case, two statements, runs.

No check follows this advice with a body that computes a value, or with an aggregate in the `on`. `bodyInJoin` in `internal/sql/stmt/body.go` chooses the advice without a look at either.

### 4. `nulls last` after a condition in a window

```sql
create table p (id int primary key, title text) strict, without rowid;
select id, row_number() over (order by title like 'a%' nulls last, id) as rn from p;
```

SQLite numbers the rows. s4ql refuses the statement: `NULLS FIRST or NULLS LAST in a window; put a term before this one, IS NULL of it for NULLS LAST and IS NOT NULL for NULLS FIRST`. Written so, the window is `order by title like 'a%' is null, title like 'a%', id`, which s4ql refuses as `LIKE as an operand`, with advice for the `order by` of a statement. For `n > 1` it is `comparison as an operand`, which names no rewrite, and parentheses are refused too.

The condition as a column of a subquery runs and gives SQLite's rows: `select id, row_number() over (order by l is null, l, id) as rn from (select id, title like 'a%' as l from p) as x`. For columns, functions, `case`, and arithmetic the advice runs as it is.

The generated check of the advice did not show it.

### 5. `group by` the position of a correlated subquery

```sql
create table u (id int primary key, team int) strict, without rowid;
create table p (id int primary key, owner int) strict, without rowid;
create index p_owner on p (owner);
select exists (select 1 from p where p.owner = u.id) as busy, count(*) from u group by 1;
```

SQLite gives a group of the users with a row in `p`, and one of those without. s4ql refuses the statement: `value in GROUP BY; leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING`. Written so, SQLite gives one row for all users, and s4ql refuses it for the subquery beside an aggregate. In `group by team, 2` the message is `leave out the term, which groups nothing`, which is false: the subquery can give another value for each row of a team. A scalar subquery does the same.

`group by busy`, by the alias, gets the advice for a correlated subquery beside an aggregate: put the `select` without the subquery in `from`, and the subquery around it. That is right where the subquery reads a grouping column. Here the subquery is the grouping term, so its column is no longer there to read. Whoever adds the column to the inner `group by` gets a row for each of its values, where SQLite gives one for each value of the subquery.

The form that runs and gives SQLite's rows has the subquery inside: `select busy, count(*) from (select exists (select 1 from p where p.owner = u.id) as busy from u) as x group by busy`.

The cause of the first message is in `checkGroupTerm` in `internal/sql/stmt/names.go`: an expression without a column of its own counts as one value for all rows, and a correlated subquery has none. `order by`, `distinct`, and windows over such a column are right.

The table of rewrites in [subqueries.md](../todo/subqueries.md) has no row for it, and the profile `correlated` draws no `group by` of its subquery.

## What was searched

About 455,000 statements at `a1ecb239`, by theme, and about 124,000 more over [keys of several columns](#keys-of-several-columns), and about 123,000 over [names, aliases, and positions](#names-aliases-and-positions), about 83,000 over [`like`](#like), about 230,000 over [bodies and `in` of a subquery](#bodies-and-in-of-a-subquery), about 166,000 over [added columns](#added-columns), about 285,000 over [unique columns and the text functions](#unique-columns-and-the-text-functions), about 95,000 over [compounds](#compounds), about 154,000 over [window functions](#window-functions), about 100,000 over [the first three fixes and the advice for bodies in joins](#the-first-three-fixes-and-the-advice-for-bodies-in-joins), and about 140,000 over [correlated subqueries](#correlated-subqueries). Of the statements through the public package in the sections before that of the unique columns, a large part, about 40% by an estimate from the last run, met a table that did not exist, and failed alike on both sides. s4ql refused 1 to 6 in a hundred of the generated ones, and about half of those through the public package, whose arguments often have another type than the column.

| Theme | Statements |
| --- | --- |
| Generated: joins of up to four tables, `or`, subqueries, `exists`, `case`, groups, `distinct`, order, limit, several rows, upserts, `returning`, transactions, over keys and columns of every type | about 158,000 |
| Generated: the same, mostly writes | about 74,500 |
| Generated: `create`, `drop`, and indexes of the same names in transactions, with writes, roll backs, and replays | 94,355 |
| Generated, through the public package beside mattn's driver: statements prepared once and run over schemas and types of arguments that change, and texts of several statements | about 72,000 |
| Generated: a length limit of 1,000 bytes, with small spools | 19,349 |
| Generated: division and overflow | about 18,400 |
| Generated: joins of four to eight tables | about 7,600 |
| Generated: tables of hundreds of rows | about 5,900 |
| Every pair of 19 conditions on an indexed column, and some triples, over six layouts of indexes, in selects, joins, updates, and deletes | 3,881 |
| By hand, second round: aliases that are names of other tables and columns, the advice for joins and `not`, sums and extremes of integers beside reals, writes that move keys through each other, subqueries in every place, 30,000 rows, and the queries of a monitoring service with a job queue | 609 |
| By hand: names and aliases, grouping, types at their ends, time, rewrites of refusals, 5,000 elements in a list, 1,000 conditions, 2,000 columns, the parser, NUL and invalid UTF-8, `randomblob`, truth values, `limit` | about 1,100 |

Of the 109 evaluation errors under division, 96 divide by zero. SQLite was run again on them with a divisor of zero made to fail, and it failed on 93. The other three are in a part that SQLite skips and s4ql computes by its rules, in a subquery or after a condition that is not true. The 13 overflows were not proved.

What else differed is recorded already: the sign of a zero under `distinct` and `group by`, the order in which a sum overflows, and errors for texts near the length limit.

One difference is SQLite's allocator and not worth a rule. Under a limit of 1,000 bytes, SQLite stores a row of up to 1,200 bytes if the row before it in the same `insert` was longer than about 100 bytes, because it checks the limit only when it needs a larger buffer. s4ql refuses the row.

### Keys of several columns

At `47fa0feb`, which brought primary keys of several columns, about 124,000 statements met them with everything older. None gave another answer than SQLite, apart from finding 1 and the recorded differences.

| Theme | Statements |
| --- | --- |
| By hand: joins on parts of a key, groups and `distinct` over its columns, upserts with computed keys and the target in another order, declarations and their refusals, keys of a real, a blob, or a long text, rewrites of refusals, a job queue, permissions, a tree, and a time series | 396 |
| By hand, second round: a key of 250 columns, which error comes first, defaults of key columns under a clock that moves, 3,000 rows under small spools, and joins, upserts, and transactions over one another | 145 |
| Every one of 15 updates of key columns with 27 conditions, about half of the pairs for each of two orders of the key and nine layouts of indexes, in transactions that roll back | 3,756 |
| Orders with limits, `distinct`, groups, and joins on every part of a key of three columns, over three orders of the key and six layouts of indexes | 3,438 |
| Generated: the themes of the table above, with keys of two and three columns of every class of type in most tables | 73,689 |
| Generated: `create`, `drop`, and indexes in transactions, where a table comes back with another key | 29,385 |
| Through the public package beside mattn's driver, where a prepared statement meets a table with another key | about 13,000 |

Of the 29 statements that divide by zero among the generated ones, SQLite confirms 28 when a divisor of zero is made to fail. The other is in a subquery that SQLite skips and s4ql computes, by its rule. The 55 overflows were not proved.

### Names, aliases, and positions

At `d8ad150a`, which brought `group by` and `order by` by alias or position and SQLite's order of name errors, about 123,000 statements met them with everything older. Only findings 1 and 2, rows that tie, and the recorded sign of a zero differed.

| Theme | Statements |
| --- | --- |
| By hand: finding 2 in every clause, aliases that trade the names of columns or of each other, positions of expressions, aggregates, and the columns of a `*`, every spelling of a number, several wrong names at once, subqueries, writes, keys of several columns, 2,000 terms, arguments inside a repeated term, the clock, quoted and folded names, and reports | 517 |
| Aliases, positions, and expressions crossed at random in groups, `having`, `distinct`, order, and limits, over one table and joins of two and three with aliases that are names of other tables | 30,020 |
| The advice of the refusals among these, followed again and again until a statement ran or no advice was left: where one ran, it gave SQLite's rows, but for rows that tie under a `limit` | about 7,400 |
| The same crossings with one or more names broken in any clause: 6,634 give the same error, and none another | 15,038 |
| Generated: the themes of the first table, with aliases and positions in groups and orders | 55,056 |
| Through the public package beside mattn's driver: prepared statements whose position counts the columns of a `*`, or whose alias is also a column, over tables that change | about 14,600 |

Of 27 statements that divide by zero, SQLite confirms 25. One of the others is in a subquery that SQLite skips, and one in an `on` whose row SQLite's `where` drops first; s4ql computes both by its rules. The 24 overflows were not proved.

### `like`

At `334649c2`, which brought `like` and `not like`, about 83,000 statements met them with everything older. No row differed, apart from finding 1 and the recorded sign of a zero. Errors differed only by the recorded rule that a constant escape character of more than one character fails before any row.

| Theme | Statements |
| --- | --- |
| By hand: escape characters that are `%`, `_`, a letter of the pattern, a number, a blob, several bytes, empty, or NULL; patterns of every type; letters outside ASCII; parentheses and `or`; `on`, `having`, aliases, keys of several columns, subqueries, and writes; wrong names; spellings; patterns of 50,000 bytes; each refusal and most of the rewrites | 489 |
| About 700 reals against patterns of their length, their digits, and their usual spellings, which pin the text that `like` reads | 837 |
| Signs of zero that `like` shows, in groups, extremes, joins, and lookups, over five layouts of indexes | 270 |
| Generated texts, patterns, and escape characters of ASCII, other letters, and invalid UTF-8, as columns, arguments, and blobs | 12,500 |
| Every pair and some triples of 25 conditions, joined by `and` and `or`, over two keys and six layouts of indexes, in selects, groups, left joins, updates, and deletes | 6,506 |
| Generated: the themes of the first table, with `like` in a third of the conditions, in the select list, in groups, and in `having` | 47,976 |
| Through the public package beside mattn's driver, with patterns and escape characters of changing types | about 14,400 |

`like` does not widen finding 1. `returning coalesce(r, 0.5) like '3.0'` gives 1 in both, since SQLite reads the text of that value as a real's. SQLite confirms the 20 divisions by zero. The 17 overflows were not proved.

### Bodies and `in` of a subquery

At `f231dc9f`, which brought common table expressions, a subquery alone in `from`, and `in (select ...)`, about 230,000 statements met them with everything older. No row that s4ql gave differed from SQLite's. Finding 3 is in the text of a refusal.

| Theme | Statements |
| --- | --- |
| By hand: bodies merged and streamed, their names given to each other's columns, groups, `distinct`, orders by columns that are not listed, limits, joins of three tables, `like`, `or`, `case`, tests as columns, values of several types, chains of up to 101 bodies, CTEs that nothing reads or that hide a table, name errors at two levels, numbers of arguments and of subqueries across levels; `in` with NULL on either side, over no row, over the table that is written, in `on` and `having`; 12,000 rows and small spools; the advice of the refusals | about 1,050 |
| Generated: up to four selects in each other over one to three tables, merged and streamed, whose columns take their names from eleven, with `in (select ...)`, scalar subqueries, and `exists` in `where`, `on`, and `having`, and updates and deletes with them | 171,656 |
| About 4,000 of these with a term taken out of the `order by` before a `limit`, and the advice followed until it ran | 41,851 |
| Through the public package beside mattn's driver. The rows of a statement that starts with `with` were compared only in a second run, at `95a47694` | about 15,900 |

The advice that names the terms to add to an `order by` under a `limit` held each time: after at most four rounds of it no statement was refused for a tie, and none gave other rows than SQLite. The 83 statements that were then refused for a `limit` without any `order by`, or without every grouping term, were not followed further.

### Added columns

At `95a47694`, which brought `alter table ... add column`, about 166,000 statements ran before, between, and after added columns. No answer differed from SQLite's but in the ways that are recorded. After each series the tables were compared again after a replay of the log from empty, row for row, and with 2,616 more reopenings of the same cache, some of them right after a column was added.

| Theme | Statements |
| --- | --- |
| By hand: a new column in `select *`, inserts without a list, joins that it makes ambiguous, `like`, groups by position, `in` of a subquery, CTE bodies, upserts, `returning`, indexes, and keys of several columns; several columns in a transaction between writes of the same rows; roll backs; a table that the transaction emptied or created again; names, comments, and read-only transactions | about 190 |
| Every type with every kind of default, on tables with and without rows: signs and whole numbers of a real, the ends of an integer, NULL, expressions, the time, other types | 5,456 |
| Defaults of 100 to 1,001 bytes beside rows of 0 to 999, under a length limit of 1,000 | 1,344 |
| A table that grows to 2,000 columns, in transactions of 331 | 2,031 |
| Generated: `create`, `drop`, `alter`, and indexes of the same names, with writes, roll backs, and replays | 31,114 |
| Generated: the nested selects, `in` of subqueries, and writes of the last section over tables that gain columns | 46,086 |
| Through the public package beside mattn's driver: statements prepared before a column is added and run after it, and texts of several statements | about 79,500 |

A statement in a transaction while the rows of another are open is refused in s4ql, an `alter table` like every other. Failures of the disk, for which an instance now stops, were not part of the search.

The refusal of `real not null default 0`, `DEFAULT of another type than its column`, does not say to write `0.0`. SQLite takes the form, and it is a usual way to add a column.

### Unique columns and the text functions

At `cc9727ff`, which brought `unique` constraints, more text functions, and `cast`, about 285,000 statements ran on both sides, and no new fault was found. The 10 that differed are updates of several rows that set a unique column. SQLite's planner took another order of the rows there, [as recorded](../todo/schema.md#known-differences-from-sqlite).

| Theme | Statements |
| --- | --- |
| By hand: unique values from functions and casts, upserts on each target, joins, bodies, `in`, indexes after an added column, texts near a length limit of 1,000, 20,000 rows, and the functions beside aggregates, aliases, positions, and `case` | about 420 |
| Updates that collide in the order of their rows: 6 schemas, 11 expressions, and 5 conditions, with the two statements that the error says to write, followed wherever no value is negative. Each gave the table that the update means | 7,692 |
| Generated: transactions that exchange unique values between rows, move keys, and make and drop unique indexes, each of the 6,018 followed by a replay from empty | 138,959 |
| Generated: inserts, upserts, and updates with computed values on tables with up to three sets of unique columns | 34,591 |
| About 150 expressions of the functions over 40 rows of awkward values, one row at a time, in 33 forms of a `select`, and in writes, an added column, a unique index, and a replay | 18,226 |
| Conversions of random numbers and texts, and `round` and `substr` with every pair of odd arguments | 19,460 |
| Defaults with the functions and `cast`, in `create table` and in an added column | 2,016 |
| Arguments of a wrong type in 35 calls and 10 clauses, and 5,835 refusals followed by the CAST that they name | 17,704 |
| Generated: the nested selects and writes of the last sections with the functions in every expression | 24,621 |
| Through the public package beside mattn's driver, on tables that exist: answers compared, beside about 28,000 refusals | about 21,000 |

No CAST that ran gave other rows than SQLite gives for the refused form. Those that did not run met another refusal or `char` of 0, which is recorded.

Two refusals of common forms do not say what to write. `on conflict (k) do update set n = t.n + excluded.n` is refused as `column with the name of a table`, and `n + excluded.n` runs. `where length(s)` and `where length(s) is null` are refused as `function call`.

### Compounds

At `51e2c50d`, which brought `union all` and `union`, about 95,000 statements ran, and no numbered finding came of them. The answers that differed show [the other sign of a zero](../todo/union.md#known-differences-from-sqlite), or another order of rows that tie.

| Theme | Statements |
| --- | --- |
| By hand: types across arms, names, aliases, tables, and positions in the `order by`, errors of names in their order, the order of the arms, errors of a later arm, arguments across arms, `limit 0`, empty arms, unique and added columns, transactions, bodies and their column names and types, 499 to 501 arms, chains of bodies that double, 20,000 rows, and small spools | about 550 |
| Generated: arms with groups, joins, `distinct`, `in` of a subquery, and functions, over compounds in bodies, also between writes and added columns | about 75,000 |
| The advice of the refusals, followed: a column for each type, `intersect` and `except` in chains of three, one `in` for each `select`, and every column in the `order by` under a `limit`, with the order compared | 6,876 |
| Through the public package beside mattn's driver: answers compared, beside about 16,700 refusals | about 12,300 |

One rewrite of `intersect` did not run: its first two arms are NULL alone, which a body reads as an integer, [as recorded](../todo/union.md#limits-found-not-of-this-step).

One difference at the length limit is not recorded. `select k, s, s from t union all select k, s, s from t order by 1` gives `string or blob too big` in s4ql where `s` is longer than half the limit, and rows in SQLite, which reads each arm in the order of `k` and needs no sort. At the default limit it takes a text of 500 MB.

Two messages could say more:

- `values` with several rows in a body says to write a `select` with the values of one row. Several with `union all` between them run there now.
- A refused `union` of rows over the length limit speaks of `SELECT DISTINCT`.

### Window functions

At `7030994a`, which brought `count(*) over ()` and `row_number()`, about 154,000 statements ran. Finding 4 came of them. No row that s4ql gave differed from SQLite's, apart from the recorded sign of a zero and the order of rows that tie.

| Theme | Statements |
| --- | --- |
| By hand: windows over joins, in arms, over groups, around bodies and in them, the latest rows of a group under groups, `in`, `limit`, and further windows, NULL and zeros in partitions, functions and conditions as terms, aliases that are names of columns, orders that a number makes total, unique and added columns, errors in terms and lists, small spools, long rows, 20,000 rows, and transactions with a replay | about 500 |
| Generated: windows nested among joins, groups, `distinct`, bodies, compounds, and functions, also between writes and added columns, 7,019 of them under a length limit of 1,000 bytes and a spool of 1,500 | about 122,000 |
| The advice of the refusals, followed: `distinct`, groups, expressions, `nulls last`, and expressions of a number in `order by`, 15,000, and the columns that a window that can tie lacks, about 7,600 | about 22,600 |
| Through the public package beside mattn's driver: answers compared, beside about 10,900 refusals | about 8,400 |

Of the 15,000, about 1,600 were refused again. Those are finding 4, and forms that s4ql has nowhere and that the search had put into its statements, such as `%` and an integer in a concatenation.

### The first three fixes and the advice for bodies in joins

At `70ce72e9`, which fixed findings 1 to 3, about 100,000 statements ran, and no new finding came of them. The refusal of a body beside another table now writes the whole statement to use for a list of forms. The search ran each statement that it wrote, with its arguments in the order that the message gives, and compared the rows, and the order where the keys decide it, with SQLite's for the refused statement.

| Theme | Statements |
| --- | --- |
| Generated: joins of two to four tables and bodies on both sides of the list, with `or` in the body, the `on`, and the `where`, bodies used twice, names of tables, bodies, and columns that meet, quoted names, comments, arguments, NULL, groups, `distinct`, and `limit` | 55,033, of which 21,425 got a written statement |
| By hand: columns that need quotes, a column `true`, added columns, a body named as a table, stars, eight items, texts with `?` in them, a table that a transaction made, and bodies in compounds and subqueries | about 170, of which 88 got a written statement |
| Findings 1 and 2: groups with each column named with or without its table, by alias, or by position, and reals through functions in `returning`, with the rewrite of its refusal | about 21,000 |
| The generated statements of the sections before, again | about 25,000 |

No written statement gave other rows than SQLite gives for the refused one. s4ql refused about one in five of them, nearly always for the index or the primary keys that the message names. One by hand ran where SQLite fails, for a column in the list of a body that its table does not have, [as recorded](../todo/cte.md#what-a-refusal-beside-another-table-says-to-do-2026-12-25).

### Correlated subqueries

At `add5f891`, which brought subqueries that name a column of the statement around them, about 140,000 statements ran. Finding 5 came of them. No row that s4ql gave differed from SQLite's.

| Theme | Statements |
| --- | --- |
| By hand: names with and without their table, and names that change their meaning when a column is added, NULL on both sides of `not in`, scalars with no row, one, and two, beside windows, over and in bodies and compounds, in the `on` of left joins, updates and deletes that read their own table, arguments, added and unique columns, positions, transactions with a replay, long rows, small spools, and 10,000 rows | about 550 |
| Generated: `exists`, `in`, and scalars in the list, the `where`, and the `on`, over tables, joins, bodies, and compounds, beside windows, groups, and `distinct`, with the order compared where keys decide it, over added columns, over 40 rows, and with scalars that give several rows | about 81,000 |
| Generated: updates and deletes with such subqueries, committed or rolled back, each series with a replay | 24,750 |
| The advice of the refusals, followed: operands, `having`, groups, `distinct`, `order by`, joins under `exists`, `like`, lists of `in`, aliases, and windows | 14,878 |
| The generated statements of the sections before, again | 12,306 |
| Through the public package beside mattn's driver: answers compared, beside about 10,000 refusals | about 7,300 |

Of the advice that was followed, `1 in (select 1 from ...)` for a join under `exists` was refused again at times, for the index that the join lacks, which the message names.

A subquery whose table has no index for its condition reads the whole table for each row, [as recorded](../todo/subqueries.md). With 4,000 rows in each table that took s4ql 15 to 34 seconds on a machine under heavy load. SQLite took at most 3, since it makes an index for the statement.

The open item on [SQLite's sorter record](../todo/select-list.md#open-sqlites-sorter-record) holds for a correlated scalar in the list as for any expression.

## Blind spots of the generated checks

- No profile puts a real column through `case` or `coalesce` and its kind in `returning`. It hid finding 1, until #401.
- No profile names one column with and without its table in a grouped statement. It hid finding 2, until #401.
- The profiles draw joins, groups, and `distinct` over integers and text. Reals and blobs as keys of a join or a group, and integers and reals together under `count(distinct ...)`, are in `TestHunt` alone. They hide no fault.
- The profile `correlated` draws no `group by` of its subquery, and no window function. The first hides finding 5.
