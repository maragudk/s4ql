# Storage formats

`internal/format` reads and writes the two storage formats of s4ql: the manifest, which is JSON, and the commit object, which is Protocol Buffers. The schema of the commit object is [proto/s4ql/v1/commit.proto](../../proto/s4ql/v1/commit.proto), and `internal/s4qlpb` holds the Go code that `make generate` makes from it.

What the formats hold, and what a reader refuses, is in the code:

- the comments of the schema
- the package comment in `format.go`, with the three kinds of refusal
- the doc comments of `Manifest`, `Lease`, `Name`, `CommitReader`, and `CommitWriter`

This file holds the reasons behind the design. Markus agreed the design on 2026-11-11 and 2026-11-12, and he reviewed the schema line by line in pull request #4 on 2026-11-12.

The research behind it is in three notes: [change-file-encodings.md](../../docs/research/change-file-encodings.md) compares the encodings, [change-file-contents.md](../../docs/research/change-file-contents.md) shows what comparable systems put in their logs, and [protobuf-practices.md](../../docs/research/protobuf-practices.md) reviews the schema against the practices of Protocol Buffers. The notes use older terms: "change file" for a commit object, "record" for what is now a change, and "evidence" for an annotation.

## Terms

- **"Commit" is the action, and "commit object" is what it stores,** the immutable object in S3, as in git. The pointer to the commit object before it is `parent`. "Commit object" replaces "change file", which was our own invention.
- **The names follow SQLite where they can.** Markus: "I'd just like to be consistent and aligned with SQLite if possible." The table name is the field `table` in every kind of change, and a column has a `name` and a `type`. The longer names from SQLite's grammar, `table_name`, `column_name`, and `type_name`, were tried and dropped; Markus: "maybe that's a bit much."
- **`UpsertRows` is Markus's name.** `PutRows`, `InsertRows`, and `ReplaceRows` were considered. An updated row is stored with a key that is already there, so "insert" alone would be wrong.

## Drafts and version 0

Both formats are drafts until we settle on version 1. Markus: "while we're developing, this is all still a draft, so breaking changes are fine until we're settling on a v1." A draft commit object and a draft manifest carry version 0, so that a later release can refuse them cleanly. The rule that field numbers and types never change holds from version 1 on, and so does the check of it with `buf breaking`, which is not set up yet.

## What the format is optimised for

Markus: "we don't optimize this for printing, but for robustness, consistency, speed, and other things. But printing to screen is not one of them."

## Protocol Buffers

Markus asked for "a binary format that is forwards and backwards compatible". The commit object uses Protocol Buffers with the standard tooling: a `.proto` file as the schema, generated Go code, and `google.golang.org/protobuf`.

- **Not Cap'n Proto,** which Markus leaned towards first. Its strengths are reading single fields without decoding, and RPC. A log that is read once from front to back uses neither. Its byte format is a memory layout with pointers and segments, which is more to trust in a file that must stay readable forever.
- **Not a hand-written codec,** which maragubot recommended first. The tooling means less code of ours, a decoder that is fuzzed continuously, the `.proto` file as the real schema, and, from version 1 on, a check in CI that a change to the schema does not break old files. Both ways write the same bytes, so the choice can change later without touching a stored file.
- **The schema uses `edition = "2024"`, not `proto3`.** Every field then records whether it was set, and the generated Go code is the kind that the documentation recommends. The bytes are the same, so this can change.

The reader and the writer handle the top level of the stream themselves with `protowire`, and use the generated code for each record inside it: the header, a change, or an annotation. They do not use `protodelim`, whose default limit of 4 MiB is below SQLite's limit for one value. The limit is `MaxRecordSize`.

## The manifest

- **A branch entry is an object,** so that it can gain fields later.
- **An empty log has a name: 32 zero bytes,** `EmptyLog`. The `head` of a new database is that name, and so is the `parent` of the first commit object. Markus proposed this on 2026-11-11. Both fields are then required, so a forgotten `parent` is an error, and not a commit object that looks like the first one and silently cuts off the log before it. The first commit is also no special case: every commit sets `parent` to the `head` it read.
- **The manifest keeps the fields it does not know** when an instance rewrites it, as the doc comment of `Manifest` says. The lease is renewed often, so without this rule an older version would delete the fields of a newer one at every renewal.
- **There is no count of commits.** Markus: "Drop the "commits", let's keep the essentials."
- **The JSON is handled with `encoding/json/v2`.** Markus, on 2026-11-12: "Make sure to use the new json/v2 from Go stdlib". By default it matches keys exactly and refuses a key given twice, invalid UTF-8, and lone surrogates, and an embedded fallback keeps the fields that the manifest does not know, so none of that needs code of our own. A `depguard` rule in [.golangci.yml](../../.golangci.yml) refuses an import of `encoding/json` in `make lint` and in CI.
- **The lease compares no clocks between machines.** Agreed with Markus on 2026-11-12: another instance takes the lease only after it has watched the manifest stay unchanged for the lease's duration, on its own monotonic clock. This replaces the expiry time, `expires`, of the first draft. Old manifests break on purpose, and the version stays 0. The fuller story is in [How the design of the lease came about](../core/README.md#how-the-design-of-the-lease-came-about) in `internal/core/README.md`.
- **The lease records its duration,** because an instance that watches must wait for the holder's duration, not for its own setting.
- **The duration is in Go's format:** a JSON string such as `"30s"` or `"1m30s"`, as `time.Duration.String` writes it. maragubot proposed milliseconds as a number. Markus, on 2026-11-12: "\"duration\" is fine, and make it seconds", and then: "Maybe even use the Go time.Duration format?" Only that spelling is read, so `"90s"`, `"30000ms"`, `"+30s"`, and a JSON number are refused. One duration then has one spelling, and a manifest that is read and written again keeps the bytes of its duration. A fraction of a second, such as `"500ms"`, is allowed.
- **The salt makes every renewal change the bytes.** It is 64 random bits, written as 16 lowercase hexadecimal digits, and the holder writes a new one at every write of the manifest. S3 makes the ETag from the content, so a renewal that wrote the same bytes would be invisible to an instance that watches, and that instance's compare-and-swap would then succeed against a live holder.
- **It is a salt, not a counter.** maragubot recommended a counter. Markus proposed to keep writing the wall-clock time without using it, and then: "Or the clock + a random salt". On the counter, on 2026-11-12: "But then we have to handle counter overflows and all that stuff. And I like that there's no state to keep track of." The time alone was not enough: safety would then rest on the wall clock never repeating a value, and the simulation sets clocks backward on purpose.
- **`renewed` is for people.** It is the holder's wall-clock time at the renewal, and nothing reads it for a decision. The package reads no clock and draws no salt: the caller passes in the renewal time and the salt, as it passes the commit time.

## The commit object

### Its shape

- **A header, a list of changes, and a list of annotations,** as the three fields of `CommitObject`, written and read as a stream so that a commit of millions of rows is never in memory at once.
- **The header is a field of `CommitObject`, not a kind of change,** because it appears exactly once. Protocol Buffers cannot mark a field as required, and it accepts bytes where the header is missing, late, or doubled, so the reader checks this itself.
- **Each commit object stands alone.** No state carries over from an earlier one.
- **A commit object holds the net effect of its commit,** and the changes are applied in order. A primary key therefore appears at most once per table.
- **The statements and the changes are not linked.** The commit object does not say which statement caused which change.
- **There are no before-images and no count of changes, for now.** Both can be added later as new fields.

### The kinds of change

- **The kinds follow the roadmap.** A kind is defined when the slice that needs it is built: indexes came with slice 9 as two kinds, `CreateIndex` and `DropIndex`, and `alter table` will become a new kind. Every `insert`, `update`, and `delete` ends up as upserted and deleted rows, so row changes need nothing new. Adding a column with a default will be one change, with no rows repeated.
- **Each kind has its own message, which holds only what it needs.** Markus asked for this in the review: "DropTable doesn't need columns nor primary key. That's my point."
- **`CreateTable` holds the table as data, not as SQL text,** so that replay needs no SQL parser.
- **`DropTable` does not list the rows as deletes.**
- **A `DropTable` drops the indexes of its table, and the commit object does not list them.** SQLite drops them itself, a list could only disagree with the cache, and a drop table does not list its rows either.
- **`CreateIndex` holds the definition of an index and none of its entries:** the name of the index in `index`, the `table`, and the `columns`. Replay builds the index from the rows of the table. Markus agreed on 2026-11-20, for slice 9 of the [roadmap](../../docs/roadmap.md#slice-9-indexes), that the log holds only the definition.
- **A column of an index is an `IndexColumn`, a position and a direction.** `column` is a position in the table's columns, as in `UpsertRows`: a position cannot disagree with the table the way a second copy of a name could. `descending` says that the index holds the column in descending order, and a column in ascending order is without it, as a column that does not take NULL is without `nullable`.
- **`DropIndex` holds only the name of the index.** A table and an index share their names in SQLite, so the name finds the index.
- **The writer and the reader refuse as malformed a change of an index that no table could make right:** a create index with no name, with no table name, with the name of its own table, as SQLite compares names, with no columns, with a column without a position, or with a column twice, and a drop index with no name (`checkCreateIndex`). SQLite takes a column twice in an index; s4ql's statement pass refuses it, so the format refuses it too.
- **What needs the table, the format cannot check,** because a commit object stands alone: a column position outside the table, an index on a table that is not there, or a name that another table or index has. The storage core refuses those at replay as a broken log (`applyCreateIndex` in `internal/core`).
- **A key is its own message, `PrimaryKey`, and not a `Row`,** because it is not a row. Markus asked for this in the review.
- **An update of a primary key is a delete of the old key and an upsert of the new row.**
- **An unknown kind of change is refused, never skipped.** Skipping a `drop table` would silently leave the cache different from the log.
- **A new kind is a new member of the `oneof`, with a new number.** Old commit objects stay valid, and `buf breaking` accepts the addition. Moving a field that is already there into a `oneof` is unsafe.
- **The version of the format stayed 0 when indexes came.** `CreateIndex` and `DropIndex` are members 5 and 6 of the `oneof`, and a reader from before refuses a commit object that holds one as needing a newer version.

### Rows carry no column names or types

Replay does not compare a row with the cache's tables. Markus: "The precondition is that the cache is correct up to the parent, and with a deterministic change, the commit is safe and the postcondition is the same." Replay already checks that precondition through the cache's recorded position, so a check of the columns could never fail. The silent failures that the research found come from systems where the reader's tables are managed apart from the writer's, which is not our case. This reverses the "heading" with names and types that was agreed on 2026-11-11.

Three checks remain without extra data, all at replay: a row with the wrong number of values for its table is refused, and so is a value of the wrong storage class for its column, and a NULL for a column that does not take NULL. The cache's strict tables do not catch every such value: for an `INT` column, SQLite converts the text `'1'` and the real `1.0` to an integer without an error. The storage core therefore checks the storage class itself (`table.checkValue` in `internal/core`).

### Only the changed columns

Markus asked on 2026-11-12: "Wouldn't we rather want only the columns that need changing?" `UpsertRows` therefore lists the columns that its rows hold values for. Markus: "I lean towards the column position first, then the values after."

- **The reason is size.** If a row holds a large text or blob and a commit changes a small value in it, a full row would store the large value again in every such commit, and with no snapshots the log keeps all of them.
- **The positions are on the batch, not on each row.** The rows that one statement changes nearly always change the same columns, so the list is stored once per batch, and rows with different columns go into different batches.
- **No marker for "unchanged" is needed,** because a column that is not listed is not touched. SQLite's changesets and Spanner send only the changed columns too, and both need such a marker apart from NULL. PostgreSQL, MySQL by default, Debezium, and CockroachDB send the full row.
- **The case with only some columns is safe to apply,** because the cache is correct up to the parent.

### Batches

An `UpsertRows` or a `DeleteRows` must be complete in memory before it is written, so it is limited to about one MiB, and a commit that changes many rows of one table writes several. The limit is on bytes, and the format knows the bytes, so `CommitWriter` makes the batches and the engine hands it one row at a time.

### Keys and values

- **The primary key is a list of column positions** in `CreateTable`, in key order. A position cannot disagree with a column name the way a second copy of the name could.
- **A column says whether it takes NULL, in `nullable`.** The lead decided the field on 2026-11-20 for slice 6 of the [roadmap](../../docs/roadmap.md#slice-6-null), and Markus confirmed it the same day. It is `nullable` and not `not_null`, so that the commit objects written before it, in which no column takes NULL, read right without it: a `bool` that is absent is false. A primary-key column never takes NULL, because every table is `without rowid`, so the writer and the reader refuse a create table where one does, and a NULL in a `PrimaryKey`, all of whose values are of primary-key columns. They cannot refuse a NULL in a row for a column that does not take NULL, or for a primary-key column, because an `UpsertRows` does not hold its table, which an earlier commit object may have created. The storage core refuses both, in a write and at replay (`table.checkValue` in `internal/core`).
- **A column carries its default, in `default`, an `Expression` with presence.** Slice 11 of the [roadmap](../../docs/roadmap.md#slice-11-default-with-a-literal) brought `default <literal>`, agreed with Markus on 2026-11-20, and the piece of work [default expressions](../../docs/todo/default-expressions.md) made the field a small tree on 2026-12-03, so that it holds `default (expression)` too. A message field records whether it was set, so that a column without a default and one with `default null` differ: the first lacks the field, the second holds a literal NULL. A default that is a literal alone is a tree of that one literal, a `Value`, which is the message that rows hold, so such a default is one of SQLite's storage classes and is checked as a value is. The reader and the writer refuse a default that a column of its type could never hold, which is any value of another storage class but NULL, and any tree of another type: the rule of exact types of s4ql refuses such a value at an insert, so the statement pass refuses the declaration, and a correct writer never writes one. They refuse, as in a row, a real that is NaN, infinite, or -0.0, and text that holds the character NUL; text that is not valid UTF-8 is refused everywhere. A NULL default is allowed on a column that does not take NULL and on a primary-key column, because SQLite takes both declarations and the statement pass supports them; such a default stores nothing, since an insert that leaves the column out is refused as it is without the default. The format has no limit on the length of a default, as it has none on a value in a row; the storage core refuses a table whose statement in the cache is longer than its length limit, and that statement holds the default.
- **A default that is an expression is a tree of the format, and its SQL text is not stored.** An `Expression` is a literal `Value`, an `Operation` of an `Operator` and its operands, or a `Call` of a `Function` and its arguments, and holds no column, no parameter, and no subquery, which a default cannot have. A stored default must mean the same for every later version of s4ql, which SQL text in one version's dialect could not promise. Markus agreed on 2026-12-03: "sure". The text that the statement wrote is only in the annotation of the commit, with the statement, and nothing reads it for meaning.
- **One field carries both kinds of default.** `Expression default = 5` replaced `Value default = 4`, whose number is reserved. With one field there is no rule across two fields to state and to check, such as "at most one is set", and no rule that the root of a tree is never a literal.
- **A stored operator or function never changes its meaning; a change of meaning is a new value of the enumeration.** Operators and functions are values of the enumerations `Operator` (`OPERATOR_NEGATE`, `OPERATOR_ADD`, `OPERATOR_SUBTRACT`, `OPERATOR_MULTIPLY`, `OPERATOR_DIVIDE`, and `OPERATOR_CONCATENATE`, 1 to 6) and `Function` (`FUNCTION_LOWER = 1`, `FUNCTION_HEX = 2`, `FUNCTION_STRFTIME = 3`, and `FUNCTION_RANDOMBLOB = 4`), never names in a string. What a value means is the number and the types of its operands, the value that it gives for them, and where it gives an error. The old value keeps its meaning for every expression that is stored with it.
- **Two functions read the host that computes them,** which is part of what they mean. `FUNCTION_STRFTIME`, of one text, formats the instant of the statement that computes it, which the host's clock gives once for that statement, as `strftime(f, 'now')` of SQLite 3.54.1 does with its set of specifiers. `FUNCTION_RANDOMBLOB`, of one integer, gives that many bytes of the host's source of randomness, drawn anew at each computation. The piece of work [default expressions](../../docs/todo/default-expressions.md#strftime-and-randomblob-in-a-default) added both on 2026-12-04, for goqite's defaults. A specifier that a later SQLite adds would change what a stored format gives, so it would be a new value.
- **A reader refuses an unknown kind of node, an unknown operator, and an unknown function,** as one of a newer version, by `checkKnown`, which refuses every unknown field and every unknown value of an enumeration in a change. It never skips one, because the value of the expression goes into rows. `checkExpression` also refuses, as of a newer version, an operator or a function of the schema that it has no rule for, so a new value of an enumeration without its rule is never taken for another.
- **A tree is bounded.** It is at most 1000 nodes deep (`MaxExpressionDepth`), where a literal alone is 1 deep, and has at most 10,000 nodes (`MaxExpressionNodes`); a reader and the writer refuse a larger one as malformed. The depth is SQLite's limit on the depth of an expression, `SQLITE_MAX_EXPR_DEPTH` at its default, which SQLite counts in the same way. A tree is never deeper than the expression of the default that it is stored for, so no default that SQLite takes is refused for its depth. The depth also bounds the call stack of whoever reads, checks, or computes the tree by recursion, and the count bounds the work of computing it. The reader's recursion limit of Protocol Buffers is 2100, since a node is two messages, so bytes of a deeper tree are refused before they are followed down.
- **A tree is typed.** `checkExpression` checks that each operand has a type that its operator or function takes, and `checkDefault` that the type of the tree is the storage class of its column: an integer for arithmetic of integers, a real where an operand is a real, text for a concatenation, `lower`, `hex`, and `strftime`, and a blob for `randomblob`. The types of its operands are part of what an operator or a function means, and `functions` is the table of the functions' signatures. A literal NULL is no operand. So a tree that the engine could not compute is refused when it is read, before any insert needs it.
- **A type is that of the values other than NULL.** A call of `FUNCTION_STRFTIME` is text, and may give NULL when it is computed, for a format with a specifier that SQLite 3.54.1 does not have or with a `%` at its end. No other node gives NULL of itself. An operator or a function that gets NULL gives what SQLite gives: a concatenation, `lower`, and `strftime` give NULL, and `hex` the empty text. A default that gives NULL stores NULL, which a column that does not take NULL refuses, as it refuses NULL from anywhere else. No tree before `FUNCTION_STRFTIME` could give NULL, so the typing of every earlier tree is as it was.
- **`MarshalExpression` and `UnmarshalDefault` give and read the bytes of a tree outside a commit object,** for the cache of the storage core, which keeps them in the statement of its table. `UnmarshalDefault` checks a default as a reader does.
- **The version of the format stayed 0 when defaults came, and when they became trees.** The format is a draft until version 1, and a reader from before refuses a column with `default` as a field that it does not know, from a newer version, so it never misreads one. A commit object of the draft before the tree is refused in the same way, for the field 4.
- **A default is never -0.0, for the reason that a row is never.** SQLite reads `default -0.0` back as 0.0 after an insert, since a strict `REAL` column stores a whole real as an integer, so the default that a column holds in effect is 0.0. A default is a value that is stored in a column, so the format refuses -0.0 there as in a row, and the storage core writes a default of -0.0 that it is handed as 0.0. This holds for a literal alone. A -0.0 inside a tree is an operand and no value that a column stores, so it stays.
- **The storage core stores nothing by a default.** The rows of a commit object hold every value of a row, also those that an insert took or computed from a default, so a reader that replays a commit object never computes a default, and a change of a default by a later version could never change what a replay of an old commit object stores.
- **A value is in one of SQLite's five storage classes,** under SQLite's names. Null is stored explicitly, because SQLite treats it as a storage class, and because a value with no kind must stay distinct from it: that is either a kind from a newer version or a malformed value, and both are refused.
- **All text is valid UTF-8:** table names, column names, text values, and SQL text. They are `string` fields, which Protocol Buffers refuses to write or read otherwise, and s4ql rejects what would produce other text; see the restrictions in [roadmap.md](../../docs/roadmap.md#restrictions). Markus: "I have a hunch that's going to make life easier down the line."
- **An unknown value of `Type` is refused.** Go keeps it as a plain number without an error, so the reader checks every enum value itself.
- **`Type` names a column's type as it was declared.** `INT` and `INTEGER` are one type in SQLite, and they are two values of `Type`, `TYPE_INT` and `TYPE_INTEGER`, so that replay declares the column in the cache as the commit was made, and a table that is read back from a cache or a log says what its create said. The roadmap's slice 4 asks for this.
- **Text never holds the character NUL, and a real is never NaN or infinite.** SQLite stores all three: text with NUL, which its own functions end at the NUL, a NaN as NULL, and an infinity as it is. Markus decided on 2026-11-19 that s4ql never stores them (see slice 4 of the [roadmap](../../docs/roadmap.md#slice-4-the-other-types)), so a reader refuses them in a row and a primary key as malformed, and never puts them into a cache, and the writer refuses them in a change. A blob takes any bytes.
- **A row and a primary key never hold -0.0.** SQLite stores a real in a `REAL` column of a strict table that has no fraction as an integer, so `-0.0` comes back from the cache as `0.0` with its sign lost. A row or a key that a commit object holds is what the cache holds, so the writer and the reader refuse `-0.0` there as malformed; a commit object that held it would make a cache that replays it agree with the commit object only by SQLite's conversion, and a later reader that compared the two bit for bit would find them apart.

### The commit time

The header holds the wall-clock time of the commit, from the lease holder's clock. Replay does not use it. It is there because a later feature, such as restoring to a point in time, needs it, and it cannot be added to old commit objects. The time that a statement read is a different thing, and the commit object does not hold it: see [Annotations](#annotations).

### The random value

The header holds 16 random bytes, `random`, which the writer of the commit draws once for its commit object from the host's source of randomness. Agreed with Markus on 2026-11-26: "a), let's add the random value to the commit object (not a UUID though)".

- **It makes a commit object's name belong to one attempt to commit.** A commit object is named by the checksum of its bytes, and a writer that lost its lease while a swap of its own had no answer looks for its object's name in the log to learn whether its commit landed. Without the value, two instances that made the same change from the same parent at the same reading of the wall clock wrote the same bytes, so one took the other's commit for its own, and both were told success ([the review](../../docs/research/adversarial-core-2026-11-26.md), fault 1; [what others do](../../docs/research/commit-identity.md)).
- **It is drawn once for a commit object, not for each attempt.** Every retry of the upload and of the manifest swap sends the same bytes, so a retry still finds its own object. In the simulation the value comes from the seeded host, so a seed gives the same values every time.
- **It is plain bytes, not a UUID:** no version or variant bits and no text form. Nothing reads it but the reader's check.
- **Exactly 16 bytes, or the commit object is malformed.** A commit object without it, as every one written before 2026-11-29 is, is refused as malformed. The version stays 0: the formats are drafts, and what they store carries version 0 until version 1.
- **The name is still the checksum of the content alone,** with no metadata in it, as the spec says. The value is part of the content.

### Annotations

Annotations are what replay may skip. An annotation is today always one statement, and holds its SQL text and nothing else. Markus chose the name "annotation" over "evidence".

- **Where something sits says whether it may be skipped.** Everything in `changes` must be understood, or the commit object is refused. Everything in `annotations` may be skipped, including a kind of annotation that the reader does not know.
- **The rows are the truth, and the annotation says which statement wrote them.** Agreed with Markus on 2026-11-26: a statement's annotation is its text only, without the arguments of its parameters, the time that it read, or the random bytes that it drew. An insert passes its values as parameters, so with them every value was in the commit twice, in its row and in its annotation. What a statement saw is in the rows that it wrote, and it is more than its inputs: above all the order in which the statement met the rows ([non-determinism.md](../../docs/research/non-determinism.md)). A record of some of its inputs would look complete without being so. Replay never depends on an annotation. A literal written into the text is in the log, and the argument of a parameter is not.
- **The field `parameters` of `Statement`, number 2, is reserved.** Version 0 held it until 2026-11-26. A commit object of that shape still reads: inside an annotation the reader skips a field it does not know, so it hands out the text and leaves the parameters as unknown bytes. The writer refuses a statement that holds them, as it refuses any field it does not know.

### Unknown fields

Agreed with Markus on 2026-11-12: a reader refuses a commit object that holds a field it does not know, anywhere outside the annotations.

- **Without the rule, an old reader would silently differ from the log.** It would skip a later field such as "not null" on a column and create the column without the constraint.
- **The rule is mechanical and needs no discipline from us.** The alternative was to raise the header's version for every such field, which depends on remembering it. The version stays for a change of meaning that adds no field.
- **Anything that an old reader may ignore goes into an annotation,** where an unknown field is skipped.
- **The reader never discards unknown fields,** because they are how it finds what a newer version wrote. The research tested the refusal with a small walker over the decoded message, which is what `checkKnown` does.

### The check against the name

The agreement was that a commit object is checked against its SHA-256 name before it is decoded. A stream that is never in memory at once cannot be checked before it is decoded, so the reader checks the bytes as it reads them and reports a mismatch at the end. The purpose stays: nothing that the reader hands out is used before the end, and a corrupt commit object is never reported as needing a newer version. The doc comment of `CommitReader` gives the details.

## Tests

`testdata/` holds sample commit objects and manifests of version 0, and the tests read them. `TestCommitSamples` fails if no sample sets some field of the schema. Since slice 9 the samples hold a create index of an ascending column, one of a descending and an ascending column, and a drop index, and since slice 11 a default of every type but the blob and a default of NULL, on a column that takes NULL and on one that does not, since 2026-12-03 a table whose defaults hold every kind of node, every operator, and every function of an `Expression`, and since 2026-12-04 goqite's table, whose defaults call `strftime` and `randomblob`. While the format is a draft, a change to it writes the samples again with `go test ./internal/format -run 'TestCommitSamples|TestManifestSamples' -update`. `manifest-v0-unknown.json` is written by hand, with fields of a pretended newer version at every level.

`make fuzz` runs `FuzzParseManifest`, `FuzzCommitReader`, and `FuzzCommitWriter`. `FuzzCommitWriter` writes creates and drops of indexes among its changes, and columns with defaults of every type, of NULL, and of valid trees, and `FuzzCommitReader` checks that a default that it accepts reads back from its own bytes. CI runs `make lint-proto`, which is `buf lint` with the `STANDARD` and `COMMENTS` rules and `buf format`, and checks that the committed generated code is what `make generate` makes.
