2026-12-23. s4ql at 40f0cdd7 (`main`). Input for what to build next. Public repositories were cloned and read; no outside project was contacted.

# Which refused forms applications use most

## Summary

- **The largest gap is the schema.** Of 24 applications, 22 declare a `unique` constraint or index besides the key, 18 add columns with `alter table`, 15 have a key of several columns, and 15 declare foreign keys. s4ql refuses all four, and none has a rewrite in one statement.
- **In queries, the largest gap is the subquery.** 19 of 24 use `in (select ...)` or `not in (select ...)`, and about 12 use a correlated subquery. Joins now replace many of these in a `select`. In an `update` or a `delete` they cannot, and 11 applications use `in (select ...)` there.
- **`like` is next** (14 of 24). A prefix has a rewrite, "contains" has none.
- **Most of the rest is spelling.** The statement pass accepts 62% of the sampled runtime statements as written, and 75% after changes such as `:name` to `?` and `insert or ignore` to `insert`. It does not check types, `limit` order, or whether a join has an index, so the engine accepts fewer.
- **One message gives advice that fails.** For a correlated `not exists (...)`, it says to write `(SELECT count(*) FROM ... WHERE ...) = 0`, which is refused too when correlated. The rewrite that runs is a `left join` with `is null`.

## Ranking

"Apps" is of the 24 sampled applications. Markus's three projects are not in it; see [the sample](#the-sample). A count with "about" was corrected by hand and may be off by one or two. "Awkward" means several statements in a transaction, or work in the application. s4ql has one writer at a time, so a check followed by a write in one write transaction has no race.

| # | Form | Today | Apps | Rewrite, and how hard | Recommendation |
| --- | --- | --- | --- | --- | --- |
| 1 | `unique` on a column or columns, `create unique index`, and `on conflict` on it | Refused | 22 | Awkward: look up, then write, in every writer; or a second table with the value as its key. No upsert on the value in one statement | Build |
| 2 | A key of several columns, `primary key (a, b)`, and `on conflict (a, b)` | Refused | 15 (13 with `on conflict` on several columns) | Awkward: one text key joined from the parts, kept beside the columns | Build |
| 3 | `alter table ... add column` | Refused | 18 | Awkward: a new table and a copy through the application. The old name needs a second copy | Build |
| 4 | `in (select ...)` and `not in (select ...)`, in `where` of `select`, `update`, and `delete` | Refused | 19 (11 in writes) | `select`: a join with `group by`, or a `left join` with `is null`, if there is a key or index. A write: none in one statement; read the keys, then `in (?, ?)` | Build, writes included |
| 5 | `like` and `not like`, with `escape` | Refused | 14 | Prefix: trivial, a range over `lower(x)`. Contains: none, filter in the application | Build |
| 6 | Correlated subqueries: `exists`, `not exists`, and a scalar in the select list or in `set`, with aliases and qualified names inside | Refused | about 12 | `select`: `left join`, `count(p.id)`, and `group by`; harder with two counts. A write: none in one statement | Build after 4 |
| 7 | Foreign keys: `references`, `on delete cascade` | Refused | 15 (13 cascade) | Awkward: check the parent and delete the children in each transaction | Build; needs a design decision from Markus |
| 8 | Text functions and `cast`: `length` first, then `substr`, `replace`, `trim`, `instr`, `upper` | Refused | about 12 (`length` 9, `cast` 9, `substr` 5) | In the select list: compute in the application. In `where` or `set`: none, except `x * 1.0` for a real | Build |
| 9 | `union` and `union all` | Refused | 11 | Two queries in a read-only transaction. Awkward with one `order by` and `limit` over both | Build after CTEs, which often hold them |
| 10 | Window functions | Refused | 9 (`row_number` 7) | `count(*) over ()`: a second query. Latest row per group: `max` with `group by`, then a lookup. `row_number`: a self-join with `count`, if indexed; awkward | Build `row_number` and `count(*) over ()` when next needed |
| 11 | JSON: `json_extract`, `json_each`, `json_group_array`, `->>` | Refused | 11 | `json_each(?)` as a list: `in (?, ?)`, trivial. A field: its own column, or decode in the application | Leave; name `in (?, ?)` |
| 12 | `offset` | Refused | 13 | Trivial for "next page": `where id > ? order by id limit n`. For page numbers: `limit m + n`, computed by the caller, and skip m rows | Refuse with rewrite; build if page numbers matter |
| 13 | `insert or ignore`, `insert or replace`, `replace` | Refused, names the rewrite | 13 | Trivial: `on conflict (key)`. None for a conflict on a unique column until 1 is built | Refuse with rewrite |
| 14 | `:name`, `$1`, `?1` | Refused | about 9 | Trivial: `?`, once for each use | Refuse with rewrite |
| 15 | `true` and `false` | Refused | about 12 | Trivial: `1` and `0` | Refuse with rewrite |
| 16 | `between` | Refused | about 6 | Trivial: `>=` and `<=` | Refuse with rewrite |
| 17 | `not` before a condition | Refused, names the rewrite | about 3, without `not exists` | Trivial: the opposite operator | Refuse with rewrite |
| 18 | `is ?`, `is not 1` | Refused | about 6 | `x <> 1 or x is null`, trivial. `is ?`: choose `= ?` or `is null` in the application | Refuse with rewrite |
| 19 | `order by` of an expression, `order by random()` | Refused | about 6 | Trivial: the expression as a result column with an alias | Refuse with rewrite |
| 20 | `collate nocase` | Refused | 6 | Trivial: `lower(x)`. It does not use an index | Refuse with rewrite |
| 21 | A scalar subquery without correlation in the select list, `set`, or `values` | Refused | about 5 | Trivial: run it first, pass the value | Refuse with rewrite; comes with 6 |
| 22 | Date functions on a stored value, or with a modifier | Refused, says to use the application | about 5 | A limit such as "7 days ago": trivial, an argument. Grouping by month: none without a stored column | Leave |
| 23 | `group_concat` | Refused | 4 | Read ordered rows, join in the application | Leave |
| 24 | Row values, `(a, b) > (?, ?)` | Refused | 4 | Trivial since `or`: `a > ? or (a = ? and b > ?)` | Refuse with rewrite |
| 25 | `min(a, b)` and `max(a, b)` of two values | Refused | 3 | `case`, once built | Refuse with rewrite |
| 26 | `with recursive` | Refused | 4 | None in one statement; one query for each level | Leave (decided) |
| 27 | `insert ... select` | Refused, names the rewrite | 17, mostly migrations that copy a table; 11 at runtime | Read, then insert several rows | Leave (decided); `alter table` removes much of the need |
| 28 | `alter table`: rename table 13, drop column 10, rename column 8 | Refused | see left | As for 3; an unused column can stay | After 3 |
| 29 | Integer keys that SQLite assigns, `autoincrement` | Refused | 19 have an `integer primary key`, 13 `autoincrement` | `default (lower(hex(randomblob(16))))` on a text key | Leave (decided) |
| 30 | `pragma` | Refused | 18 (`foreign_keys` 11, `journal_mode` 10) | Leave it out; most tune SQLite's own file | Leave; say so in the message |
| 31 | `sqlite_master` | Refused | 12 | None. Used by migrations, maintenance, and tests; `if not exists` and a version table cover part | Leave |
| 32 | `begin`, `commit` in SQL | Refused | about 11 | Trivial: `db.BeginTx` | Refuse with rewrite |
| 33 | Index on an expression 7, partial index 5 | Refused | see left | A stored column; a plain index. A partial unique index has none | Leave until 1 is built |
| 34 | Triggers 7, FTS5 6, `check` 6, views 4, generated columns 2 | Refused | see left | In the application; none for FTS5 | Leave |
| 35 | `update ... from` | Refused | 3, only in migrations | Read, then one `update` for each row | Leave |

Hardly or never seen: `glob`, `sum(distinct)`, `total`, `nulls first`, `is distinct from`, and `set (a, b) = ...` had no use; `abs`, `round`, `except`, `%`, and the bit operators one each at most; `filter` and `default values` two each. `savepoint` was sent by at least two.

`returning` is supported and used by 12 applications. At most two return more than columns, so expressions there can wait.

A `limit` whose order can tie was not counted. 22 applications use `limit`. The refusal names the fix, which is trivial.

## Why this order

- **1 to 3 come first** because an application cannot start without its schema, and working around each touches every write. They also meet: `on conflict` on several columns names a composite key or a unique index, and a `limit` can then be total through a composite key, or through a unique index on columns that are not null.
- **4 comes before 6** because it is more common, and its subquery runs once. The scalar subquery that s4ql has already runs so.
- **7 is below its count** because an application runs without the clause, though it then loses the check. The roadmap says that foreign keys are always enforced, so accepting the clause and ignoring it is not an option.

## The sample

27 repositories, cloned on 2026-12-23: string literals in Go, Python, TypeScript, and JavaScript, and `.sql` files, without tests, examples, and code for other databases. That gave 2,740 different runtime statements in the 24 applications, 276 of which did not parse because the code fills in parts of them. Fragments that code joins to a query counted for "Apps" only.

| Repository | Commit, date |
| --- | --- |
| [usememos/memos](https://github.com/usememos/memos) | b1a94e3, 2026-12-23 |
| [binwiederhier/ntfy](https://github.com/binwiederhier/ntfy) | 6101f5d, 2026-12-23 |
| [benbjohnson/wtf](https://github.com/benbjohnson/wtf) | 05bc90c, 2021-12-14 |
| [pocketbase/pocketbase](https://github.com/pocketbase/pocketbase) | 7f2773e, 2026-10-26 |
| [navidrome/navidrome](https://github.com/navidrome/navidrome) | 00ad42d, 2026-12-23 |
| [go-shiori/shiori](https://github.com/go-shiori/shiori) | cc3fcc0, 2026-12-21 |
| [nkanaev/yarr](https://github.com/nkanaev/yarr) | 4baf463, 2026-12-22 |
| [nalgeon/redka](https://github.com/nalgeon/redka) | d3c353f, 2026-02-04 |
| [umputun/tg-spam](https://github.com/umputun/tg-spam) | 3db5ae3, 2026-12-22 |
| [charmbracelet/crush](https://github.com/charmbracelet/crush) | 815e019, 2026-12-23 |
| [authelia/authelia](https://github.com/authelia/authelia) | 3cb69bd, 2026-12-23 |
| [writefreely/writefreely](https://github.com/writefreely/writefreely) | 1966ff5, 2026-12-14 |
| [simonw/llm](https://github.com/simonw/llm) | 57cacca, 2026-12-14 |
| [simonw/datasette](https://github.com/simonw/datasette) | fa8ff08, 2026-12-22 |
| [beetbox/beets](https://github.com/beetbox/beets) | c7422d1, 2026-12-20 |
| [jarun/Buku](https://github.com/jarun/Buku) | 6cd3e57, 2026-12-12 |
| [lemon24/reader](https://github.com/lemon24/reader) | 84c5ad9, 2026-12-16 |
| [sabnzbd/sabnzbd](https://github.com/sabnzbd/sabnzbd) | b3f815a, 2026-12-23 |
| [signalapp/Signal-Desktop](https://github.com/signalapp/Signal-Desktop) | 2ad75a9, 2026-12-17 |
| [TriliumNext/Trilium](https://github.com/TriliumNext/Trilium) | 55494ce, 2026-12-23 |
| [actualbudget/actual](https://github.com/actualbudget/actual) | fe93c03, 2026-12-23 |
| [laurent22/joplin](https://github.com/laurent22/joplin) | 965e40a, 2026-12-23 |
| [louislam/uptime-kuma](https://github.com/louislam/uptime-kuma) | 392ed98, 2026-12-23 |
| [karakeep-app/karakeep](https://github.com/karakeep-app/karakeep) | 8be59b3, 2026-12-23 |

**The milestones,** counted apart: [goqite](https://github.com/maragudk/goqite) (e44408d), [glue](https://github.com/maragudk/glue) (2f0e98a), and [uptime](https://github.com/maragudk/uptime) (fc0993b). Of the ranked forms, goqite's SQLite code has a trigger. No other form in the table was found in the SQLite code of the three repositories themselves; what their dependencies send was not read.

**A published study** agrees in part. [Pocket Data: The Need for TPC-MOBILE](https://odin.cse.buffalo.edu/papers/2015/TPCTC-sqlite-final.pdf) (Kennedy and others, 2015) traced 45 million statements on 11 Android phones. Among 33.5 million `select`s, `in` was a condition in 1,041,611 (lists and subqueries together), `like` in 156,309, `between` in 2,393, and `exists` in 1,584; `union` was in 13,801. 46,122 of 1.25 million `delete`s had a nested `select`. The most used function was `group_concat` (583,474 call sites); `length` had 102,747 and `substr` 88,462. It counts executions, so a few busy applications weigh most.

**s4ql's state** was read in the documents, then checked by running about 140 statements through the driver on `main`. The `select` rewrites of 4, 5, 6, 12, 19, 20, and 24 ran, as did the self-join of 10. Forms that are being built or that Markus decided against were left out, except where the table says so.

## What could not be verified

- **The sample is not random.** I chose well-known repositories. They are servers, desktop applications, and command-line tools, and some are far larger than what s4ql is for: Signal-Desktop alone has 474 of the runtime statements.
- **Text matching misses and overcounts.** Query builders hide forms: karakeep, navidrome, and pocketbase were searched by hand for only some forms, and uptime-kuma for fewer. The matches of the main forms were read, one for each application; the rest of the counts were not.
- **How often a form runs** is unknown. The counts are of places in the code.
- **Whether `like` is a prefix or "contains"** is mostly hidden in an argument. Of the literal patterns, at least 7 applications have a "contains".
- **The rewrites in several statements** (1, 2, 3, and 7) were not run as whole sequences, and no rewrite's cost was measured.
- **Unmerged branches** were not tested, so 6, 21, and 25 may change when they land.
