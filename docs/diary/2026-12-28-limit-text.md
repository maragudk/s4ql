# Diary: a limit that the text decides

A `limit` ran only where its `order by` held a primary key or a unique set without `null`. Agreed with Markus on 2026-12-25: it also runs where tied rows give the same result row. This piece of work builds the two rules of it, on the branch `limit-text`.

## Step 1: Requirements and plan

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-limit-text/brief.md and carry it out.

**Interpretation:** The brief asks for two rules. Rule 1: a column that the `where` pins by `=` counts as if the `order by` had it, so the pins and the order can hold a key or a unique set together. Rule 2: a `limit` runs where every result column depends only on the columns of the order and on pinned ones. For each I had to settle what pins, per type and per condition, and where the rules apply among joins, bodies, `distinct`, `group by`, compounds, and windows, and to refuse the rest. The checks are hand-written tests, a profile `limittext` in slot 67 in every generated check, at least eight planted bugs, the overlay check of the oracle, and a search of 100,000 statements against SQLite.

**Inferred intent:** Real applications and the established OLTP workloads write `where a = ? order by b limit 1`, and s4ql refused it although the answer is certain. The rule has to widen without one statement whose answer can change from run to run.

### What I did

I read the refusals of today in `/internal/engine/total.go`, `/internal/engine/distinct.go`, `/internal/engine/body.go`, and `/internal/engine/window.go`, the models in `/internal/sql/stmt/stmttest` that judge the same from the text, and the two research notes. I decided to put both rules in one file, `/internal/engine/pins.go`, and to have the models state them again in `/internal/sql/stmt/stmttest/limitmodel.go`.

### Why

Every order that must be total already asks one function, `rowKeys.apart`, so rule 1 is one more way for a column to count there. Rule 2 is new, since it looks at the select list, which no refusal of an order did before.

### What worked

The access needed nothing. The choice of an access already leaves pinned columns out of the order, so the statements that now run also stop early.

### What didn't work

Nothing yet at this step.

### What I learned

`is null` cannot pin: several rows hold `null` in a unique column. `=` can pin a column that takes `null`, since a row with `null` never passes.

### What was tricky

A `real`. `0.0` and `-0.0` are equal, tie, and differ in their bits, and SQLite 3.55.0 keeps both. A pinned `real` is good for rule 1, where only the tie matters, and not for rule 2, where what shows matters.

### What warrants review

The comment at the head of `/internal/engine/pins.go`, which is the rule as built.

### Future work

None at this step.

## Step 2: The rules, their models, and the profile

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.

**Interpretation:** Build the rules test first, then the profile that draws them in every generated check, with a generator that states the rules without looking at the engine or the models.

**Inferred intent:** Three writings of the rules, by the engine, by the models, and by the generator, so that a mistake in one shows as a difference.

### What I did

`/internal/engine/pins.go` has `pinsOf`, `decided`, and `reads`; `total.go`, `distinct.go`, `body.go`, `window.go`, and `operator.go` ask them. `TestEngine_limitDecidedByText` in `/internal/engine/pins_test.go` has each rule and each exclusion against SQLite, and the rows read. `/internal/sql/stmt/stmttest/limittexts.go` is the profile: it starts from a statement that is decided, changes it at one place now and then, and expects the refusal, followed by the statement it came from. Ten planted bugs are in `limitBugs` in `/internal/engine/bugs.go`.

### Why

A statement that differs from a decided one in a single place is where a wrong rule shows.

### What worked

The generator found mistakes in the models rather than in the engine, which the hand-written tests had covered.

### What didn't work

- The profile `uniqueorder` failed at 400 sequences: its generator expected refusals that the new rules take. `/internal/sql/stmt/stmttest/uniqueorders.go` now knows the pins, which moved its digest.
- `stmttest.WithLeaves` flattens an `or` into its sides. A rule that ran on its result took a side of an `or` for a pin. The models read the statement as it was written.
- The models of joins and windows held no `real`, so they answered "a column of the type REAL outside of LIKE" and "its model does not hold it", first in the engine's checks and then again in the driver's, where `Reals` was set for the profile `forward` alone.
- `tiedReal` was found by 1 seed in 100, until the generator listed and ordered by a `real` more often. After that each of the ten was found by 17 to 81 of 100.
- `go test -short ./internal/engine` stopped after ten minutes with Go's own timeout beside another run. It needs `-timeout`.

### What I learned

A `limit` inside `exists` can never show which row it took, so it needs no order.

### What was tricky

A unique set that takes `null` under a body. The set counts by its pins, but the event of the statement has to name the indexes that it needs, and the body passes on only the sets that it shows. A body that shows no whole set is refused.

### What warrants review

`build.decided` and `build.fixed` in `/internal/engine/pins.go`, and the two places that clear the pins: an insert with `on conflict`, and a body around another.

### Future work

`/docs/todo/key-lookups.md` lists what stays refused. The largest is a join whose tables decide each other: `on u.id = p.user_id order by p.id`.

## Step 3: What the review found, and what the checks count

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.

**Interpretation:** Run the panel once over the two commits, one reviewer on Claude Opus and one on `gpt-6.3-astra` through codex, check each claim against SQLite, and fix those that change an answer or a truthful event.

**Inferred intent:** The rules may run a statement only where SQLite can give no other answer.

### What I did

Both reviewers found that a `distinct` with a `real` in its list ran under the new rules, although it shows the first of the equal rows that it reads, and `0.0` and `-0.0` are equal. The same holds for a pinned `real` of a `group by`, a `union`, or a `union all` in `from`. `distinct.zeros` in `/internal/engine/distinct.go` and `uniqueSet.zeros` in `/internal/engine/unique.go` refuse both now. `pins.off` keeps `insert ... select distinct ... on conflict` at the rule that it had. The event `statement.order.unique` named an index that the statement did not need, where both rules decide it, and left one out of a body that shows a single unique set; `eitherNeeds` and `apart` in `/internal/engine/total.go` correct that. The models and the generator in `/internal/sql/stmt/stmttest` state the same rules in their own terms. Each fix has cases in `/internal/engine/pins_test.go`, `/internal/engine/unique_test.go`, or `/internal/engine/insertselect_test.go` that failed before it.

### Why

An order that names every column of the list ran on `main` too, and still runs, so the rule applies only where a statement needs the new rules.

### What worked

Running a search of my own against SQLite, with the statements drawn by a separate generator, on every index path, in both directions of SQLite, and with the bits compared. Its first round, before the fixes, had shown the same signs of zero as the reviewers. Two rounds of 120,000 statements after them, with bodies of a `group by`, a `union`, and a `union all` too, found 74 comparisons that differ, each the same on `main` (76f0c22d) and each a `distinct` that shows another zero. `main` refused 203,983 of the 240,000, and 72,986 of these run now; none that ran on `main` is refused.

The five overlays of the oracle, an engine without rule 1, one without rule 2, an SQLite that fails on the form, a model that takes `is null` for a pin, and a generator that forgets the `real`, each failed every sequence of `limittext` that finished.

### What didn't work

- `TestDifferential` counted what decides a `limit` nowhere: the count stood in `pair.stepAlone`, which returns early for nearly every statement of the profile. It is in `pair.checkModel` now. The kinds would have had no floor for "a pin of a key", and nothing would have said so.
- `TestLeftJoinRefusals` and `TestJoinChainRefusals` in `/internal/engine/join_test.go` failed with `Expected "not supported", but got ""`: they listed only ordered columns under a `limit`, which runs now. They list another column.
- The recount of `TestDifferential` stopped with `no run reaches "reached: in: an order of a select that needs several unique indexes", which is required, three times`: the event names fewer indexes where the list decides too.
- `TestSimulation` failed in one seed of the profile `insertselect` with `the insert gives "s4ql: not supported: ON CONFLICT in an INSERT of a SELECT without ORDER BY whose rows can meet (at offset 181)", and the rules refuse it with []`. `tieOf` in `/internal/sql/stmt/stmttest/joinmodel.go` asked the rule of a `limit` a second time, for the message, and lost there that pins do not count. `TestMeetRefusal` has the cases now, and showed the same mistake for a `distinct`.
- The planted bug `pinPart` failed at 1,000 seeds: two seeds of it showed as a window function that draws no direction, which one pinned column causes by making its order total. That is one of its symptoms now.
- The first full run of `/internal/engine` failed in `TestDifferential_plantedBugs/constantsServeNothing`: `pinsOf` read the flag of that bug, which is of the access, and refused a `limit` that the text decides. `TestEngine_joinedBodyRefusals` there and `TestPair` in `/internal/sqlite/crosscheck/drivercheck` expected what the old rule gave, for `select g.k ... order by g.k, o.u limit 1` and for a `limit` under `where v1 = (select ...)`. The targeted runs before had missed all three.
- The generator named the unique indexes of `lines` by the wrong numbers, so an index path that it forced did not exist.

- `main` moved during the last runs, with the profile `bodychains` in slot 68 at the same places as `limittext`. The conflicts were in the lists of profiles and in the counts, and the four recounts ran again on the merged tree.

### What I learned

SQLite's own answer for equal rows with both zeros depends on the index that it reads by. s4ql has shown another zero there since before this branch, for a `distinct`, a `group by`, or a `union all` that reads by another index than SQLite.

### What was tricky

Keeping apart the differences that are older than the branch. The search runs each statement on `main` as well.

### What warrants review

`distinct.total` in `/internal/engine/distinct.go`, which tries the rule without pins first, and `canBeReal` in `/internal/sql/stmt/stmttest/bodymodel.go`, which has to say `real` for every expression that can give one.

### Future work

None beyond `/docs/todo/key-lookups.md`.
