# JSON

SQL reads a value of a JSON document in a text by its path. The study before it, with what SQLite and other engines do, is [json-2026-12-25.md](../research/json-2026-12-25.md). `json_each`, the functions that change or build JSON, and every other function of JSON stay refused, each with what to write instead.

## `->` and `->>`, 2026-12-25

`doc -> 'path'` gives the JSON text of a value, `cast(doc ->> 'path' as text)`, `as integer`, or `as real` the value itself, and `doc ->> 'path' is null` or `is not null` whether there is one. They run wherever an expression runs, but not in a `default`. What is supported is in the [roadmap](../roadmap.md#expressions-and-functions), the forms in the [README of `stmt`](../../internal/sql/stmt/README.md#json) and their refusals in its [table](../../internal/sql/stmt/README.md#names-of-the-checks), what each gives in the [evaluator's README](../../internal/expr/README.md#semantics), and the rest in the [engine's README](../../internal/engine/README.md#json).

### Decisions

The rule for every case was to be strict, and to refuse if in doubt.

- **The path is a literal, and a full path from `$`.** SQLite finds a fault in a path only on the rows where the lookup reaches it, and the statement pass finds it before any row. The refusal of a shorthand writes out the full path: `d -> 'a b'` is told to write `'$."a b"'`.
- **The steps of a path are strict too.** A name without quotes has only ASCII letters, digits, `_`, and `$`, and starts with no digit. An index has no zeros before it and fits in 32 bits. `[#]` and `[#-0]`, the place after the last element, are refused, since no read finds a value there. A path has at most 100 steps.
- **The document must be strict, all of it, wherever the path leads.** JSON5, a name twice in one object, an unpaired surrogate, and the character NUL in a name are errors of s4ql's own. Other engines refuse such a document or read it in another way. So whether a statement fails for a document does not depend on the path. A text that is no JSON for SQLite either gives SQLite's own `malformed JSON`, as does a document deeper than 1,000.
- **`->` gives SQLite's text byte for byte:** the document's own, without the space between its tokens. The escapes and the spelling of the numbers stay.
- **A `cast` takes only its type.** `integer` takes a whole number of 64 bits, written without a fraction or an exponent, and `true` and `false` as 1 and 0. `real` takes any number, and `text` a string. A JSON null is NULL. SQLite converts anything to anything, so a string in a sum would count as 0 without a word.
- **A value that s4ql has no value for is an error:** a string with the character NUL, or with U+99999 written as an escape, which SQLite drops, and a number that is infinite as a real, such as `1e999`. `-0` as a real is 0.0, as in SQLite, and `-0.0` is -0.0.
- **`->>` stands only in a `cast` or before `is null`.** Its type in SQLite follows the data, and the rule of exact types needs it before the statement runs.
- **`cast(d ->> p as text) is null` is refused in `where` and `on`,** with the shorter `d ->> p is null`. It runs as a result column and in `having`.
- **`->` is compared only by equality, and only with string literals that are compact JSON:** `=`, `<>`, `in`, `not in`, `case x when`, and `nullif`. Its order, a parameter, a column, another expression, another `->`, and `in (select ...)` are refused. A text of JSON has its quotes and its spelling, so `d -> '$.a' = 'x'` would be false for every row.
- **Elsewhere `->` is an ordinary text:** in `coalesce`, `max`, `like`, `group by`, and `order by`, and behind the alias of a subquery. So `'"x"'` does not find a document that writes the `x` as `\u0078`, and `10` sorts before `9`.
- **`cast(d -> p as blob)` runs, and as text, integer, and real is refused.** `cast(d -> '$.n' as integer)` reads the texts `true` and `null` as 0 in SQLite. The form that the message names gives 1 and NULL.
- **A chain is refused.** Where every operator before the last is a `->`, the chain stays within one document, and the refusal writes out the one path. With a `->>` before the last, as in `d ->> '$.a' -> '$.b'`, SQLite takes the quotes off a string and reads what it holds as a document of its own. So the refusal names both forms: `cast(d ->> '$.a' as text) -> '$.b'` where the field is such a string, and one path where it is an object or an array.
- **Neither operator is a condition alone,** in `where`, `on`, `having`, or a `case`. The refusal of `where d ->> '$.active'` says to write `cast(d ->> '$.active' as integer) <> 0`, the same as real with `<> 0.0`, or `d ->> '$.active' is not null`. That of `->` also says that SQLite reads its text as a number, which is 0 for `true`.
- **Parentheses around either operator before `is null` in a `where` are refused** with the advice to leave them out: `(d -> '$.a') is null`, as `(d ->> '$.a') is null`.
- **For `json_extract` of an object or an array the message names `nullif(d -> '$.a', 'null')`,** since `json_extract` gives NULL for a JSON null, and `->` gives its text.
- **A `default` takes no JSON.** The refusal says to pass the value in each `insert`.
- **A field serves no index.** A condition on it reads every row that the other conditions do not leave out, and [`statement.json_reads`](../../internal/engine/README.md#events) counts the operators in the conditions. An application that looks a field up often writes it to a column of its own: `insert into t (k, d, a) values (?, ?, cast(? ->> '$.a' as text))`.
- **No new exported error.** The errors of a document and of a type match `s4ql.ErrEvaluation` alone. A number that is infinite matches `s4ql.ErrNotFinite` too, as an infinite `cast` does, and `malformed JSON` is SQLite's own error and matches neither.
- **Own Go code reads the document,** `internal/jsondoc` over `encoding/json/jsontext`. The code that knows what JSON5 is runs only once the document is refused, so a fault in it can give the wrong error and never a wrong value.

### Known differences from SQLite

s4ql gives an error where SQLite gives a value. `doc` stands for the document in the second column.

| Statement | `doc` | SQLite | s4ql |
| --- | --- | --- | --- |
| `select doc -> '$.a'` | `{"a":1,}`, JSON5 | `1` | `document that is JSON5 and no JSON` |
| the same | `{"a":1,"a":2}` | `1` | `document with a name twice in one object` |
| the same | `{"a":1,"b":"\ud83d"}` | `1` | `document with an unpaired surrogate` |
| the same | `{"a\u0000b":1}` | `1` | `document with the character NUL in a name` |
| `select cast(doc ->> '$.a' as integer)` | `{"a":"12"}` | 12 | `a string at $.a in a CAST to INTEGER` |
| the same | `{"a":{"b":1}}` or `{"a":[7]}` | 0 | `an object at $.a`, `an array at $.a` |
| the same | `{"a":1.0}` | 1 | `a real at $.a` |
| `select cast(doc ->> '$' as integer)` | `9223372036854775808` | 9223372036854775807 | `an integer beyond 64 bits at $` |
| `select cast(doc ->> '$.a' as real)` | `{"a":"1.5"}` | 1.5 | `a string at $.a in a CAST to REAL` |
| the same | `{"a":true}` | 1.0 | `a boolean at $.a` |
| the same | `{"a":{}}` or `{"a":[1]}` | 0.0 | `an object at $.a`, `an array at $.a` |
| `select cast(doc ->> '$' as real)` | `1e999` | an infinity | `real result that is not finite` |
| `select cast(doc ->> '$.a' as text)` | `{"a":true}` | `1` | `a boolean at $.a in a CAST to TEXT` |
| the same | `{"a":1.50}` | `1.5` | `a real at $.a` |
| the same | `{"a":[1]}` | `[1]` | `an array at $.a` |
| `select cast(doc ->> '$' as text)` | `"a\u0000b"` | a text with NUL | `text that is not valid UTF-8 or has the character NUL` |

`TestBound_Eval_json` pins each. Two more differences are of the rows that a statement computes:

- **A document in `set` that is no JSON and has no column** fails before any row. `update t set s = '{' -> '$.a' where k = 99`, where no row has that key, gives `malformed JSON`, and SQLite changes nothing without an error.
- **A join, a subquery, or a body can fail for a document that SQLite's plan leaves out.** s4ql tests the conditions in the order of the text, and SQLite in that of its plan. So `malformed JSON` can come in s4ql alone. A held body of a join is computed whole, so one such text fails the statement also in a row that the join does not match or a column that nothing names: see [the known differences of bodies](cte.md). The driver's check excuses it where a table holds such a text.

Two errors can also differ. `update bad set k = k + 10 where d -> '$.a' = '1'` stops in s4ql at the first document of JSON5, and SQLite reads that one and stops at a later one with `malformed JSON`.

### The checks

- **By hand:** `json_test.go` in `internal/sql/stmt`, `internal/expr`, and `internal/engine`. `TestEngine_jsonAdvice` follows the advice of the refusals and compares it with SQLite's answer to the refused form, or to what it means.
- **The reader:** `TestFind` in `internal/jsondoc` compares 40,000 generated documents with SQLite's `->`, `->>`, and `json_type`. `FuzzFind` has the same judge, in which SQLite's `json_valid` says which text is strict.
- **The evaluator:** `TestDifferential_json` compares 8,000 cases with SQLite, whose own functions say which must be an error.
- **The profile `json`** of `stmttest`, in slot 49, draws the operators in the four generated checks, with its kinds and their least numbers in `testdata/reached`. [Its README](../../internal/sql/stmt/stmttest/README.md#json) has the rules.
- **Planted bugs,** through `expr.Env.Fault`: `jsonComma`, `jsonFirstName`, `jsonMalformedNull`, `jsonLastOff`, `jsonSplitName`, `jsonMissingNull`, `jsonSpace`, `jsonCanonical`, `jsonEscaped`, `jsonNullText`, `jsonTrueAny`, and `jsonWide`.
- **A search of its own, not committed:** 5,000 statements over 200,000 documents against SQLite. No answer differed. SQLite's own functions said for each of the 5,000,000 pairs of a statement and a document whether a read of it must fail. The rows of the 3,125,850 pairs without one were SQLite's. Of the others, up to 40 for each statement ran one at a time: 182,372 gave the error that was due (84,008 a text that is no JSON, 46,328 a type, 18,358 a surrogate, 12,926 JSON5, 12,137 a name twice, 8,465 NUL in a name, 106 a text that s4ql has no value for, and 44 an infinity), and 10,973 reached no such read and gave SQLite's answer.
- **The oracle itself was checked by overlay:** with an engine whose operators give NULL, with an SQLite that fails for every statement with `->`, with a model that takes `true` for no integer, with one that swaps the kinds of bad documents, and with an engine that fails for the string `x`. Every generated check that it ran in found each: the first by 42, 10, and 39 sequences of `TestDifferential`, `TestConn_differential`, and `TestSimulation`, and by the driver's `TestGenerated`; the second by 42, 12, and 1, as the simulation stops at its first failure; the third by 38, 6, and 29, and the driver's; the fourth by 22, 8, and 19, and the driver's; and the last by 32, 6, and 24, and the driver's.

### The sample

Of the 13 statements in [the study](../research/json-2026-12-25.md#the-sample-statement-by-statement) that read a field while the application runs:

- **1 has its JSON as written:** Signal `Server.node.ts:6213`.
- **8 run after the rewrites that the messages name:** Signal `:5700` and `:9125`, actual `api.ts:141`, `cleanup-template-notes.ts:163`, and `statements.ts:96`, navidrome `plugin_cleanup.go:39` and `:78`, and karakeep `0084`, whose rewrite is exact only if every document is valid.
- **4 are left for `json_each`:** Signal `:9916`, actual `cleanup-groups.ts:48`, memos `user_setting.go:90`, and crush `stats.sql.go:117`.

Outside JSON, five of the nine also needed other rewrites of forms that s4ql refuses: Signal `:6213`, `:5700`, and `:9125`, and both of navidrome. The forms are named parameters, which run by now, `is` with a value, a `limit` without a total `order by` or with `offset`, and `true` and `false`.

### Open

- **Fields of the elements of an array.** `json_each` has no rewrite in SQL for them. The application reads the document and walks it.
- **An index on a field.** The column of its own is the way until then.
- **A `->>` compared with a parameter,** whose type would decide the `cast`, if anyone asks.
