# Diary: more text functions, and `cast`

About half of the sampled applications use `length`, `substr`, `replace`, `trim`, `instr`, `upper`, or `cast`, and s4ql refuses them all. In `where` and `set` they have no rewrite. This piece of work builds them, wherever the text functions run today.

## Step 1: Build the functions and `cast`

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-text-functions2/brief.md and carry it out.

**Interpretation:** Build the functions in the brief's order, `length`, `upper`, `substr`, `replace`, `trim`, `instr`, and then those that fall out of the same work, and `cast` to the four types that s4ql's tables have. Each gives what SQLite 3.54.1 gives, measured and not remembered, or an error. An argument that SQLite converts silently is refused or converted by one rule for all of them. Then check it all: the evaluator against SQLite first, hand tests, a search of my own, a profile `textfns` in slot 34 for every generated check, at least eight planted bugs, and an oracle that is itself tested.

**Inferred intent:** An application can cut, search, clean, and convert text in SQL, without s4ql ever giving another answer than SQLite.

### What I did

I built it from the text down to the row. `/internal/sql/stmt/function.go` has one table of the functions, with the count and the types of their arguments and the type of their result, and `/internal/sql/stmt/recognize.go` reads them and `cast` by it. `/internal/expr/function.go` computes them. The classes and refusals of the engine, the stored defaults of `/proto/s4ql/v1/commit.proto` (functions 15 to 35), and the format's checks read the same table.

For the checks I wrote the profile `textfns` in `/internal/sql/stmt/stmttest/textfns.go`, the rules of the oracle in `functions.go` beside it, twelve planted faults in `/internal/expr/fault.go`, and wired them into the engine's differential tests, the simulation, the driver's generated test, and `FuzzSQL`. A search of my own, not committed, drew 90,000 statements over adversarial texts, blobs, and numbers, and ran each select in up to four draws of the directions.

### Why

One rule for every function keeps the refusals and the oracle small: a function takes the types of its arguments, and names the `cast` that gives SQLite's answer for any other. `cast` is then the only conversion, and the only place where SQLite's reading of numbers has to be right.

### What worked

The search found no wrong value. 75,500 statements gave an answer or an error, and 14,500 were refused. Two statements differed, both in the sign of a zero in a `min` and a `group by`, where SQLite read an index on the text and s4ql reads the key, as `/docs/todo/aggregates.md` already says.

Faults planted in the checks were all found: an engine that gives the first argument in place of the value, a SQLite that fails on every such statement, a rule that never excuses an invalid text, and a wrong rule of the length limit.

### What didn't work

`castHex` was found by 5 of 200 seeds and `instrBytes` by 20 of 200 at first. I gave the generator more texts such as `' 0x10 '` and an `instr` that looks for a part of the text itself, and they rose to 28 and 32 of 200.

An update that fails with `integer overflow` from `abs` left the count of changes at its old value in the oracle, where SQLite gives 0. And the simulation's ranking of groups failed with the same error, `1/1: integer overflow`, on sums of huge integers that the generator had stored, so a stored cast is now clamped to three digits.

The texts of the older profiles for "a function that s4ql does not have" were `abs(...)` and `upper(...)`, which run now. They are `quote(...)` now. That moves the digests of `arithmetic`, `several`, `textfunctions`, and `aggregates`, since a digest hashes the text, and nothing else: with the old texts all four digests are the pinned ones.

The first version of a test for `count(*)` in a default expected the old name of its refusal, and I found that only by running the root package.

### What I learned

SQLite's `unicode` of U+FFFE is 65534 in 3.54.1. I had written that it reads U+FFFD there, which is true only of the tokenizers of its full-text search. The writer of the documents caught it by reading the source.

`abs` of the smallest integer is an error that SQLite gives with no offset. `trim` with a set allocates 12 bytes for each character of the set, so a set of 84 characters is too big under a limit of 1,000.

### What was tricky

`Slots` is 32 and the brief reserved slot 34. A larger `Slots` would have moved every seed of every profile. So a slot from 32 on takes its seeds from 1,000,000,000, and the profiles below keep theirs.

mattn's driver steps the first row inside `Query`, so an error of SQLite's own on the first row comes earlier there than in s4ql's driver. The comparison takes the two as one.

### What warrants review

The conversions in `/internal/expr/function.go`: a real to text, which a stored default now freezes, and a text to an integer and a real. The functions 15 to 35 in `/proto/s4ql/v1/commit.proto`, whose meaning can never change.

### Future work

`quote`, and the advice of the older places (`||`, `lower`, `hex`, `strftime`, arithmetic, `randomblob`), which name no `cast` yet. Both are in `/docs/todo/text-functions.md`.

## Step 2: Review and follow-up

**Author:** builder

### Prompt Context

**Verbatim prompt:** (the section "Review" of the lead's brief) "fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed."

**Interpretation:** Run the panel of `fabrik:code-review`, fix what is right, and run the panel again over what the fixes changed.

**Inferred intent:** Nothing that a reader of another model family sees at once reaches `main`.

### What I did

The first panel read the branch at 18bf659f, and I fixed what follows, each with a test that failed before it:

- `substr(s, julianday())` and `char(coalesce(julianday(), 1))` gave s4ql's internal error, "a bug in s4ql", since the statement pass knew a `julianday` only as the length of a `randomblob`. It is refused with the `cast` to write.
- `default (min('x', abs(coalesce(null, null))))` was taken by `create table` and refused by every insert, since the pass and the evaluator gave `abs` of nothing but NULL different types. It is an integer in the pass, in the evaluator, and in the check of the commit format.
- The sums that guard the length limit in `replace` and `trim` could pass 32 bits. They are 64 bits wide.
- `upper(substr(x'c3a961', 3, 1))` said to cast the argument of `substr`, and that gives another part. The refusal is at the `substr` now.
- `length(null)` said to write NULL in place of the call, which hides an error of another argument and is refused again as an operand. It names a `cast` of the NULL.
- `s = cast(? || ? as text)` in a statement with `or` gave rows where SQLite gives `string or blob too big` when it starts.

The second panel read those fixes at 4fad61bd, the third at e213e6dd, and the fourth at 091abf18:

- `length(max(9, 10))` said to cast the 9, and `max` then compares texts and gives '9'. The advice puts the `cast` around the outermost `min`, `max`, or `nullif` in the argument.
- `set i = abs(null)` said to write a `cast` to a real, which an integer column refuses. The refusal names both casts.
- The oracle of the write order did not compare the function of an error, and the model of `or` expected the operand before `in` to be computed too early.
- `? || ? in ('a', 'b')` in an `or` failed when the statement starts, where SQLite waits for a row. That was so before this branch.
- My fix of the start of an `or` was wrong twice. It first dropped an evaluation error that stood before a text that is too long, and then failed at once for `n >= 0 or n = 100 / cast('0' || '' as integer)`, which must wait for its row. `expr.Bound.Long` now adds up the lengths, past such an error.

### Why

A refusal is part of the interface here, so an advice that gives another answer is a wrong answer.

### What worked

Two reviewers found the `julianday` alone, from the code. The generator had no function of time inside these functions, and has now.

### What didn't work

`agy` failed at once with `RESOURCE_EXHAUSTED (code 429): Individual quota reached`, so no Gemini model read this branch, and a second Opus took its place in both rounds.

The planted bug `nullArgument` gave `substr` of a NULL blob a text, so one seed of 1,000 found it by another violation: "the default of the column b, of the type TYPE_BLOB, gives a value of the kind text". The bug leaves such a `substr` alone now.

`codex` reached its limit in the fourth round: "You've hit your usage limit". So Opus alone read that round, and alone read dbbcb8c9, which answers it, in a fifth. That one found no wrong value, and three errors that come early or say another thing than SQLite's; they and the limit of the advice for values of two types are recorded in `/docs/todo/or.md` and `/docs/todo/text-functions.md`, not fixed. For dbbcb8c9 I ran 4,887 random conditions with long texts, casts, and failing arithmetic in an `or` against SQLite: s4ql gave rows in none where SQLite fails, and failed for the length in none where SQLite does not.

My first fix of a slow oracle took `abs` out of the model of joins, and the differential test failed within seconds: "the model of joins does not hold the statement: the function abs". The oracle wrote the argument of `abs` three times, which grew with 3 to the power of the depth. It writes a nested one once, through a subquery.

### What I learned

SQLite puts `i = -9223372036854775808` in place of the column in `abs(i)`, computes that before any row, and fails also on an empty table. s4ql does not. And where s4ql computes `abs` of a constant before any row, SQLite waits for a row. Both are in `/docs/todo/text-functions.md` and pinned by a test, since the error is SQLite's own in either case.

### What was tricky

The rows of `/internal/engine/testdata/reached` that a recount writes move for `aggregates`, `time`, and `conditional`. They move in the same way at the merge base, so they were stale before this branch, and I kept the merge base's rows for every profile but `textfns`.

### What warrants review

`textsAtStart` in `/internal/engine/or.go`, which now goes through casts and arithmetic, and `expr.Bound.Long`, which decides what of it fails before a row.

### Future work

None beyond that of step 1.

## Step 3: The merge with `main`

**Author:** builder

`main` had gained expressions in `values` and `returning`, keys of several columns, joins of three tables, names in `group by` and `order by`, and `like`.

### What I did

- The seeds follow `main`'s rule for a slot from 32 on, and the counts of `textfns` are new.
- The refused form `abs(-3)` in `values` runs now, so the profile `valuesexprs` refuses `sign(-3)`. That moves its digest, and some of its counts by one or a few.
- `main` had a second port of SQLite's text of a real for `like`. It is gone, and `like` uses `stmt.RealText`.

### What didn't work

A search over statements that mix both sides, and a review by codex, found that the two halves did not know each other. `delete from t where k = 99 returning cast(? || ? as text)` gave no row for a text over the limit, where SQLite fails before any row, since `stmt.Expression.Calls` took a `cast` for a call. In an `or`, the rule for `in` was applied to `like`, which is a call in SQLite. `TestEngine_castAtStart` holds both.

### What I learned

SQLite's `returning coalesce(r, 1.0)` gives the integer 100 for a `real` column of 100.0 after an insert or an update, and `typeof` of the same expression is `real`. s4ql gives the real, and `/docs/todo/writing.md` says so.

### Future work

None from this step.

## Step 4: The merge with common table expressions and `in` of a subquery

**Author:** builder

`main` had gained #394: a common table expression or a subquery in `from`, and `in (select ...)`.

### What I did

- `textfns` keeps slot 34, and slots 35 to 40 are reserved. The counts of the other profiles are those of `main`.
- A long text without a column in the subquery of `in` fails at the start of the statement by the rule that `textsAtStart` has, also in a `cast`. `callsAlone` and `testedAtStart` in `/internal/engine/or.go` hold the rule for both places.
- A function over a column of a body with values of several types names the CAST where it gives SQLite's answer, such as `upper(cast(n as text))`.
- `/docs/todo/text-functions.md` lists the seven pieces of followed advice that ended in an error, and why none needs another advice.

### What didn't work

After the text merge, the build failed with `undefined: plainText`: `main` had a second caller, in `/internal/engine/in.go`, of the function that this branch had replaced.

### What I learned

No CAST gives what SQLite gives for `in` of a subquery of another type. `s in (select h from u)` finds the text `1.0` for the integer 1, and `s in (select cast(h as text) from u)` does not. So the refusal of #394 stays as it is.

### Future work

None from this step.
