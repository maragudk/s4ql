# Review of pull request #236, `exact-write-errors` (2026-12-01)

Independent review at 8e7af312. Read-only: nothing was pushed or commented. Every planted fault has been taken out again, and the worktree is clean.

## Fix before the merge

### 1. The "text or record too long" exemption is wider than its reason, and it hides a fault of order

**Where:** `pair.writeOrder` in `internal/engine/expression_test.go`, the line `if got.err == tooBig { p.count(writeOrderTooBig); return false, "" }`.

The exemption depends only on what the engine answered, not on what the walk found. Any write where the engine gives `string or blob too big` goes back to the SQLite comparison. SQLite does not stop on an arithmetic quirk, so it reaches the same too-big text. A fault in the engine's order that turns the due arithmetic error into a later too-big text therefore passes. The stated reason is that the rules of text are open, but the roadmap leaves only *text without a column* open. Text with a column follows the general rules (rows forward, conditions, SET, operands left to right), and those rules decide the case below.

**Reproduction** (a temporary test, built with `newInstanceLimited(t, engine.Options{}, nil, 1000)` and `newPair`):

```
create table m (k int primary key, i int, s text) strict, without rowid
insert into m values (1, 9223372036854775807, 'x')
insert into m values (2, 0, '<600 × y>')
update m set s = s || s where i + 1 > 0
```

- Correct engine: `integer overflow in +` on row 1. The pair counts it as "judged" and "due and given".
- With fault (e) planted (`case !query: how.backward = true` in `Engine.reading`): row 2 is read first, its change gives `too big`, and the pair **passes**, counted as `exact write errors: loose, a text or a record too long`.

At 400 sequences the builder counted 283 such writes (231 in `textfunctions`). In those writes every fault of order is invisible.

**Proposed fix:** accept `too big` only where text could come first. Two options:

- *Cheap:* in `FirstFailure`, where it finds a failure `f`, run one more query over the rows in the walk's order up to and including `f`'s row. It asks whether any concatenation or call with a column on those rows, or any constant text, is longer than the instance's limit (`length(...) > limit`; the walk already runs unlimited). If none is, `too big` is wrong and the write fails.
- *Exact:* give `ExprConcat` and `ExprCall` with a column a step code of their own in `quirkCode` (`length(l) + length(r) > limit`, and for `lower` `length(x) + 1 > limit`). Text with a column is then judged by the walk itself, and only constant text and the length of a record stay loose.

If neither goes in now, record the exemption in `docs/todo/exact-errors.md` as hiding any fault of order in a write that also has a too-long text, not only an open question about text.

### 2. The walk follows the engine, not the roadmap, for a constant NULL in SET

**Where:** `FirstFailure` in `internal/sql/stmt/stmttest/arithmetic.go`, the block `if update && !perRow { ... nullFor ... }`, which mirrors `update.check` and `update.perRow` in `internal/engine/operator.go`.

The roadmap says: "A value of `set` without a column that is `null`, for a column that does not take `null`, fails before any row changes, once the update finds a row." It sets no condition. The walk and the engine apply this rule only where *no* value of SET has a column. Otherwise the NULL is caught by the NOT NULL check of each changed row, which comes after every WHERE when the update does not change its rows in one pass. Engine answers, with the walk agreeing (the pair counts all three as "due and given"):

```
create table m (k int primary key, a int, b int not null) strict, without rowid
insert into m values (1, 1, 1); insert into m values (5, 1, 1)
update m set k = k,     b = null where 10 / (k - 5) < 0   -> division by zero (row 5)
update m set k = k + 0, b = null where 10 / (k - 5) < 0   -> division by zero (row 5)
update m set k = 7,     b = null where 10 / (k - 5) < 0   -> NOT NULL constraint failed: m.b
```

By the roadmap's sentence all three should fail NOT NULL, since the update finds row 1 first. Because the walk copies the engine's split, it agrees with the engine whatever the fault in this area, so it does not judge independently. The behaviour is consistent and deliberate (see the comment on `update.check`), so the cheap fix is in the roadmap's words:

- Add to that sentence "where no value of `set` has a column; otherwise each row that it changes checks it with the others, as above".
- State what "finds a row" means: the first row, in the order of the access, that the WHERE holds for, before the WHERE of any later row is evaluated, also for an update that otherwise evaluates every WHERE first. The third statement depends on exactly that.

If the roadmap's sentence stays as written, the engine and the walk are both wrong.

## Acceptable for now

- **Places where the walk decides something the roadmap leaves unsaid**, all matching the engine:
  - A constant subexpression inside an expression with a column, such as `(2 / ?)` in `(2 / ?) / (k - i)`, is computed per row, not once (`walk.constants` checks `HasColumn` only at the top of each value of SET and each side of a comparison). The roadmap's "an expression without a column is computed once" could be read to include it. One phrase in the roadmap would settle it: "a value of `set` or a side of a comparison without a column".
  - NULL as an operand gives NULL before a division by zero is checked (`NULL / 0` is NULL). That is SQLite's answer, so it is right, but it is not a rule of order.
  - Rows are ordered by SQLite's `ORDER BY` over the index columns and then the primary key. This assumes that s4ql's index order equals SQLite's, including NULL placement with `desc`. -0.0 is stored as 0.0 (`internal/core`), so it does not split ties. I did not check NULLs under a descending index.
- **Rules of the roadmap that the walk does not model**, all named in the todo: the length of a record; the uniqueness of a new key; text too long; subqueries; upserts; selects. A write in a read-only transaction is skipped in `writeOrder`.
- **The UNIQUE exemption** (`isUpdate && f.Changed > 0 && UNIQUE`) would also pass a fault that skips the due error and meets UNIQUE on a *later* row. The SQLite comparison catches it in most shapes, because SQLite stores a real into an INT column and fails with a type error. It counted 16 at 400 sequences. One query could narrow it: do the new keys of the first `f.Changed` rows in the order of the change collide? This is not needed now.
- **The other exemptions:** "access the model does not take", "path the test forces", and "walk SQLite refuses" depend on the model or on test flags, not on the engine's answer, and each counted 0. They cannot hide an ordinary arithmetic error.
- **Rows that fail at the same operator with the same kind cannot be told apart**, because the error message carries no row. This is inherent to the message and stated in the todo.
- **Nothing got weaker** (question 4):
  - The removed floor "arithmetic of a write whose evaluation error the model's access judges" is unreachable in the generated tests. `pair.justify` now sees a write's evaluation error only after the walk gave `ErrNoAccess` or was refused (0 each at default size). A write with a subquery never had a guard (`modelAccess` refuses subqueries). Only `-scanall` or `SetPath` would reach it again.
  - Selects and subqueries return `false` from `writeOrder` before anything else and go to `pair.justify` as before. Upserts go through `checkUpsert`, which is untouched.
  - In the success branch, when `writeOrder` decides, it skips `pair.due`. The excuse stays "", so SQLite's comparison still runs, and `writeOrder` with `f == nil` covers everything `due` checks for a write.
  - In the error branch, `writeOrder` with `f == nil` is "judged" and the SQLite comparison follows.
  - No path that used to fail now returns early.

## Planted faults

Each fault was planted in the production engine on its own and taken out again. "Unit" means `go test -count=1 -run '^(TestPair_arithmetic|TestEngine_arithmetic)$' ./internal/engine/`. The `stmttest` package does not import the engine, so engine faults cannot affect it; I ran it once, and it passes.

| Fault | Where planted | Caught by | Judgement |
|---|---|---|---|
| (a) right operand before left | `Bound.evalNode`, `internal/expr/expr.go` (global) | Unit: `TestPair_arithmetic`, hand-written (`delete … (9223372036854775807 + k) + 10 / (k - k) > 0`) and generated | new |
| (b) conditions last to first | `filter.holds`, global | Unit: older select checks first (`justify`, `due`) and `TestEngine_arithmetic` | older |
| (b′) same, writes only (flag set in `build.change`) | `filter.holds` | Unit: hand-written and generated | new |
| (c) SET last to first | `update.newRow` | Unit: hand-written and generated; also `TestEngine_arithmetic` | new + older |
| (d) NOT NULL after each SET value, before the rest | `update.newRow` | Unit: generated only (no hand-written case has a NOT NULL); also `TestEngine_arithmetic` | new + older |
| (e) writes read backward | `Engine.reading`, `case !query` | Unit: hand-written (delete) and generated (update) | new |
| (f) WHERE constants before SET constants | `build.change`, `computeAndReach` before `u.evalConstants` | Unit: **only** `TestEngine_arithmetic`; `TestPair_arithmetic` passes (no case). `TestDifferential` and `TestConn_differential` at default size: both fail, by the new judgement ("…before any row") | older; new only in the differential tests |
| (g1) should evaluate every WHERE first, does one pass | `build.changeOrder`, first return `onePass: true` | Unit: hand-written and generated | new |
| (g2) should do one pass, evaluates every WHERE first | `build.changeOrder`, `onePass` false on both other returns | Unit: generated only | new |
| (h) a later row's error instead of the first (writes only) | `filter.rows`, keeps the last error | Unit: hand-written and generated | new |
| (i) error swallowed when no later row matches (writes only) | `filter.rows` | Unit: hand-written and generated ("…was due") | new |
| Exemption probe: (e) on the too-long-text case above | `Engine.reading` | **Survives**: counted "loose, a text or a record too long" | none (finding 1) |

Gaps in the hand-written cases that a builder could add cheaply: a constant of SET against a constant of WHERE, which would catch (f) in `TestPair_arithmetic`; a NOT NULL against a later SET value (d); and a one-pass update whose change fails before a later row's WHERE (g2).

## Cost

One run each, on the Mac Mini with other work running:

| | origin/main | branch |
|---|---|---|
| `TestPair_arithmetic` | 5.29 s | 4.89 s |
| `TestDifferential` (default size) | 72.95 s | 73.51 s |

The difference is within noise.

## What I did not look at

- I ran no nightly sizes, simulation, mutation testing, or fuzzing, and no `TestDifferential_plantedBugs` or `TestSimulation_plantedBugs`.
- I did not read the `.tsv` recounts or `TestFirstFailure` in detail. I did not check the NOT NULL comparison's parse of SQLite's message beyond reading it.
- I did not check NULL ordering under a descending index against the engine.
- I did not review `docs/` wording.
