# Diary: Leftovers of the oracle's work

The open findings that the stricter checks of 2026-12-25 and 2026-12-26 left behind: a seed of the simulation, sums, the order of two `union all` in one join, refusals that are not needed, and rows where SQLite fails at extreme sizes. No new feature.

## Step 1: Sums, joins of a `union all`, two lifted refusals, and long records

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at `handoff-leftovers/brief.md` and carry it out. The brief:

> # Brief: the open findings on answers, after a week of merges
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/leftovers`, on the branch `leftovers`, new from `main` at 5f6ded83. Work only there. Commit; when done, push the branch; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/leftovers/` only; delete only that. Another builder works at the same time; at most two test processes at once. Do not start the Nightly or Mutation workflows.
>
> Read first: `AGENTS.md` (its Memory section binds you), `docs/spec.md`, `docs/roadmap.md` ("Order of rows and expressions"), `internal/engine/README.md`, `docs/todo/oracle.md`, `docs/todo/answers.md`, `docs/todo/aggregates.md`. Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of this work's diary from this brief.
>
> This is consolidation: no new feature. The spec: s4ql gives SQLite's answer or an error, never another answer; it may fail where SQLite answers; it may give rows where SQLite fails only where its written order of evaluation explains it. Since 2026-12-26 a refusal names the unsupported form only (`not supported: WHAT`), with no advice; add none. Nothing is built for state that no writer produces.
>
> ## The items, in this order
>
> 1. **A possible engine fault, first:** without a planted bug, `TestSimulation` seed 4611686018427404366 (workload `default`) gives rows before an overflow where SQLite's raised text gives none (`docs/todo/oracle.md`). Replay it, reduce it to one statement with data, and class it: a fault of the engine (fix, test first), of the check (fix), or a difference a written rule allows (register it with its demonstration).
> 2. **The open findings on sums** in `docs/todo/oracle.md` (three), and the one recorded there by the last integration: a real beside a body with a sum can differ unnoticed by the text check.
> 3. **Order of ties:** two `union all` in one inner join tie in another order than SQLite's, and no generated check draws `CarryItems`: make a profile draw it, then fix or refuse what it finds.
> 4. **Needless refusals** that reviews named: `level.signed` refuses `r - 1`; `min(y.a), min(y.b)` of one column (from 100bfa70). Let them run only if you can show by a search against SQLite that the answers match; otherwise leave them and say why.
> 5. **From `docs/todo/answers.md`:** rows where SQLite fails at extreme sizes (a string over 0.5 GB under `group by s, r`; a group record of over 1,000 parts). Decide each by the strictness rule: if a cheap refusal or SQLite's error can be given, give it; if it needs machinery, record it as a known difference in the register and stop.
> 6. **Do not decide, only report:** the sign of a group's zero can be that of another SQLite path (91 in 60,000 statements; SQLite gives each with `cross join`). The lead puts that to Markus. Say what you learn about it on the way.
>
> For every engine change: a hand-written test compared with SQLite, the generated checks holding it (a draw and a planted bug with a narrow symptom, found by more than one seed in twenty), and a search of your own of some thousand statements of the touched form against SQLite, counted by class. Run the shards of the profiles you touch for `TestDifferential` (`-sequences 400`) and `TestSimulation` (100 seeds), your planted bugs at 1,000 seeds, and the recount if rows move (never hand-edit a count file). A dropped floor needs a dated comment and is listed in the report; prefer strengthening the draw.
>
> ## Review and report
>
> fabrik's `code-review` skill; Gemini is cancelled: one Claude sub-agent **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one topic per prompt). Fix what matters, each with a test that fails first. If an item's right behaviour is undecided and changes what a caller sees, write the question in the report (`STATUS: question`) and wait in your tab.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-leftovers/report.md`, first line `STATUS: done` or `STATUS: question`, under 600 words: per item, what it was (with the statement), what you did, and the numbers; what a caller sees change; floors, symptoms, and register entries added; every command with result and duration; the review by family with model and commit; open points; commits.

**Interpretation:** Six items: fix or refuse, each with a hand-written test, a draw, a planted bug, and a search of my own against SQLite.

**Inferred intent:** Close what the audits of the oracle left open, so that a difference from SQLite is either gone, refused, or in the register.

### What I did

**The seed 4611686018427404366** was a fault of the check. SQLite gives the rows of the groups before a sum that overflows too, and the raised text of the check did not. The check now takes the rows before such an error from SQLite's own sums (`b89e0506`).

**Sums of reals** (`0073e251`): a sum of another path is held to the bit, also where a `limit` keeps another group and where a key is computed from the sum.

**Two `union all` in one inner join.** SQLite writes the join once for each arm, so its rows come arm by arm, and s4ql runs one loop within the other. Where the rows are equal but for the sign of a zero, a `row_number()` or a `limit` could show another one. `/internal/engine/joinedbody.go` refuses that in `level.oneOrder`. The search found more: with one `union all` after the first item, a `distinct`, a `group by`, an aggregate over a body with the join, and a `union` show another first zero too.

**Two needless refusals** are lifted. `x - y` is `-0.0` only for `-0.0` and a zero, so `r - 1` never is. `min(y.a), min(y.b)` of one column decide on one row whether SQLite takes them for one call or two, unless a call of another value stands between them.

**Long records.** `Select.Merge` drops a term of a `group by` that has the value of an earlier one, and `GroupRepeated` now counts it, so that the length of SQLite's record is checked with it. The same for a body that s4ql streams would need the columns beside each value, so it is the entry `streamed-group-record` of the register.

**The checks.** `/internal/sql/stmt/stmttest/crossed.go` draws the forms from a second stream, so the other statements of the profile stay the same. Eight planted bugs hold the changes.

### Why

s4ql gives SQLite's answer or an error. Two of the items gave another answer, one gave rows where SQLite fails, and two refused what was right.

### What worked

Searches of some ten thousand statements per form, counted by class, found forms that a rule had missed before a reviewer did, though not all of them. A planted bug that no seed found was twice a sign that the check could not see the fault at all: `carriedItemsLost` needed a demand for each carried value, and `callsTaken` needed the rule that rows are wrong where SQLite fails on every path.

### What didn't work

- The first draws came from the stream of `crossed` itself. Every other statement moved, and two old gaps of the check showed up at new seeds, which hid what the change did. A stream of its own ended that.
- `differenceUnsigned` and `callsTaken` were found by 0 of 200 seeds. The zero that s4ql picks beside a `min` was SQLite's by chance in every drawn form. The arm of a `union`, for which SQLite sorts and computes the term again, shows it.
- The planted bugs of `level.signed` did nothing at first, since `level.bugs` was not set on the innermost level.
- The driver's check failed in 30 sequences of 150 with `s4ql: not supported: join without a lookup on zeros`: I had drawn `zeros` on the right of a join by a column without an index. The engine's checks had taken the refusal, so those draws tested nothing.

- After the fixes, `unionsJoined` was found by 41 of 1,000 seeds. A larger share of `union all` joins brought it back above one in twenty, and took `differenceUnsigned` to 49, so three draws moved before every bug was above 50.
- One draw in four of the grouped joins named `x.h`, which that body does not have, so SQLite's `no such column: x.h` was all it tested. Joining by the computed `x.g` instead failed the check: s4ql holds such a body and computes all its columns, on `main` too, which is a known difference that `Raised` does not know there. The draw joins by `x.k` alone now.
- `level.shows` read `l.list.items` at first and panicked with `index out of range [7] with length 7` in my search, on a statement that no test had. It reads the results of the select now.

### What I learned

A record of SQLite's sort has a value once for each term of the text, and an index on the column does not spare the sort for `group by s, r` of one column, where the primary key does. SQLite also reorders the terms of a `group by` to fit an index, and then sorts the groups again for an equal `order by`. In a join, s4ql did not count that second record.

### What was tricky

Which zero a query shows is decided in SQLite by the plan, and the automatic index is part of it. A difference is a fault only if no path of SQLite's gives it, so each search ran every differing statement again on other paths.

### What warrants review

`level.oneOrder` and the loop over `decided` in `level.checkWritten`. In the checks, the clause of `judgeText` that takes an error of a group for a row of another path, and its twin in the driver's `textOutcome`, which has no paths to run and takes the error as it is.

**Self-review.** One Claude reviewer on Opus and one codex reviewer on `gpt-6.3-astra`, in three runs by topic, read the branch at `3f274b5c`. Both found that `level.oneOrder` stopped one level too early. A `limit` of a compound, or of a body, whose arm has a join with one `union all` ties in another order too, since the arm left out the key of the first item. Both also found that a sum of reals shows the order without any zero. Codex added `min(k * 0.0)`, whose zero comes from integers, the items beside such a body, and the row that stands for a group beside a window function. Claude added what was refused for nothing: a `distinct` without a real, and `max(z + 0.0)`. I rewrote the rule and its twin in `/internal/sql/stmt/stmttest/unionjoins.go`, with a failing test first, and changed the end of the message to `whose order shows`.

Both found that the record of finished groups was counted once too few or once too often, by the order of the names. The merged select does not say which name stood where, so the record has a least and a greatest length now, and between the two s4ql refuses. In the checks, a `limit` excused an error that s4ql did not give although a window function reads every row first, and the driver's check took any error of a group. Both are narrower.

The first full run failed in `TestPair_checkWindow`: a `limit` keeps a result column beside a window function from being computed for the other rows, so `Raised.Windowed` leaves those out of what a window reads first.

A second codex run read the fixes at `e420419f`. It found one more other answer, a scalar subquery in the result that gives the zero of the outer row, and one that my fix had brought in: `order by max(a), max(b)` of one value no longer counted the second. Both are fixed with a failing test, as are `julianday()`, which is a real without an operand, a condition of a `case`, and `x.*`, which were taken for reals that show. The refusal of a long record can still come after the first groups, on `main` too, and that is in `/docs/todo/oracle.md`.

I left four gaps of the checks that no draw reaches, listed in `/docs/todo/oracle.md`. A last finding is older than this branch and not decided: SQLite 3.55.0 merges the rows of `c` into `a union b union all c` in a body, and s4ql gives them last. It is in `/docs/todo/union.md`.

### Future work

- Decide what `a union b union all c` in a body does where its order shows.
- Refuse a long record of finished groups before the first row.
- A sum of integers over a join with a `union all` can overflow in SQLite's order alone.
- Three old gaps of the check of `crossed` at seeds that no run draws are in `/docs/todo/oracle.md`.
