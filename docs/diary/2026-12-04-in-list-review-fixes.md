# Diary: the fixes of the review of IN of a list (PR #327)

An independent review of the branch `in-list` found no wrong answer in the engine, the evaluator, the statement pass, or the driver, but five rules of IN that no test pinned, judges in `internal/sql/stmt/stmttest` and in the engine's tests that ignored `Condition.List`, and four minor items. This round closes them on the branch and lands the pull request.

## Step 1: the five rules that no test pinned (G1 to G5)

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** "G1 to G5: five rules that no test pins. For each, add a real test in the package's own style (most belong in `TestEngine_in` or beside it, against the oracle where the oracle can judge, by the counting source of randomness for draws), plant the review's fault exactly as it describes it (F9, F11, F15, F14, F7), see the new test fail, and take the fault out"
**Interpretation:** five new subtests of `TestEngine_in`, each shown to fail with the review's planted fault.
**Inferred intent:** the rules of order of IN are the kind of thing that breaks unseen; each must have a test that a fault in it fails.

### What I did

Added five subtests to `/internal/engine/in_test.go`: the order of two failing elements with a column (G1), a later condition's refusal before a failing constant element (G2), the part without a column of an element of `do update` before the insert, with and without a conflict (G3), the draws of `update t set n = null where b in (randomblob(1), x'01')` by the counting source, five draws and five bytes on both the cached and the memory instance (G4), and `excluded.c` as an element of `do update` against SQLite (G5). Committed the tests first, then planted each fault alone with `sed` or a small Python replacement on the production file, ran `go test -count=1 -run '^TestEngine_in$' ./internal/engine/`, and restored the file with `git checkout -- <file>`.

Each planted fault failed exactly its test: F9 (`slices.Backward(c.list)`) gave `division by zero in / (at offset 53)` for the overflow at 28; F14 (no `c.List` in `draws`) gave 1 draw for 5; F15 (`[]Expr{c.Value}` in `build.parts`) let the insert succeed; F7 (`list[i] = e`) gave `internal error: an expression of kind 11`; F11 (`b.constants(c.list)` in `build.types`) gave the evaluation error where the refusal was due.

### Why

The review showed that these five faults passed every test of the package.

### What worked

Committing the tests before planting, so that restoring a production file could never touch them.

### What didn't work

My first script planted all four faults in one go and restored with `git checkout -q internal/engine/` after each; the permission classifier refused it, rightly, since the new tests were not yet committed and that checkout would have thrown them away. The first run of the new tests failed on my own offsets: `Expected "s4ql: integer overflow in + (at offset 30)", but got "s4ql: integer overflow in + (at offset 28)"`. The offset of an evaluation error is the start of the operator's node, its left operand, not the operator's token. The refusal of G2 has no offset in its message.

### What I learned

The message of an evaluation error points at the node of the operator, which starts at its left operand.

### What was tricky

G4: the counting source gives draw 1 the byte x'01', which is the blob of the first row, so the first row read holds; that is what makes the planted fault visible (the early `NOT NULL` check fires after one draw).

### What warrants review

That the G2 statements are refused for the later condition and not for IN: each message is that of the later comparison.

### Future work

None.

## Step 2: the judges that ignored the list (G6)

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** "G6: the judges in `internal/sql/stmt/stmttest` that still ignore `Condition.List`. ... Make each read the list exactly as the engine's rules say (the tested side, then each element, in the order of the text), with a test for each that fails before the fix ... Then search the package for every other place that walks a condition's sides ... For statements without `in`, every helper must give what it gave before"
**Interpretation:** fix the named helpers red/green, audit every walker of a condition in `stmttest`, and compare old and new helpers over generated statements.
**Inferred intent:** the fuzzed pairs must judge IN by the same rules as the engine, without changing any verdict on statements without IN.

### What I did

Fixed, each with a test that failed first: `renumbered` (`TestSelectOf_in`, which panicked with `index out of range [2] with length 2`), `walk.leaves` (a `TestFirstFailure` case that gave the overflow where `string or blob too big` was due), `MissingColumn` (cases in `TestMissingColumn_arithmetic`, whose expected names I checked in the `sqlite3` shell, 3.54.1, and in `TestEngine_in` against the oracle), `hasText` (`TestHasText`), and in the engine's tests `conditionTerms`, `textIn`, and the long-literal checks of `subqueryFound` (`TestPair_in`). The audit found one more: `walk.rows` decided whether an update checks `NOT NULL` for each row from `randomblob` on the sides only, not in an element, which is the model's copy of the engine's `draws`; a `TestFirstFailure` case with `update v set k = null where s in (hex(randomblob(1)), s) and i + 1 > 0` failed before the fix, and a scratch engine test confirmed that the engine gives the overflow there, as the fixed model does.

The comparison: a scratch internal test copied the old `MissingColumn`, `walk.leaves`, `renumbered`, `hasText`, and the `perRow` predicate of `walk.rows` from `origin/in-list`, and ran old against new over `NewSequence(0..3999)`, 120 calls each: 438,571 statements, none with IN, with no difference (`walk.leaves` at the limits 0, 1, 10, and 1000 by the queries that it sends; `MissingColumn` with every name present and with half missing; `renumbered` on every condition). A second scratch test did the same for the engine's `conditionTerms` and `textIn`: 438,571 statements, 275,966 conditions, no difference. Both scratch files are in `/Volumes/990/s4ql/in-list-fixes/` and not committed.

### Why

The judges reach IN only through fuzzed seeds today, where they would raise false alarms or panic, and `walk.leaves` and `walk.rows` could have passed a fault.

### What worked

Copying the old functions verbatim with `git show origin/in-list:<file> | awk` into the scratch test, which makes the comparison exact.

### What didn't work

The first oracle of the `subqueryFound` test, `newOracleLimited(t, 10)`, refused even `create table`: `Expected "", but got "18/18: string or blob too big"`; with the limit set after the tables, a limit of 70 still failed inside `subqueryFound` with `sqlite: string or blob too big (code 1)`. A limit of 200 works. A `MissingColumn` case with `lower(x) is null` failed at `stmt.Check` with `not supported: function call`.

### What I learned

The comparison over generated statements turned up a panic that has nothing to do with IN: `SelectOf` renumbered the parameters of a subquery's WHERE and LIMIT but not of its select list, so `SelectText` read out of range for `update ... set a = ? where exists (select -? from u ...)`. Two of the first 22,070 statements hit it. Fixed with a case in `TestSelectOf_in`.

### What was tricky

The review's list of judges was incomplete (`walk.rows`); only reading every function that touches a condition found it.

### What warrants review

`/internal/sql/stmt/stmttest/rule.go` `MissingColumn`: IN no longer goes through `inComparisons` there, whose repeated side would walk `x` once for each element.

### Future work

None beyond the open items of `docs/todo/in-list.md`.

## Step 3: the minor items

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** "`docs/todo/in-list.md` (about lines 37 and 71) calls the case of `randomblob(2000000000)` as an element on an empty table "another answer than SQLite's error". That is wrong ... The refusal messages disagree ... `internal/engine/README.md`: "Every element is computed for each row" is wrong for constant elements. `ArithmeticSites` returns the same sites in another order for some statements without `in`: decide whether the order matters to any caller"
**Interpretation:** correct the documents, make the refusals one message per kind of position, and decide the order of the sites.
**Inferred intent:** the documents and the messages say what the code does.

### What I did

Rewrote both places of the todo. The lead's statements use an INT `k`, which s4ql refuses against a blob under exact types, so the todo and a new check in `TestEngine_in` use a BLOB column: `where k in (x'01', randomblob(2000000000))` with `k` the key gives SQLite's `string or blob too big`, and with `b` without an index SQLite's no row; s4ql gives no row for both. Made the refusals consistent in `/internal/sql/stmt/recognize.go`: IN as the operand of IS is "IN as an operand" (it was "IN"), and IN in one pair of parentheses as the whole value of SET is "IN" (it was "IN as an operand"), as IS and EXISTS there are named for themselves; cases in `checkCases` failed before the change. Updated the README of the statement pass, the todo's table, and the engine's README. Decided that the order of `ArithmeticSites` matters to no caller: every caller asks whether some site matches or counts each site once.

### Why

The brief asked for one message for one kind of position, and for the todo to be true.

### What worked

A throwaway `main` package that printed `stmt.Check`'s error for each position, also for IS, EXISTS, and comparisons in the same places, which showed the convention that IN should follow.

### What didn't work

The first version of the randomblob check used an INT key and failed: `s4ql: not supported: an expression of type blob compared with the column e.k of type INT`.

### What I learned

SQLite answers the lead's statements with an INT `k` (0, or the error by the key), but s4ql refuses them for the type, so the case only exists for s4ql with a BLOB column.

### What was tricky

The recognizer change is production code, though only of a refusal's message, so the simulation and the planted bugs run once at the end.

### What warrants review

`setValue` in `/internal/sql/stmt/recognize.go`: it accepts the parentheses and takes the opening one before `unexpected`, so that the refusal names the IN at its first token.

### Future work

None.
