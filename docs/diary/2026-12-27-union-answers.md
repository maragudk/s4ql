# Diary: Answers over `union` beside `union all`

Three open findings where s4ql gave an answer that SQLite does not, or a refusal after rows: the order of `a union b union all c` in a body, an integer `sum` over a join with a `union all`, and the record of a finished group over the length limit.

## Step 1: The order of the arms, sums in any order, and an error for the long record

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at `handoff-union-answers/brief.md` and carry it out. The brief:

> # Brief: three open answers that differ from SQLite's
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/union-answers`, on the branch `union-answers`, new from `main` at 17888d53. Work only there. Commit; push when done; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/union-answers/` only; delete only that. Another builder (`test-debt`: symptoms of planted bugs, floors, the nightly) works at the same time; at most two test processes at once. Do not start the Nightly or Mutation workflows.
>
> Read first: `AGENTS.md` (its Memory section binds you), `docs/spec.md`, `docs/roadmap.md` ("Order of rows and expressions", "Of equal rows"), `internal/engine/README.md`, `docs/todo/union.md`, `docs/todo/oracle.md`, `docs/todo/answers.md`. Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief.
>
> The spec: SQLite's answer or an error, never another answer; s4ql may fail where SQLite answers; it may give rows where SQLite fails only where its written order of evaluation explains it. The pinned SQLite is 3.55.0. A refusal names the unsupported form only (`not supported: WHAT`), with no advice. "When a function or form has quirks, be strict and refuse." Nothing is built for state no writer produces.
>
> ## The three items (the last builder's report: `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-leftovers/report.md`, section "Open, for you")
>
> 1. **Another answer than SQLite's:** SQLite 3.55.0 merges `c` into `a union b union all c` in a body; s4ql gives `c` last. `select min(z)` over it can give `-0.0` for `0.0`, and `sum(v)` rows for an overflow (`docs/todo/union.md`). First establish exactly what SQLite does and when (which mixes of `union` and `union all`, in which positions, in a CTE, a subquery in `from`, at the top level). If one rule makes s4ql give SQLite's rows in SQLite's order for every such compound, build it; if SQLite's behaviour depends on its planner, refuse the mixed compound where the order can show and let it run where it cannot (decide that from the text, conservatively).
> 2. **An integer `sum` over a join with a `union all`** can give rows where SQLite overflows on every path. Make s4ql fail as SQLite does, or refuse.
> 3. **The refusal of a long ORDER BY record can come after rows** have been returned, against the roadmap (a refusal comes before any row); also on `main`. Make it come at planning, or, where only the data can tell, make it an error of evaluation with SQLite's message if SQLite has one for the case.
>
> Also: the commit 4d7c3742 on `main` (from the last builder) had no panel review; include it in yours.
>
> For every engine change: a hand-written test compared with SQLite; the generated checks holding it (a draw in a profile slot of your own, 65, named `unionorder`, and planted bugs with narrow symptoms, each found by more than one seed in twenty at 1,000 seeds); a search of your own of some tens of thousands of statements of the touched forms against SQLite, counted by class, with zero left of "another value" and every "rows where SQLite fails" explained by a written rule or fixed. Run the shards of the profiles you touch for `TestDifferential` (`-sequences 400`) and `TestSimulation` (100 seeds), and the recount if rows move (never hand-edit a count file; no floor lowered without a dated comment, listed in the report). Update `docs/dialect.md` through its generator and the catalogue for new refusals; the roadmap for the rule; `docs/todo/union.md`.
>
> ## Review and report
>
> fabrik's `code-review` skill; Gemini is cancelled: one Claude sub-agent **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one topic per prompt). Fix what matters, each with a test that fails first. If the right behaviour is undecided and changes what a caller sees beyond this brief, write the question in the report (`STATUS: question`) and wait in your tab.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-union-answers/report.md`, first line `STATUS: done` or `STATUS: question`, under 600 words: per item the statement, SQLite's behaviour as established, what you built or refused, and the search's numbers; what a caller sees; floors, symptoms, register entries; commands with result and duration; the review by family with model and commit; open points; commits.

**Interpretation:** Three items: establish what SQLite does, then do the same, fail as it does, or refuse, each with a hand-written test, a profile of generated statements with planted bugs, and a search of my own.

**Inferred intent:** Leave no statement for which s4ql gives an answer that no path of SQLite's gives.

### What I did

**The order.** SQLite's `multiSelect` runs a compound that has a `union` and a `union all` through `multiSelectByMerge`: it sorts each arm by every column, ascending, and merges them, and of equal rows the earlier arm's comes first. It does so in a CTE, a subquery in `from`, a held body, and at the top, whatever the planner chooses. So it is one rule, and s4ql now sorts such a body (`level.sortsArms` in `/internal/engine/compound.go`). At the top the order is open in both, so a statement streams the last arm as before.

**The sum.** SQLite can write a join with a `union all` once for each arm, and then adds the integers up in another order. s4ql adds the values above 0 and those below apart, and fails where one of the two overflows, which is where some order of the rows does (`/internal/engine/sum.go`).

**The record.** The refusal needed the data, so it could come after groups. It is SQLite's `string or blob too big` now, an error of evaluation, and the entry left the catalogue.

**The checks.** The profile `unionorder` (`/internal/sql/stmt/stmttest/unionorders.go`) draws the three forms, and their text judges them, as with `crossed`. Slot 65 needed a third block of seeds.

### Why

s4ql gives SQLite's answer or an error. Two items gave another answer, and the third refused after it had given rows.

### What worked

Reading `sqlite3.c` before measuring: the merge explained the sorted arms too, which no brief mentioned, and with them the zero of a group in an arm.

### What didn't work

- The sort had no effect at first: a compound that starts with an arm of its own was merged into the select around it by `Body.merges`, which never sorted.
- The first planted bug of the long record was found by 0 of 60 seeds. My draw grouped by two names of one text, whose record is already too long for the `group by`, so the check of the finished group never ran. A list that repeats the text, over an index in another order, reaches it.
- `go test` of the whole engine package beside the planted bugs at 1,000 seeds hit its timeout: `panic: test timed out after 20m0s`.
- The driver's check failed with `database is locked` and `cannot start a transaction within a transaction`: `pair.trial` took a text that starts with `with` for a write.
- The fixture of the overflow in `TestEngine_compoundMixed` did not overflow in either order, so the test held nothing there. A reviewer worked the sums out. `-2` in place of `0` does.
- My rule for ordered groups in the check took any `string or blob too big` of SQLite for that of the record. `TestEngine_valueSearch` drew a `randomblob(1001)` in a scalar subquery that SQLite computes and s4ql does not. The rule asks now whether the statement has the error without its `order by` too.

### What I learned

An integer `avg` over the same join gave the same bits in every order of 4 to 1,000 values that I tried, so it needs no rule.

SQLite's order is fixed in the select of an `insert` as well, which decides a state under `on conflict`. The rule that the order there is drawn is older than this branch, so I left it and wrote it down.

### What was tricky

Telling a fault from another path. Each statement that differed ran again without the automatic index, with the join turned, and on each path of `pathAnswers`. What was left is the order of a window in a body, which has a written rule.

### What warrants review

`level.sortsArms` and `Body.merges`, the refusal that now covers the arms of such a compound also in a statement, and the two rules of `judgeText`: `SplitSums` and `sortsTooBig`.

**Self-review.** One Claude reviewer on Opus read the branch at `19c48f1b` and the commit `4d7c3742`, and ran 149,000 statements of its own against SQLite. One codex reviewer on `gpt-6.3-astra` read them in three runs, by topic: the engine, the checks, and the earlier commit.

Neither found another answer in the three items. What they found in the checks is fixed: the driver's check took the row of a sum without a `group by` that overflows; the check took rows for ordered groups where SQLite's record is too long, which the new planted bug `longGroupsGiven` holds now; and `Raised.Windowed` left out an aggregate and a result column that the `order by` names, both of which s4ql computes for every row. `SumsJoined` for the whole statement is written down.

Both found that the length of SQLite's sort of an arm is not checked, which is the known difference `sorted-record`. Claude found that a `row_number` in a body also decides the sign of a zero, that the rows of an `insert ... select` with a `union` have a fixed order in SQLite, and that the refusal of a long `distinct` can come after rows. Codex worked out an integer `avg` of 18 million values that depends on the order. These are older than this branch, or beyond its three items, and are open items in `/docs/todo/`.

### Future work

- Decide whether an `insert ... select` with a `union` and an `on conflict` takes SQLite's order.
- Decide what a body with a `row_number()` does where its order shows.
- Give SQLite's error for a long `distinct`, as for the groups.
