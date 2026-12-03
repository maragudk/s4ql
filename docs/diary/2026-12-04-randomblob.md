# Diary: randomblob

The function `randomblob(N)` in s4ql, the last missing piece of goqite's id `default ('m_' || lower(hex(randomblob(16))))` beside `strftime` (landed in #311) and `default (expression)` (another builder, branch `default-expression`). The random bytes come from the host (`host.Host`), and an expression that calls `randomblob` is computed anew for every row and every call, never once for a statement.

## Step 1: random bytes from the host

**Author:** randomblob builder

### Prompt Context

**Verbatim prompt:** (the lead's brief, abridged where it repeats the docs) "You build one piece of the Go project s4ql ... The milestone is to run the web framework glue with the queue goqite on s4ql. goqite's table gives its rows an id with `default ('m_' || lower(hex(randomblob(16))))`. `default (expression)` is being built by another builder right now (branch `default-expression`), with the expressions s4ql had before; `strftime` landed yesterday; you build `randomblob`. A small follow-up joins the three. For the diary's prompt context: the product owner, Markus, agreed on 2026-12-02 to the order of features (after the select list: date functions, then `default (expression)` with `randomblob`): "Leave out count(*) for now, otherwise agreed". ... Your task: `randomblob(N)` ... 1. `randomblob(N)` wherever an expression with a function is supported today ... 2. N is an integer expression ... 3. How often it is computed: the rule (decided; write it into the roadmap's "Order of rows and expressions"). An expression that calls `randomblob` is never a constant. ... 4. What a write stores is the bytes ... 5. Telemetry: none new. ... Judging randomness against the oracle ... SQLite's own `randomblob`, by shape ... One stream on both sides, for exact comparison everywhere else ... Freshness and the count of draws, by a counting host ..."
**Interpretation:** build `randomblob` through every layer (pass, evaluator, engine, driver), make every once-computed place compute it per row or refuse it, and judge it against SQLite in three ways: SQLite's real function by shape, a replacement function whose bytes are a pure function of N on both sides, and a counting host.
**Inferred intent:** goqite's id needs `randomblob`; Markus cares about trust in correctness, so a random function must not open a hole in the oracle comparison.

### What I did

`host.Host` had only `Uint64`. I added `Random(p []byte)` beside it: `crypto/rand.Read` in production (`/internal/host/host.go`), and in the simulation (`/internal/sim/sim.go`) the bytes of the next numbers of the seed's generator, eight per number, little-endian, so `Random` and `Uint64` draw from one sequence and a seed replays both. `sim.Scheduler.Random` delegates to its world instance, as `Uint64` does. The simulator's `procHost` embeds `*sim.Instance` and the test hosts embed `host.Host`, so nothing else needed a method. Tests: `TestNew` (production fills every byte, differs at each call) and `TestScheduler_Run` (the same seed gives the same bytes, which are those of `Uint64`, and the next number follows them).

### Why

A separate method, and not bytes built from `Uint64` in the engine, so that a test host can give the bytes of `randomblob` as a pure function of N without also deciding the direction of the scan, which the engine draws from `Uint64`.

### What worked

Everything compiled at once: every other host embeds one of these.

### What didn't work

Nothing in this step.

### What I learned

`internal/sim.Scheduler` keeps its world as an `*Instance`, so methods of the scheduler that draw delegate to it.

### What was tricky

Nothing in this step.

### What warrants review

That the simulation's bytes come from the seed's generator under the scheduler's lock, as `Uint64` does.

### Future work

None from this step.
