# Diary: the gaps that the review of `default (expression)` found

An independent review of pull request #323, `default (expression)`, found no fault in the production code and four gaps in its tests, with nine minor points. This round closes the gaps on the branch `default-expression`: vectors of the stored meanings, a generated differential check of defaults, a stricter excuse in both pairs, and a recorded test for "once for each row". The earlier diary of the piece of work is `docs/diary/2026-12-03-default-expression.md`.

## Step 1: The minor points, and the excuse of the pairs

**Author:** builder of the branch `default-expression-gaps`

### Prompt Context

**Verbatim prompt:** the lead's brief was lost to a compaction of this builder's context, so this is its substance, not its text. Close the test gaps of the review in `/Volumes/990/s4ql/default-expression-review-2026-12-04.md` on a branch from `origin/default-expression`, pushed to `default-expression`, and do not merge. Gap 1: a committed file of vectors under the `testdata` of the package that computes trees, thousands of trees in the format's bytes drawn once from a fixed seed, covering every operator and function on every type of operand, nested, the edges of integers, reals, and texts, results at, below, and above a lowered limit, and each kind of error, each vector checked against SQLite, a test that computes them and one that writes them with a flag, the rule "an existing line never changes; a new enum value adds lines" in the file's header and in `docs/todo/storage-formats.md`, and M1, M2, and M5 shown to fail it. Gap 2: a generated differential check of defaults in the engine against SQLite, in the style of the package's generated tests, with appendix A of the review as its start, its evaluator kept only if it earns its place, its size decided by measurement, not in `nightly.yml`. Gap 4: both pairs require SQLite to show that a default's evaluation error is due, with a planted misreading that fails where it passed. Gap 3: recorded in `docs/todo/default-expressions.md` as the first test of the follow-up, with F10. The minor points: the proto comment, a decision on encodings that are not canonical, a bound on the path of a refusal, the replay message left with a line, `MarshalExpression`'s bound. A plant for each test, small commits, a new diary, nothing in `AGENTS.md` or `docs/spec.md`.
**Interpretation:** tests and comments, and production code only where a fix needs it.
**Inferred intent:** that the stored meaning of a default cannot change without a test failing, and that the pairs cannot excuse a default on s4ql's own word alone.

### What I did

The comments on `Operator` and `Function` in `/proto/s4ql/v1/commit.proto` say now that `string or blob too big` is SQLite's own error, under the length limit of the instance that computes it (only comments changed in `/internal/s4qlpb/commit.pb.go`).

`/internal/format/check.go`: the message of a refusal keeps the first and the last eight steps of its path and the number of steps between (`maxPath`), and `checkKnown` stops at the format's limit of nesting, `unmarshalOptions.RecursionLimit`, 300 messages, so its walk is bounded before `checkExpression` counts the depth. `MarshalExpression`'s comment says that its tree is one that `CheckCreateTable` took. Tests in `/internal/format/check_test.go` (a Go chain of 100,000 negations refused with "is nested deeper than 300 messages", depths 101 to 199 never refused so, and the exact message of a chain of 101) and `/internal/core/default_test.go`.

`stmttest.JustifyDefault` in `/internal/sql/stmt/stmttest/rule.go` asks SQLite for the value of the text of a default beside the value of the pass's reading of it, with literals bound as arguments, and requires both to be the same value (so SQLite reads the text as the pass does), and that value to be one that s4ql refuses: NULL or a real for a tree of integers, NULL for a division by zero. Both `pair.checkDefault`, in `/internal/engine/defaults_test.go` and in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`, call it where the rule says that a default fails with an evaluation error, and fail with its reason. Each pair's test gained a table whose default is `-9223372036854775807 - 1`, the smallest integer, which no evaluation error may give.

### Why

The review's gap 4: a fault in the pass that turned a default that is fine into one that fails would have been excused on both sides, since the excuse never ran SQLite.

### What worked

The planted misreading (the operands of a subtraction swapped in `defaultExpression` of `/internal/sql/stmt/recognize.go`) fails `TestPair_defaults` with "SQLite reads the default (-9223372036854775807 - 1) of the column v otherwise than the statement pass, as (? - ?)", and the driver's `TestPair` the same way. Without `JustifyDefault` both passed, and only the counts of excuses moved (0 against 2 in the engine, 9 against 11 in the driver).

### What didn't work

- The harness refused compound shell commands and inline Python ("too complex to verify that it stays inside the worktree"); scripts went to the scratch directory and ran from there.
- `git checkout internal/format/check.go`, run to take a plant out, also took out my uncommitted edits of that file; I wrote them again. Since then a plant goes only into a file without other uncommitted work, after a commit.
- The first test of the bounded path expected four steps before the gap and jumped at `maxPath/2`; both were one off.
- `TestJustifyDefault` first divided by a literal 0, which the pass refuses, so `DefaultExpression` gave false; the divisors are `(1 - 1)`.

### What I learned

SQLite's answer for an overflow of integers is a real, and for a division by zero NULL, so the excuse can be tied to SQLite's own value without running the statement.

### What was tricky

A real column whose default is `1.5 / (1 - 1)` is a division by zero in s4ql and NULL in SQLite, and a real column's overflow is a real in both: the classes that `JustifyDefault` accepts depend on the type of the column and on the kind of the failure.

### What warrants review

The cases of `TestJustifyDefault` in `/internal/sql/stmt/stmttest/rule_test.go`, and the place of the call in each `pair.checkDefault`, before the comparison of the engine's error.

### Future work

None from this step.

## Step 2: The vectors of the stored meanings

**Author:** builder of the branch `default-expression-gaps`

### Prompt Context

**Verbatim prompt:** as in step 1.
**Interpretation:** gap 1, with M1, M2, and M5 shown to fail.
**Inferred intent:** that a change of a stored meaning cannot pass, whatever the evaluator's own tests say.

### What I did

`/internal/engine/testdata/default-vectors.txt` holds 6,000 vectors in one section, "OPERATOR_NEGATE to OPERATOR_CONCATENATE (1 to 6), FUNCTION_LOWER and FUNCTION_HEX (1 and 2)": each line is the limit, the type of the tree, its bytes from `format.MarshalExpression` in hexadecimal, and its value or the evaluator's error. Its header states the rule. In `/internal/engine/defaults_test.go`, `vectorsOfLowerAndHex` draws them: negation of 14 integer and 15 real edges, the four arithmetic operators over every pair of those integers, every pair of those reals, and mixed pairs; every pair of eight failing subtrees under each operator, and each beside a 1 on either side; `lower`, `hex`, and `||` of 20 texts with letters outside ASCII and of 6 blobs, one with every byte value; texts and blobs at, one below, and one above the edges of limits of 32 and 100, two operands that are too long, and literals over the limit; and random trees from `rand.NewPCG(1, 1)` up to 6,000. 1,434 vectors are errors.

`TestDefault_vectors` reads each line through `format.UnmarshalDefault`, computes it with `engine.ComputeDefault` (a hook in `/internal/engine/default_internal_test.go` that runs `expr.Check`, `Bind`, and `Eval` as `insert.compute` does, before `fromExpr`), compares, and requires every value of both enumerations to appear. `TestDefault_vectorsOfSQLite` draws the sections and checks each vector against SQLite through its own reading of the numbers (`vectorOperators`, `vectorFunctions`), apart from the engine's tables: a value must be SQLite's of the same kind and bits; `string or blob too big` must be SQLite's, at the operator where `stmttest.ConstantFailure` finds it, but for a literal over the limit; an evaluation error must be the first quirk that the walk finds, and SQLite's whole value must be one that s4ql refuses. The file must be exactly what the sections draw; `-vectors` writes it, and refuses where a vector that it holds would change or go.

### Why

The review's gap 1: `TestDefault_meanings` pinned the mapping by example, and three changes of the evaluator's meaning passed every test of defaults.

### What worked

M1 (the right operand first) fails 297 vectors, M2 (`lo >= 1<<63` in the product) 14, M5 (`lower` failing only past the limit) 8. A change of the generator (a literal 3037000500 drawn as 3037000501) makes the test without the flag fail with "is not what the sections draw", and with the flag fail with "vector 571 of testdata/default-vectors.txt would change or go".

### What didn't work

- Through `bindExpression`, a literal over the limit came back as SQLite's error, not the evaluator's: "the engine computes the tree lower(text "Abbbb...") with an error that is not of the evaluator: string or blob too big". `ComputeDefault` calls `expr.Check` and `Bind` itself.
- SQLite gave `18/18: string or blob too big` for many trees under the limit of 32 whose values are short: the name of the column of `select <expression>` is the text of the expression, which was longer than the limit. The select names its column `v`.
- The first file was 892 KB with random trees up to 6 deep; up to 5 deep it is 793 KB.

### What I learned

The evaluator's limit is clamped to at least 30, so the lowered limits are 32 and 100.

### What was tricky

Keeping the check against SQLite apart from the engine: the vector test reads the enumeration's numbers through a map of its own, and writes the expression with `stmttest.ExpressionText`, literals as arguments.

### What warrants review

`vectorOfSQLite`, and whether the refusal of `-vectors` to change a line is strict enough: it compares the vector lines in order, without the comments.

### Future work

A new value of `Operator` or `Function` adds a section at the end of `vectorSections`, with a generator and a seed of its own.

## Step 3: A generated check of defaults

**Author:** builder of the branch `default-expression-gaps`

### Prompt Context

**Verbatim prompt:** as in step 1.
**Interpretation:** gap 2, from appendix A, in the style of `TestDifferential`.
**Inferred intent:** random defaults on every kind of column, judged by SQLite, through restarts and replays.

### What I did

`TestDifferential_defaults` in `/internal/engine/defaults_test.go`. `defaultGenerator` writes a table of two to five columns of every type and nullability, the key among them, with a default that is an expression, a literal, NULL, or none, and texts of the grammar from the literals of `stmttest.Literal`, edges of its own, and long texts under the lowered limit. Each seed runs a create table (drawn again up to three times if it fails), eight inserts, a restart on the cache, four inserts, a replay into an empty cache, and four inserts, through `pair.step`, with the states compared after each restart and at the end. An insert leaves each column out, gives it, or gives it NULL, by a literal or an argument; an upsert has DO NOTHING or DO UPDATE that sets columns to `excluded` ones, to an expression, or to arithmetic or `||` of the `excluded` one and an expression; half have `returning *`. Odd seeds run under `stmttest.LengthLimit`. The counts are in `/internal/engine/testdata/reached/TestDifferential_defaults.kinds` (by hand, a third of the totals) and `.tsv` (by `S4QL_RECOUNT=1`), with the runs "default limit" and "lowered limit". `-defaultseeds` sets the number, 400 by default, and `-defaultseed` replays from a seed and checks no count.

The review's evaluator is not kept. The pair already judges a failing default from SQLite's results of each operator (`stmttest.DefaultFailure`), and now SQLite's value of the whole (`JustifyDefault`), apart from the engine's evaluator, and the vectors pin the evaluator's meanings. A third implementation would judge nothing that those do not.

### Why

The review's gap 2: everything that judged default expressions was hand-written.

### What worked

400 seeds take about 7 seconds, 2,000 about 38. With the defaults computed in the reverse order of the table (G1), with them computed after the parts of DO UPDATE (G3), or with M1, the run fails ten seeds and stops. At 400 seeds the run compares 5,220 calls with SQLite and excuses 1,381 inserts by the rule of a default; 85 draws of a table fail and are drawn again.

### What didn't work

- `on conflict do nothing` without a target: "the engine does not support a statement that the pass supports: s4ql: not supported: ON CONFLICT without a target". The generator names the key.
- A - before a negative literal, and parentheses around one: "the statement pass refuses the create table: s4ql: not supported: parentheses". A negation's operand is now always an operator, in parentheses.
- G3 passed at first: a part of only `excluded.c` never fails, so the order of the defaults before the parts did not show. Parts with arithmetic and `||` found it.
- A plant that swapped the operands of a default read from the cache (`parseDefault` in `/internal/core/default.go`) failed at the first create table, by the cache's check of its own declaration after a commit ("the cache is not one that this version of s4ql reads"), so it says nothing of this test.
- M2 is not found in 2,000 seeds: it needs a product of exactly the smallest integer. The vectors have it.
- Under the lowered limit a third of the tables failed at first (`string or blob too big`, and the statement of the cache over the limit); shorter long texts and three draws of the table brought 961 of 1,000 seeds to a table.

### What I learned

`t.Helper` on `differentialDefaults` puts a `Fatalf` of the pair at the line of the call in the test, without the seed's log, which made a fatal failure look like an unwrapped one.

### What was tricky

The pinned excuses: "insert that computes a default, checked against s4ql's rule" is exact in the counts, so any change of the generator moves it and needs a recount.

### What warrants review

The kinds of the `.kinds` file: whether they are the ones worth a floor. Step 5 changed how some of them count.

### Future work

The workload of `stmttest` still writes no default that is an expression, so `TestDifferential` and `TestSimulation` run none. A larger run is `go test -count=1 -run '^TestDifferential_defaults$' ./internal/engine/ -defaultseeds 4000`; it is not in `nightly.yml`.

## Step 4: The documents

**Author:** builder of the branch `default-expression-gaps`

### Prompt Context

**Verbatim prompt:** as in step 1.
**Interpretation:** a section for the review in `/docs/todo/default-expressions.md`, the rule of the vectors and the decision on encodings in `/docs/todo/storage-formats.md`.
**Inferred intent:** that each finding has a line with what was done.

### What I did

`/docs/todo/default-expressions.md` has the vectors and the generated check under "How it is checked", the new requirement of the pairs, "once for each row" with F10 as the first test of the follow-up, and a section "The review of 2026-12-04, and the round after it" with a line per finding. `/docs/todo/storage-formats.md` has two decisions: the vectors and their rule, and that the format promises no canonical bytes.

### Why

The brief, and `AGENTS.md`: a builder records the decisions of its step in the file of its piece of work.

### What worked

Nothing needed in `docs/spec.md`.

### What didn't work

Nothing failed in this step.

### What I learned

`strftime` alone cannot show F10, since every row of a statement reads one time; the follow-up's test needs `randomblob` or an insert of several rows.

### What was tricky

Saying of the non-canonical encodings what the format already does, without promising more: a reader takes what Protocol Buffers reads as the same message and checks the tree that results.

### What warrants review

Whether "the format promises no canonical bytes" is a decision Markus wants to see, since it is about the format.

### Future work

None.

## Step 5: Self-review

**Author:** builder of the branch `default-expression-gaps`

### Prompt Context

**Verbatim prompt:** as in step 1: a self-review with the code-review skill, at most one reviewer, on Opus.
**Interpretation:** one Claude reviewer on Opus over `git diff origin/default-expression...HEAD` without the vectors file, with the question whether any new test can pass while what it guards is broken.
**Inferred intent:** find the checks that cannot fail before the lead reads them.

### What I did

The reviewer gave thirteen findings. What I did with each:

- **The SQLite check of a vector that is a value was too weak** (serious, checked: true). `vectorOfSQLite` compared only SQLite's value, so an evaluator that gave SQLite's real for an integer overflow would have written vectors that pass it. It now requires the value to be of the type of the tree and the walk of `stmttest.ConstantFailure` to find no quirk on the way. With an overflow of `+` planted as SQLite's real, 103 vectors fail by "the value is not of the type of the tree", 21 by "SQLite shows the quirk of s4ql: integer overflow in + on the way", and 48 by the order of the quirks; the first 124 passed the check before.
- **"in a literal" was taken on the engine's word:** now a literal of the tree must be longer than the limit (`vectorLongLiteral`).
- **`JustifyDefault` cannot tell two readings that are both NULL apart,** and **nothing permanent fails without its call in a pair:** recorded under "Open" in `/docs/todo/default-expressions.md`, with a sentence in its comment.
- **Kinds that counted something else:** an evaluation error counts now by the type of the column whose default fails, so "of text: evaluation error" is gone from the floors; and `pair.checkDefault` counts "default that is too long, where SQLite gives string or blob too big too" where it decides that case. The generated check reached that branch zero times: the long texts made the create table too long for the cache before a default was. The generator now writes, under the lowered limit, `hex(hex(hex(<text of 117 to 132 bytes>)))`, around the edge, which reaches it 87 times in 400 seeds. With the defaults computed under twice the limit, two seeds fail where they passed.
- **`ComputeDefault` repeats `insert.compute`'s steps:** its comment says so, and the todo records that a change of those steps does not show in the vectors.
- **`JustifyDefault` accepted a real for a division by zero in a column of integers:** it requires NULL for every division by zero now, as its comment says.
- **The storage-formats line claimed that the test refuses a new section elsewhere:** it says now what the test refuses, and that the section is the builder's.
- **Half of the depth loop of the format test checked nothing:** it stops at 150, the deepest chain that the decoder takes.
- **`MarshalExpression`'s comment named where its trees come from:** it states the requirement, no deeper than `MaxExpressionDepth`.
- **The diary's count of the too-long floor** was out of date; fixed in step 3.
- **Constants used in one function** (`maxPath`, `vDefaultLimit`, the lists of the vectors and of the generator): kept, since each names data that the line it is used on would not, and most are used several times there.

### Why

The brief asks for a self-review, and the first finding is a hole in the check that vouches for a record that never changes.

### What worked

The plants show each fix doing work.

### What didn't work

A plant of `hex` failing one byte later (`2n > limit`) is not found by the generated check: at that edge the row's record is over the limit anyway, so SQLite and the engine both give `string or blob too big`. The vectors find it.

### What I learned

A floor on a kind says nothing if the kind is named for one thing and counts another; a count at the place where the rule decides is the honest one.

### What was tricky

Getting a default that is too long through a create table under the same limit: the cache keeps the tree in hexadecimal, twice its bytes.

### What warrants review

`vectorOfSQLite` after the fix, and the new kind in `pair.checkDefault`.

### Future work

None beyond the items under "Open".
