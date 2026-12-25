Date: 2026-12-25. s4ql at 2a23b02c (`main`), SQLite 3.54.1 as pinned. Asked by the lead, because Markus leans towards matching SQLite on `-0.0` ("it's a floating point weirdness, not a SQLite one"): **what do other engines do with negative zero, and can s4ql match SQLite exactly?** It settles entries 48 to 50 of [oracle-drift-2026-12-25.md](oracle-drift-2026-12-25.md).

# Negative zero

**Marks:** **[M]** measured here. **[C]** read in code, at the version named. **[D]** read in documentation. **[B]** read in a bug report. **[I]** inferred. The SQLite measurements read the bits of the double through the C API, from the pinned source built with the repository's `options.h`. "Path" is the order in which a table is read: its key or an index, in one direction.

## Summary

- **`union` in SQLite follows a fixed rule: the last arm that holds the row wins.** It held for every index, `order by`, and body tried, and for all of 6,000 random compounds of 2 to 7 arms, 0 mismatches [M]. s4ql keeps the first arm's row. This is a real difference, and s4ql can remove it.
- **`distinct`, `group by`, `min`, and `max` keep the first row visited.** The operator's rule is fixed, and which row comes first follows SQLite's plan: adding `create index on t (x desc)` flips the answer [M]. s4ql has the same operator rule, over its own path. The spec already covers this: "judged as SQLite's for that order".
- **There is a third fault, which no record names: the sign can change from one run to the next in s4ql.** An arm of a `union` draws its direction, so `select x * 0.0 from t union select x * 0.0 from t` gave `-0.0` 23 times and `0.0` 17 times in 40 runs on the same data [M].
- **Matching is possible exactly, for s4ql's own path.** Matching SQLite's *plan* is impossible in general, and the spec rules it out.
- **Other engines:** most keep the sign and leave the survivor of a merge to chance. Spark normalises in keys. Oracle normalises everywhere, and BigQuery when it stores. Of those that merge the two zeros without normalising, none was found to document which one it keeps.
- **Recommendation:** match SQLite. Last arm wins in `union`, its arms read forward where a sign can show, and `distinct`, `group by`, `min`, and `max` stay as they are. The check then compares zeros bit for bit. Its excuse shrinks to one counted predicate: SQLite, made to read s4ql's path, gives exactly s4ql's answer.

**The strongest argument against:** it makes a rule out of something SQLite does not document. SQLite 3.54.0 as macOS ships it already differs from 3.54.1 in one form (`union ... limit 1` without `order by`, which s4ql refuses) [M], so an update of the pinned version can move the rule. The exact check would show that on the day of the update.

## 1. SQLite 3.54.1

### Where a negative zero arises [M]

| Gives `-0.0` | Gives `0.0` |
| --- | --- |
| the literals `-0.0`, `-(0.0)`, `-0e0`, `-1e-400` | `-(-0.0)`, `-x` of a column or a parameter holding either zero |
| `0.0 * -1`, `0 * -1.0`, `-0.0 * 1` | `0 - 0.0`, `-0.0 + 0.0`, `-0.0 + 0` |
| `-0.0 - 0.0`, `-0.0 + -0.0`, `0.0 / -3`, `0 / -3.0` | `-0.0 % 3`; `0 / -3` is the integer 0 |
| a product that underflows, `-1e-200 * 1e-200` | `sum`, `total`, and `avg` of negative zeros |
| `abs(-0.0)`, `round(-0.04, 1)` | `round(-0.0)`, `round(-0.4)`, `round(-0.0, 2)` |
| `ceil(-0.5)`, `trunc(-0.5)`, `floor(-0.0)` | `sign(-0.0)` is the integer 0 |
| `cast('-0.0' as real)`, `cast(-0.0 as real)` | `'-0.0' + 0`; `cast('-0.0' as numeric)` is the integer 0 |
| a parameter bound to `math.Copysign(0, -1)`, alone or `* 1` | that parameter `+ 0`, or negated |
| `coalesce`, `iif`, `case`, a subquery, a CTE that pass it on | |

The scalar functions also depend on the order of their arguments: `min(0.0, -0.0)` is `-0.0` and `min(-0.0, 0.0)` is `0.0` (the last of equal ones). `max(0.0, -0.0)` is `0.0` and `max(-0.0, 0.0)` is `-0.0` (the first). s4ql has this rule and tests it (`internal/expr/function_test.go:105`) [C].

### Text never shows the sign [M]

The brief assumed that SQLite prints `-0.0`. It does not. `cast(-0.0 as text)`, `-0.0 || ''`, `quote`, `printf` with `%f`, `%g`, or `%+.1f`, `json_array`, `group_concat`, and the shell all give a positive zero. The sign is visible only in the double that the C API returns, which s4ql's driver and oracle read, and through `atan2(0.0, x)`. s4ql gives `"0.0"` for the cast as well.

### Storage [M]

| Column | Stored `-0.0` reads back as |
| --- | --- |
| `real` in a strict table, also through its index, a stored or a virtual generated column, `returning` | `0.0` |
| `real` affinity in a table that is not strict | `0.0` |
| `integer` or `numeric` affinity | the integer `0` |
| `any` in a strict table; `blob` affinity or no type; an index on an expression; `create table as select` | `-0.0` |

The record format can hold the sign. A `real` column loses it because SQLite writes a real without a fraction as an integer and turns it back when it reads. The documentation calls that optimisation "completely invisible at the SQL level" ([datatype3](https://sqlite.org/datatype3.html)) [D]; the sign of zero is the exception.

s4ql has only strict tables without `any`, so **no column of s4ql ever holds a negative zero.** Only a computed value can be one, and only a merge of computed reals can choose between two.

### Comparison and keys [M]

`-0.0` equals `0.0` and the integer `0` under `=`, `is`, `in`, `between`, `case`, and `nullif`, and is neither less nor greater. Both sort as ties, ascending and descending. They are one key: a primary key and a `unique` column refuse the second, `on conflict` finds the first, `count(distinct)` counts 1, and `rank` and `partition by` put them together.

### Which of two equal rows survives

Each form ran with no index and with six different ones, over rows `(1, -1.0), (2, 1.0)` and with the signs swapped. 3.54.0 (macOS) and 3.55.0 (Homebrew) agree with 3.54.1, but for the `limit 1` named above. [M]

| Form | Survivor | Fixed? |
| --- | --- | --- |
| `a union b`, also under `order by` in either direction, in a body, in a CTE read twice, with a filter around it | the row of `b` | **yes** |
| `a union b union c`, up to 7 arms | the last arm that holds the row | **yes** |
| `a union all b union c` | `c`; failing that, `a` before `b` | **yes** |
| several equal rows within one arm of a `union` | the first that the arm visits | operator yes, row by plan |
| `distinct` over a `union all` body | the first arm | **yes** |
| `select distinct`, with or without `order by` | the first visited | operator yes, row by plan |
| `group by`, the key alone or beside `count(*)` | the first visited | operator yes, row by plan |
| `group by` with the key twice and a `max(k)` | one key from the first row, one from the row of the maximum | as `aggregates.md`, step 6 |
| `min`, `max`, alone, in groups, and over a body | the first visited | operator yes, row by plan |
| `a intersect b` (refused by s4ql) | the row of `a` | yes |
| `a union b limit 1` without `order by` (refused by s4ql) | `a` in 3.54.1 and 3.55.0, `b` in 3.54.0 | no |

**Why `union` keeps the last arm.** `multiSelectByMerge` (`internal/sqlite/c/sqlite3.c:153037`) sorts both sides and merges them. For equal rows its table of subroutines says "AeqB: nextA": it skips the row of the left side and later gives that of the right. With more than three arms it splits the chain in halves, and the right half still wins. Every `union` takes this path, but for `limit 1` without `order by`. [C]

**Why the others keep the first.** `codeDistinct` (`:150492`) skips a row whose key it has already. `minmaxStep` (`:136382`) replaces its value only by a strictly better one. [C]

**What the plan changes** [M]: an index on `x` or `x desc` serves a scan for `x * 0.0` as a covering index and so changes the first row. With an index on `x * 0.0` itself, `max` reads backward and `order by z desc` does too, and both then show the other row.

**Pinning the path pins the answer** [M]: 400 random tables without rowid, 2 to 8 rows, each with one of four indexes, and 28 forms of `distinct`, `group by`, `min`, `max`, `except`, and a `union` with one arm that reads the table. SQLite's own plan gave another sign than the order of the key in 94 to 156 of 400 runs per form. With `indexed by sqlite_autoindex_t_1` it was 0 of 11,200.

## 2. Other engines

None was installed here, so nothing in this table is measured.

| Engine | Sign in storage and output | Grouping, `distinct`, set operations | Is the survivor documented? |
| --- | --- | --- | --- |
| PostgreSQL 18 | Kept. B-tree deduplication is off for floats because the two zeros "have distinct representations" and "this difference must be preserved" ([btree](https://github.com/postgres/postgres/blob/REL_18_STABLE/doc/src/sgml/btree.sgml)) [D] | One key: `hashfloat8` gives both the hash 0, `float8_eq` uses `==` [C]. `nodeUnique.c` returns the first tuple of a group [C], so the plan decides [I]. `max` keeps the last of a tie (`float8larger`) [C] | no, incidental |
| MySQL | Kept, prints `-0` [B] | Meant to be one key, but temporary tables compared bytes: `distinct` and `group by` gave both `-0` and `0` ([120785](https://bugs.mysql.com/bug.php?id=120785), in 9.6; [67978](https://bugs.mysql.com/bug.php?id=67978), now closed with a fix) [B] | no; treated as bugs |
| MariaDB 11.8 | Normalised when stored in a `float` or `double` field: "correct negative zero" (`sql/field.cc:4855`, `:5003`) [C] | one key after storing [I] | no |
| DuckDB 1.4.0 | Kept [I] | One key: the hash turns `-0.0` into `0.0` in a local copy, not in the value (`hash.cpp:35`) [C], so an input's sign survives [I] | none found |
| CockroachDB 25.2 | Kept: `-0` is a "composite" datum, whose key is that of `0` and whose sign is stored beside it (`datum.go:993`, `encoding/float.go:37`) [C] | one key [C]; survivor by plan [I] | none found |
| ClickHouse 25.8 | Kept [I] | The hash is equal for both (`Hash.h:115`), but keys are compared with `memcmp` (`HashTable.h:76`) [C], so they are probably **two** groups [I] | none found |
| SQL Server | Not established: the page on `float` says nothing [D] | not established | none found |
| Oracle | **Normalised everywhere**: "-0 is coerced to +0" ([data types](https://docs.oracle.com/en/database/oracle/oracle-database/23/sqlrf/Data-Types.html)) [D] | cannot arise | yes |
| Snowflake | Kept in output: an example of a `float` column shows `-0` ([numeric types](https://docs.snowflake.com/en/sql-reference/data-types-numeric)) [D] | not established | none found |
| BigQuery | Arithmetic has signed zeros, "but you can't store a negative zero" ([data types](https://docs.cloud.google.com/bigquery/docs/reference/standard-sql/data-types)) [D] | "All zero values are considered equal when grouping" [D] | the equality yes, the survivor no |
| Spark 4.0 | Kept outside keys [C] | **Normalised in keys** of grouping, joins, and window partitions (`NormalizeFloatingNumbers.scala`) [C]. Until 2.4 they were two groups, which the migration guide calls a bug; since 3.0 the group is `(0.0, 2)` [D] | **yes, `0.0`** |
| Trino 476 | Kept [I] | One key: equality by `==`, and the hash maps both to 0 (`DoubleType.java:200`) [C] | none found |
| Arrow, DataFusion 50 | Kept. Comparison follows IEEE's `totalOrder`: "positive and negative zeros are different", and the caller is to normalise ([cmp.rs](https://github.com/apache/arrow-rs/blob/56.0.0/arrow-ord/src/cmp.rs)) [C] | Hashes and compares the bits (`primitive.rs:64`, `:133`) [C], so **two** groups [I] | the comparison yes |
| Polars | Kept [I] | One key: hashes a canonical copy, `x + 0.0` (`total_ord.rs:40`) [C] | none found |

**Table formats.** Parquet tells a writer to store a minimum of zero as `-0.0` and a maximum as `+0.0`, and a reader to expect the other sign, because old writers disagreed. Iceberg orders `-0.0` before `+0.0` in its bounds. [D] ([parquet.thrift](https://github.com/apache/parquet-format/blob/master/src/main/thrift/parquet.thrift), [Iceberg](https://iceberg.apache.org/spec/)). Delta's protocol does not mention it [D].

**The SQL standard** is not free to read, and I did not read it. No claim is made about it.

**Tally of the 14 rows:** in grouping, 1 normalises keys (Spark), 1 normalises everywhere (Oracle), 2 normalise when storing (MariaDB, BigQuery), 6 merge and leave the survivor open (PostgreSQL, MySQL, DuckDB, CockroachDB, Trino, Polars), 2 probably split the zeros (ClickHouse, DataFusion), and 2 are not established (SQL Server, Snowflake).

## 3. Languages and formats, and s4ql's commits

IEEE 754-2019 dropped the `minNum` and `maxNum` of 2008 for new, recommended operations with a changed "NaN and signed zero handling" ([background](https://grouper.ieee.org/groups/msc/ANSI_IEEE-Std-754-2019/background)) [D]. Go's built-in `min` takes "negative zero is smaller than (non-negative) zero", and a Go constant cannot be a negative zero, so only `math.Copysign` or arithmetic brings one to s4ql ([spec](https://go.dev/ref/spec)) [D]. Rust's `total_cmp` tells the two apart [D]. Protobuf writes `-0` even where it leaves out a default of `+0` ([proto3](https://protobuf.dev/programming-guides/proto3/)) [D]. JSON's grammar allows `-0` [I].

**s4ql's commit format never holds a stored negative zero.** The core turns it into `0.0` before it writes, as SQLite's `real` column would, and `checkStoredValue` (`internal/format/check.go:996`) refuses a commit that has one as malformed [C]. So replay gives the same rows as the cache. The one place that keeps a sign is an operand inside the tree of a default, such as `default (-0.0 * 1)`, and the value it computes is stored as `0.0` [C]. The protobuf rows of the spools keep the sign, which is needed. **Nothing in the formats has to change under any option below.**

## 4. Can s4ql match exactly?

40 runs of each statement, on the same data [M]:

| Statement | s4ql today | SQLite |
| --- | --- | --- |
| `select -0.0`, `abs`, `round`, `cast` | the same bits | |
| `select 0.0 union select -0.0` | `0.0` | `-0.0` |
| `select -0.0 union select 0.0` | `-0.0` | `0.0` |
| `select x * 0.0 from t union select 7.0` | **either sign, at random** | that of the first row visited |
| `select distinct x * 0.0 from t`, `group by`, `min`, `max`, no index or one on `x` | `-0.0` | `-0.0` |
| the same with an index on `x desc` | `-0.0` | `0.0` |

- **`union` across arms: yes, always.** One flat rule covers mixed chains: a row of an arm joined by `union` replaces an equal one of an earlier arm, a row of an arm joined by `union all` does not, and within an arm the first stays. The random compounds of section 1 confirm the nested form of this rule, and the flat one agreed with that in 200,000 random chains (`flat.py`) [M]. It costs nothing in streaming or memory: `union` already reads every arm before its first row, and one row per key stays in the spool. `distinctRows.put` (`internal/engine/distinct.go:739`) drops a duplicate that is `Held`; it would replace the held row's body instead. That is needed only when the row has a real zero, since equal rows of one type are otherwise identical. `Options.SpoolLimit` counts the same bytes.
- **Within an arm: yes, for s4ql's path,** once an arm that computes a real reads forward. The precedent is written: `distinct.md:62` says "the draw decides no sign", and Markus decided on 2026-12-18 that an aggregate reads forward so that nothing changes from one run to the next. The order of the *rows* is still drawn, because the spool sorts them afterwards.
- **`distinct`, `group by`, `min`, `max`: matched already, for s4ql's path.** The survivor is the first row of the scan, also where `distinct` streams, so written order, streaming, and an early end under `limit` stay as they are. To match SQLite's own plan, s4ql would have to copy its choice of a covering index, which the spec excludes.

### The options

| Option | Is it SQLite's answer? | What the check can compare |
| --- | --- | --- |
| **(a) Match the fixed rules, record the path** | Yes: exactly where the rule is fixed, and for s4ql's path elsewhere, as the spec says | Every zero, bit for bit. A difference from the text needs proof by path, and is counted |
| (b) Normalise where rows merge, as Spark | No. `select distinct -0.0` has one answer in SQLite, `-0.0`, and so has every group whose zeros are all negative, and every `union`. It would contradict SQLite where SQLite does not waver | Zeros need a rewrite in the oracle for all merging statements |
| (b2) Normalise only a group with both signs | Not for `union`, whose rule is fixed. For the others it is an answer that SQLite may never give in that order: `min` over `-0.0` and then `0.0` is `-0.0` | As (b), and the oracle must know each group's signs. It also ends the streaming of a `distinct` under `limit`, since a later duplicate can change a row already given |
| (c) Normalise everywhere | No: `select -0.0`, a parameter, `abs`, and all arithmetic differ | The excuse for every column stays, now as a rule |
| (d) Refuse | An error, so allowed. But no exact form can be found from the text: the sign depends on the data, so every merge of a computed real would go, such as `select distinct price * 1.1` | Exact, at the price of useful statements |

An application that wants one zero can have it under (a) without a new rule: `x * 0.0 + 0.0` is never negative, in SQLite and in s4ql.

## 5. Recommendation: (a)

It follows Markus's lean, needs no change of the spec, and leaves SQLite as the judge of every bit.

1. **`union`:** the last arm that holds the row wins, by the flat rule above. An arm whose list computes a real reads forward. This closes entry 48 and the change of sign between runs. The study of [sums of reals](real-sums-2026-12-25.md) found the same cause for aggregates over streamed bodies, so one change of `queryReading` may serve both.
2. **`distinct` and `group by`:** no change in the engine. Entry 49 becomes a consequence of the rule for paths, not an open question.
3. **`min` and `max`:** no change. Entry 50 stands as decided.

**The check.** The models already compare exact text, so they see the sign. The hole is the second comparison, with SQLite's answer to the text as written: `unsigned` in `distinct_test.go:764`, used in `body_test.go`, `compound_test.go`, and `distinct_test.go`. Replace it:

- Compare the bits first. For a statement that merges no computed reals, that is the end: a difference fails.
- If only signs of zeros differ, accept the answer only if SQLite gives exactly it, bit for bit, when it is made to read s4ql's path. `sumsOtherwise` (`body_test.go:1057`) does this for sums, with `indexed by` and `reverse_unordered_selects`. It must itself compare without `unsigned`, and take the path that the engine's event names, not any path that happens to fit.
- Where a path cannot be forced (joins, arms with paths of their own), accept it only if the model matched exactly and the rows of the *deciding* arm hold both signs in that group. The models have those rows.
- Count each acceptance under a name. For a `union` of arms with one row each, or without a table, nothing may be accepted.
- `checkBody` and `checkDistinct`, which judge what no model holds, use the same predicate. `checkWindow` already names its columns and counts, and should use it too.

**The generator must first be able to fail.** The profile `union` cannot make a negative zero: its reals are an integer times `0.5`, `1.0`, or `2.0`, plus `1.5`, or a positive literal (`stmttest/unions.go:204`, `:216`) [C]. So entry 48 was excused in a check that never reaches it. Add `h * 0.0` with an `h` of both signs, and the literals `0.0` and `-0.0`, and require these kinds: the two signs in two arms, in one arm, and in three arms under mixed operators.

**Planted bugs:**

| Bug | What it does | Seen by |
| --- | --- | --- |
| `unionFirstArm` (new) | keeps the first arm's row, today's behaviour | the model and the text, with nothing to excuse |
| `unionArmDrawn` (new) | an arm of a computed real draws its direction, today's behaviour | the model, once it allows only forward |
| `zeroSignLost` (new) | gives `0.0` for each `-0.0` of a result | the exact comparison; today `unsigned` hides it from the text |
| `distinctShowsLast`, `maxLastReal`, `groupSignedZero` (there) | another row of a tie; two groups | as today, and now by the text too |

**What stays recorded:** one sentence in the roadmap, for `distinct`, `group by`, `min`, `max`, and the rows within an arm: which of two equal zeros shows follows the path that s4ql reads, so a new index can change it, as it can in SQLite. The entries at `union.md:38` and `distinct.md:62` go or shrink to that.

## Not established

- How often the excuse fires today: it is not counted, and I did not run the generated checks, because the machine was loaded. The first run with the counter will tell.
- The behaviour of SQL Server, grouping in Snowflake, and the survivor in every engine marked [I]. None of it bears on the recommendation.
- The change to `union` is not prototyped. The rule is verified against SQLite, the edit to the spool is not.

The scripts are in `~/scratch/s4ql/negzero/`: `one.py` (section 1), `plans.py` (survivors), `rule.py` and `flat.py` (random compounds), `forced.py` (pinned paths), and `ov/zz_test.go` (s4ql, run through `go test -overlay`).
