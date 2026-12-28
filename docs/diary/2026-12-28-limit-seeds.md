# Diary: Two sequences where the engine refused a `limit` that the rules allow

Two runs at the nightly's sizes failed on `main`, each on one sequence: the engine refused a `limit` that the models of the checks take. Both had one cause, in the engine.

## Step 1: A subquery that gives a column of the statement around it

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: two sequences where the engine refuses a `limit` that the checks' rules allow
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/limit-seeds`, on the branch `limit-seeds`, new from `main` at cbe3adad. Work only there. Commit; push when done; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/limit-seeds/` only; delete only that. Another branch (`statement-cost`: kept plans and prepared statements, groups sorted in Go) is landing now; keep your change narrow, and merge `origin/main` before you report. At most two test processes at once. Do not start the Nightly or Mutation workflows.
>
> Read first: `AGENTS.md` (Memory: the nightly entry; an excuse or a symptom changes only with the cause shown; "When a function or form has quirks, be strict and refuse"), `docs/roadmap.md` and `docs/todo/key-lookups.md` on the rule of an ordered `limit` (pull request #446, merged today: a column pinned by `=` counts as if the `order by` listed it; two rules; where neither holds the statement is refused), `internal/engine/README.md`. Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief.
>
> ## The fault
>
> Two runs at the nightly's sizes fail on `main` (seen at 9239c335, by a builder working on something else), each on one sequence, with the same kind of message: the engine refuses a `limit` that the harness's rules allow.
>
> - `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400` fails; replay with `-seed 24815`.
> - `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/` fails; replay with `-replay 9601388 -workload hammer` (the README says how).
>
> Tonight's nightly will fail on them. Replay both, reduce each to the statement, schema, and data, and decide which side is wrong by the documented rule: if the rule allows the statement, the engine refuses needlessly and the engine is fixed; if the rule does not allow it, the model of the check is wrong and the model is fixed (a refusal where SQLite answers is allowed, but the engine and its model must state the same rule, and the documents too). If the two sequences have different causes, treat each. Then look for the neighbours: what do the two statements have in common that the profile `limittext` (slot 67) and the older profiles draw rarely, and does the same disagreement exist in the forms next to it (the other pin kinds, a pin beside a join, a window, a body, `distinct`)? Run a search of your own of at least 100,000 statements that compares the engine's verdict (runs or refuses) with the model's for ordered `limit`s, and results with SQLite where it runs.
>
> Proof: each replay fails before and passes after; a hand test of each reduced statement against SQLite; a planted bug or an overlay that puts the fault back and is found (say by how many seeds of 1,000); `TestDifferential -sequences 400` and `TestSimulation` with 100 seeds in full, since the failures came from the full runs and not from one shard (say durations); the ten planted bugs of #446 (`pin*`, `tied*`) at 1,000 seeds; the recount if a count file changes (no floor lowered without a dated reason); lint.
>
> ## Review and report
>
> One Claude sub-agent **on Opus** and codex **on `gpt-6.3-astra`** (plain correctness wording). Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-limit-seeds/report.md`, first line `STATUS: done` or `STATUS: question`, under 350 words: each sequence's reduced statement, which side was wrong and why, the fix; neighbours found; what a caller sees (statements that newly run or are newly refused); the proof with numbers and durations; the review by family with model and commit; commits.

**Interpretation:** Reduce both sequences, decide by the documented rule which side is wrong, fix that side, and look for the same disagreement in the forms beside it.
**Inferred intent:** The engine, its models, and the documents state one rule, and the nightly fails only for a new fault.

### What I did

- **Both sequences have one cause, and the engine was wrong.** A correlated scalar subquery whose one result column is a column of the statement around it, under a `limit` whose order can tie, was refused. The outer column has one value for a run of the subquery, so by rule 2 every row that ties shows the same, and the `limit` decides nothing. The models took it.
  - Seed 24815, reduced: `select * from s4qlx where (? || detach) < (select "-- not a comment" from cascade where indexed is null limit ?)`, where only `s4qlx` has the listed column. The engine said `LIMIT without ORDER BY`.
  - Seed 9601388 of `hammer`, reduced: `select _x, _x from generated where trigger > (select filter from full order by _x desc limit 1) order by trigger limit 3`, where only `generated` has `filter`. The engine said `LIMIT under an ORDER BY that can tie`.
- **The fix.** `correlate` in `/internal/engine/correlated.go` puts the first column of the key of the inner table in place of such a result column, and `totalSubqueries` in `/internal/engine/total.go` judged that column. `inner.stands` says now that the column stands in for one of the statement around it, so the subquery shows no column of its table.
- **The models.** A search found the opposite kind of fault in them: for a scalar subquery with `distinct`, a `limit`, and no order, `orderRuleOf` in `/internal/sql/stmt/stmttest/rule.go` took every list but a lone column, so also `distinct b + s`, which can tie. It asks the shared rule now, and `SubqueryNeeds` names the unique index that such a subquery needs.
- **The generator.** `limittext` never drew the form. A correlated subquery that is refused comes again with an outer column as its list (`limitDraw.showing`), and has to run.
- **The planted bug `tiedStandIn`** puts the fault back.
- **The documents** (`/docs/dialect.md`, `/docs/roadmap.md`, `/docs/todo/key-lookups.md`, and the comment on rule 2 in `/internal/engine/pins.go`) name the outer column.

### Why

The documented rule asks whether the rows that tie can show another value. They cannot, so a refusal was needless, and an excuse in the check would have hidden it. The stand-in is a detail of the plan, so the plan has to say what it is, and the rule stays as written.

### What worked

A search of my own over the pin kinds, joins, windows, bodies, `distinct`, writes, and nested subqueries: about 240,000 statements in 4,000 sequences, of which about 116,000 ran and gave SQLite's rows and about 104,000 were refused for their order. No ordered `limit` that the models hold had another verdict in the engine. It found the fault in the models.

Both replays failed before the fix and pass after it. On the branch merged with `main` at a61d5c43, on a loaded machine: `TestDifferential -sequences 400` passed in 50 min 43 s, and `TestSimulation` with 100 seeds in 15 min 3 s, both in full. At 1,000 seeds, `tiedStandIn` is found by 139, and the ten planted bugs of the rules by 142 to 727, near their numbers before. The search and the review ran before the merge.

### What didn't work

- The first form of the generator's change drew the new form in place of one in four correlated subqueries. Each draw after it moved, and rare kinds fell below their floor: `no run reaches "reached: limittext: refused: correlated subquery: compare with = in place of IN", which is required, three times: the runs reach it limittext 2 times`. More sequences did not help, since the kind comes once in 66 of them and the old count had been luck. The form that draws nothing keeps every sequence as it was but for its last calls. Those calls cost a few kinds a hit, so `limittext` runs 120 sequences in `TestDifferential` in place of 80, and 90 seeds of `hammer` in place of 40. No floor was lowered.
- An outer REAL in the generator failed seeds without the bug: `the model of joins does not hold the statement: a column outside a subquery that has the value 0.5`. `limittext` leaves it out, and a hand test has it.
- `go vet` stopped a commit on the temporary search test: `append with no values`.

### What I learned

A count in a `.kinds` file that was set as a third of one run is a matter of luck for kinds that the run reached three or four times. A change of a generator that draws nothing new is much cheaper to land than one that does.

### What was tricky

The violation of the planted bug comes from the model of joins first, and offsets are in it, so the text by which the bug is found had to start after the offset.

### What warrants review

`inner.stands` and its use in `totalSubqueries`; the branch for `distinct` in `orderRuleOf`; and whether the two new sentences in `/docs/dialect.md` and `/docs/roadmap.md` say the rule for a REAL as meant: one that is pinned or ordered can show two zeros, an outer one cannot.

**Self-review.** One Claude sub-agent on Opus and codex on `gpt-6.3-astra`, both on 19f8a6c5. Neither found a statement that runs now and can give another answer. Both found that `/docs/dialect.md` and `/docs/roadmap.md` read as if an outer REAL did not count: fixed. codex found that `existsOf` in `/internal/sql/stmt/stmttest/selectlist.go` missed an `exists` on a side of an OR or in an ON, so that the models asked for an order there: fixed, with tests. The Claude reviewer found a missing row in the table of planted bugs and three unclear comments: fixed. It noted too that no generator draws an unordered `distinct` with a `limit` inside `in`, or the outer REAL: left to the hand tests. codex also found the disagreement of the models on `distinct` of an outer column, which is under future work, and a comment on `limitDraw.one`: fixed. The generator was rewritten after the review, as said above.

### Future work

- The models refuse `distinct` of a column of the statement around it inside `exists` and `in`, with or without a `limit`, where the engine runs it (`/internal/sql/stmt/stmttest/arithmetic.go` near line 310 lacks the exemption of a set, and `/internal/sql/stmt/stmttest/correlatedmodel.go` near line 88 that of `exists`). No generator draws it, and it is older than this work.
- The rules of the scalar subquery of a write know no OR, and `BodyModel` does not know a body with `group by` under a `limit` without its order, which the engine refuses rightly.
