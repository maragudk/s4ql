# Key lookups and limits decided by the text

The design is in [key-lookups-2026-12-25.md](../research/key-lookups-2026-12-25.md). The rules of what is built are under [Order of rows and expressions](../roadmap.md#order-of-rows-and-expressions) in the roadmap.

## A `limit` runs where tied rows cannot be told apart

Built on 2026-12-28 on branch `limit-text`, in the engine (`internal/engine/pins.go`). Agreed with Markus on 2026-12-25, asked whether a `limit` should also run where rows can tie but every tied row gives the same result row: "yes". The rule agreed as a trial was that a `limit` is refused unless its `order by` leaves no two rows tied; its purpose, the same answer on every run, is kept.

```sql
select * from items where org = ? order by id limit 10;        -- the key is (org, id)
select name from users where email = ? limit 1;                -- email is unique, and may take null
select 1 from items where org = ? and state = 'new' limit 1;
select n from items order by n desc limit 1;
```

- **Rule 1:** a column that a condition pins counts as if the `order by` had it. So no two rows tie where the pins and the `order by` hold a primary key or a unique set together.
- **Rule 2:** a `limit` runs where every result column is the same in all rows that tie.
- **A `limit` inside `exists` needs no order.**
- **A column of the statement around a correlated subquery is one value for the run of the subquery,** as a parameter is: a condition can pin with it, by rule 1, and a subquery that shows it shows the same in every row, by rule 2. So `select k from q where g < (select q.w from p limit 1)` runs. Until 2026-12-28 the engine refused it: the plan of such a scalar subquery reads the key of `p` in place of `q.w`, and the rule judged that column. The nightly's sizes found it, in two sequences of older profiles, and `limittext` draws it since then.

### Decisions

- **A pin is `=` between a column and a value that is one for the run of the statement:** a literal, a parameter, an expression without a column and without `randomblob`, a scalar subquery that is not correlated, and, inside a correlated subquery, a column of the statement around it. It stands alone or is joined by `and`. The types are exact and text compares by its bytes, so every row that passes has that value there, for every type but `real`, where it has one that is equal to it.
- **What pins nothing:** `is null`, since several rows can have `null` in a unique column; `in`, also of a list with one element, since the length of a list decides nothing in s4ql; a side of an `or`, also where every side has the same `=`; two bounds that leave one value; `=` between two columns, or with an expression on the column.
- **A pinned column of a unique set may take `null`,** since `=` leaves no row with `null` there. One that only the `order by` has may not. So `where a = ? and b = ?` pins `unique (a, b)` with both nullable, and `where a = ? order by b` does only with `b` not null.
- **Joins:** both rules, for each table. The `on` of an inner join pins as the `where` does. The `on` of a left join pins nothing, as it leaves out no row of the left table and gives rows of `null` for the right one. A `=` in the `where` on a column of the right table pins it.
- **Rule 2 and `real`:** `0.0` and `-0.0` are equal and both are stored, so a `real` of the `order by` or one that a condition pins is not fixed, also inside an expression. It is where the rows of its table are told apart by rule 1.
- **Rule 2 by table:** in a join, a result column is also fixed where the pins and the order tell the rows of its own table apart. So `select u.name from posts as p join users as u on u.id = p.user_id where u.id = ? limit 1` runs, whichever of the posts it reads.
- **`distinct`:** rule 1 for each table that the list reads, and rule 2, over tables. A pinned column needs no place in the list. Where the statement needs either rule, a listed `real` has to be of a table whose rows are told apart: of the equal rows `0.0` and `-0.0` a `distinct` gives the first that it reads, so another index could show the other. `select distinct r, h from t where h = 1 order by r limit 1` was refused for it until 2026-12-29. It runs now, as `order by r, h` always did: the order of its rows is total, and [which zero stands for a row](row-order.md) is decided apart.
- **Windows:** rule 1, for the `limit` and for the order of a `row_number()`: `row_number() over (order by d, k)` runs under `where g = ?` with the key `(g, d, k)`. Not rule 2, since the numbers and the count are not columns that the order decides.
- **Bodies:** rule 1, with the pins of the `where` of the `select` that has the `limit`, on the columns that the body shows. A body whose rows only their own values tell apart, of a `distinct`, a `group by`, a `union`, or a `union all`, takes no pin where one of these values can be a `real`, for the same reason: the equal rows of a `union all` can hold both zeros.
- **Which of the tied rows is read can still decide whether the statement fails,** as `select 1 from t where 10 / a > 1 limit 1` shows. Every query with a `limit` reads forward, so it fails on every run or on none.
- **An `insert ... select` with an `on conflict`** decides by its order as before: pins do not count there.
- **The event names only the unique indexes that the statement cannot lose,** in `statement.order.unique`. Where the order has a unique set and the list would do without it, no index is named. A body that shows one unique set without `null` needs its index also where a pinned one that takes `null` tells the rows apart.
- **The messages of the refusals did not change.**

### Access

Nothing was built for it, and nothing was needed for the common forms. The choice of an access already leaves pinned columns out of the `order by`, so an index or a key that starts with the pinned columns and goes on with the order delivers it, and the scan stops at the `limit`: `where g = ? order by d desc, k desc limit 2` with the key `(g, d, k)` reads two rows, and `where h = ? limit 1` with an index on `h` reads one. `TestEngine_limitDecidedByText` pins the rows read of such statements.

- **A `limit` under rule 2 with no index on its order** reads the range of its access and sorts it, as any `order by` does.

### Known differences

None in the rows. A `distinct`, a `group by`, or a `union all` over a stored `real` with both zeros shows one of them by the order in which its rows are read, which is older than this and holds without a `limit` too ([sqlite-pin.md](sqlite-pin.md)); no statement that the two rules let run adds to it. Each statement that is refused here and runs in SQLite is one entry of the catalogue, `limit-that-can-tie`.

### Refused, and open

- **Equal columns of a join do not pin each other.** In `select p.title, u.name from posts as p join users as u on u.id = p.user_id order by p.id limit 10`, the key `p.id` decides the row of `p`, that row decides `p.user_id`, and `=` in the `on` decides the row of `u`. The proof is short and follows from the text and the schema: a table whose key or unique set is compared by `=` with columns of tables that are told apart is told apart too. It is neither of the two agreed rules, so it is refused, and `, u.id` makes it run. It is the shape that the most statements would gain from.
- **`group by`** with a pinned term that the `order by` leaves out: `where g = ? group by g, d order by d limit 5`.
- **A compound,** where each arm pins the same column to the same value. No proof covers two arms.
- **Pins inside a body** do not count outside it: `select ... from (select d, k, t from p where g = 1) order by d, k limit 2`.
- **Rule 2 over a body** or beside a window function. A body that is merged could have it: its columns are those of its table, and which bodies merge is a choice of the engine that no refusal should depend on.
- **A pin on a unique set with `null` over a body that shows no other set:** `select t from (select e, t from p) where e = 'x' limit 1`.
- **An alias of an expression in the `order by`:** `select lower(s) as l from t order by l limit 1`. Tied rows show the same text, unless the expression is a `real`, whose type is not known from the text everywhere.
- **`is ?` and `in (?)`** as pins, by the decision above.

## `in` of a list

Built on 2026-12-25 on branch `in-lookups`, in the engine and the core.

```sql
select * from posts where id in (?, ?, 3);
select * from items where org = ? and id in (?, ?) order by id desc limit 10;
update jobs set state = 'done' where id in (?, ?);
```

A set of points is one scan of one key with gaps. The access holds the values in `access.points`, apart from the columns that `=` pins in `access.equal`, because many places read the length of that one as the number of columns that have one value. `access.scans` gives one `core.IndexScan` for each point, in the order of the key.

### Decisions

- **The three risks that the first step of [IN of a list](in-list.md) named.** The promised order holds, because the points come in the order of the key or its reverse, and because `delivers` does not take the column of an IN for a pinned one. An update meets no row twice, because a row has one value in the column, the points are distinct, and `changeRows` collects the keys in a set before it changes a row. The row whose error comes first is the first in the order of the key that is read, as for a range.
- **The IN stays a filter** on each row that is read, as every condition that serves does. For a list that is computed once, `condition.in` searches the sorted values, so a list of 32,766 values does not cost its length for each row.
- **A list of NULL alone** gives an access with no point, which reads no row. It is the same kind of access as for any other list, so the plan does not depend on the values. The study proposed the access `none`.
- **`=` and `is null` on a column win over an IN on it,** wherever they stand in the text. Of two INs on one column the first serves, as of two `=`: in a join that is the one in `where`, also where `on` comes first in the text. A range on the column of the IN stays a filter.
- **`=` and one IN that hold the whole primary key win over every index.** Otherwise the column of the IN counts as pinned, and of two keys that pin as many, the one without an IN wins, before the order and the range are looked at.
- **A sort by the storage** reads the points in one scan, `x in (...)` in the SQL of the cache, with the list padded to a power of two so that the scans of one transaction share few texts in the statement cache of the core. Above 16,384 distinct values it reads the range from the least to the greatest and leaves out the other rows in Go. So a long list has no limit of its own. The access and the rows are the same on both sides of that number, and only the rows read differ, which is the one place where the length of a list shows. To look all of them up, the sort would have to be made over several statements.
- **The first table of a join** uses its points. The lookup of a later table takes no IN, and tests it on each pair.
- **The event** has `statement.in.lookups`, the number of values that the access looks up. It is there exactly where an IN serves, 0 for a list of NULL alone. With `statement.rows_read` it tells a long list from a value with many rows, and its absence beside `full_scan` finds an IN that serves nothing. `statement.access` keeps its words, because a set of points is a scan of the same key.

### Known differences

None in the rows, in their promised order, or in the changes of a write. As with every access, a row that the IN leaves out is no longer evaluated, so `select k from t where 10 / n > 1 and k in (1, 2)` does not fail for a third row whose `n` is 0. SQLite gives `null` for that division and the same rows.

### What is refused

Nothing new. An IN that serves no access still runs as a filter. The refusals of IN are in [in-list.md](in-list.md); `(a, b) in (...)` is refused, and `a = 1 and b = 2 or ...` in its place reads the whole table. One statement for each value of `a`, `a = ? and b in (...)`, reads by the key.

### Open

- **IN of a subquery** as lookups by its values. The study says how: the set is sorted, and rule "the whole primary key wins" does not hold for it, since the text does not say how many values it has.
- **`or`, `like 'abc%'`, `min`, and `max`** by a key, as the study says.
- **The product of two INs** on two columns of one key. One serves, and the other filters the rows of its range. No statement of the study's sample needs more.
- **An `order by` with a `limit` beside an IN on an index.** Pins are compared before the order, as for `=`, and the study found no reason in the sample to differ. So `where feed in (...) order by created desc limit 50` reads every row of the feeds and sorts them, also with an index on `created`, exactly as `feed = ?` does with an index on `feed` alone. By the primary key the two differ: with an index on `state`, `where state = ? order by id limit 5` stops after 5 rows, and `where state in ('new', 'done') order by id limit 5` reads every row of the two states and sorts them. Before lookups it read by `id` and stopped early, so it read 5 rows of 400 where it now reads 400, in the review's table with only those states. The other way round, a state that few rows have is now found at once, where the scan by `id` read the whole table. Neither the text nor the schema says which holds. Both could be had by one scan for each value, merged in the order of the rest of the key, which stops after 5 rows of each.
