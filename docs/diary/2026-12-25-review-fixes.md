# Diary: Fixes for the findings of the deep reviews

Several reviews of s4ql by reading found a crash that a statement can cause, a check that takes far more memory than its text, a commit object that is downloaded for ever, refusals without a rewrite that runs, and sentences of the roadmap that disagree. This work corrects the first batch.

## Step 1: The requirements

**Author:** review-fixes builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-review-fixes/brief.md and carry it out.

**Interpretation:** Five findings, and five more that the lead sent while I worked. (1) `select 1+1+…` with 300,000 terms ends the process with a stack overflow: bound every walk over the tree that comes before a check of the depth. (2) `stmt.Check` allocates 250 to 1,400 times the text: remove what is wasteful, without a new limit, and pin it. (3) The timeout of a download includes the replay, so a commit object that takes long to apply is tried for ever: bound the store, not the replay. (4) Two places of the roadmap. (5) `row_number() over (order by <condition> nulls last)` names a rewrite that is refused. (6) Two refusals of grouped statements name no rewrite. (7) The rewrite for a correlated subquery that reads an ungrouped column gives an error. (8) `lower(p.g)` and an alias of `lower(g)` are not one term for a `limit`. (9) A column that is only `null` in a body counts as an integer. (10) `exists` of an aggregate and of `t.*` name no rewrite. Each is reproduced first, and each fix has a test that fails with the fault planted.

**Inferred intent:** A statement must never end the process, a cold cache must always come to serve, and a refusal must send an agent to a statement that runs.

### What I did

I read the brief, the findings, and the code that they name.

### Why

The brief asks for the diary to begin with the requirements.

### What worked

The findings name the statement and the line, so each was found at once.

### What didn't work

Nothing yet.

### What I learned

The parser's limit on nesting does not bound a chain of operators, since the parser reads one in a loop and the tree is deep only to the left.

### What was tricky

Nothing yet.

### What warrants review

Nothing yet.

### Future work

None from this step.

## Step 2: The stack, the memory of the check, and the timeout of a download

**Author:** review-fixes builder

### Prompt Context

**Verbatim prompt:** The same brief, items 1 to 3; and from the lead: "the machine is overloaded (load near 80 on twelve cores). Locally run only the tests your change touches, one process at a time. For everything whole (the -short suites, full-size differential and simulation, race, asan, nightly sizes) push your branch, open a DRAFT pull request (title starting with "Draft:"), and read its 42 checks with gh pr checks. Do not merge it; name it in your report."

**Interpretation:** As in step 1.

**Inferred intent:** As in step 1.

### What I did

`recognizer.operators` in `/internal/sql/stmt/recognize.go` walks a chain of operators in a loop, down to its first operand and back up, so the refusal comes at the 1,000th level with a stack that does not grow with the text. `ast.Walk` keeps its nodes in a slice. A scratch test ran 31 kinds of chains of 200,000 terms at 32 places of a statement, and 37 other long statements, with a stack of 64 MB: none overflowed.

For the memory, the recognizer kept a map of every node that it accepted, which only a refusal reads: it is a slice now, and `recognizer.describe` makes the map. The parser kept every token until the end, and now drops those it has passed. `ast.Walk` read every token through reflection, which allocates, also when nobody asked for them. The lists of rows, terms, and result columns are made at their size.

`host.Host` has `WithIdleTimeout`, a context with a timer that can be stopped and started. `DB.fetchOnce` runs it while the store answers and during each read of the content, and stops it while the replay applies what was read.

### Why

A walk that calls itself for each operator needs a check of the depth before each call, and a loop needs none. A timeout on progress still ends a download that hangs, and lets a slow link and a long build of an index finish.

### What worked

`debug.SetMaxStack` makes the overflow come at 30,000 terms, so the test is small. With the old `recognize.go` it ends with "goroutine stack exceeds 33554432-byte limit". Bytes for each repeated part, before and after, measured by `stmt.Check` on 100,000 of them, as multiples of the text: rows 564 and 260, result columns 2,480 and 681, values of `in` 1,661 and 470, terms of `or` 275 and 93, parameters 471 and 287.

### What didn't work

The first test of `ast.Walk`, with 300,000 operators and a stack of 32 MB, passed with the old code: its frame is small. The limit is 8 MB there. The test of a stalled download first waited without an end, and with the timer never started it ran until `go test` gave up after 100 seconds; it has a limit of an hour on the fake clock now.

### What I learned

The core reads the monotonic clock before each change that a replay applies, so a host whose clock sleeps when `core.replay` calls it is a replay that takes long, on the fake clock.

### What was tricky

The order of the refusals must not move: the checks of an operator come on the way down, and the depth and the operator's token on the way up, as in the recursion.

### What warrants review

`recognizer.operators` against the recursion that it replaces, the window of tokens in `/internal/sql/parser/parser.go`, and `timedReader` in `/internal/core/catchup.go`. The tests are "should refuse a chain of operators that is far too long in bounded stack" and "should allocate for a long statement in proportion to its text" in `TestCheck`, and the three about timeouts in `TestReplay`.

### Future work

An upload has `ObjectTimeout` for all of it still. A statement of 4 MB still takes about 1 GB in the check.

## Step 3: The refusals, the types of a null column, and the files of a crash

**Author:** review-fixes builder

### Prompt Context

**Verbatim prompt:** The same brief, items 4 and 5; from the lead while I worked: "three more for your batch, from the aggregates review", "two more for your batch, from the subqueries review", "(11) A commit or annotation spool file (<cache>-spool-*, internal/core/spool.go:36-40) left by a crash between create and unlink is never swept […] Confirm, sweep those files at open as the others are, and test it by leaving one behind.", and "(12) FuzzCommitReader round-trips the defaults of CreateTable only, not of AddColumn: extend it."

**Interpretation:** Give each refusal a rewrite that runs, by a list of the cases where it does, and no advice elsewhere. Refuse a correlated subquery for the column that is wrong with it. Let a column that is only `null` meet every type. Sweep the spool files.

**Inferred intent:** An agent follows the message without a person, so a message that sends it to a second refusal is worse than none.

### What I did

`recognizer.nullsInWindow`, `havingRefusal`, and `instead` in `/internal/sql/stmt/`, and `matchOrder` in `/internal/sql/stmt/names.go`, choose the advice from the tree. In the engine, `build.ungrouped` finds the column outside the groups before the other two refusals of a correlated subquery, `level.onlyNull` gives the check of a correlated subquery a NULL for a column without a type, and `resultList.numbersRows` compares resolved expressions. `DB.removeSpools` in `/internal/core/spool.go` runs at open, beside the sweep of SQLite's files.

### Why

`create index` and an update of a unique column in the roadmap follow what `TestSorterLimit` and `build.changeOrder` do.

### What worked

Every rewrite was run before its message was written. Then a search that is not committed drew about 27,000 statements and followed the advice of each refused one: no result differed from SQLite's. It found what the messages leave open: a rewrite that s4ql's exact types refuse, where the refused statement already compared an integer with a real.

### What didn't work

The first list of tests had wrong offsets and one rewrite with `n > r`, an integer and a real, which gave "s4ql: not supported: an integer compared with a real (at offset 48)". The search first drew `%`, which s4ql does not have. A row in `/internal/sql/stmt/README.md` with `\|\|` failed `TestExpression_Window_refusals` with "is not in the vocabulary of the README", since that table writes `||`.

### What I learned

An `exists` over an aggregate of the outer statement's columns is not always true in place: `select id, exists (select max(t.id) from p) from t` makes the whole statement an aggregate in SQLite, with one row. The message says so.

### What was tricky

`nulls last` on a condition needs a term before it that tells NULL from the other two, and `is null` takes no condition in s4ql. `case when c then 0 when not-c then 0 else 1 end` does, with the opposite operator.

### What warrants review

The allow-lists: that a message with advice never comes where its rewrite gives other rows. The tests are the five new cases of `TestHunt`, the rows of `TestEngine_windowAdvice`, and `TestSpool`. With each fault put back, its test fails.

### Future work

A column that is only `null` still has the type of an integer outside a correlated subquery. `/docs/todo/review-fixes.md` has it with the other known differences.

## Step 4: The review

**Author:** review-fixes builder

### Prompt Context

**Verbatim prompt:** From the brief: "The panel is two reviewers: one Claude sub-agent on Opus and one OpenAI reviewer (codex)."

**Interpretation:** Run fabrik's `code-review` with those two, and fix what is right, each with a test that fails first.

**Inferred intent:** Two families see what one misses.

### What I did

Both reviewed 20435e8e. They agreed that the message for an `exists` with `group by` and `having` sends a result column to a second refusal, and I checked the rest against SQLite one at a time.

These were right and are fixed. Two walks still called themselves for each operator before the check of the depth, `recognizer.negatesKey` and `plainCondition`, and `recognizer.tokensOf` read every token of the statement for each condition. The download that reads back a commit object after a lost answer had one timeout for all of it, in `Tx.uploaded`. The advice for `like` forgot the escape character. The advice for `exists` gave other rows for an aggregate of outer columns, for `json_group_array`, and for an alias that `where` names. An alias named `false` was read as FALSE. A null column lost its type when the engine merged the select around it. A stalled download was reported as a cancellation, since `s3store.ended` did not look at the cause.

The second round, over ad284f3a, had two reviewers on Opus, because codex stopped with "You've hit your usage limit" before it wrote anything. Both found that `not exists`, and a window function in the list of `exists`, still had the advice that drops an alias. One found a fault that I had just made: `notExistsRefusal` walked the whole statement for each `not exists`, also in a statement that runs, so 500 of them took 1.3 seconds and 10,000 took 97. It walks the subquery alone now, and only where it refuses. The test of allocations has such a statement: 15,002 bytes for each condition, and 272,565 with the fault put back.

The third round, over 6e611692, had one reviewer on Opus. It found that the walk of one select missed an aggregate in a later arm of a compound and in a nested subquery, so it is of the whole select of the `exists` now, and that the messages about a window function did not say when their rewrite does not hold.

The fourth round, over the difference from 20435e8e to 16a34e9e, had codex again, on its second try, and one reviewer on Opus. codex found the worst of it: `aggregatesOutside`, which I wrote for the first round, called itself for each `in (select 1)` of a chain, so `not exists` before a long chain still overflowed the stack. It is a loop now, and with the old one the test ends with "goroutine stack exceeds 8388608-byte limit". Both found that `json_group_array` beside `group by` still got a rewrite with other rows. codex also found an aggregate over a subquery that reads outer columns, a position in `group by`, and an alias of a condition in `having`. Opus found that in a `where` SQLite does not compute the aggregate of outer columns, so writing 1 for it is right there.

The fifth round, over 7343d99d, had codex and Opus. Both found that writing 1 for such an aggregate is wrong again when the aggregate is one of the `exists` itself, as in `exists (select p.*, (select max(p.views) from t) from p)`: following it, a `delete` with `not exists` would remove rows that SQLite keeps. So I took that advice out. An `exists` with an aggregate that can be one of another select names no rewrite now, whatever clause it stands in. codex also found that `[count](*)` passed as no aggregate, and that `group by +1` is a position too. The last commit only takes advice away, and no reviewer has seen it.

### Why

An advice that runs and gives other rows is the worst kind, so where the pass cannot tell, the message now names no rewrite.

### What worked

The first run of the pull request's checks found two more: the vocabulary needs the bare `* of a table` for the corpus, and `/internal/sql/mutation/equivalent.txt` names mutants by the function that they are in.

### What didn't work

My search for deep recursion in step 2 had no `having not (…)` and no join with a body in `from`, so it missed both walks, though I had written that there were none. A list of the functions that call themselves, taken by a script, finds them in seconds. In CI, `TestEquivalent` failed with "no such mutant: stmt/recognize.go recognizer.expression swap arguments: max(hl, hr) => max(hr, hl)", and `TestCheck_corpus` with ""* of a table" is not in the vocabulary of the README".

### What I learned

SQLite gives an aggregate to the innermost select that has one of its columns, with `group by` in the subquery too.

### What was tricky

`case when g like 'a' …` is refused, so a `like` cannot have the advice of a comparison.

### What warrants review

`joinedIn` in `/internal/sql/stmt/recognize.go`, and `recognizer.instead` with its list of when to say nothing.

### Future work

Dropped from the review: that `limit 0` over an aggregate cannot be run alone as its message asks, that `order by -g limit 3` is refused a second time for its ties with a message that says what to add, and that a test names the private function `core.replay`, which fails loudly if it is renamed.
