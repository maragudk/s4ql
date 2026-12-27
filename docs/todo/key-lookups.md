# Key lookups and limits decided by the text

The design is in [key-lookups-2026-12-25.md](../research/key-lookups-2026-12-25.md). The rules of what is built are under [Order of rows and expressions](../roadmap.md#order-of-rows-and-expressions) in the roadmap.

## Agreed, not built: a `limit` runs where tied rows cannot be told apart

Markus on 2026-12-25, asked whether a `limit` should also run where rows can tie but every tied row gives the same result row: "yes". The rule agreed as a trial was that a `limit` is refused unless its `order by` leaves no two rows tied; its purpose, the same answer on every run, is kept.

- **Rule 1, the lead's detail:** no two rows tie where the `where` pins columns by `=` and the `order by` holds the rest of a primary key or of a unique set without NULLs.
- **Rule 2, agreed above:** a `limit` runs where every result column depends only on the columns of the `order by` and on pinned columns, such as `select 1 from t where g = ? limit 1` and `select n from t order by n limit 1`. Not over a body that is not merged, since a computed real can be `-0.0`.
- A `limit` inside `exists` needs no order.
- **Check:** every such statement gives the same answer, bit for bit, with its rows read in both directions.
- **Measured:** 40 of 132 refused `limit` statements of real applications are decided this way, 17 of them by rule 2.
- **Ready to build:** the two pieces of work that it waited for, [orders by a unique set](schema.md#orders-by-a-unique-set) and [aggregates that read forward](aggregates.md#read-forward-at-every-level-2026-12-25), are merged.
- **To settle before rule 2 is built:** SQLite keeps `-0.0` in a `real` column, so a stored column can hold both zeros, which tie and differ in their bits. Rule 2 then holds for a `real` column only if the engine shows that it cannot be told apart, or leaves `real` columns out.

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
