# How a statement's access is chosen

Which index or scan a statement reads by. The [roadmap](../roadmap.md#order-of-rows-and-expressions) has the rules, and the [engine's README](../../internal/engine/README.md#the-rules) says how they are built. Research: [access-choice-2026-12-29.md](../research/access-choice-2026-12-29.md), and the older [index-selection.md](../research/index-selection.md), whose premise that the choice never shows in a result no longer holds.

## Decided

- **The access follows from the statement and the schema alone, by fixed rules, never from the data.** Agreed with Markus on 2026-12-30, as a trial: "Yeah, let's try that for now. We can revisit cost-based later if needed." So no statistics and no `analyze`: the same statement on the same schema always takes the same path. The reason beside predictability: the rows no longer depend on the access, but which error comes first and whether a statement meets a limit of its spools still do, and with statistics a change of the data could turn rows into an error. With fixed rules only a change of the schema can. It is not in the spec while it is a trial.
- **A statement that reads a whole table runs.** Decided by Markus on 2026-12-30. Asked whether s4ql keeps running reads of a whole table, where Cassandra and Firestore refuse them, he said: "yes, definitely". A caller sees one in the attribute `statement.reads` of the span.
- **An error of evaluation comes only from a row that the statement reads.** So s4ql can give rows where SQLite gives an error for a row that s4ql never read, such as one outside the ranges or one that a `limit` leaves out. The access follows fixed rules, so the outcome is the same for the same statement, schema, and data. To add or drop an index can turn an error into rows or back, and never rows into other rows; the one exception is the [other zero of a `max`](#what-changed-for-a-caller), as long as `-0.0` is stored. Decided by the lead on 2026-12-30, after Markus called it an edge case that he had no view on. It is decided for now and open to be revisited, and is not a rule of the spec.

## One list of rules, and three new ones (built 2026-12-30)

- **The rules are one ordered list,** `accessRules` in `rules.go` of the engine. Other engines left rules because rules added one by one began to conflict (CockroachDB); an ordered list of tie-breaks is what FoundationDB's Record Layer keeps. Each entry ranks an access by one property, and the first entry that ranks two candidates differently decides. A new rule is a new entry, and its place says what it may overrule.
- **What there was.** The engine already chose in one function, for a table, a subquery, a body, and the lookup of a join. Its order of precedence stood in two `if`s and a `switch`, and the order of the first three rules in the control flow around them. No choice depended on the data, on the order of a map, or on the value of an argument. A value decides one thing, which is the first rule: a comparison with NULL is never true, so nothing is read. The types of the arguments may choose, as before.
- **A text of several statements chose by the same rules,** but the engine did not know the names of a statement in one, nor those of a write that a read-only transaction refuses. For the rule of an index that holds every column it has to, or the same statement would read in two ways. Both now know them.
- **`min` and `max` by the end of a key.** The rule holds for a `select` of one table that computes one `min` or `max` of a column and nothing else over the rows. It stands above the order under a `limit` where the key alone decides whether the first row passes, and beside the order otherwise, since then the scan may read many rows before one passes. NULL needs two scans for a `min`: the rows with a value, and then those without, for the select whose rows are all NULL. A streamed body, a window, a `group by`, and a `distinct` are left out.
- **An `or` of ranges of one key.** The text decides whether an `or` serves, and the ranges are computed from the values at each run, as the bounds of one range are. Overlapping ranges are joined, so the order in which the bounds come does not matter, and a range whose lower bound is above its upper one holds nothing. More than 100 ranges, the most that the storage reads in one sorted scan, are read as one from the first to the last where the rows have to be sorted, and the rows between them are left out before a condition is tested. So are more ranges than have 16,384 values and bounds together. A range outside the bounds beside the `or` is not read either.
- **An index that holds every column.** The scan asks for the columns that the text of the statement names, and an index that holds all of them answers without the rows. The names are those of the whole text, whatever they name there: a column that shares its name with an alias counts as used, which costs a lookup and can never lack a column. A `*` uses every column, and so does a write. A column that the scan did not ask for has no value in the row, so a mistake would fail with an internal error and give no wrong value.
- **It decides last.** The order of the rules is that of what they save: a pinned column and a range leave rows out, an order saves a sort or lets a scan stop, and the index alone saves a lookup for each row that is read.
- **What a caller sees** is the attribute `statement.reads` of the span and the event of a statement: for each table, how it was read, and by which key, such as `recordings end recordings_microphone_night covering`.

### What changed for a caller

A row that is not read is not tested. So these statements can give rows where they gave an evaluation error, as SQLite does when it reads by the same key:

- a `min` or a `max` whose condition fails on a row after the first that passes;
- an `or` of ranges with a condition that fails on a row in none of them, such as `(1 / n > 0 and k = 1) or k = 2` for a row 3 with `n` 0.

The first error of a statement can be another one where an index is now read that was not, as with a new index: where one index holds every column and an older one, which won the tie before, does not. No statement gives an error where it gave rows but by that change of the order in which the rows are read.

An `update` whose `where` has an `or` of `=` of one indexed column, as in `g = 1 or g = 2`, now changes its rows in the order of that index, as with `g in (1, 2)`, and not in that of the primary key, so another row can be the first that fails. SQLite does the same. It reads `g < 2 or g = 2` as `g <= 2`, in the order of the index too, where s4ql takes the primary key's as for any other `or`.

A `max` alone over a real column can give the other zero where both `0.0` and `-0.0` are the greatest value, since it now reads from the far end of the key, as SQLite does.

## Open

- **A statement of the dialect for it,** such as `explain`: a caller sees the access only in the telemetry.
- **A side of an `or` with a bound that is computed,** such as `k > ? + 1`, makes no range, since what an `or` computes waits for the first row that reaches it, by [its rule](../roadmap.md#order-of-rows-and-expressions). The `or` is then a filter.
- **`is not null` as a range.** It leaves out the rows with NULL for a `min` alone. Other statements read them and filter.
- **An `or` over several keys,** `a = 1 or b = 2` with an index on each, reads the whole table. See [or.md](or.md#next-and-open).
- **Cost-based choice** is to be looked at again if fixed rules pick badly among several usable indexes in practice.
- No settings that change behaviour, for now.
