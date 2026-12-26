# The pinned SQLite

SQLite 3.55.0 is the oracle of the generated checks and the engine of the cache, since 2026-12-25. Markus: "Let's upgrade SQLite", and then: "And keep it up to date from now on." The study before the move is in [docs/research/sqlite-3.55-2026-12-25.md](../research/sqlite-3.55-2026-12-25.md). Records in this directory that say "measured with the pinned shell (3.54.1)" stay as they were written. Where this file names another answer, it counts.

## From 3.54.1 to 3.55.0

`t` has the key `k` and the columns `r real`, `s text`, and `b blob`. "Follows" means that s4ql gives the answer of 3.55.0.

| Statement | 3.54.1 | 3.55.0 | s4ql |
| --- | --- | --- | --- |
| `update t set u = v`, where a row of `t` references `u` and the update leaves it without its parent | runs | `FOREIGN KEY constraint failed` | follows, as it did before |
| `update t set b = a`, which changes no value, in a table that references its own `b` | `FOREIGN KEY constraint failed` | runs | follows, as it did before |
| `insert into t (k, r) values (1, -0.0)`, and any other way to store -0.0 in a `real` column, a key and a default included | stores 0.0 | stores -0.0, and gives it back | follows |
| `abs(-0.0)`, `round(-0.4)`, `round(-0.004, 2)` | -0.0 | 0.0 | follows |
| `round(0.49999999999999994)` | 1.0 | 0.0 | follows |
| `substr(x'', 1)`, `substr(x'', 1, 1)`, `substring(x'', 0)` | NULL | `x''` | follows |
| `substr('abc', -9223372036854775808)`, also of a blob | `'ab'` | `'abc'` | follows |
| `cast('inf' as real)`, in any case and with a sign or spaces before it | 0.0 | an infinity | refuses, `real result that is not finite in cast`, as for `cast('1e999' as real)`. `cast('inf' as integer)` stays 0 |
| `select r, min(w) from t group by r`, where a group holds both zeros | 0.0, since a column held no -0.0 | the zero of the row that the last `min` or `max` takes, and without one that of the first row | follows, but where an index gives SQLite the groups backward, as below |
| `1e228951821647873`, `1e-228951821647873`, and other exponents that its arithmetic of 48 bits wraps to a small one | an infinity, `0.0` | `10.0`, `0.1` | refuses, as an infinite real number, like `1e999` |
| `strftime('%Y')`, `'%F'`, and `'%G'` before the year 0 | `-005` | `-0005` | follows. No host's clock gives such a year |
| `strftime('%g')` before the year 0 | `-13` | `13` | follows |
| `strftime('%J')` | 16 digits of the number | 16 digits of its 18, so the last can differ: `2461377.500005174` for `…173` | follows |
| An insert or an update of one row, or a delete, that fails with `string or blob too big` in a transaction | keeps the transaction, and the rows changed before | rolls back and ends the transaction | takes back the statement and keeps the transaction |
| `update t set s = s \|\| s` over several rows that fails so in a transaction | keeps the rows changed before | takes the statement back | follows, as it did before |
| `alter table t add column c int not null default (unixepoch()) references p (id)` on a table with a row: which of its errors | `Cannot add a REFERENCES column with non-NULL default value` | `Cannot add a column with non-constant default`. The order is now that, REFERENCES, NOT NULL | follows |
| `alter table t add column c int not null default (cast(null as int))` on a table with a row | `NOT NULL constraint failed: t.c` | `Cannot add a NOT NULL column with default value NULL` | follows |
| The same column with `references` and without `not null` | `Cannot add a REFERENCES column with non-NULL default value` | runs | refuses as before, and says to write the value as a literal. `default null references p (id)` runs |
| `'{true:1}' ->> '$.a'`, and the names `false`, `null`, `NaN`, `inf`, and `Infinity` without quotes | `malformed JSON` | NULL, since it reads the document | refuses as before, now with `document that is JSON5 and no JSON` and no longer with `malformed JSON` |
| `exists (select distinct v from t limit 1 offset 4)` over four values of `v` | 1, since it counts duplicates | 0 | refuses, since `offset` in `exists` is not supported. The advice no longer says to leave out `distinct` |
| `select n, count(*) from t where s not like '%z' escape p group by n having n not like '%'` with a `p` of two characters | no row | `ESCAPE expression must be a single character` | gave that error before |
| `create table t (a intgenerated always as (1))`: the declared type | `INT` | `intgenerated always`, since only two words of their own are taken off | refuses the form |
| A `with` once the statement has opened 50,000 tables and indexes | runs | `too many CTEs` | refuses a statement of more than 1,000 `select`s |

The messages and codes of all other errors are the same in the corpus of SQLite's own scripts, whose texts s4ql's parser and statement pass are checked with. That corpus is of 3.55.0 now: 2,109 texts are new, and 5 are gone.

Outside s4ql, `mattn/go-sqlite3` v1.14.55 gives for a text that ends in an empty statement or a comment the count of the last statement. v1.14.53 gave 0 there.

## Decisions

By the lead on 2026-12-25, but for the second:

- **s4ql keeps the transaction where SQLite ends it for `string or blob too big`.** [The spec](../spec.md) says that a statement that fails leaves its transaction as it was. The core writes the cache in forms for which SQLite holds a statement journal: `insert ... select ... where true`, and `update ... where k between ? and ?` for one key. So SQLite's own order of errors still decides between `UNIQUE constraint failed`, `do nothing`, and `string or blob too big`, which a length computed in Go would have to copy.
- **A `real` column keeps the sign of a zero.** Markus decided it, to match SQLite. The commit object holds -0.0. Its version is not raised, since a build from before refuses it as malformed in a row, a primary key, and a default that is the literal alone. It reads a default that is an expression, and stores 0.0 where that gives -0.0. The live cache, a replay from the start, and a cache that is opened again agree bit for bit.
- **The advice for a `real` column in a `case` or a function of `returning` is `r * 1.0`** and no longer `r + 0.0`, which loses the sign of -0.0.
- **`round`, `abs`, `substr`, and `strftime` follow, and `cast` of a text `inf` is refused,** since an infinity is refused everywhere else.
- **A stored default is redefined in place,** as the next section says.

## Stored defaults

A default that the log holds as a tree computes by the new rules from now on. There is no new value of `Operator` or `Function`, and no new version of the format. This is an exception from the rule in [storage-formats.md](storage-formats.md) and from "A stored expression keeps its meaning" in the spec. It changes 197 of the 18,119 vectors of `testdata/default-vectors.txt`, in the values of new rows only, since a commit object holds the values of its rows:

- `substr` and `substring` of an empty blob give `x''` for NULL, and what is computed from that changes with it, such as `length(substr(x'', 1))`, 0 for NULL.
- `substr` and `substring` from -9223372036854775808 without a length give the whole text or blob, and not all but its last character or byte.
- `cast` of a text or a blob `inf` to a real fails the insert, where it gave 0.0.
- `strftime` with `%Y`, `%F`, `%G`, and `%g` before the year 0, and `%J` in its last digit.
- `abs` and `round` give 0.0 for -0.0, and `round(0.49999999999999994)` gives 0.0 for 1.0.
- A default of -0.0 is stored with its sign.

## The cache

The file format is the same: https://sqlite.org/fileformat2.html names no change after 3.54.1, and the schema and the write versions that SQLite writes are equal in the two sources. The layout of the cache stays at its version. `TestEngine_cacheOfAnOlderSQLite` opens a cache of the build before the move, reads it without a commit object in the store, writes to it, and compares it with a replay from the start. The archive in `internal/engine/testdata/cache` holds the statements that made it.

## What the move closed

- **SQLite's miscount of broken keys.** 3.54.1 looked for the children of a new parent key before it had removed the old row from the table. The checks no longer excuse it, and the core no longer writes a whole row for an update of a table that references itself. `TestTx_Upsert_selfReference` and `TestTx_Commit_foreignKeys_random` in `internal/core` fail when they run on 3.54.1, so they would find the fault again. The core still leaves out the columns with a parent key that do not change (`unchangedParents`), for their cost alone: 100 updates of another column of a row with 20,000 children without an index take 0.7 ms with it and 1.06 s without.
- **The rows that a failed statement left in a transaction,** row 36 of the [study of the drift from the oracle](../research/oracle-drift-2026-12-25.md).

Of the other differences in that study, these changed:

- Rows 48, 49, and 50, on which zero of two equal ones a `union`, a `distinct`, a `group by`, `min`, and `max` show, now hold for plain `real` columns too. A column held no -0.0 before. The rule is unchanged: the first row that the access reads, in the order of its key where no `order by` decides the direction. Around a body or the arms of a compound, that row follows the direction that the engine draws for them, so the sign can differ between two runs, as [cte.md](cte.md) says.
- Row 9, a default of `cast('12' as int)` on a table with rows, also covers `cast(null as int)` with `references`, as the table above says.
- No other row changed. 63 statements after the examples of the study, at two length limits each, give the same rows, errors, and states on both versions.

## The next move

1. **Notice it.** Compare `internal/sqlite/c/source.json` with https://sqlite.org/changes.html at the start of a session, beside the nightly. Check that a version of `mattn/go-sqlite3` bundles the release, by `SQLITE_SOURCE_ID` in its `sqlite3-binding.h`.
2. **Read** the release notes, and then the difference of the two amalgamations in the parts that s4ql relies on: `func.c`, `util.c`, `date.c`, `vdbe.c`, `vdbeaux.c`, `insert.c`, `update.c`, `fkey.c`, `alter.c`, `select.c`, `json.c`, `parse.y`, and `tokenize.c`. The two changes that mattered most in 3.55.0 are not in its notes. Check the compile options in `options.h` against https://sqlite.org/compile.html, and the callers of `xOpen` that the [README of the binding](../../internal/sqlite/README.md) names.
3. **Measure.** Build one small program with each amalgamation and `options.h`, and run the same statements in both: the functions on edge values with the bits of each real, the errors of every kind of statement, the state of a transaction after an error, and `add column`. Go's `-overlay` does not replace `sqlite3.c`, since another C file includes it. To run the repository's tests on the old version, copy the tree.
4. **Move every place together:**
   - `make sqlite-update VERSION=x.y.z` and `make sqlite-browser-update VERSION=x.y.z`
   - `go run ./internal/sql/corpus/update -version x.y.z`, for the corpus and `parse.y`
   - mattn's version in `internal/sqlite/crosscheck/go.mod`
   - the version in the READMEs of the binding, the browser build, and the corpus, and the line numbers of `sqlite3.c` in `internal/sql/token/token.go`
5. **Sort each difference** into a table as above: s4ql follows, or refuses a quirk, or never reaches it. Update the vectors of defaults with `-vectors -vectors-redefine`, and record the cases.
6. **Let CI find the rest,** then run the nightly's workflow on the branch: `gh workflow run nightly.yml --ref <branch>`.
7. **Remove what the release closes:** excuses in the checks, and records of differences in `docs/todo/`. Make a cache with the build before the move, and add it beside the archive in `testdata/cache`.
8. **Tell Markus** which answers change for a caller, and whether a format changed.

## Open

- **The sign of a zero over a drawn body.** `select r from t union select r from t` over a column with both zeros gives SQLite's zero in about half of the runs. If a body or an arm read forward wherever an aggregate, a `group by`, a `distinct`, or a `union` takes its rows, the draw would decide no sign, and not the last bits of a real `sum` either. No row or order that a caller sees would lose its variation.
- [The parser's README](../../internal/sql/parser/README.md) lists the errors of SQLite's grammar actions by file and line of 3.54.1. The lines have moved. The checks against the corpus found no message that is missing.
- s4ql refuses `add column c int default (cast(null as int)) references p (id)` on a table with rows, where SQLite 3.55.0 now takes it. The advice, to write the value as a literal, runs as `default null`.
- **The zero of a group under `order by r desc`, a known difference.** With an index on `r`, SQLite reads `select r, count(*) from t group by r order by r desc` backward, so the first row of the group of zeros is the last in the order of the index. s4ql reads the rows of a group forward and shows the zero of the first, which SQLite gives without the index. The same holds for the first of two equal values of a `max`.
- **The generated checks reach a group of a plain `real` column with both zeros rarely.** The nightly found that s4ql showed the zero of the first row, and not that of the row of the `min`, in 2 of its sequences. The groups of `stmttest.Aggregates` hold one of the two zeros each.
- **A real key of a `group by` beside a `min` or `max` over a body, refused where the row whose zero SQLite shows cannot be told.** SQLite writes the body into the query, and then compares the calls and the keys by the texts of the values of the body. s4ql compares the names of the columns, and gave the wrong zero for some of these before the move, too. The message is `real key of GROUP BY beside MIN or MAX over a CTE or a subquery in FROM, of which SQLite can show the zero of another row; write + 0.0 after the key in every place, which makes -0.0 a 0.0`. The query then shows 0.0 also where SQLite would show -0.0 for the one before. It is refused for:
  - three or more calls, where two of them can be one: `min(a), max(k), min(b)` over `k+1 as a, k+1 as b`, which SQLite takes for two calls, or over `k+1.0 as a, k+1.00 as b`, which it takes for three,
  - a call that is written twice around another one, of a column that is a subquery, of which SQLite takes no two copies for one: `min(a), max(w) ... order by min(a)`,
  - a computed key that is itself a column of the body beside a window function: `group by g` for `r * 1.0 as g`, and not `group by g * 1.0`,
  - any computed key beside two keys that can be one value, or where a key has a subquery in it,
  - a value that is longer than 1,000 parts or 64 KiB once the values of the body are written into it, where the others would have to be compared with it, or keys of more than 10,000 parts together, which are not all searched for a subquery.

  Any other computed key shows SQLite's zero: that of the first row in the last place of the key, as [aggregates.md](aggregates.md) says, and beside a window function that of the row of the `min` or `max` in every place.
- **Two aggregates with `randomblob` over two names for one value of a body draw twice.** `select min(randomblob(a)) = min(randomblob(b)) from (select k as a, k as b from t)` is 1 in SQLite, which computes one aggregate, and can be 0 in s4ql. It was so before the move. Over a table, the same aggregate written twice is refused as `duplicate aggregate with randomblob`, and that refusal compares the names.
- **Two wrong answers for an expression of `group by` over a computed column of a body, beside a window function.** They were there before the move. SQLite computes the columns of the body that the expression names for every row, and stores them in the record of the window. s4ql writes them into the expression.
  - `with x as (select k, abs(v) as a from t) select coalesce(k, a), min(k), count(*) over () from x group by 1` with the smallest integer in `v` is `integer overflow` in SQLite. s4ql gives the row, since `coalesce` stops before `a`.
  - `with x as (select k, s||s||s as a, s||s||s||s as b from t) select length(a)+length(b), min(k), count(*) over () from x group by 1`, with 800 characters in `s` and a length limit of 4,096, is `string or blob too big` in SQLite. s4ql gives the row.

  A fix could refuse such an expression, and advise to write it as a column of the body.
- **No generated check compares the zeros of a `group by` over a body.** The tables of the profile of the common table expressions have no `real` column. A search outside the tree over 12,273 queries, 7,776 of which show a -0.0, found no difference to SQLite. In 542 of them the drawn direction of a body had to be another one, as the first point here says. The next move of the pin should repeat it, since the rule follows how SQLite compares expressions.
- **The models of `stmttest` do not know the refusal of an exponent that wraps in a `cast`,** which they take for a real. No generator draws such a text.
- **No generated check compares which zero a `distinct` over a `real` column shows.** `stmttest.DistinctModel` holds no `real` column of a table, so such a statement is compared with SQLite with the signs of its zeros left out. `TestEngine_distinctZeros` alone fails when the engine shows the other zero.
- A replay of an upsert that lists the primary key alone writes the row again where the key holds a zero, also if the stored zero has that sign. If an added column has made that row longer than the length limit, the replay fails with `string or blob too big`. No writer gives such an upsert: the core lists every column.
