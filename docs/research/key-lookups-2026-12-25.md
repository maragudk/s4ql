# Lookups by key for `in`, `or`, `like`, `min`, and `max`, and a `limit` that the text decides

Date: 2026-12-25. Asked by the lead, as the design for items 4 and 5 of [gaps-2026-12-25.md](gaps-2026-12-25.md): **(A) how do `in`, `or`, `like`, `min`, and `max` read by a key without a new source of wrong answers, and (B) which `limit`s are decided by the text and the schema although their `order by` can tie?**

**Studied:** s4ql `main` on 2026-12-25 (906d4af0), and the branches `unique-order` (fad7b5bb), `aggregate-forward` (d5e3e4c1), and `body-joins` (b9dd71ee), read with `git show`. SQLite 3.54.1, as pinned, in its shell. The statements are those of the gaps study.

**Marks:** **[M]** measured here. **[C]** read in code. **[D]** read in documentation of this repository. **[I]** inferred. Line numbers are of `main`, and will drift.

## Summary

**A.** Read a set of points as **one scan of one key with gaps**: the distinct values sorted in the direction of the key, one lookup for each. Every rule that is written for one range then still holds.

| Form | Statements that stop scanning | Build |
| --- | --- | --- |
| `x in (list)` | 44 in 8 apps [M] | first |
| `min(x)`, `max(x)` | 13 in 7 apps [M] | second, independent |
| `x in (select ...)` | 12 in 7 apps [M] | third |
| `or` | 2 in 2 apps, both over two columns [M] | not now |
| `like 'abc%'` | 0 with a literal, 6 in 2 apps with a `?` [M] | not now |

**B.** Two rules, both from the text and the schema. They decide **40 of the 132 refused statements, in 12 apps, and 34 of them, in 9 apps, then run as written** [M].

1. **Pinned columns count as ordered.** A column that `where` compares with `=` to one value has that value in every row, so it orders nothing and can complete a key. A pinned whole key is the case where nothing is left to order.
2. **Rows that tie are the same row.** If every result column depends only on ordered and pinned columns, it does not matter which of the tied rows is given.

**Recommendation:** build rule 1 and rule 2 of B first, on top of `unique-order`. They are small. Then `in` of a list, then `min` and `max`, then `in` of a subquery.

**The strongest argument against A:** a scan is always right, and three days of features show that most faults come from a second path to the same rows. The answer is that a set of points is not a second path in the order: it reads the rows that the scan of the same key reads, less some, in the same order. A union for `or` would be a second path, which is why it is left out.

**Three things in the brief that the evidence does not support:**

- **`min` and `max` of a column cannot meet a `-0.0`.** No column of s4ql holds one ([negative zero](wdoed-negative-zero-2026-12-25.md)) [D], and a bound one is stored as `0.0` (`internal/core/cache.go:163`) [C]. A plain column read back gives `0.0` [M]. Only a computed argument can show the sign, and it has no index.
- **None of the 132 refused `limit`s is on an aggregate without `group by`.** The three cases of the gaps study are the pinned key (15), the constant list (10), and the ordered column alone (7) [M]. One other statement of the sample has the form [M].
- **A unique index over NULL is safe where the columns are pinned by `=`.** `=` is never true of NULL. NULL is a danger only for a column that is *ordered*.

## What decides the access today

- The rule: "A statement reads by the access that the engine's fixed rules choose from its `where`, its `group by`, its `order by`, and whether it has a `limit`", and "a row that the access does not read is not evaluated" (`docs/roadmap.md:51`) [D].
- No statistics, "so the choice is the same on every instance and for every state of the rows" (`internal/engine/access.go:11-18`) [C]. The todo says it with one more word: "from its text, the schema, **and its arguments**" (`docs/todo/limit-order.md:76`) [D].
- **So the project's rule is: text, schema, and arguments, never the number of rows.** One narrow exception exists: a comparison with NULL and an `exists` that finds nothing give the access `none` (`access.go:301`), and that value can come from a subquery, which is data [C]. The comment at line 14 is therefore not strictly true. The exception is harmless, since `none` reads nothing.
- Constants and subqueries are computed before the access is chosen (`operator.go:2809`, `subquery.go:951`) [C], so the values of a list and of a set are known in time.

## A1. `x in (list)`

### The rule for a set of points

1. **Which `in` serves.** One of `where`, joined by `and` at the top, whose tested side is a plain column, and whose every element is computed once: no column, no `randomblob`, no correlated subquery. One element with a column makes the whole `in` a filter, as today. `not in` never serves. The `in` also stays a filter on each row that is read, as every condition that serves does.
2. **The points** are the distinct values of the list without NULL, compared as the column compares them. `0.0` and `-0.0` are one point. If none is left, the access is `none`, as for `x = null`.
3. **The order of the points is the order of the key:** ascending where the key holds the column ascending, descending where it holds it descending, and reversed as a whole for a scan backward. The order of the list in the text decides nothing.
4. **At most one `in` serves an access.** The columns of the key before it are pinned by `=` or `is null`. After it, further `=` pins and then one range apply within each point, as they do after an `=`. A second `in` is a filter. The product of two lists would need a bound, and no statement of the sample needs it [I].
5. **Several columns.** `a = ? and b in (...)` over a key `(a, b)` gives points. `(a, b) in (...)` stays refused: the message already names the `or` to write [M], which scans; see [A3](#a3-or).

### Which candidate wins

Rules 1 and 2 of `chooseAccess` (`access.go:239-292`) stay. Then:

- **2b, new.** If `=` and one `in` of a *list* together hold the whole primary key, read those points. Each is one row at most.
- **Rule 3** counts the column of the `in` as a pinned column. Between two candidates that pin as many, one that needs no `in` wins. The rest of the rule is unchanged.

2b is needed because of `where id in (?, ?) and org = ?` with an index on `org`. Both pin one column, and without 2b the index would win and read every row of the organisation [I]. For a subquery 2b does not hold, since its set can be large and the text does not say so.

With `order by` and `limit`, an `in` that pins more wins over an index that delivers the order, exactly as `=` does today. That can be slower than today for a feed such as `where feed in (...) order by created desc limit 50`. No statement of the sample has `in` of a list with both clauses [M]. The rule should not differ from the one for `=` without evidence.

### No bound on the length of the list

A bound is not needed for a right answer, and a bound on a subquery would be a plan that depends on data. On the pinned SQLite with 200,000 rows, `without rowid`, best of one run on a loaded machine, CPU time [M]:

| Read | CPU |
| --- | --- |
| scan of 200,000 rows | 12 to 15 ms |
| 1,000 points | 0.9 ms |
| 32,766 points, the longest list of parameters | 24 ms |
| 200,000 points, every row | 78 ms |

A point costs about as much as reading six to twelve rows. The worst case is a list much longer than a small table, and it costs tens of milliseconds in SQLite and some multiple of that through Go [I]. **If a bound is wanted later, it must count the elements in the text,** duplicates and NULLs included, so that `?, ?, ?` has one plan whatever is bound.

### The three risks that `in-list.md` names

`docs/todo/in-list.md:68` lists what stood in the way [D].

- **The promised order of rows.** The points are visited in the order of the key, so the rows come as from a range scan of the key with gaps. A key therefore delivers an `order by` for points exactly where it delivers it for a scan that bounds that column. **The trap is that a column of an `in` is not pinned.** `delivers` (`access.go:137`) takes pinned columns out of the key and out of the `order by`. With `g in (1, 2) order by k` and a key `(g, k)`, treating `g` as pinned gives the rows of 1 and then those of 2, unsorted. So the points need a field of their own in `access`, beside `equal` and never in it: `len(a.equal)` is read as "this many columns are fixed" also in `total.go:282-301`, `join.go:547` and `1094`, and `distinct.go` [C].
- **An update that meets a row twice.** It cannot. A row has one value in the column, so it belongs to one point, and the points are distinct. `changeRows` also collects every key in a set before it changes a row (`operator.go:2180-2198`) [C]. `changeOrder` (`operator.go:2296`) replays the order of the index that the access reads by, which is the order of the points, so it needs no change [C].
- **The row whose error comes first.** It is the first in the order of the key, as for a range. Rows outside the points are not evaluated, by the rule at `roadmap.md:51`. So `where 10 / n > 1 and k in (1, 2)` no longer fails for a third row with `n` of 0. Errors only disappear for rows that the `where` leaves out anyway, but the first of several can change, because the key that is read can change. Both are allowed today when an index is created.

### Types and NULL

- Exact types stay. `k in (1, 1.0)` is refused before any value is computed [M].
- `k in (1, null, 1)` runs today [M] and gives the row of 1. SQLite gives the same with an index [M].
- The length check of text and blob elements comes with the constants, before the access, and stays there.

### How it reads

- **One cache scan for each point,** with the point appended to `Equal`, as `scanIndex` already does for the prefixes of a reversed key (`internal/core/index.go`, `IndexScan.prefix`) [C]. The statement text is the same for each, so it is prepared once. No change in `internal/core` is needed for a list [I].
- For groups, `ReverseFrom` and `ReverseTo` reverse part of a key. The points turn round if their column lies in it.
- A `sorted` access needs one sort over all points, where today the cache sorts one scan. **This is the one real piece of work:** either the cache's statement gets the condition `x in (?, ...)` for a sorted scan, whose order the sort decides anyway, or the engine's read spool sorts. The first keeps `rows_read` and the tie order as they are.

### Where it applies

- One table, and the first table of a join, since both use `chooseAccess` on conditions of that table alone.
- **Not the lookup of a later table in a join** in the first step. `join.go:535` calls the same `chooseAccess` and then refuses a join where nothing is pinned [C]. An `in` that slipped in there would turn a refusal into a cross product with points.
- A subquery, an arm of a compound, and a merged body get it for nothing. In a correlated subquery, `u.k in (t.a, t.b)` has the outer columns as `?`, so it serves too.
- `body-joins`: a merged body is a table of the join, so the rule above covers it. A held body has no key and is untouched.

## A2. `min(x)` and `max(x)`

**The rule.** A `select` without `group by`, from one table, whose only aggregate is `min(c)` or `max(c)` of a plain column, chooses its access as if it had `order by c limit 1`. If the winner delivers that order **and every condition of the `where` is served by the access itself**, the engine reads one row. Otherwise it reads what it reads today, forward.

- **"Served by the access itself"** means: each condition is one of the `=` or `is null` pins of the leading columns, or a bound on `c` that the access uses. With any other condition the engine would have to step over rows and test them, and an error of a row could appear or vanish. That is a later step, if ever: 8 statements in 5 apps have another condition [M].
- **Direction.** The row is at the end of the range that has the smallest or the largest value. In a key that holds `c` descending, `max` reads forward and `min` backward.
- **NULL, the trap.** NULL sorts first, so the first row of the range is NULL as long as one exists, and `min` must skip them all in one step. The cache refuses NULL as a bound (`index.go`, `checkScan`) [C]. The existing bound works with the least value of the type instead: the smallest integer, `-math.MaxFloat64`, `''`, `x''`, inclusive. No infinity can be stored (`cache.go:956`) [C]. `max` needs no bound: it meets a NULL only where every value is NULL, and then NULL is the answer.
- **The empty range** gives NULL, in one row, as today.
- **Which of equal values** is kept shows nowhere, since equal values of a column are the same bytes. So "reads forward" and "keeps the first" hold trivially. A **computed** argument, such as `min(x * 0.0)`, must keep the scan.
- **What can change:** no error can, because a plain column cannot fail, and no condition is evaluated on a row that the access would not have read. `statement.rows_read` becomes 0 or 1.
- **An expression around it** works: `coalesce(max(position), 0) + 1` is computed after the aggregate.
- **SQLite does the same** for one `min` or `max`, and scans for `min(n), max(n)` together [M]. No statement of the sample has two [M], so two keep the scan.
- **The largest gain is in a correlated subquery,** `(select max(ts) from m where m.room = r.id)`, which runs once for each row [I].

Counts [M]: 7 statements in 5 apps without a `where`, and 6 in 4 apps with `=` on the leading columns of a key that then holds `c`. Eleven of the 13 run today. Three more without a `where`, and 7 with `=`, have no index that serves.

## A3. `or`

Today an `or` serves nothing (`roadmap.md:120`), and `a = ? or a = ?` scans [D]. Constants inside an `or` are computed only when a row reaches them, so that one side can guard the next (`docs/todo/or.md`, step 1) [D].

- **One column, `a = ? or a = ?`.** It could be read as `a in (?, ?)`. **The trap is the guard:** `k = 1 or k = 1 / ?` does not fail today where every row passes the first side, and the values must be known before the access. So it may serve only where every value is a literal or a parameter, which cannot fail. No statement of the sample has the form [M].
- **One key of several columns, `(a = ? and b = ?) or (a = ? and b = ?)`.** This is what the refusal of a row value tells the caller to write. If every side pins the whole of the same key and holds nothing else, the sides are points of that key: sorted, distinct, in key order. It needs nothing beyond A1 but points of several columns. No statement of the sample has it [M].
- **Two columns, `a = ? or b = ?`.** The points lie in two keys, so a row that satisfies both sides is found twice, and the two reads share no order. The form that keeps today's rules is in [or-2026-12-22.md](or-2026-12-22.md), section 4: collect the primary keys of every side, remove duplicates, and read the rows in primary-key order, testing the whole `where` once for each. An update then follows the order of the primary key, as it does for a scan. A side without an index turns the whole statement back into a scan.

**Recommendation: build none of them now.** Two statements in 2 apps have a key on each side, and one of the two is refused for something else [M]. `statement.ors` beside `full_scan` already shows who needs it [D]. Until then `in` is the form to write for one column, and the message for `(a, b) in (...)` can stay.

## A4. `like` with a prefix

- **SQLite does not use a plain index for it.** `s like 'abc%'` is a scan on a binary index, also for `'12%'`, which has no letter. With `pragma case_sensitive_like = on`, and for `glob`, it is a range [M]. So a range here would go beyond SQLite, with only the rows as an oracle.
- **The plain range is wrong.** `'ABC'` matches `'abc%'` and is outside `s >= 'abc' and s < 'abd'`. The least range that holds every match goes from the prefix in capitals to after the prefix in small letters. For data in small letters that is a large part of the table, since every text that starts with a smaller small letter is inside it. A tight read needs one range for each case of the first letters, `2^n` of them, on the machinery of A1.
- **What an exact version needs** [I]: only a TEXT column, since `like` reads a number as its digits; only ASCII letters in two cases; the prefix ends at the first `%`, `_`, escape, or NUL in the pattern; and the upper bound is the next *code point* and not the next byte, since the cache refuses text that is not UTF-8 (`cache.go:962`) [C].
- **A `?` as the pattern.** The bounds could follow the argument, as the tightest of two bounds does today, but then `'%x'` reads the whole index and not the table, which is slower than now. The text cannot tell.

**Recommendation: do not build it.** No statement has a literal prefix on a key, and 6 in 2 apps have a `?` [M]. The range has a message in the roadmap already (`roadmap.md:129`), and is exact where the caller knows the case. That is "one supported form and a refusal that names the rewrite", except that `like` is not refused, only slow. A page for agents should show it.

## A5. `x in (select ...)`

The rule is that of a list, with the values of the set in place of the elements, and these differences:

- **The number of values is data, and must decide nothing.** The set serves if the text says so, for one value or a million. The worst case is a set that holds every key: about six times the CPU of a scan by the measurement above [M]. That is the price of a fixed plan. It is the case for keeping 2b to lists.
- **The values are not in order.** `core.ValueSet` keeps a Go map and then a temporary database (`internal/core/valueset.go`) [C]. It needs an iterator in the order of the column, forward and backward.
- **The trap: the set folds a real that is whole into an integer** (`setValueOf`, `valueset.go:58-68`) [C]. That is right for "is it in the set", but a value read back for a REAL column is then an INTEGER, which `checkValue` refuses. The iterator must turn it back into the type of the column.
- An `in` inside an `or`, and a correlated one, have no set before the rows, so they stay filters.
- A write that reads its own table in the set is safe: the set is read whole before the rows, and the subquery makes the update collect its keys first (`operator.go:2297`) [C].

## A6. What the roadmap must say, as proposals

> **A set of points.** `x in (...)` of a list or of a subquery serves the access where `x` is a column, `and` joins it at the top of the `where`, and no element is computed for each row. The engine takes the distinct values that are not NULL and looks each up in the key once, in the order in which the key holds them, whatever the order of the text. So the rows come as from a scan of that key that leaves the others out, forward or backward by the same rules, and an `order by`, a group, an `update`, and the first error follow that order. One `in` serves an access, after the columns that `=` pins, and it counts as a pinned column where the engine chooses. It pins no column for an `order by`. The length of the list and the number of values never change the choice. The lookup of a later table in a join takes no `in`.

> **One `min` or `max` of a column,** as the only aggregate of a `select` from one table without `group by`, reads one row, at the end of a key, where the key delivers `order by` that column and the access alone decides the whole `where`. `min` skips NULL. Otherwise the rows are read forward, as for every aggregate.

Lines 139, 142, and 318 of the roadmap, and step 1 and step 4 of `docs/todo/in-list.md`, say that `in` serves no access. They change with it.

**Telemetry.** `statement.access` keeps its words. **New: `statement.points`,** the number of lookups. Without it, a list of 30,000 keys that finds nothing has `rows_read` 0 and looks free.

## A7. The checks

- **`stmttest.ChosenAccess`** (`rule.go:1814`) leaves an `in` out of its terms (`accessTerms`, `rule.go:1721`) [C]. `Access` gets the sorted distinct values and the place of their column in the key, and `Same`, `String`, `AccessRange`, and `AccessText` learn them. The model must sort and remove duplicates with SQLite's order and not with the engine's code. A subquery comes as in the other models: the caller lets SQLite compute the values and gives them as a list.
- **The guard of errors.** `pair.accessRange` tells which rows an error may come from. For points it is `column in (...)`, and it is what finds a point too many or too few.
- **The old scan as a second oracle.** `path` (`access.go:446`) forces an access already, and `pathFull` is the scan. Each statement runs by both. The rows must be the same multiset, and the same list under an `order by` that ties nothing. An error on one path only is accepted where a row outside the points fails, and counted under a name of its own.
- **Rows read, pinned** in `TestEngine_rowsRead` (`access_test.go:433`): 3 for `id in` of three keys; 3 with a duplicate and a NULL added; 0 for `in (null)`; the rows of two groups for `g in (5, 6)`; 1 for `max(id)`; 1 for `min(n)` over 1,000 NULLs; 1 for `max(ts)` with `room = ?`.
- **A profile of its own,** `keysets`. It varies the length of the list, duplicates, NULL, both zeros, elements with a column, the place of the `in` in the key, a second `in`, descending keys, `order by` with and without `limit`, groups, updates of the tested column, and `min` and `max` over columns with many NULLs. Slots 40, 42, and 43 are taken by branches in flight and `aggregate-forward` reserves 38 and 41 to 50 [C], so the lead assigns one.

| Planted bug | What finds it |
| --- | --- |
| `pointsAsWritten`: points in the order of the text | order under `order by`, first error of an update |
| `pointsTwice`: duplicates kept | a row given twice |
| `pointsPin`: the column counts as pinned for `order by` | rows unsorted |
| `pointsForward`: a backward scan, or a descending key, turns each point but not their order | order under `desc` |
| `pointsNull`: a NULL finds the rows of NULL | rows too many |
| `pointsPerRow`: an element with a column serves, with the value of the first row | rows lost |
| `pointsLast`: the last point is left out | rows lost |
| `pointsReal`: a whole real of a set is looked up as an integer | an error, or rows lost |
| `extremumNull`: `min` gives the first row, NULL | NULL for a value |
| `extremumEnd`: the wrong end of a descending key | the other extremum |
| `extremumFiltered`: used beside a condition that the access does not serve | a value that the `where` leaves out |

## B1. The rule today, and what `unique-order` changes

- A `limit` needs an `order by` with every column of the primary key of each table (`total.go`, `totalOrder`) [C]. "A `where` that pins the key to one row does not satisfy it, and neither does `limit 0`" (`roadmap.md:909`) [D].
- `unique-order` adds unique sets of which no column takes NULL, and puts the rule into `rowKeys.apart(holds)`, where `holds` says whether a column is ordered [C]. **By itself it lets none of the 132 run** [M]: each statement with a unique set in it has a column that is pinned and not ordered. Its todo lists the pinned column as open [D].
- Already accepted, so nothing to do [M]: groups ordered by all their terms, and a `distinct` ordered by its whole list.

## B2. Rule 1: a pinned column counts as ordered

**Condition.** For each table there is a unique set (the primary key, a `unique` constraint, or a unique index) of which every column is

- *pinned*: `and` joins a condition `c = e` at the top of the `where`, or of the `on` of an inner join, and `e` has one value for the statement: no column, no `randomblob`, no correlated subquery; or
- *ordered*: a term of the `order by`, as a plain column, **and not nullable**.

**Why no two rows tie.** Take two rows that pass the `where` and agree in every term of the `order by`. They agree in the pinned columns, whose value is `e` in both and not NULL, since `=` is not true of NULL. They agree in the ordered columns of the set, which are not NULL either. So they agree in a whole unique set without a NULL, and are one row.

**Traps:**

- `c is null` pins the access and must not pin here: many rows can have NULL in a unique column. The function `pinOf` (`access.go:346`) gives both, so the rule needs one of its own.
- `c in (?, ?)` and a condition inside an `or` pin nothing. A list of one element could, and no statement needs it.
- In a left join, a condition of `on` removes no row of the left table, so it pins nothing there.
- A set that is nullable is in `tableKeys.nullable` on `unique-order` and does not count there [C]. Here it counts if each of its nullable columns is pinned.

**It covers** `where id = ? limit 1`, and also `where path = ? and session_id = ? order by version desc, created_at desc limit 1` with `unique (path, session_id, version)`, which is the commoner shape of "the latest one".

**Later, not now:** an equality between two tables, `b.k = a.x`, decides `b` once `a` is decided. Three of the 132 need it, and each is refused for something else too [M]. The same step would let a one-to-one join under a `limit` leave out the second key.

## B3. Rule 2: tied rows give the same result row

**Condition.** The `select` reads tables and not a streamed or held body; and every result column is computed from ordered columns, pinned columns, and values without a column, without `randomblob` and without a correlated subquery that names another column.

**Why the answer is decided.** Rows that tie agree in every value that the list reads, bit for bit: equal values of one type in a column of s4ql are the same bytes, since no column holds `-0.0`, and text compares by its bytes. So their result rows are equal. The number of rows is the smaller of the count and the limit.

- **With an empty list of columns** it is `select 1 from t where … limit 1`, the usual test for existence: 9 statements in 3 apps [M].
- **With the ordered column alone** it is `select created from t order by created desc limit 1`: 7 in 3 apps [M].
- **The trap is the error and not the row.** The `limit` stops at the first row that passes, so which rows are evaluated depends on the direction. In `select 1 from t where 10 / n > 2 limit 1` one direction can give a row and the other a division by zero. `aggregate-forward` reads every level of a `select` with a `limit` forward [C], and that is needed here: this rule must land after it.
- **Bodies are left out** because a computed real in one can be `-0.0`, which ties with `0.0` and is not the same bits.
- `returning`, `row_number()`, and a `limit` in `in (select …)` ask a different question, which rows, and not which values. For `in` the values are the question, so rule 2 holds there as well. For `row_number()` only rule 1 holds.

## B4. The other cases

| Case | Of the 132 | Verdict |
| --- | --- | --- |
| `limit` inside `exists` | 2 in 2 apps | Accept. A `limit` above 0 cannot change whether a row exists. Refused today [M], although a `distinct` there is let through (`total.go`) [C]. Neither of the two runs then, for other reasons |
| An aggregate without `group by` | 0 | Accept, since it is one row whatever is read. The statement pass refuses it, `LIMIT with an aggregate`, without advice [M], so the change is there and not in `totalOrder`. `limit 0` must give no row and compute nothing |
| `limit 0` | 0 | Leave refused. It is decided, and nobody writes it |
| `where n is not null order by n`, `n` unique; a group with a pinned term | 0 | Leave them |
| One value of a scalar subquery, `(select … limit 1)` | in the counts above | Both rules, by the same function |

## B5. What the 132 become

By my classifier over the statements, the adapted schemas, and the unique indexes of the apps [M]:

| | Statements/apps | Run as written after the change |
| --- | --- | --- |
| Rule 1, whole key pinned | 15/5 | 14/4 |
| Rule 1, key pinned in part and ordered in part | 6/4 | 3/2 |
| Rule 2, no column in the list | 9/3 | 9/3 |
| Rule 2, ordered columns alone | 7/3 | 7/3 |
| Rule 2, pinned columns alone | 1/1 | 1/1 |
| Inside `exists` | 2/2 | 0 |
| **Decided by the text** | **40/12** | **34/9** |
| Select list put together at run time, so unknown | 10/4 | |
| Order that can tie | 45/12 | stays refused |
| No order | 22/8 | stays refused |
| With `offset`, 7; other forms, such as `rowid`, 8 | 15 | stays refused |

The gaps study counted 32. The difference is the partly ordered key, the pinned list, and `exists`; its 10 constant lists are my 9 and one of the two in `exists`. I checked the list by eye.

**The 67 without an order or with one that can tie are what the rule was made for,** so the trial's question is unchanged.

## B6. The checks

- **The model.** `stmttest.OrderRule` states both rules in its own words, from the columns and the indexes that SQLite lists, and judges every statement that runs and every one that is refused.
- **The answer.** Every `limit` that is accepted by the new rules runs forward and backward through `path.direction`, and by each index that can serve, and must give the same rows in the same order. The check of `aggregate-forward` runs every select again in each direction [C] and does the first half. Errors are compared for the forward direction alone.
- **Against SQLite** the rows compare exactly, as under every `limit`.
- **Generated:** unique sets with and without a nullable column; each column pinned, ordered, tested with `is null`, in an `in`, in an `or`, or left out; rows with NULL in several of them; many rows with equal values.

| Planted bug | What finds it |
| --- | --- |
| `pinnedByNull`: `is null` counts as pinned | another row in the other direction |
| `pinnedInOr`, `pinnedByList`: an `=` inside an `or`, or `in (?, ?)`, counts | the same |
| `pinnedNullable`: a nullable *ordered* column counts | the same, with NULLs |
| `pinnedPart`: one column of the set is enough | the same |
| `pinnedOuter`: the `on` of a left join pins the left table | the same |
| `listedOther`: rule 2 ignores a column inside an expression | another value |
| `limitDrawn`: a `limit` by rule 2 reads in the drawn direction | an error on one run only |

## B7. What the roadmap must say

Proposals, in place of the sentence at line 909 that a pinned key does not satisfy the rule:

> A column that the `where` compares with `=` to one value for the statement counts as if the `order by` named it, also where it takes NULL. So `where id = ? limit 1` needs no `order by`, and `where a = ? order by b limit 10` is total with a unique `(a, b)` whose `b` is `not null`. `is null`, `in`, and a condition inside an `or` do not count.

> A `limit` also runs where tied rows cannot be told apart: where every result column depends only on the columns of the `order by` and on such pinned columns. `select 1 from t where g = ? limit 1` and `select n from t order by n limit 1` run. This does not hold over a body that is not merged. A `limit` inside `exists` needs no order, and neither does one on an aggregate without `group by`.

The refusal should then name the shorter fix where a column is pinned: today `where a = 1 order by b limit 1` with the key `(a, b)` is told to add `a` [M], which is right but no longer needed.

**For the product owner.** The agreed rule was "a `limit` is refused unless its `order by` leaves no two rows tied". Rule 1 keeps its sense: no two rows tie. **Rule 2 does not keep its letter:** rows do tie, and only the answer is the same. It serves the reason that was given, the same rows on every run. The lead should say so when telling him.

## Steps for builders

1. **B, rules 1 and 2, `exists`, and the aggregate.** After `unique-order` *and* `aggregate-forward` are merged: it extends `apart(holds)` and `beside` of the first, and needs the forward read and the check of the second. `body-joins` also changes what tells the rows of a body apart, so land after it or expect a conflict in `total.go`.
2. **A1, `in` of a list.** Independent of 1 in the engine (`access.go`, `operator.go`), and of the three branches but for `stmttest/rule.go`, which `unique-order` and `refusals` edit too. The sorted read is the part to design first. Can run beside 1.
3. **A2, `min` and `max`.** Shares `chooseAccess` with 2 and little else. Start it when 2 has settled the shape of `access`, or give both to one builder in two steps.
4. **A5, `in` of a subquery.** After 2. It changes `internal/core`: an ordered iterator over `ValueSet`. (Step 2 does too, if the cache sorts the points.)
5. **Not now:** `or`, `like`, joins by `in`, the equality between tables in rule 1.

Each of 2 to 4 changes the plan of statements that exist, so counts of reached kinds in other profiles will move. The builder runs the nightly sizes of `TestDifferential` and `TestSimulation` for its own profile and leaves the rest to CI.

## How the statements were counted

A program with sqlglot over `data/rt2-main.json`, `adapted.json`, and `schema.jsonl` of the gaps study, runtime statements only, in the rewritten text where there is one. "Stops scanning" means that no key had a pinned or bounded leading column before, and one has with the `in`. I also counted 6 statements in 4 apps with a list, and 2 in 1 with a subquery, that had an access and get a narrower one. Of the 44 with a list, 41 run on `main` as written or rewritten; of the 12 with a subquery, 6. The gaps study has 40 and 9: it looked at the outermost statement alone, and I looked at every `select` in it. Refusals marked [M] were run on the gaps study's build of `main` (70ce72e9).

## What could not be settled

- The cost of a point through Go and cgo. Only SQLite's own was measured, on a machine with a load of 80 to 100.
- Whether the read spool or the cache should sort points. It needs a try in code.
- Whether real feeds use `in`, `order by`, and `limit` together. Query builders, which the sample misses, write that form.
- The 10 statements whose select list is built at run time.
