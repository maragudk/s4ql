Date: 2026-12-28. s4ql at 8ac7937a (`main`), SQLite 3.55.0 as pinned. Asked by the lead after Markus called the zeros "such an odd one" and asked what other engines do. **What do other engines do about `0.0` and `-0.0`, which compare as equal and are different values, where one of them has to stand for both: in `min`, `max`, `distinct`, `group by`, `union`, and as a key?**

This builds on [wdoed-negative-zero-2026-12-25.md](wdoed-negative-zero-2026-12-25.md) (made with SQLite 3.54.1), [order-dependent-values-2026-12-28.md](order-dependent-values-2026-12-28.md), and [order-inventory-2026-12-28.md](order-inventory-2026-12-28.md), and repeats them only where something changed.

**Marks:** **[M]** run here. **[D]** read in documentation. **[C]** read in source code. **[B]** read in a bug report, a check-in, or a mailing list. **[E]** taken from one of the earlier notes, not checked again. **[I]** inferred. Outside projects were only read. No other database engine was run.

**What ran it.** The shell built from `internal/sqlite/c` with `internal/sqlite/options.h`, so the C code and options of s4ql's binding, but not the binding. Bits were read with the shell's `hex(ieee754_to_blob(x))`, and for bound parameters with `sqlite3_column_double` in a small C program. s4ql was read, not run.

# The two zeros

## Summary

- **A `real` column of SQLite 3.55.0 stores `-0.0` and gives it back,** also in a key and an index [M]. That is new in 3.55.0. The release notes do not mention it.
- **SQLite takes the two for one value everywhere, and shows the first one it visits.** In a `union` it shows that of the last arm [M].
- **No engine was found that fails or warns.** They either have one zero (Oracle, Feldera), drop the sign when they store (BigQuery, MariaDB) or in keys (Spark, Impala), or leave the choice to chance. PostgreSQL's Tom Lane: "This is pure chance."
- **No fixed representative is always SQLite's answer.** For the rows `-0.0, 0.0, -0.0`, no plan tried gives `0.0`. With two columns it is worse: over the rows `(-0.0, 0.0)` and `(0.0, -0.0)`, no *order of the rows* gives `0.0` for both `min(x)` and `min(y)` [M]. So widening the rule from "one of its plans" to "some order of the rows" does not save option 2.
- **There is a place in the text to choose, after all: `x + 0.0`,** which is never `-0.0`. `min(x + 0.0)` and `group by x + 0.0` have one answer in every order, in SQLite and in s4ql.
- **A `-0.0` arises easily.** `x * -1` and Go's `-x` both turn `0.0` into it. SQL's `-x` does not.

**Reading (mine):** option 1, an error by the data, whose message names `+ 0.0`.

## 1. SQLite 3.55.0

### What changed, and a disagreement settled

`docs/todo/sqlite-pin.md:44` and the code are right: a `real` column keeps the sign. `order-dependent-values-2026-12-28.md:212` ("s4ql's columns hold no `-0.0`") is wrong for the pinned version. It took the statement from the note of 2026-12-25, which was true of 3.54.1. Conclusions there that rest on it, such as "only computed reals are concerned", do not hold.

| Check-in | Date | What it says [B] |
| --- | --- | --- |
| [696155ad01](https://github.com/sqlite/sqlite/commit/696155ad01) | 2026-11-02 | "Minor changes to the abs() and round() SQL functions to better deal with negative zeros." |
| [7c7c4efbb1](https://github.com/sqlite/sqlite/commit/7c7c4efbb1) | 2026-11-21 | "Do not convert -0.0 to +0.0 when storing in a REAL column of a table." In 3.55.0 |
| [002a9ab0b6](https://github.com/sqlite/sqlite/commit/002a9ab0b6) | 2026-12-16 | "Only REAL affinity preserves the sign of -0.0. INTEGER and NUMERIC affinity once again store -0.0 as integer 0 so that STRICT INT columns accept -0.0." **After 3.55.0** |

The last one is a fault that the pinned version still has: `insert into i values (1, -0.0)` into a strict `int` column fails with "cannot store REAL value in INT column i.n", and `0.0` is taken [M]. s4ql's exact types should keep it from reaching this [I]. The next move of the pin will meet the change.

In the code, `sqlite3VdbeIntegerAffinity` has the new condition `(ix || !signbit(pMem->u.r))` [C].

**Documentation:** one sentence was found, "A binary-64 can also be 0.0 (and -0.0)" ([floatingpoint](https://sqlite.org/floatingpoint.html)), and nothing about comparison, storage, or which one shows. The [release notes of 3.55.0](https://sqlite.org/releaselog/3_55_0.html) are silent [D].

### Storage [M]

Into a `real` column of a strict table:

| Reads back as `-0.0` | Reads back as `0.0` |
| --- | --- |
| `-0.0`, `-(0.0)`, `0.0 * -1`, `-1e-200 * 1e-200` | `-0` (an integer), `-(-0.0)` |
| `cast('-0.0' as real)`, `cast(-0.0 as real)`, the text `'-0.0'` | `abs(-0.0)`, `round(-0.0)`, `round(-0.04, 1)` (the last was `-0.0` in 3.54.1) |
| `'-0.0' ->> '$'` | `sum`, `avg`, and `total` of negative zeros |
| a bound `-0.0`, also in `returning` | a bound `-0.0` negated, or `+ 0` |

It holds for a primary key without rowid and through an index on `x` or `x desc`. `avg` of `-5e-324` and `0.0` is `-0.0`, by underflow.

**The sign shows only in the bits.** `typeof` is `real`. The column itself, `quote`, `cast ... as text`, `|| ''`, `json_array`, `printf` with `%f`, `%g`, `%!.17g`, and `%+.1f`, and `hex(x)` (`302E30`, the text `0.0`) are the same for both. `atan2(0.0, x)` tells them apart.

### Equality and keys [M]

- `=`, `is`, `in`, and `between` say equal, `<` says no. `count(distinct x)` is 1. `order by` leaves them tied.
- **They are one key.** After `-0.0`, inserting `0.0` fails with "UNIQUE constraint failed", for a primary key and for a `unique` column. `on conflict (k) do update` finds the row and leaves its key as `-0.0`. So a key needs no choice: the stored one stays.

### Which one shows [M]

| Form | Rows `-0.0`, `0.0` | Rows `0.0`, `-0.0` |
| --- | --- | --- |
| `min(x)`, `max(x)`, `distinct x`, `group by x`, `union` of the table with itself | `-0.0` | `0.0` |
| `0.0 union -0.0`, and `-0.0 union 0.0` | the last arm | the last arm |
| `partition by x` | both rows, each with its own zero | the same |

`min(x order by id desc)` and `max(x order by id desc)` give the same as without the `order by`. SQLite ignores it, so it is no place to state an order.

## 2. Other engines

| Engine | Is `-0.0` stored? | Equal for grouping, joins, uniqueness? | Which one shows, and is it defined? |
| --- | --- | --- | --- |
| **PostgreSQL 18** | Yes. "These types have distinct representations for `-0` and `0`, which are nevertheless considered equal. This difference must be preserved." ([btree](https://www.postgresql.org/docs/18/btree.html)) [D] | Yes. The hash gives both 0: "minus zero and zero have different bit patterns but should compare as equal" (`hashfunc.c`) [C] | **By chance,** quoted below. `float8larger` and `float8smaller` return the second argument of a tie [C], so the last row of a scan [I] |
| **MySQL** | Yes [E] | Meant to be. The sort key sets `-0.0` to `0.0` (`field.cc`) [C]. Hash indexes of `MEMORY` tables, which `group by` used, split them. [67978](https://bugs.mysql.com/bug.php?id=67978) is closed as fixed: they "now respect numerical equality" [B] | Undefined; none found |
| **MariaDB 11.8** | **No, dropped when stored:** `nr= 0.0; // correct negative zero` (`field.cc:4857`, `:5005`) [C] | Yes, once stored | Not needed for a stored value |
| **SQL Server** | Not established for `float`. Version 7.0 had a fault where `SELECT 0.0 * -1` returned a negative zero that the ODBC driver refused ([Q235281](https://jeffpar.github.io/kbarchive/kb/235/Q235281)) [B]. That was called a bug and fixed | Not established | Not found |
| **Oracle** (`BINARY_DOUBLE`) | **No.** "-0 is coerced to +0" ([data types](https://docs.oracle.com/en/database/oracle/oracle-database/23/sqlrf/Data-Types.html)) [D] | One value | **Defined: `0`** |
| **DuckDB** | Yes [I] | Yes. The hash works on a copy: "Turn negative zero into positive zero" (`hash.cpp`) [C] | Undefined; none found |
| **ClickHouse** | Yes [I] | **No for `group by` and `distinct`** [I]: the hash is the same, but the keys are compared with `bitEquals`, a `memcmp` (`HashTable.h:89`) [C]. The documentation says of NaN that "Hash tables in ClickHouse compare keys byte-wise" ([float](https://clickhouse.com/docs/en/data_types/float/)) [D], and does not mention zero | Two groups, so no choice. `min` keeps the first (`setIfSmaller`) [C] |
| **CockroachDB** | Yes, also in a key: "This encodes both positive and negative zero the same. Negative zero uses composite indexes to decode itself correctly" (`encoding/float.go`) [C] | Yes [C] | Undefined. `min` and `max` replace only by a better value [C], so the first [I] |
| **TiDB** | Yes [I] | Yes. The hash sets it to 0 because the bits make "-0's hash val different from 0's" (`codec.go`) [C] | Undefined. `min` and `max` keep the first, and partial results merge by the same rule (`func_max_min.go`) [C] |
| **BigQuery** | **No:** "You can perform arithmetic operations with signed zeros but you can't store a negative zero, `-0.0`, in a table" ([data types](https://docs.cloud.google.com/bigquery/docs/reference/standard-sql/data-types)) [D] | "All zero values are considered equal when grouping" [D] | Not stated for computed values |
| **Spanner** | The page has the sentence on grouping, but not the one on storing ([data types](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/data-types)) [D] | Yes [D] | Not stated |
| **Snowflake** | Shows `-0` in an example ([numeric types](https://docs.snowflake.com/en/sql-reference/data-types-numeric)) [D] | Not established | Not stated |
| **Spark** | Yes | Yes, since 3.0 | **Defined in keys: `0.0`.** Not in `min` and `max`, which the rule does not name [C] |
| **Impala** | Yes [B] | Yes, since 3.4 ([IMPALA-6660](https://issues.apache.org/jira/browse/IMPALA-6660)). Before, `distinct` gave both | "the canonical form for -0/+0 is changed to +0" [B] |
| **Trino** | Yes [I] | Yes [E] | Undefined for these. `max` keeps the first [C]. `normalizeZero` ("keep a single representation of zero") serves the next value of a range only [C] |
| **Materialize** | Yes, with different bytes | Yes: "-0.0 and +0.0 have different encodings but are equal" (`row.rs`) [C] | Not found |
| **Feldera** | **No:** "Feldera has only one zero." "An operation whose IEEE 754 result is a negative zero produces `0e0`" ([float](https://docs.feldera.com/sql/float)) [D] | One value | **Defined: `0`** |

Three of them say more.

**PostgreSQL** had the question as a bug report in January 2026: a join showed `-0` and `intersect all` showed `0`. Tom Lane ([message](https://www.postgresql.org/message-id/3961913.1768246172%40sss.pgh.pa.us)) [B]:

> This is pure chance. Because the float types regard zero and minus zero as equal (as required by the IEEE floating-point standard), the Postgres executor just sees those values as equal for joining and uniqueness purposes. So it's coincidental which one of a set of "equal" values propagates to the output of the query. […] In no case do queries do any deliberate normalization to prefer one of such a set of values over another.

**Spark** made the opposite choice for keys. Before 3.0, `groupBy` over `0.0, 0.0, -0.0` gave one group and over `0.0, -0.0, 0.0` two: "the only difference between the first 2 lines is the order of the elements" ([SPARK-26021](https://issues.apache.org/jira/browse/SPARK-26021)) [B]. So order dependence was the reported fault, as it is here. The first fix changed every value that was read. It was "replaced by a better fix that retains the difference between -0.0 and 0.0" [B]: the rule `NormalizeFloatingNumbers`, for the keys of grouping, joins, and windows. The migration guide gives the result as `[(0.0, 2)]` ([guide](https://spark.apache.org/docs/latest/sql-migration-guide.html)) [D]. The reason for keys only is that they are compared as raw bytes, and that normalising everywhere would be "a breaking change" ([SPARK-32110](https://issues.apache.org/jira/browse/SPARK-32110)) [B]. A comment there says that PostgreSQL and others "simply normalize both"; for PostgreSQL its own documentation says otherwise.

**No engine was found that raises an error or warns.** Dropping the sign when storing is the common way to avoid the question (MariaDB, BigQuery).

## 3. Languages and standards

| | The minimum and maximum of `-0.0` and `0.0` |
| --- | --- |
| **IEEE 754-2008**, `minNum`, `maxNum` | Either one. The standard itself was not read; Rust's documentation, below, describes it so |
| **IEEE 754-2019**, `minimum`, `maximum`, and the `Number` forms | `-0 < +0` ([article](https://zenn.dev/mod_poppo/articles/implementing-ieee754-min-max?locale=en)) [D, secondary]. The committee: "NaN and signed zero handling are changed from 754-2008" ([background](http://grouper.ieee.org/groups/msc/ANSI_IEEE-Std-754-2019/background/)) [D]. `totalOrder` puts `-0` below `+0` too [E] |
| **Go**, `min`, `max`, `math.Min`, `math.Max` | `-0.0` and `0.0`: "negative zero is smaller than (non-negative) zero" ([spec](https://go.dev/ref/spec#Min_and_max)) [D, M] |
| **Java**, `Math.min` | "this method considers negative zero to be strictly smaller than positive zero" ([Math](https://docs.oracle.com/en/java/javase/21/docs/api/java.base/java/lang/Math.html)) [D] |
| **JavaScript**, `Math.min` | "+0 is considered to be larger than -0" ([ECMA-262](https://tc39.es/ecma262/#sec-math.min)) [D] |
| **Rust**, `f64::min` | "either input may be returned non-deterministically"; the unstable `minimum` orders them ([f64](https://doc.rust-lang.org/std/primitive.f64.html)) [D] |
| **C**, `fmin` | "not required to be sensitive to the sign of zero" ([cppreference](https://en.cppreference.com/w/c/numeric/math/fmin)) [D] |
| **The SQL standard** | Not free to read, and not read |

So where a rule exists for a minimum and maximum, it is `-0.0` and `0.0`. These rules say nothing about `distinct` or a group, where the engines that define one take `0.0`. A single rule for all forms would break with one of the two groups.

## 4. Can a defined answer always be SQLite's?

**No, for all five forms.** 880 small statements [M]: every mix of the two zeros in tables of 2 and 3 rows, with no index, one on `x`, one on `x desc`, and one on `(c, x)`, read as written, `not indexed`, and `indexed by`, each with `reverse_unordered_selects` off and on.

**The counterexample to "under one of its plans":**

```sql
create table t (id int primary key, x real) strict, without rowid;
insert into t values (1, -0.0), (2, 0.0), (3, -0.0);
```

`min`, `max`, `distinct`, `group by`, and `union` of the table with itself give `-0.0` under every plan tried, also with an index on `x` or `x desc`, and with `min(x), count(*)` read in both directions. With the signs swapped they give `0.0` under every one. So:

- "`0.0` if both" fails for the first table.
- "`-0.0` for `min`" fails for the second, "`0.0` for `max`" for the first.
- An index on `(c, x)` that puts the middle row first gives the other zero. That is another schema.

**The counterexample to "under some order of the rows":**

```sql
create table t (id int primary key, x real, y real) strict, without rowid;
insert into t values (1, -0.0, 0.0), (2, 0.0, -0.0);
select min(x), min(y), count(*) from t;
```

Two rows have two orders. One gives `-0.0, 0.0` and the other `0.0, -0.0`, and `reverse_unordered_selects` shows both [M]. "`0.0` if both" would give `0.0, 0.0`, which neither gives; "`-0.0` if both" fails in the same way. `select distinct x, y` and `group by x, y` give one of the two rows, and `(0.0, 0.0)` is not a row of the table. The IEEE rule fails for `min(x), max(x)` in one statement: SQLite gives both the same zero in every order, since both keep the first.

**`union` is stricter still.** SQLite takes the last arm, whatever the order of the rows, so `select 0.0 union select -0.0` is `-0.0` always. "`0.0` if both" contradicts it with no order to appeal to. The order of the arms is written in the text, so "the last arm" does not depend on an order of rows, unless that arm itself holds both.

**So option 2 needs a rule wider than either:** that s4ql's representative need not be SQLite's at all, for each value by itself. That is a new exception to "SQLite's answer or an error".

## 5. How a `-0.0` gets into s4ql

s4ql follows SQLite's arithmetic here, and its tests hold it to the bits (`internal/expr/expr_test.go:120-132`, `function_test.go:107-113`) [C].

| Source | `-0.0`? |
| --- | --- |
| The literal `-0.0` | Yes |
| A parameter: `argument` in `conn.go` passes a `float64` as it is | Yes. In Go, `-x` of a variable that is 0, `x * -1`, `math.Round(-0.4)`, and `strconv.ParseFloat("-0", 64)` all give `-0.0` [M]. The constant `-0.0` does not |
| `x * -1`, `0 * -1.5`, `x / -3` with `x` 0.0 | Yes |
| A tiny negative product that underflows; `avg` in the same way (the `avg` was run in SQLite only) | Yes, rare |
| `-0.0 + -0.0`, `-0.0 - 0.0` | Yes, from another `-0.0` only |
| `cast('-0.0' as real)`, `cast(doc ->> '$.a' as real)` of `-0.0` | Yes. The JSON number `-0` gives `0.0` |
| `-x` in SQL, which is `0 - x`; `x + 0.0`; `a - a` | No |
| `round`, `abs`, `sum`, `total` | No |

**The likely sources are a sign flip:** `update t set amount = amount * -1`, and `-amount` in Go. Neither looks wrong to the one who writes it. How often one group then holds both zeros in real data was not measured.

**Refusing to store `-0.0`** would remove the stored case: plain columns could then be merged without a check. It is an error, so it is allowed. What remains is every merge of computed values, such as `group by x * -1` and `min(x * 0.0)`. So option 1 or another answer is still needed for these, and the write gets an error besides: `amount = amount * -1` would fail as soon as one row holds `0.0`, with no other zero near.

## The options

| Option | Who does it | What a caller sees | Within "SQLite's answer or an error"? |
| --- | --- | --- | --- |
| **1. Fail by the data,** where both zeros meet and the choice would show | Nobody found | Rarely, an error at run time. `x + 0.0` cures it | **Yes, always** |
| **2. A defined representative** | `0.0` in keys: Spark, Impala. `-0.0` and `0.0` for `min` and `max`: Go, Java, JavaScript, IEEE 754-2019 | One stable answer, never an error | **No.** Not under a plan (3 rows), nor under an order of the rows (2 columns), nor for `union` |
| **3a. Drop the sign when storing** | MariaDB, BigQuery; Oracle and Feldera everywhere; SQLite up to 3.54.1 | `-0.0` goes in, `0.0` comes out | **No,** since 3.55.0 gives `-0.0`. Computed values remain |
| **3b. Refuse `-0.0` when storing** | Nobody found | An error for a sign flip of a zero | **Yes.** Computed values remain |
| **4. Refuse by the text** | Nobody found | `max(price)` and `group by price` fail always | Yes, but far too broad |
| **5. Leave it open** | PostgreSQL ("pure chance"), and most others | A zero whose sign can change with a new index | Yes under a plan, but against the decision that s4ql is deterministic |

## Reading (mine, not a finding)

**Option 1.** It is the only one that is always within the rule and deterministic, and leaves the common statements running. That nobody else does it is a fact to weigh, but the engines that define an answer do not have SQLite as their judge.

- **The error can teach the cure, which is a choice written in the query.** `min(x + 0.0)`, `select distinct x + 0.0`, and `group by x + 0.0` gave `0.0` in SQLite over the three rows above [M]. This is the counterpart of the `order by` that s4ql asks for elsewhere, and s4ql already names this rewrite for a `group by` that it refuses (`docs/todo/aggregates.md:146`) [C].
- **It should come only where the choice shows:** in `min` and `max`, when the result is a zero and both were met; in `distinct` and `group by`, when one group holds both and the statement shows the key. `count(distinct x)`, `=`, `in`, joins, keys, `order by`, and `select count(*) ... group by x` need none.
- **For `union`,** the last arm can stand as the rule, with the error only when that arm holds both. The stricter form fails wherever the arms differ. SQLite does not document the rule, so this is a choice.

**Against it:**

- The error comes from data, so it can first come in production. Once a `price` column holds both zeros, `group by price` fails until the data or the statement changes. The two zeros print alike in SQL, so the message has to say what they are.
- `distinct` that streams under a `limit` can give a row before it meets the other zero [E].
- `min` and `max` that take the first entry of an index have to read on through the zeros to see whether both are there [I].

If this is judged too harsh for a sign that hardly anyone wants, the honest alternative is option 2 with `0.0`, written into the spec as an exception. It cannot be brought in under the rule of 2026-12-27.

## Not established

- `float` in SQL Server, and grouping in Snowflake.
- Which zero DuckDB, Spark, MySQL, and Materialize give for `min` and `max`. Nothing in the table was run, so each survivor is read from one function, and another path of the engine may differ.
- The text of IEEE 754 and of the SQL standard.
- What SQLite gives with an automatic index or in a join. A `cross join` in the other order did change the zero of a `min` [M], so joins have more plans than the 880 statements tried.
- What s4ql itself answers: it was read, not run.

## Source versions

Read on 2026-12-28: PostgreSQL `REL_18_STABLE` 79f1f2346, Spark 957429001, DuckDB 963fdefcd, ClickHouse f3b47bf33, CockroachDB 11147ab57, TiDB 18e796c7e, MariaDB 11.8 fc4c1ae2a, MySQL 4573da372, Materialize 7f5ac22ea, Trino 8cd637feb.
