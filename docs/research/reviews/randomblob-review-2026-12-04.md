# Review of pull request #324, `randomblob`

Reviewed on 2026-12-04 at `b99d0c2d` (`origin/randomblob`), against `origin/main`. The diff is 71 files, +2781 and -446. I changed nothing on the branch. Everything below was run unless it is marked as not verified.

## Verdict

**Merge after fixes, and the fixes are tests only.** I found no wrong answer and no broken rule in the code. I found five planted faults that no test of the pull request catches, three of them in the guarantees that `docs/todo/randomness.md` writes down for "an update that draws". The code is right in all five places today. Nothing holds it there.

## Are statements without `randomblob` unchanged?

Yes.

- **By argument.** With `Expression.Random()` false, `PerRow()` equals `HasColumn()` and `update.draws` is false. Then `build.arithmetic`, `update.evalConstants`, `build.parts`, `update.check`, `update.newRow`, `update.run`, and `update.mayReplay` reduce to the code of `main`, line for line. The changes in `internal/expr/expr.go` are behind `placeLength` and `FuncRandomblob`. The new blob case of `scalarOf`, `protoScalar`, and `compareScalars` is reached only by a condition that has a bound expression of class blob, and the only expression of class blob is a call of `randomblob`: a blob column alone is a plain condition, and `excluded.b` becomes a plain column.
- **By test.** `TestReviewAB` (appendix) runs statements without `randomblob` and writes, in 1,793 lines, the answer, the message, the rows in the order given, the access, the count of changes, and the state after each. The output of a copy of `origin/main` and of the branch is the same byte for byte (544,376 bytes each, with `-directions=7`). It covers constants and keys and bounds, the constants of `set`, `NOT NULL`, the parts of `do update`, an update by an index that fails and is replayed, and 477 statements on a blob key and blob indexes (`=`, `<`, ranges, `order by`, uniqueness, NULL, the empty blob, prefixes, the value on either side). The 477 blob statements also agree with SQLite on both trees.

## Findings

### Wrong answer or broken rule

None.

### Gap in the tests

Each of these is a fault that I planted, one at a time, in the code of the branch. "Not caught" means that these pass with the fault in: the whole of `internal/engine` (`go test -count=1`, 3 to 4.5 minutes), the root package, and `drivercheck` and the rest of the module `internal/sqlite/crosscheck`; and `internal/sql/stmt/...` too for G1 and G5. I did not run `TestDifferential` at 400 sequences, `TestSimulation` at the nightly's sizes, or the fuzz tests beyond their seeds. `docs/todo/randomness.md` says that the generated workload writes no `randomblob`, so they would not see these either.

**G1. An update whose `where` draws, with a plain NULL for a `NOT NULL` column, is never run on a row that it finds.**

- Planted: `perRow := false` in place of `perRow := u.draws` in `update.newRow` (`internal/engine/operator.go:811`).
- Statement: `update t set h = null where u <> hex(randomblob(4))`, with `h text not null` and a row that the `where` holds for. Also `update t set h = null where b = randomblob(4)` under the fixed stream, with a row whose `b` is that blob.
- With the fault a caller sees `s4ql: internal error: the storage core refused a call that the engine had checked: invalid: NULL in the column "h" ...`. SQLite, and the branch, give `NOT NULL constraint failed: t.h`. The storage core stops the NULL, so no data is lost, but the error is the wrong one.
- Why nothing sees it: the one test of this path, `update t set h = null where b = randomblob(4)` at `internal/engine/expression_test.go:4255`, runs under the counting host, where no row matches. It checks the count of the draws and never reaches the check of `NOT NULL`.
- The rule: `docs/todo/randomness.md` line 37, "It checks `NOT NULL` on each row that it changes".
- Closed by `TestReviewOrder` in the appendix (its last five statements), which fails with the fault in.

**G2. Nothing tells SQLite's order from the order of the key for an update that draws.**

- Planted: `if o.by != nil {` in place of `if o.by != nil && !u.draws {` in `update.run` (`operator.go:867`). The update then runs in the order of the key and is still not replayed.
- Statement, with `create index t_n on t (n desc)`, a length limit of 1000, the rows `(k, n, s)` = `(1, 1, null)`, `(2, 2, 'x')`, `(3, 2000, 'y')`, `(4, 5, 'z')`, and `h text not null`: `update t set b = randomblob(n), h = s where n >= 1`.
- With the fault a caller sees `NOT NULL constraint failed: t.h` (the row of k = 1 first). SQLite, and the branch, give `string or blob too big` (the row of n = 2000 first, by `t_n`).
- Why nothing sees it: the test named "should run an update that draws in SQLite's order, once, without a replay" (`expression_test.go:4298`) expects 2 draws. The row that fails, k = 2, is the second row in SQLite's order (k = 4, k = 2) and also in the order of the key (k = 1, k = 2). So the count is 2 either way. The test catches a replay, and does not catch the order.
- Closed by `TestReviewOrder` in the appendix (its first four statements).

**G3. `draws` is not tested for a call on the side of a condition that has the column.**

- Planted: `if random(c.Value) {` in place of `if c.Expression.Random() || random(c.Value) {` in `draws` (`operator.go:1026`).
- Statement, with `t_n` as above and five rows of which four have n >= 1: `update t set m = 1 / (n - 4) where n >= 1 and randomblob(k) > x''`.
- With the fault the update is replayed after its row fails, and the counting host sees 8 draws where the branch makes 4. With real random bytes the replay can find other rows than the run did. Then a caller gets another error than the one that the run found, or the internal error of a replay that does not fail.
- Why nothing sees it: every test of an update that draws has the call in `set` or as the value of a condition (`b = randomblob(4)`). None has it inside the tested side, as in `randomblob(k) > ?` or `hex(randomblob(k)) <> u`.
- Closed by `TestReviewTestedSide` in the appendix.

**G4. No update that draws gives a row a key that another row has.**

- Planted: in `update.runIn`, where `insertNew` reports that the key exists and `u.draws` is true, the row is written with `upsert` in place of the UNIQUE error.
- Statement: `update bt set b = randomblob(8) where n >= 3` on a table with the blob key `b`, where two rows match. Both get the same key under the fixed stream.
- With the fault the second row silently takes the place of the first: a row is lost. SQLite, and the branch, give `UNIQUE constraint failed: bt.b` and change nothing.
- This fault is artificial, since the path of a new key is shared with updates that do not draw and is tested there. I list it because the brief asked for it, and because the fixed stream makes this case easy: every update of a key by `randomblob` over two rows collides in SQLite, so the comparison is exact. The pull request has none. The driver's test of goqite's id runs only where the ids differ.
- Closed by the statements of `TestReviewUpdateDraws` in the appendix that set `k` or the key `b`.

**G5. No test pins the refusal of `where randomblob(1) = randomblob(1)`.**

- Planted: `PerRow()` in place of `HasColumn()` in `comparand.hasColumn` (`internal/sql/stmt/recognize.go:1293`).
- With the fault `select k from t where randomblob(1) = randomblob(1)` and `... where randomblob(1) = x'00'` are accepted, where the branch refuses them with "value compared with a value". The engine then gives SQLite's rows for the three statements that I tried.
- This is the least of the five: the caller would get an answer where s4ql says it refuses. A line in the refusals of `stmt` would pin it.

### Minor

- **m1. The comparison of blobs by bytes is held by a unit test only.** With signed bytes, or with the length before the content, in `compareScalars`, only `TestCompareScalars` fails among the engine's targeted tests. With the length before the content I also ran `TestDifferential` at its default size and the seeds of `FuzzSQL`, `FuzzWhere`, and `FuzzChanges`: they pass. No test of the engine compares `b < randomblob(n)` with SQLite where the order of bytes decides. `TestReviewUpdateDraws` does (appendix).
- **m2. `Random()` at depth is held by a unit test and the driver's test, not by the engine's.** A `Random()` that misses a call two levels down, as in `'m_' || lower(hex(randomblob(16)))`, fails `TestExpression_Random` in `stmt` and `TestRandomblob` in `conn_test.go`. The engine's targeted tests pass, because their counted statements nest the call one level at most.
- **m3. A query inside a transaction is covered by the driver check only.** With an `Env` without random bytes at `internal/engine/tx.go:521`, only `TestSequences` of `drivercheck` fails. That is enough, and the job `crosscheck` runs it.
- **m4. The rule does not say when the `where` of an update draws.** The engine reads every row that the `where` holds for before it changes the first. So `update t set h = null where b <> randomblob(4)` on five rows draws 5 times and then fails at the first row, where SQLite's one pass would draw once. Only the count of a failed statement differs, and no caller sees it. "Their number and their order follow from these rules alone" would be true with one more sentence in the rule.
- **m5. Nothing but a convention keeps `AddTestRandomblob` out of production code.** The rule of depguard covers the Go package `fixedrandom`. `sqlite.Conn.AddTestRandomblob` is an exported method in `internal/sqlite/sqlite.go`, as `AddTestFunctions` is. No file outside the tests calls it on the branch.
- **m6. In the browser's simulator `randomblob` is seeded.** Its instances embed `*sim.Instance` (`internal/simulator/run.go`, `procHost`), so the same seed gives the same blobs. That is what a simulator should do. It is not "real randomness", and the browser has no production host. `make check-browser` passes here.
- **m7. The simulation's workload calls no `randomblob`.** The seeded `Random` is tested alone (`internal/sim/sim_test.go`), and `TestRandomblob` runs on the simulation's host without faults. No simulated run with faults, a lost lease, or a replay computes a `randomblob`. The todo records this as open.
- **m8. The second entry that left `equivalent.txt` has a twin that survives.** `update.newRow boolean: false => true` is gone because the literal is gone. `perRow := u.draws` mutated to `true` is equivalent for the old reason, and mutated to `false` is G1.

## The planted faults

Nineteen faults, each alone, none of the builder's fourteen. "Engine, targeted" is 33 tests of `internal/engine` that touch the changed code, about 20 seconds. Fourteen are caught, and five are not.

| # | Fault | Caught? | By |
|---|---|---|---|
| P1 | Every value expression of a condition is computed for each row, so no constant serves the key or a bound | yes | `TestFilter`, `TestPair_arithmetic`, `TestEngine_arithmetic`, `TestPair_text` |
| P2 | Blobs of a computed comparison compared with signed bytes | yes | `TestCompareScalars` only (m1) |
| P3 | Blobs compared by length before content | yes | `TestCompareScalars` only (m1) |
| P4 | An update that draws does not check `NOT NULL` of plain values on its rows | **no** | G1 |
| P5 | An update that draws runs in the order of the key | **no** | G2 |
| P6 | The production host fills only the first 16 bytes | yes | `TestNew` in `internal/host` |
| P7 | The simulation's host repeats one number over a blob | yes | `TestScheduler_Run` in `internal/sim` |
| P8 | A blob of exactly the length limit is refused (`>=`) | yes | `TestBound_Eval_randomblob`, `TestDifferential`, `FuzzExpr` in `internal/expr` |
| P9 | A blob longer than 8 bytes is filled by two draws | yes | the same three |
| P10 | A length of NULL gives NULL, not an error | yes | the same three |
| P11 | `Random()` misses a call two levels down | yes | `TestExpression_Random`, `TestRandomblob` (m2) |
| P12 | `draws` looks at `set` only | yes | `TestEngine_randomblob` |
| P13 | `draws` misses a call on the tested side of a condition | **no** | G3 |
| P14 | The Go twin of the fixed stream repeats after 32 bytes | yes | `TestConn_AddTestRandomblob`, `TestRegister` |
| P15 | An update that draws overwrites the row that has its new key | **no** | G4 |
| P16 | A constant of `set` that is a call or a unary operator is computed for each row | yes | `TestPair_arithmetic`, `TestPair_text`, `TestEngine_text` |
| P17 | A query inside a transaction gets no random bytes | yes | `TestSequences` of `drivercheck` only (m3) |
| P19 | `limit` computes the row after its last | yes | `TestEngine_rowsRead`, `TestEngine_arithmetic`, `TestEngine_orderBy` |
| P20 | The pass takes a comparison of two sides without a column when one calls `randomblob` | **no** | G5 |

There is no P18: I meant to make a subquery's `randomblob` count for the outer statement, and found no place where a small change does that. `draws` ignores a subquery by its type, and the builder's test counts one draw for a subquery over four outer rows.

My scratch tests catch P4, P5, P13, and P15, and not P20. They miss P16, which the builder's tests catch.

The first mutant that left `equivalent.txt`, `condition.computed`: `!c.valueFirst => true`, is killed: `TestEngine_randomblob` fails on "a value written first, once for each row".

## What I checked and found sound

**The rule, with a counting host of my own.** `TestReviewDraws` counts the draws and their bytes of about 70 statements on a core instance and a memory instance: a `where` with the call on either side, nested in `hex` and `||`; a blob key that is not used as a key or a bound; result columns after a `limit`; a sorted alias, once for each row; a subquery and an `exists`, once; `limit 0`; a read-only transaction; refusals; a failure before a row; `delete`; the parts of an upsert; and `returning`, which shows the stored blob. Every count is the rule's.

**The update that draws, against SQLite with the fixed stream.** `TestReviewUpdateDraws` runs about 75 statements, each alone and inside a transaction: updates by an index that succeed (the path that on `main` ran only in replays), keys changed to drawn values, forced collisions, a failure at a later row that leaves nothing behind in and out of a transaction, deletes whose `where` draws, upserts, and the state after a restart and a replay. All agree. The replay protected three things: SQLite's error where two rows fail, nothing left behind, and the rows found. Each holds without it. The order is SQLite's from the start (`TestReviewOrder`), the statement's savepoint takes back the rows (`writeIn`), and the keys are collected before the first change (`changeRows`).

**A differential test of my own.** `TestReviewDifferential` generates selects, updates, deletes, upserts, subqueries, and `exists` with `randomblob` in random places, over a table with an integer key and one with a blob key, blob and text indexes, and text columns fed by `hex` and `lower(hex())`, in and out of transactions. Over 15,000 sequences, about 210,000 statements: 173,426 agree with SQLite exactly in rows, total order, changes, errors, and tables; 27,476 are evaluation errors of s4ql alone (a length of NULL or below 1), after which I checked that nothing changed; 673 are refused; and the UNIQUE, NOT NULL, and "no such column" errors are SQLite's. No difference.

**N.** `TestReviewLength` runs about 80 forms of N with 18 argument values, 30 column forms over 9 rows, and three wrappers, under the default limit and a limit of 1000, against SQLite's real `randomblob`. Where s4ql gives a value (346 and 217 cases) its type and length are SQLite's. Where SQLite fails (74 and 203) s4ql gives the same error. Under the default limit 924 are refused and 330 are evaluation errors. No statement that failed in `randomblob(N)` drew. Nothing is accepted with another length or type than SQLite's. In `Bound.randomblob` the limit is checked before `make`.

**Types.** `TestReviewTypes` runs about 95 forms that mix a drawn blob with text, integers, reals, NULL, arguments, and subqueries, in `where`, the select list, `set`, and `do update`. Each is refused or gives SQLite's answer.

**Determinism and hosts.** Only `internal/host/host.go` reads `crypto/rand` or the clock outside tests. `Value.Proto()` copies the blob, and each call of `randomblob` makes its own slice, so no two values share a buffer. `crypto/rand.Read` cannot fail in this version of Go (it ends the program), so `Random` needs no error. `sim.Instance.Random` draws under the scheduler's lock, and its test holds the bytes to `Uint64`.

**The C.** In `internal/sqlite/fixedrandom.h` the loop stays inside `n` bytes, a length below 1 is 1, the limit is checked before `sqlite3_malloc64`, the cast to `int` is safe because `n` is at most the limit, a failed allocation gives `SQLITE_NOMEM`, and the function is registered as not deterministic, as SQLite's is. CI's job `asan` at `b99d0c2d` ran `internal/sqlite` (88 s), `drivercheck` (218 s), and `mattnrandom` under the address sanitizer, and passed. All 31 checks of the pull request passed.

**The tests' judgement.** The code of a step, `8*step + kind` with `kind` from 1 to 4, has no collision. With the old factor of 4 a fourth kind would have collided. Every user of `EvaluationKinds` (`expression_test.go`, `upsert_test.go`, `drivercheck_test.go`) loops over the slice. The simulation's model does not use it. The builder's excuses for s4ql's stricter errors come from a model that says which step fails, which is narrower than the blanket excuse of my own differential test.

## Where the fixed stream is blind, and whether a stream by position would help

The fixed stream gives every call of one length the same bytes. So a comparison with SQLite cannot see:

- an expression computed once where it should be computed for each row (P11 passes every test that uses the fixed stream);
- which row gets which draw, and the order of the draws;
- a drawn value used as a key or a bound of an index;
- the success of goqite's update over two or more rows. Under the fixed stream SQLite gives both rows one id and fails with UNIQUE, so only the failure is compared with SQLite. The success is checked by the counting host, the simulation's host, and the production host.

My own differential test adds a blind spot of its own: it excuses every evaluation error of s4ql, so one raised wrongly would hide. The builder's model does not have it.

A stream that depends on the number of the call cannot be compared in general. The two sides visit rows in different orders (s4ql draws the direction of a scan from a seed). s4ql evaluates the `where` of every row before it changes one, and SQLite's one pass interleaves. The two test the conditions of a row in different orders, and a condition that is false ends the row. And s4ql fails where SQLite gives one byte. It could be compared in three places: a statement of one row by its key, a select without `from`, and, as sets of values and not row by row, a select list or a `set` over every row of a table. The third is the heart of the feature, "each row gets its own". A counter for each length in the C function and in the host, with the values compared as a set, would let SQLite judge it.

The counting host is the right instrument for the rule, because the number of the draws is s4ql's own rule and differs from SQLite's with good reason in the places above. It is enough for the merge. The gaps above are in what the counted and compared statements cover, not in the instrument.

## What I did not check

- `TestDifferential` at 400 sequences, `TestSimulation` and the planted bugs at the nightly's sizes, and the long fuzz runs. The builder ran them, and CI passed.
- A browser. I read that the simulator's host is seeded, `make check-browser` builds here, and CI's jobs `browser` and `browser-test` passed. I did not open the page.
- A real bucket. `TestOpen_realBucket` fails here without credentials, as it should. It was the one failure of the root package without `-short`, also with G1 planted.
- Whether a stale build cache keeps an old `fixedrandom.h` in `mattnrandom`. The todo records the hazard. I did not reproduce it.
- A mutation round. The todo records it as open.
- Whether a `randomblob` in a subquery can reach `PerRow` of the outer statement by a path that I did not find. The count of one draw for a subquery holds in every statement that I tried.

## Appendix: the scratch tests

Each is a file of the package `engine_test` in `internal/engine`, and uses the helpers of the tests there (`newDuo`, `newInstance`, the counting host). They pass on the branch. The first, `zz_review_order_test.go`, closes G1, G2, and G3 and is the one most worth keeping as a real test. `TestReviewAB` needs `REVIEW_AB_OUT`, the file to write, and fails without it; as a real test it would compare with a golden file.

### `zz_review_order_test.go`

```go
package engine_test

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

// TestReviewTestedSide counts the draws of updates by an index that fail at a row, whose call of
// randomblob is on the side of a condition that has the column: a replay or a check that reads rows
// would draw more or fewer times.
func TestReviewTestedSide(t *testing.T) {
	for _, c := range []struct {
		src   string
		draws int
	}{
		// The WHERE of each of the four rows of n >= 1, once, and then the row of n = 4 fails.
		{"update t set m = 1 / (n - 4) where n >= 1 and randomblob(k) > x''", 4},
		{"update t set m = 1 / (n - 4) where n >= 1 and x'' < randomblob(k)", 4},
		{"update t set m = 1 / (n - 4) where n >= 1 and hex(randomblob(k)) <> u", 4},
		{"update t set m = 1 / (n - 4) where n >= 1 and u <> hex(randomblob(k))", 4},
		{"update t set m = 1 / (n - 4) where n >= 1 and u <> hex(randomblob(2))", 4},
		{"update t set m = 1 / (n - 4) where n >= 1 and hex(randomblob(2)) <> u", 4},
		// A plain NULL for a column that does not take it.
		{"update t set h = null where n >= 1 and randomblob(k) > x''", 4},
		{"update t set h = null where n >= 1 and hex(randomblob(k)) <> u", 4},
		{"update t set h = null where n >= 1 and u <> hex(randomblob(2))", 4},
	} {
		i := newInstance(t, engine.Options{})
		for _, src := range []string{
			"create table t (k int primary key, n int, m int, u text, h text not null default '', b blob) strict, without rowid",
			"create index t_n on t (n desc)",
			"insert into t (k, n, u) values (1, 1, 'a')",
			"insert into t (k, n, u) values (2, 4, 'b')",
			"insert into t (k, n, u) values (3, 2, 'c')",
			"insert into t (k, n, u) values (4, 7, 'd')",
			"insert into t (k, n, u) values (5, 0, 'e')",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		before := i.state()
		i.random.count()
		got := i.exec(c.src)
		is.True(t, got.err != "", c.src)
		draws, _ := i.random.drawn()
		is.Equal(t, c.draws, draws, c.src+": "+got.message)
		is.Equal(t, before, i.state(), c.src)
	}
}

// TestReviewOrder runs updates that draw and that fail for two rows in two ways, so that the error
// tells the order in which the rows were changed: SQLite's order, by the index, or the order of the
// key. It also runs an update whose WHERE draws and holds, and whose SET gives NULL to a column that
// does not take it.
func TestReviewOrder(t *testing.T) {
	setUp := []string{
		"create table t (k int primary key, n int, s text, w text, h text not null default '', g text not null default '', b blob, u text) strict, without rowid",
		"create index t_n on t (n desc)",
		"insert into t (k, n, s, w, u) values (1, 1, null, 'a', 'a')",
		"insert into t (k, n, s, w, u) values (2, 2, 'x', 'b', 'b')",
		"insert into t (k, n, s, w, u) values (3, 2000, 'y', null, 'c')",
		"insert into t (k, n, s, w, u) values (4, 5, 'z', 'd', 'd')",
	}
	for _, src := range []string{
		// By t_n, the row of n = 2000 comes first: `string or blob too big`. By the key, the row of k = 1:
		// NOT NULL of h.
		"update t set b = randomblob(n), h = s where n >= 1",
		// By t_n, k = 3 first: NOT NULL of g. By the key, k = 1: NOT NULL of h.
		"update t set b = randomblob(4), h = s, g = w where n >= 1",
		// The same with the draw in the WHERE only.
		"update t set h = s, g = w where n >= 1 and u <> hex(randomblob(4))",
		"update t set h = s, g = w where n >= 1 and hex(randomblob(4)) <> u",
		// And without a draw, which the engine replays.
		"update t set h = s, g = w where n >= 1",
		// A WHERE that draws and holds, with NULL for a column that does not take it.
		"update t set h = null where u <> hex(randomblob(4))",
		"update t set h = null where k = 2 and u <> hex(randomblob(4))",
		"update t set k = null where u <> hex(randomblob(4))",
		"update t set h = null, b = randomblob(4) where k = 9",
		"update t set h = null where u = hex(randomblob(4))",
	} {
		for _, tx := range []bool{false, true} {
			d := newDuo(t, 1000, setUp...)
			if tx {
				bothTx(t, d, "begin")
			}
			got := d.run(src)
			t.Logf("%v (in a transaction: %v): %v %v", src, tx, got.got.err, got.got.message)
			if tx {
				bothTx(t, d, "commit")
			}
			d.same()
		}
	}
}
```

### `zz_review_rule_test.go`

```go
package engine_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
)

func fixed(n int) []byte {
	p := make([]byte, n)
	fixedrandom.Fill(p)
	return p
}

func blobArg(b []byte) *s4qlpb.Value {
	return s4qlpb.Value_builder{Blob: b}.Build()
}

// TestReviewDraws counts the draws of statements against the rule.
func TestReviewDraws(t *testing.T) {
	setUp := []string{
		"create table t (k int primary key, n int, m int, b blob, h text not null default '', r real) strict, without rowid",
		"create index t_b on t (b)",
		"create index t_n on t (n desc)",
		"insert into t (k, n, b) values (1, 1, x'01')",
		"insert into t (k, n, b) values (2, 4, x'02')",
		"insert into t (k, n, b) values (3, null, null)",
		"insert into t (k, n, b) values (4, 16, x'04')",
		"insert into t (k, n, b) values (5, 8, x'05')",
		"create table bt (b blob primary key, n int) strict, without rowid",
		"insert into bt (b, n) values (x'01', 1)",
		"insert into bt (b, n) values (x'02', 2)",
		"insert into bt (b, n) values (x'03', 3)",
	}
	for name, i := range map[string]*instance{"core": newInstance(t, engine.Options{}), "memory": newMemoryInstance(t)} {
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		i.random.count()
		draws, bytes := i.random.drawn()
		check := func(src string, a answer, wantErr string, n, b int) {
			t.Helper()
			gotDraws, gotBytes := i.random.drawn()
			if a.err != wantErr || gotDraws-draws != n || gotBytes-bytes != b {
				t.Errorf("%v: %v: err %q (%v), want %q; draws %v bytes %v, want %v and %v", name, src, a.err, a.message, wantErr, gotDraws-draws, gotBytes-bytes, n, b)
			}
			draws, bytes = gotDraws, gotBytes
		}
		q := func(src string, wantErr string, n, b int, args ...int64) answer {
			t.Helper()
			a := i.query(src, args...)
			check(src, a, wantErr, n, b)
			return a
		}
		x := func(src string, wantErr string, n, b int, args ...int64) answer {
			t.Helper()
			a := i.exec(src, args...)
			check(src, a, wantErr, n, b)
			return a
		}

		// WHERE: each side, nested, two calls.
		q("select k from t where b = randomblob(4)", "", 5, 20)
		q("select k from t where hex(b) = hex(randomblob(4))", "", 5, 20)
		q("select k from t where 'm' || hex(b) = 'm' || lower(hex(randomblob(4)))", "", 5, 20)
		q("select k from t where n is not null and randomblob(n) = randomblob(4)", "", 8, 45)
		q("select k from t where n is not null and randomblob(4) = randomblob(n)", "", 8, 45)
		q("select k from t where k < 3 and randomblob(n) <> x'00'", "", 2, 5)
		// A key and a bound: a blob key.
		q("select n from bt where b = randomblob(1)", "", 3, 3)
		q("select n from bt where b < randomblob(1) and b < randomblob(2)", "", 6, 9)
		q("select n from bt where b >= x'02' and b <> randomblob(1)", "", 2, 2)
		q("select n from bt where b = x'02' and b <> randomblob(1)", "", 1, 1)
		q("select n from bt where b <> randomblob(1) and b = x'02'", "", 1, 1)
		q("select k from t where n >= 4 and b <> randomblob(3)", "", 3, 9)
		q("select k from t where b <> randomblob(3) and n >= 4", "", 3, 9)
		q("select k from t where b is null and b <> randomblob(3)", "", 1, 3)
		q("select k from t where k = 9 and b <> randomblob(3)", "", 0, 0)
		// Result columns: when the row is given, after WHERE, ORDER BY, and LIMIT.
		q("select randomblob(4), k from t order by k limit 2", "", 2, 8)
		q("select randomblob(4), k from t order by n, k limit 2", "", 2, 8)
		q("select randomblob(4), k from t order by k limit ?", "", 0, 0, 0)
		q("select randomblob(4), k from t where k > 1 order by k desc limit 3", "", 3, 12)
		q("select k from t where b <> randomblob(4) order by k limit 2", "", 2, 8)
		q("select k from t where b <> randomblob(4) order by n desc, k limit 2", "", 2, 8)
		q("select k from t where b <> randomblob(4) order by k desc limit 2", "", 2, 8)
		q("select hex(randomblob(2)) || hex(randomblob(3)), randomblob(1) from t where k <= 2", "", 6, 12)
		q("select randomblob(4) = randomblob(4), b = randomblob(2), b from t", "", 15, 50)
		q("select randomblob(4) is null, k from t where k = 1", "", 1, 4)
		// A sort key through an alias.
		a := q("select hex(randomblob(4)) as a, k from t order by a, k limit 2", "", 5, 20)
		is.Equal(t, 2, len(a.rows))
		a = q("select randomblob(4) as a, k from t order by a desc", "", 5, 20)
		is.True(t, slices.IsSortedFunc(a.rows, func(x, y string) int { return strings.Compare(y, x) }), fmt.Sprint(a.rows))
		a = q("select randomblob(4) as a, randomblob(2), k from t where k > 1 order by a", "", 8, 24)
		is.Equal(t, 4, len(a.rows))
		// Subqueries: once, for the rows that the subquery reads.
		q("select k from t where k = (select k from t where k = 2 and b <> randomblob(4))", "", 1, 4)
		q("select k from t where k = (select k from t where b <> randomblob(4))", "evaluation error", 2, 8)
		q("select k from t where exists (select k from t where b <> randomblob(4))", "", 1, 4)
		q("select k from t where exists (select k from t where b = randomblob(4))", "", 5, 20)
		q("select k from t where exists (select k from t where b = randomblob(4)) order by k limit 0", "", 0, 0)
		q("select exists (select k from t where b <> randomblob(4)), randomblob(2) from t", "", 6, 14)
		q("select k from t where b <> randomblob(2) and k = (select k from t where k = 2 and b <> randomblob(4))", "", 2, 6)
		// SET.
		x("update t set b = randomblob(4) where k = 9", "", 0, 0)
		x("update t set b = randomblob(4), h = hex(randomblob(1)) where n >= 4", "", 6, 15)
		x("update t set b = randomblob(4) where b <> randomblob(2)", "", 9, 26)
		x("update t set m = 1 where b <> randomblob(2)", "", 5, 10)
		a = q("update t set b = randomblob(4) where k <= 2 returning k, b", "", 2, 8)
		for _, row := range a.rows {
			parts := strings.Split(row, ",")
			stored := i.query("select b from t where k = " + parts[0])
			is.Equal(t, parts[1], stored.rows[0], "RETURNING gives the stored blob")
		}
		_, _ = i.random.drawn()
		// A failure before a row, and refusals.
		x("update t set b = randomblob(4) where k = 9223372036854775807 + 1", "evaluation error", 0, 0)
		x("update t set b = randomblob(4), m = 1 / (? - 1)", "evaluation error", 0, 0, 1)
		x("update t set b = randomblob(4), m = 'x'", "not supported", 0, 0)
		q("select randomblob(4), k from t where k = 1 / (? - 1)", "evaluation error", 0, 0, 1)
		x("delete from t where b = randomblob(4) and k = 1 / (? - 1)", "evaluation error", 0, 0, 1)
		// DELETE with a WHERE that draws: once for each row read.
		x("delete from t where b = randomblob(4)", "", 5, 20)
		x("delete from t where k >= 4 and b = randomblob(4)", "", 2, 8)
		q("delete from t where b = randomblob(4) returning k", "", 5, 20)
		is.NotError(t, i.c.Begin(t.Context()))
		x("delete from t where b = randomblob(4)", "", 5, 20)
		x("update t set b = randomblob(3) where n >= 4", "", 3, 9)
		is.NotError(t, i.c.Rollback(t.Context()))
		// A read-only transaction draws nothing.
		is.NotError(t, i.c.BeginReadOnly(t.Context()))
		x("update t set b = randomblob(4)", "8/8: attempt to write a readonly database", 0, 0)
		x("delete from t where b = randomblob(4)", "8/8: attempt to write a readonly database", 0, 0)
		x("insert into t (k) values (1) on conflict (k) do update set b = randomblob(4) where b <> randomblob(4)", "8/8: attempt to write a readonly database", 0, 0)
		q("select randomblob(4) from t where k = 1", "", 1, 4)
		is.NotError(t, i.c.Rollback(t.Context()))
		// Upserts.
		x("insert into t (k, n) values (1, 9) on conflict (k) do update set b = randomblob(excluded.n), h = hex(randomblob(2)) where b <> randomblob(3) and h <> hex(randomblob(1))", "", 4, 15)
		x("insert into t (k, n) values (1, 9) on conflict (k) do update set b = randomblob(4) where b = randomblob(3) and h <> hex(randomblob(1))", "", 1, 3)
		x("insert into t (k, n) values (77, 9) on conflict (k) do update set b = randomblob(? - 1)", "", 0, 0, 1)
		x("insert into t (k, n) values (77, 9) on conflict (k) do update set b = randomblob(? - 1)", "evaluation error", 0, 0, 1)
		x("insert into t (k, n) values (78, 9) on conflict (k) do update set b = randomblob(? + 1)", "evaluation error", 0, 0, 9223372036854775807)
		x("insert into t (k, n) values (78, 9) on conflict (k) do nothing", "", 0, 0)
		x("delete from t where k >= 77", "", 0, 0)
		// A NOT NULL of an update that draws, in each order.
		x("update t set h = null where b = randomblob(4)", "", 5, 20)
		x("update t set h = null where b <> randomblob(4)", "19/1299: NOT NULL constraint failed: t.h", 5, 20)
	}
}

// TestReviewUpdateDraws compares updates and deletes that draw with SQLite, with the fixed stream:
// collisions, a changed key, a failure at a later row, in and out of a transaction.
func TestReviewUpdateDraws(t *testing.T) {
	f1, f2, f4 := fixed(1), fixed(2), fixed(4)
	hi := slices.Clone(f4)
	hi[0] ^= 0x80
	last := slices.Clone(f4)
	last[3]++
	lastDown := slices.Clone(f4)
	lastDown[3]--
	setUp := func(t *testing.T) *duo {
		d := newDuo(t, 0,
			"create table t (k int primary key, n int, m int, b blob, h text not null default '') strict, without rowid",
			"create index t_b on t (b)",
			"create index t_n on t (n desc)",
			"create table bt (b blob primary key, c blob, n int, h text not null default '') strict, without rowid",
			"create index bt_c on bt (c)",
			"create index bt_n on bt (n desc)",
		)
		for k, b := range [][]byte{f4, hi, last, lastDown, f4[:3], append(slices.Clone(f4), 0), {}, nil, f2, f1, {0xff, 0xff, 0xff, 0xff, 0xff}} {
			lit := "null"
			if b != nil {
				lit = fmt.Sprintf("x'%x'", b)
			}
			d.run(fmt.Sprintf("insert into t (k, n, m, b) values (%v, %v, %v, %v)", k+1, (k*7)%5, k, lit)).ok()
			if b != nil {
				d.run(fmt.Sprintf("insert into bt (b, c, n) values (%v, x'%x', %v)", lit, f4, (k*7)%5)).ok()
			}
		}
		d.same()
		return d
	}
	statements := []string{
		// The comparison of a blob column with a drawn blob, every operator, both sides.
		"select k from t where b = randomblob(4)",
		"select k from t where b <> randomblob(4)",
		"select k from t where b < randomblob(4)",
		"select k from t where b <= randomblob(4)",
		"select k from t where b > randomblob(4)",
		"select k from t where b >= randomblob(4)",
		"select k from t where randomblob(4) < b",
		"select k from t where randomblob(4) >= b",
		"select k from t where b > randomblob(1) and b <= randomblob(4)",
		"select k from t where b < randomblob(2)",
		"select k from t where b > randomblob(3)",
		"select k from t where randomblob(n) < randomblob(4) and n > 0",
		"select k from t where randomblob(n) = ? and n > 0",
		"select k from t where randomblob(n) < ? and n > 0",
		"select k from t where ? >= randomblob(n) and n > 0",
		"select k from t where n > 0 and randomblob(n) = (select b from t where k = 1)",
		"select k from t where n > 0 and randomblob(n) > (select b from t where k = 9)",
		"select k from t where n > 0 and randomblob(n) > (select b from t where k = 8)",
		"select b from bt where b = randomblob(4)",
		"select b from bt where b < randomblob(4)",
		"select b from bt where b >= randomblob(4)",
		"select b from bt where b > randomblob(2) and b < randomblob(4)",
		"select b from bt where c = randomblob(4) and b > randomblob(1)",
		"select b from bt where c > randomblob(4)",
		"select randomblob(4) as a, k from t order by a, k",
		"select randomblob(n + 1) as a, k from t order by a desc, k desc",
		"select randomblob(n + 1) as a, k from t order by a, k limit 3",
		"select b = randomblob(4), b < randomblob(4), randomblob(4) > b, k from t",
		"select randomblob(2) = randomblob(2), randomblob(2) < randomblob(3), randomblob(3) < randomblob(2)",
		// Updates that draw.
		"update t set b = randomblob(4) where n >= 1",
		"update t set b = randomblob(n) where n >= 1",
		"update t set b = randomblob(n) where n >= 0",
		"update t set b = randomblob(4), m = 1 / (n - 3) where n >= 1",
		"update t set b = randomblob(4), m = 1 / (n - 2) where n >= 1",
		"update t set m = m + 1 where b = randomblob(4)",
		"update t set m = m + 1 where b >= randomblob(4) and n >= 1",
		"update t set n = n + 1 where n >= 1 and b <> randomblob(4)",
		"update t set h = null where b = randomblob(8)",
		"update t set h = null where b = randomblob(4)",
		"update t set h = hex(randomblob(n)) where n >= 1",
		"update t set h = hex(randomblob(n)) where n >= 0",
		"update t set k = k + 100 where b >= randomblob(4)",
		"update t set k = 1 where b = randomblob(2)",
		"update t set k = 1 where b >= randomblob(2)",
		"update t set b = randomblob(4) where n >= 1 returning k, b",
		"update t set m = n where b > randomblob(4) returning k, m",
		// A blob key that is drawn: a changed key, a collision.
		"update bt set b = randomblob(8) where n = 4",
		"update bt set b = randomblob(8) where b = randomblob(8)",
		"update bt set b = randomblob(8) where n >= 3",
		"update bt set b = randomblob(4) where b = randomblob(2)",
		"update bt set b = randomblob(4) where b = randomblob(4)",
		"update bt set b = randomblob(2), n = 100 where b = randomblob(4)",
		"update bt set b = randomblob(n) where n >= 1",
		"update bt set b = randomblob(n + 5) where n >= 0",
		"update bt set b = randomblob(n + 5), h = null where n >= 0",
		"update bt set c = randomblob(2) where c = randomblob(4) and n >= 2",
		"update bt set c = randomblob(2), n = 1 / (n - 3) where n >= 2",
		"update bt set n = n + 1 where c >= randomblob(4)",
		"update bt set b = randomblob(9) returning b, n",
		// Deletes.
		"delete from t where b = randomblob(4)",
		"delete from t where b < randomblob(4) and n >= 2",
		"delete from t where n >= 1 and randomblob(n) > x'80'",
		"delete from t where randomblob(n) > x'80'",
		"delete from bt where b = randomblob(4)",
		"delete from bt where b > randomblob(4) returning b",
		"delete from bt where c = randomblob(4) and n < 2",
		// Upserts.
		"insert into t (k, n) values (1, 2) on conflict (k) do update set b = randomblob(excluded.n) where b = randomblob(4)",
		"insert into t (k, n) values (2, 2) on conflict (k) do update set b = randomblob(excluded.n) where b = randomblob(4)",
		"insert into t (k, n) values (2, 0) on conflict (k) do update set b = randomblob(excluded.n) where b <> randomblob(4)",
		"insert into t (k, n) values (2, 3) on conflict (k) do update set h = null where b <> randomblob(4)",
		"insert into t (k, n) values (2, 3) on conflict (k) do update set h = null where b = randomblob(4)",
		"insert into t (k, n) values (99, 3) on conflict (k) do update set h = null where b = randomblob(4)",
		"insert into bt (b, n) values (x'', 3) on conflict (b) do update set c = randomblob(n + 1), n = n + 1 where c >= randomblob(4) returning b, c, n",
		"insert into bt (b, n) values (?, 3) on conflict (b) do update set c = randomblob(2) where b = randomblob(4) and excluded.b = randomblob(4)",
	}
	snapshot := func(d *duo) string {
		a := d.i.query("select k, n, m, b, h from t order by k")
		b := d.i.query("select b, c, n, h from bt order by b")
		return fmt.Sprint(a.err, a.rows, b.err, b.rows)
	}
	run := func(t *testing.T, d *duo, src string) {
		t.Helper()
		args := []any{}
		if strings.Contains(src, "?") {
			args = append(args, f4)
		}
		before := snapshot(d)
		is.Equal(t, "", d.o.run(t, "savepoint rv").err)
		query := strings.HasPrefix(src, "select") || strings.Contains(src, " returning ")
		var got answer
		if query {
			got = d.i.queryValues(src, values(args))
		} else {
			got = d.i.execValues(src, values(args))
		}
		if got.err == "evaluation error" || got.err == "not supported" {
			t.Logf("%v: %v (%v)", src, got.err, got.message)
			is.Equal(t, before, snapshot(d), "a statement that failed changed something: "+src)
			is.Equal(t, "", d.o.run(t, "rollback to rv").err)
			is.Equal(t, "", d.o.run(t, "release rv").err)
			return
		}
		want := d.o.run(t, src, oracleArgs(args)...)
		if !query {
			want.columns, want.rows = "", nil
		}
		is.Equal(t, want.String(), got.String(), src)
		changes, _ := d.o.changes(t)
		is.Equal(t, changes, d.i.changes, "changes after "+src)
		is.Equal(t, "", d.o.run(t, "release rv").err)
		if got.err != "" {
			is.Equal(t, before, snapshot(d), "a statement that failed changed something: "+src)
		}
		if strings.Contains(src, " order by ") && !strings.Contains(src, " returning ") {
			is.EqualSlice(t, want.rows, got.rows, "the order of "+src)
		}
	}
	for _, src := range statements {
		t.Run(src, func(t *testing.T) {
			// Alone.
			d := setUp(t)
			run(t, d, src)
			d.same()
			// In a transaction, after another change, and then a roll back.
			d = setUp(t)
			is.Equal(t, "", bothTx(t, d, "begin"))
			d.run("update t set m = m + 1000 where k <= 3").ok()
			d.run("update bt set n = n + 1000 where b >= x'80'").ok()
			run(t, d, src)
			d.run("select k, n, m, b, h from t order by k")
			d.run("select b, c, n, h from bt order by b")
			run(t, d, src)
			is.Equal(t, "", bothTx(t, d, "commit"))
			d.same()
			d.i.restart(true, engine.Options{})
			d.same()
		})
	}
}
```

### `zz_review_diff_test.go`

```go
package engine_test

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

var reviewSequences = flag.Int("review-sequences", 300, "sequences of TestReviewDifferential")
var reviewSeed = flag.Uint64("review-seed", 1, "first seed of TestReviewDifferential")

// reviewGen writes random statements of the accepted forms that call randomblob in random places.
type reviewGen struct {
	r *rand.Rand
}

func (g *reviewGen) pick(options ...string) string {
	return options[g.r.IntN(len(options))]
}

func (g *reviewGen) chance(n int) bool {
	return g.r.IntN(n) == 0
}

// length of a randomblob, for the table whose integer columns are ints.
func (g *reviewGen) length(table bool) (string, []any) {
	if !table {
		switch g.r.IntN(6) {
		case 0:
			return "?", []any{int64(1 + g.r.IntN(6) - g.r.IntN(2)*g.r.IntN(2))}
		case 1:
			return "? + 1", []any{int64(g.r.IntN(5))}
		case 2:
			return fmt.Sprint(1+g.r.IntN(2), " + ", g.r.IntN(3)), nil
		default:
			return fmt.Sprint(1 + g.r.IntN(9)), nil
		}
	}
	switch g.r.IntN(12) {
	case 0:
		return "n", nil
	case 1:
		return "n + 1", nil
	case 2:
		return "m * 2 - 1", nil
	case 3:
		return "?", []any{int64(1 + g.r.IntN(6) - g.r.IntN(2)*g.r.IntN(2)*g.r.IntN(2))}
	case 4:
		return "? + n", []any{int64(g.r.IntN(3))}
	case 5:
		return "-(-n)", nil
	default:
		return fmt.Sprint(1 + g.r.IntN(5)), nil
	}
}

func (g *reviewGen) blob(table bool) (string, []any) {
	l, args := g.length(table)
	return "randomblob(" + l + ")", args
}

func (g *reviewGen) text(table bool) (string, []any) {
	b, args := g.blob(table)
	switch g.r.IntN(5) {
	case 0:
		return "hex(" + b + ")", args
	case 1:
		return "lower(hex(" + b + "))", args
	case 2:
		return "'m_' || lower(hex(" + b + "))", args
	case 3:
		b2, args2 := g.blob(table)
		return "hex(" + b + ") || hex(" + b2 + ")", append(args, args2...)
	default:
		return "lower(hex(" + b + ")) || ''", args
	}
}

var reviewOps = []string{"=", "<>", "<", "<=", ">", ">="}

// condition of the table name: one that draws, or a plain one.
func (g *reviewGen) condition(name string, inner bool) (string, []any) {
	blobCols, textCols := []string{"b", "c"}, []string{"h", "u"}
	op := g.pick(reviewOps...)
	switch g.r.IntN(14) {
	case 0, 1, 2:
		e, args := g.blob(true)
		col := g.pick(blobCols...)
		if g.chance(2) {
			return e + " " + op + " " + col, args
		}
		return col + " " + op + " " + e, args
	case 3, 4:
		e, args := g.text(true)
		col := g.pick(textCols...)
		if g.chance(2) {
			return e + " " + op + " " + col, args
		}
		return col + " " + op + " " + e, args
	case 5:
		e, args := g.blob(true)
		col := g.pick(blobCols...)
		return "hex(" + col + ") " + op + " hex(" + e + ")", args
	case 6:
		// A drawn blob with a column in its length, against a literal, an argument, or another draw.
		e := "randomblob(" + g.pick("n", "n + 1", "m + 1") + ")"
		switch g.r.IntN(3) {
		case 0:
			return e + " " + op + " " + g.pick("x'80'", "x''", "x'00ff'", "x'ff'"), nil
		case 1:
			return e + " " + op + " ?", []any{fixed(1 + g.r.IntN(4))}
		default:
			e2, args := g.blob(true)
			if g.chance(2) {
				return e2 + " " + op + " " + e, args
			}
			return e + " " + op + " " + e2, args
		}
	case 7:
		if name == "t" {
			return "k " + op + " " + fmt.Sprint(g.r.IntN(12)), nil
		}
		return "b " + op + " " + g.pick("x'80'", "x''", "x'40'", "x'c0'"), nil
	case 8:
		return "n " + op + " " + fmt.Sprint(g.r.IntN(5)), nil
	case 9:
		return g.pick("n", "b", "c", "u") + " is " + g.pick("null", "not null"), nil
	case 10:
		return "n > 0", nil
	case 11:
		return g.pick("b", "c") + " " + op + " " + g.pick("b", "c"), nil
	case 12:
		if inner {
			return "n >= 1", nil
		}
		sub, args := g.subquery(name)
		if name == "t" {
			return "k " + op + " " + sub, args
		}
		return "n " + op + " " + sub, args
	default:
		if inner {
			return "m >= 0", nil
		}
		w, args := g.where(g.pick("t", "bt"), true)
		return "exists (select n from " + g.pick("t", "bt") + w + ")", args
	}
}

func (g *reviewGen) subquery(name string) (string, []any) {
	inner := g.pick("t", "bt")
	w, args := g.where(inner, true)
	col := "n"
	if name == "t" && inner == "t" && g.chance(2) {
		col = "k"
	}
	key := "k"
	if inner == "bt" {
		key = "b"
	}
	return "(select " + col + " from " + inner + w + " order by " + key + g.pick("", " desc") + " limit 1)", args
}

func (g *reviewGen) where(name string, inner bool) (string, []any) {
	n := g.r.IntN(4)
	if n == 0 {
		return "", nil
	}
	var parts []string
	var args []any
	for range n {
		c, a := g.condition(name, inner)
		parts, args = append(parts, c), append(args, a...)
	}
	return " where " + strings.Join(parts, " and "), args
}

// statement gives the text, its arguments, and whether the order of its rows is total.
func (g *reviewGen) statement() (string, []any, bool) {
	name := g.pick("t", "t", "bt")
	key := "k"
	if name == "bt" {
		key = "b"
	}
	switch g.r.IntN(10) {
	case 0, 1, 2:
		// A select with expressions in its list.
		var items []string
		var args []any
		aliases := 0
		var alias []string
		for range 1 + g.r.IntN(3) {
			var e string
			var a []any
			switch g.r.IntN(7) {
			case 0:
				e = g.pick(key, "n", "b", "c", "hex(b)")
			case 1, 2:
				e, a = g.blob(true)
			case 3:
				e, a = g.text(true)
			case 4:
				var b string
				b, a = g.blob(true)
				e = g.pick("b", "c") + " " + g.pick(reviewOps...) + " " + b
			case 5:
				b1, a1 := g.blob(true)
				b2, a2 := g.blob(true)
				e, a = b1+" "+g.pick(reviewOps...)+" "+b2, append(a1, a2...)
			default:
				var b string
				b, a = g.blob(true)
				e = b + " is " + g.pick("null", "not null")
			}
			if g.chance(2) {
				aliases++
				al := fmt.Sprint("a", aliases)
				e += " as " + al
				alias = append(alias, al)
			}
			items, args = append(items, e), append(args, a...)
		}
		w, wargs := g.where(name, false)
		args = append(args, wargs...)
		src := "select " + strings.Join(items, ", ") + " from " + name + w
		total := false
		if g.chance(2) {
			total = true
			var by []string
			if len(alias) > 0 && g.chance(2) {
				by = append(by, alias[g.r.IntN(len(alias))]+g.pick("", " desc"))
			} else if g.chance(3) {
				by = append(by, "n"+g.pick("", " desc"))
			}
			by = append(by, key+g.pick("", " desc"))
			src += " order by " + strings.Join(by, ", ")
			if g.chance(2) {
				src += fmt.Sprint(" limit ", g.r.IntN(5))
			}
		}
		return src, args, total
	case 3:
		// A select without FROM.
		var items []string
		var args []any
		for range 1 + g.r.IntN(3) {
			var e string
			var a []any
			switch g.r.IntN(3) {
			case 0:
				e, a = g.blob(false)
			case 1:
				e, a = g.text(false)
			default:
				b1, a1 := g.blob(false)
				b2, a2 := g.blob(false)
				e, a = b1+" "+g.pick(reviewOps...)+" "+b2, append(a1, a2...)
			}
			items, args = append(items, e), append(args, a...)
		}
		return "select " + strings.Join(items, ", "), args, true
	case 4, 5, 6:
		// An update.
		var sets []string
		var args []any
		seen := map[string]bool{}
		for range 1 + g.r.IntN(3) {
			col := g.pick("b", "c", "h", "u", "n", "m", key)
			if seen[col] {
				continue
			}
			seen[col] = true
			var e string
			var a []any
			switch col {
			case "b", "c":
				e, a = g.blob(true)
				if g.chance(6) {
					e, a = g.pick("b", "c", "x'80'", "null"), nil
				}
			case "h", "u":
				e, a = g.text(true)
				if g.chance(6) {
					e, a = g.pick("null", "'x'", "u"), nil
				}
			case "k":
				e = g.pick("k + 100", "k", "1", "k + 1")
			default:
				e = g.pick("n + 1", "1", "n", "m")
			}
			sets, args = append(sets, col+" = "+e), append(args, a...)
		}
		w, wargs := g.where(name, false)
		args = append(args, wargs...)
		src := "update " + name + " set " + strings.Join(sets, ", ") + w
		if g.chance(4) {
			src += " returning " + g.pick(key+", b", "*", "b, c, n")
		}
		return src, args, false
	case 7:
		w, args := g.where(name, false)
		src := "delete from " + name + w
		if g.chance(3) {
			src += " returning " + g.pick(key, "*")
		}
		return src, args, false
	default:
		// An upsert.
		var args []any
		var src string
		if name == "t" {
			src = fmt.Sprint("insert into t (k, n, m) values (", g.r.IntN(14), ", ", g.r.IntN(5), ", ", g.r.IntN(4), ") on conflict (k) do ")
		} else {
			src = fmt.Sprintf("insert into bt (b, n, m) values (x'%x', %v, 1) on conflict (b) do ", fixed(g.r.IntN(5)), g.r.IntN(5))
		}
		if g.chance(6) {
			return src + "nothing", nil, false
		}
		var sets []string
		seen := map[string]bool{}
		for range 1 + g.r.IntN(2) {
			col := g.pick("b", "c", "u", "n")
			if name == "bt" && col == "b" {
				col = "c"
			}
			if seen[col] {
				continue
			}
			seen[col] = true
			var e string
			var a []any
			switch col {
			case "b", "c":
				l := g.pick("4", "excluded.n", "excluded.n + 1", "n + 1", "? + 1", "?")
				if strings.Contains(l, "?") {
					a = []any{int64(g.r.IntN(4))}
				}
				e = "randomblob(" + l + ")"
			case "u":
				e = g.pick("hex(randomblob(excluded.n + 1))", "'m_' || lower(hex(randomblob(4)))", "u || hex(randomblob(2))", "null")
			default:
				e = g.pick("n + 1", "excluded.n")
			}
			sets, args = append(sets, col+" = "+e), append(args, a...)
		}
		src += "update set " + strings.Join(sets, ", ")
		if g.chance(2) {
			var parts []string
			for range 1 + g.r.IntN(2) {
				c := g.pick("b", "c") + " " + g.pick(reviewOps...) + " randomblob(" + g.pick("4", "excluded.n + 1", "n + 1", "2") + ")"
				if g.chance(3) {
					c = g.pick("n >= excluded.n", "c is null", "b is not null", "u <> hex(randomblob(2))", "randomblob(excluded.n + 1) <> c")
				}
				parts = append(parts, c)
			}
			src += " where " + strings.Join(parts, " and ")
		}
		if g.chance(4) {
			src += " returning *"
		}
		return src, args, false
	}
}

// TestReviewDifferential runs random statements that call randomblob on the engine, with the fixed
// stream, and on SQLite, with the replacement, and compares rows, their order where one is due,
// the count of changes, the errors, and the tables.
func TestReviewDifferential(t *testing.T) {
	counts := map[string]int{}
	for seed := *reviewSeed; seed < *reviewSeed+uint64(*reviewSequences); seed++ {
		g := &reviewGen{r: rand.New(rand.NewPCG(seed, 99))}
		d := &duo{t: t, i: newMemoryInstance(t), o: newOracle(t)}
		if seed%4 == 0 {
			d.i = newInstance(t, engine.Options{})
		}
		for _, src := range []string{
			"create table t (k int primary key, n int, m int, b blob, c blob, h text not null default '', u text) strict, without rowid",
			"create index t_b on t (b)",
			"create index t_n on t (n desc)",
			"create index t_u on t (u)",
			"create index t_cn on t (c, n)",
			"create table bt (b blob primary key, c blob, n int, m int, h text not null default '', u text) strict, without rowid",
			"create index bt_c on bt (c)",
			"create index bt_n on bt (n desc)",
			"create index bt_u on bt (u desc)",
		} {
			d.run(src).ok()
		}
		for k := range 10 {
			n := 1 + g.r.IntN(5)
			if g.chance(12) {
				n = 0
			}
			f := fixed(1 + g.r.IntN(5))
			b := fmt.Sprintf("x'%x'", f)
			switch g.r.IntN(6) {
			case 0:
				f[0] ^= 0x80
				b = fmt.Sprintf("x'%x'", f)
			case 1:
				f[len(f)-1]++
				b = fmt.Sprintf("x'%x'", f)
			case 2:
				b = fmt.Sprintf("x'%x'", f[:len(f)-1])
			case 3:
				b = "null"
			}
			c := fmt.Sprintf("x'%x'", fixed(1+g.r.IntN(5)))
			if g.chance(5) {
				c = "null"
			}
			ns := fmt.Sprint(n)
			if g.chance(12) {
				ns = "null"
			}
			h := g.pick(fmt.Sprintf("'%X'", fixed(n+1)), fmt.Sprintf("'%x'", fixed(n+1)), fmt.Sprintf("'m_%x'", fixed(n+1)), "'m'", "'~'")
			u := g.pick(h, "null", fmt.Sprintf("'%X'", fixed(2)))
			mv := 1 + g.r.IntN(3)
			d.run(fmt.Sprintf("insert into t (k, n, m, b, c, h, u) values (%v, %v, %v, %v, %v, %v, %v)", k, ns, mv, b, c, h, u)).ok()
			if b != "null" {
				// A key that is there is left out.
				_ = d.i.exec(fmt.Sprintf("insert into bt (b, c, n, m, h, u) values (%v, %v, %v, %v, %v, %v) on conflict (b) do nothing", b, c, ns, mv, h, u))
				_ = d.o.run(t, fmt.Sprintf("insert into bt (b, c, n, m, h, u) values (%v, %v, %v, %v, %v, %v) on conflict (b) do nothing", b, c, ns, mv, h, u))
			}
		}
		d.same()
		snapshot := func() string {
			a := d.i.query("select k, n, m, b, c, h, u from t order by k")
			b := d.i.query("select b, c, n, m, h, u from bt order by b")
			return fmt.Sprint(a.err, a.rows, b.err, b.rows)
		}
		oracleSnapshot := func() string {
			a := d.o.run(t, "select k, n, m, b, c, h, u from t order by k")
			b := d.o.run(t, "select b, c, n, m, h, u from bt order by b")
			return fmt.Sprint(a.err, a.rows, b.err, b.rows)
		}
		inTx := false
		for step := range 14 {
			if !inTx && g.chance(5) {
				is.Equal(t, "", bothTx(t, d, "begin"))
				inTx = true
			} else if inTx && g.chance(4) {
				is.Equal(t, "", bothTx(t, d, g.pick("commit", "commit", "rollback")))
				inTx = false
			}
			src, args, total := g.statement()
			what := fmt.Sprint("seed ", seed, " step ", step, ": ", src, " ", args)
			before := snapshot()
			is.Equal(t, "", d.o.run(t, "savepoint rv").err)
			query := strings.HasPrefix(src, "select") || strings.Contains(src, " returning ")
			var got answer
			if query {
				got = d.i.queryValues(src, values(args))
			} else {
				got = d.i.execValues(src, values(args))
			}
			switch got.err {
			case "evaluation error", "not supported":
				counts[got.err]++
				if got.err == "not supported" {
					counts["not supported: "+got.message[:min(len(got.message), 70)]]++
				}
				is.Equal(t, before, snapshot(), "a statement that failed changed something: "+what)
				is.Equal(t, "", d.o.run(t, "rollback to rv").err)
				is.Equal(t, "", d.o.run(t, "release rv").err)
				continue
			case "internal error":
				t.Errorf("%v: %v", what, got.message)
			}
			want := d.o.run(t, src, oracleArgs(args)...)
			if !query {
				want.columns, want.rows = "", nil
			}
			if want.String() != got.String() {
				t.Errorf("%v:\n  sqlite %v\n  s4ql   %v (%v)", what, want.String(), got.String(), got.message)
			}
			changes, _ := d.o.changes(t)
			if changes != d.i.changes && (got.result.SetsChanges || want.err != "") {
				t.Errorf("%v: changes sqlite %v, s4ql %v", what, changes, d.i.changes)
			}
			is.Equal(t, "", d.o.run(t, "release rv").err)
			if total && strings.Contains(src, " order by ") && fmt.Sprint(want.rows) != fmt.Sprint(got.rows) && want.err == "" {
				t.Errorf("%v: order\n  sqlite %v\n  s4ql   %v", what, want.rows, got.rows)
			}
			if got.err != "" {
				counts["error: "+got.err]++
				if before != snapshot() {
					t.Errorf("%v: a statement that failed changed something", what)
				}
			} else {
				counts["ok"]++
				if len(got.rows) > 0 {
					counts["ok with rows"]++
				}
				if got.result.Changes > 0 {
					counts["ok with changes"]++
				}
			}
			if s, o := snapshot(), oracleSnapshot(); s != o {
				t.Fatalf("%v: the tables differ\n  sqlite %v\n  s4ql   %v", what, o, s)
			}
		}
		if inTx {
			is.Equal(t, "", bothTx(t, d, "commit"))
		}
		d.same()
		if t.Failed() {
			t.Fatalf("seed %v", seed)
		}
	}
	for k, v := range counts {
		t.Logf("%6d %v", v, k)
	}
}
```

### `zz_review_n_test.go`

```go
package engine_test

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// TestReviewLength compares the shape of randomblob(N), for every kind of N, with SQLite's own
// randomblob: where s4ql gives a value, it is a blob of SQLite's length, and where SQLite fails, s4ql
// fails with the same error or refuses.
func TestReviewLength(t *testing.T) {
	for _, limit := range []int{0, 1000} {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { _ = c.Close() }()
		real := &oracle{c: c}
		if limit > 0 {
			real.lengthLimit(t, limit)
		}
		i := newInstanceLimited(t, engine.Options{}, nil, limit)
		i.random.count()
		setUp := []string{
			"create table t (k int primary key, n int, g integer, r real, s text, b blob) strict, without rowid",
			"insert into t (k, n, g, r, s, b) values (1, 1, 1, 1.0, '1', x'01')",
			"insert into t (k, n, g, r, s, b) values (2, 16, 16, 16.5, '16', x'3136')",
			"insert into t (k, n, g, r, s, b) values (3, null, null, null, null, null)",
			"insert into t (k, n, g, r, s, b) values (4, 0, 0, 0.0, '', x'')",
			"insert into t (k, n, g, r, s, b) values (5, -3, -3, -3.5, 'abc', x'ff')",
			"insert into t (k, n, g, r, s, b) values (6, 1000, 1000, 1e3, '1000', x'31303030')",
			"insert into t (k, n, g, r, s, b) values (7, 1001, 1001, 1001.0, '1001', x'00')",
			"insert into t (k, n, g, r, s, b) values (8, 9223372036854775807, 9223372036854775807, 9.3e18, '9e99', x'00')",
			"insert into t (k, n, g, r, s, b) values (9, 500, 499, 1.0, 'x', x'00')",
		}
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", real.run(t, src).err, src)
		}
		type arg = any
		var cases []struct {
			n    string
			from string
			args []arg
		}
		add := func(n, from string, args ...arg) {
			cases = append(cases, struct {
				n    string
				from string
				args []arg
			}{n, from, args})
		}
		for _, n := range []string{"1", "2", "7", "8", "9", "16", "0", "-1", "-0", "- 1", "+4", "2.5", "1.0", "1e0", "1e2", "'16'", "'abc'", "''", "x'10'", "x''",
			"null", "0x10", "0X0", "1_000", "007", "999", "1000", "1001", "1000000000", "1000000001", "2147483647", "2147483648", "4294967296", "4294967297",
			"9223372036854775807", "9223372036854775808", "-9223372036854775808", "1 + 1", "2 * 8", "5 / 2", "1 / 2", "3 - 3", "1 - 5", "-(-3)", "- -3", "-(3)",
			"9223372036854775807 + 1", "5 / 0", "(4)", "((4))", "1 + 1.5", "2 * 0.5", "1 || 6", "'1' || '6'", "lower('16')", "hex(x'01')", "randomblob(2)", "hex(randomblob(2))",
			"4 = 4", "4 is null", "4 is not null", "(select 4)", "exists (select 4)", "distinct 4", "all 4", "*", "", "4, 4", "4,", "true", "false", "current_timestamp",
			"?", "? + 1", "-?", "? * ?", "?1", ":a", "@a", "$a", "? + ?",
		} {
			switch strings.Count(n, "?") + strings.Count(n, ":a") + strings.Count(n, "@a") + strings.Count(n, "$a") {
			case 0:
				add(n, "")
			default:
				two := strings.Count(n, "?") == 2
				for _, a := range []arg{int64(1), int64(16), int64(0), int64(-1), int64(1000), int64(1001), int64(math.MaxInt64), int64(math.MinInt64), 2.0, 2.5, -0.5, math.MaxFloat64, "16", "abc", "", []byte("16"), []byte{}, nil} {
					if two {
						add(n, "", a, int64(3))
						add(n, "", int64(3), a)
						continue
					}
					add(n, "", a)
				}
			}
		}
		for _, col := range []string{"n", "g", "r", "s", "b", "k", "n + 1", "g * 2", "n - n", "-n", "n / 2", "n + g", "n + r", "n * 1.0", "r + 1", "n + ?", "n || ''", "s || ''", "lower(s)", "hex(b)", "nosuch", "t.n", "N", "\"n\"", "n is null", "n = 1", "n + 9223372036854775807", "g + 1 - 1", "n * 62 + 8", "n * 2"} {
			for k := 1; k <= 9; k++ {
				if strings.Contains(col, "?") {
					add(col, fmt.Sprint(" from t where k = ", k), int64(1))
					add(col, fmt.Sprint(" from t where k = ", k), 1.5)
					add(col, fmt.Sprint(" from t where k = ", k), nil)
					continue
				}
				add(col, fmt.Sprint(" from t where k = ", k))
			}
		}
		agree, refused, stricter, sqliteErr := 0, 0, 0, 0
		refusals := map[string]int{}
		for _, c := range cases {
			for _, wrap := range []string{"randomblob(%v)", "hex(randomblob(%v))", "'m_' || lower(hex(randomblob(%v)))"} {
				call := fmt.Sprintf(wrap, c.n)
				src := "select " + call + c.from
				what := fmt.Sprint("limit ", limit, ": ", src, " ", c.args)
				drawsBefore, _ := i.random.drawn()
				got := i.queryValues(src, values(c.args))
				drawsAfter, _ := i.random.drawn()
				want := real.run(t, "select typeof(x), length(x) from (select "+call+" as x"+c.from+")", oracleArgs(c.args)...)
				if got.err != "" && wrap == "randomblob(%v)" && drawsAfter != drawsBefore {
					t.Errorf("%v: a statement that failed (%v) drew %v times", what, got.err, drawsAfter-drawsBefore)
				}
				switch {
				case got.err == "not supported" || got.err == wrongArguments:
					refused++
					m := got.message
					if j := strings.Index(m, " (at offset"); j > 0 {
						m = m[:j]
					}
					refusals[m]++
				case got.err == "evaluation error":
					stricter++
					refusals[got.message[:min(len(got.message), 60)]]++
				case got.err != "":
					sqliteErr++
					if want.err != got.err {
						t.Errorf("%v: s4ql %v (%v), SQLite %v %v", what, got.err, got.message, want.err, want.rows)
					}
				default:
					agree++
					if want.err != "" {
						t.Errorf("%v: s4ql gives %v, SQLite fails: %v", what, got.rows, want.err)
						continue
					}
					if len(got.rows) != len(want.rows) {
						t.Errorf("%v: s4ql gives %v rows, SQLite %v", what, len(got.rows), len(want.rows))
						continue
					}
					for j, row := range got.rows {
						var typ string
						var length int
						switch {
						case strings.HasPrefix(row, "x'"):
							typ, length = "blob", (len(row)-3)/2
						case strings.HasPrefix(row, `"`):
							typ, length = "text", len(row)-2
						default:
							typ = "other " + row
						}
						if w := fmt.Sprintf("%q,%v", typ, length); w != want.rows[j] {
							t.Errorf("%v: s4ql gives %v (%v), SQLite %v", what, w, row, want.rows[j])
						}
					}
				}
			}
		}
		t.Logf("limit %v: %v cases agree with SQLite's shape, %v refused, %v evaluation errors, %v SQLite's errors", limit, agree, refused, stricter, sqliteErr)
		for m, n := range refusals {
			t.Logf("  %5d %v", n, m)
		}
	}
	_ = s4qlpb.Type_TYPE_INT
}
```

### `zz_review_types_test.go`

```go
package engine_test

import (
	"strings"
	"testing"
)

// TestReviewTypes runs comparisons and assignments of a drawn blob with every other type, where s4ql
// must refuse or give SQLite's answer.
func TestReviewTypes(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, n int, g integer, r real, h text, b blob) strict, without rowid",
		"insert into t (k, n, g, r, h, b) values (1, 1, 1, 1.5, 'a', x'01')",
		"insert into t (k, n, g, r, h, b) values (2, 2, 2, 2.5, '', x'')",
		"insert into t (k, n, g, r, h, b) values (3, null, null, null, null, null)",
	)
	for _, c := range []struct {
		src  string
		args []any
	}{
		{"select k from t where h = randomblob(1)", nil},
		{"select k from t where randomblob(1) = h", nil},
		{"select k from t where n = randomblob(1)", nil},
		{"select k from t where r < randomblob(1)", nil},
		{"select k from t where hex(b) = randomblob(1)", nil},
		{"select k from t where b = hex(randomblob(1))", nil},
		{"select k from t where h = hex(randomblob(1))", nil},
		{"select k from t where randomblob(n) = 'a'", nil},
		{"select k from t where randomblob(n) = 1", nil},
		{"select k from t where randomblob(n) = 1.5", nil},
		{"select k from t where randomblob(n) = null", nil},
		{"select k from t where randomblob(n) = ?", []any{"a"}},
		{"select k from t where randomblob(n) = ?", []any{int64(1)}},
		{"select k from t where randomblob(n) = ?", []any{1.5}},
		{"select k from t where randomblob(n) = ?", []any{nil}},
		{"select k from t where n > 0 and randomblob(n) = ?", []any{nil}},
		{"select k from t where n > 0 and randomblob(n) <> ?", []any{[]byte{}}},
		{"select k from t where n > 0 and randomblob(n) > ?", []any{[]byte{}}},
		{"select k from t where b = ? and b <> randomblob(1)", []any{nil}},
		{"select k from t where b <> randomblob(1) and b = ?", []any{nil}},
		{"select k from t where n > 0 and randomblob(n) = h", nil},
		{"select k from t where n > 0 and randomblob(n) = hex(b)", nil},
		{"select k from t where n > 0 and hex(randomblob(n)) = b", nil},
		{"select k from t where n > 0 and randomblob(n) = (select h from t where k = 1)", nil},
		{"select k from t where n > 0 and randomblob(n) = (select n from t where k = 1)", nil},
		{"select k from t where n > 0 and randomblob(n) = (select b from t where k = 3)", nil},
		{"select k from t where n > 0 and randomblob(n) = (select b from t where k = 9)", nil},
		{"select k from t where n > 0 and randomblob(n) > (select b from t where k = 2)", nil},
		{"select k from t where n > 0 and (select b from t where k = 2) < randomblob(n)", nil},
		{"select k from t where b < (select b from t where k = 1 and b <> randomblob(2))", nil},
		{"select k from t where k = (select k from t where h = randomblob(1))", nil},
		{"select k from t where exists (select k from t where n = randomblob(1))", nil},
		{"select randomblob(1) = 'a'", nil},
		{"select randomblob(1) = 1", nil},
		{"select randomblob(1) = null", nil},
		{"select randomblob(1) = ?", []any{"a"}},
		{"select randomblob(1) = ?", []any{nil}},
		{"select randomblob(1) < ?", []any{[]byte{0xff, 0xff}}},
		{"select randomblob(1) = hex(randomblob(1))", nil},
		{"select h = randomblob(1), k from t", nil},
		{"select n < randomblob(1), k from t", nil},
		{"select b < randomblob(1), b = randomblob(1), b is null, k from t", nil},
		{"select randomblob(1) is null, randomblob(1) is not null", nil},
		{"select -randomblob(1)", nil},
		{"select randomblob(1) * 2", nil},
		{"select lower(randomblob(1))", nil},
		{"select randomblob(1) || randomblob(1)", nil},
		{"select 'a' || randomblob(1)", nil},
		{"select hex(hex(randomblob(1)))", nil},
		{"select lower(hex(randomblob(1))) || hex(randomblob(2)) || 'x'", nil},
		{"select strftime(randomblob(1))", nil},
		{"select randomblob(strftime('%d'))", nil},
		{"update t set h = randomblob(1)", nil},
		{"update t set n = randomblob(1)", nil},
		{"update t set r = randomblob(1)", nil},
		{"update t set b = hex(randomblob(1))", nil},
		{"update t set k = randomblob(1)", nil},
		{"update t set b = randomblob(1) where h = randomblob(1)", nil},
		{"update t set b = randomblob(k), h = hex(randomblob(k)), n = n + 1 where b is not null", nil},
		{"insert into t (k) values (1) on conflict (k) do update set h = randomblob(1)", nil},
		{"insert into t (k) values (1) on conflict (k) do update set b = randomblob(1) where h = randomblob(1)", nil},
		{"insert into t (k) values (1) on conflict (k) do update set b = randomblob(1) where excluded.b = randomblob(1)", nil},
		{"insert into t (k) values (1) on conflict (k) do update set b = randomblob(1) where excluded.b is null and b <> randomblob(1)", nil},
		{"insert into t (k, b) values (1, x'00') on conflict (k) do update set b = randomblob(excluded.k) where excluded.b < randomblob(1)", nil},
		{"insert into t (k, b) values (1, x'00') on conflict (k) do update set b = excluded.b where randomblob(excluded.k) > excluded.b", nil},
		{"insert into t (k, b) values (1, x'00') on conflict (k) do update set b = excluded.b where randomblob(1) > randomblob(1)", nil},
		{"select k from t where randomblob(1) = randomblob(1)", nil},
		{"select k from t where randomblob(1) = x'00'", nil},
		{"select k from t where randomblob(1) is null", nil},
		{"select k from t where randomblob(n) is not null", nil},
		{"select k from t order by randomblob(1)", nil},
		{"select k from t order by k limit randomblob(1)", nil},
		{"select randomblob(1) as a from t order by a", nil},
		{"select randomblob(1) as a, k from t order by a, k limit 1", nil},
		{"select randomblob(1) as a from t order by a limit 1", nil},
		{"select randomblob(1) as a, k from t where a > x'00'", nil},
		{"select * from t where k in (randomblob(1))", nil},
		{"select k from t where b between randomblob(1) and randomblob(2)", nil},
		{"select k from t where b like randomblob(1)", nil},
		{"select k from t where not b = randomblob(1)", nil},
		{"select k from t where b = randomblob(1) or k = 1", nil},
		{"select distinct randomblob(1) from t", nil},
		{"select randomblob(1) from t group by k", nil},
		{"select count(randomblob(1)) from t", nil},
		{"delete from t where randomblob(k) = b returning randomblob(1)", nil},
		{"select \"randomblob\"(1), RANDOMBLOB(1), RandomBlob(1)", nil},
		{"select 'randomblob'(1)", nil},
		{"select `randomblob`(1)", nil},
		{"select [randomblob](1)", nil},
		{"select randomblob (1)", nil},
		{"select randomblob(1) filter (where 1)", nil},
		{"select randomblob(1) over ()", nil},
		{"select main.randomblob(1)", nil},
	} {
		query := strings.HasPrefix(c.src, "select") || strings.Contains(c.src, " returning ")
		var got answer
		if query {
			got = d.i.queryValues(c.src, values(c.args))
		} else {
			got = d.i.execValues(c.src, values(c.args))
		}
		note := got.err
		if got.message != "" {
			note += ": " + got.message
		}
		if note == "" {
			note = "ok " + strings.Join(got.rows, " | ")
		}
		t.Logf("%-110v %v => %v", c.src, c.args, note)
		if got.err == "not supported" || strings.HasPrefix(got.err, "eva") {
			continue
		}
		want := d.o.run(t, c.src, oracleArgs(c.args)...)
		if !query {
			want.columns, want.rows = "", nil
		}
		if want.String() != got.String() {
			t.Errorf("%v: SQLite %v, s4ql %v", c.src, want.String(), got.String())
		}
	}
	d.same()
}
```

### `zz_review_ab_test.go`

```go
package engine_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"maragu.dev/is"
)

// TestReviewAB runs statements without randomblob on the engine and on SQLite, and writes what each
// gave to the file of REVIEW_AB_OUT, so that the output of two source trees can be compared.
func TestReviewAB(t *testing.T) {
	out := os.Getenv("REVIEW_AB_OUT")
	if out == "" {
		t.Fatal("REVIEW_AB_OUT is not set")
	}
	var b strings.Builder
	mismatches := 0
	run := func(d *duo, src string, args ...any) {
		t.Helper()
		query := strings.HasPrefix(strings.ToLower(strings.TrimSpace(src)), "select") || strings.Contains(strings.ToLower(src), " returning ")
		var got answer
		if query {
			got = d.i.queryValues(src, values(args))
		} else {
			got = d.i.execValues(src, values(args))
		}
		fmt.Fprintf(&b, "SQL %v %v\n", src, args)
		access := ""
		if got.access != nil {
			access = got.access.String()
		}
		fmt.Fprintf(&b, "  s4ql: %v | msg %q | rows-in-order %q | before %q | access %q | changes %v/%v\n", got.String(), got.message, got.rows, got.before, access, got.result.Changes, got.result.SetsChanges)
		if got.err == "not supported" {
			return
		}
		want := d.o.run(t, src, oracleArgs(args)...)
		if !query {
			want.columns, want.rows = "", nil
		}
		changes, _ := d.o.changes(t)
		state := d.o.state(t)
		same := want.String() == got.String() && changes == d.i.changes && state == d.i.state()
		if !same {
			mismatches++
			fmt.Fprintf(&b, "  MISMATCH sqlite: %v | changes %v vs %v\n    sqlite state %q\n    s4ql state   %q\n", want.String(), changes, d.i.changes, state, d.i.state())
		}
		if strings.HasPrefix(want.err, "") && want.err != "" && got.err != want.err {
			// A different error is fine only where s4ql's is its own.
			fmt.Fprintf(&b, "  NOTE errors differ: sqlite %q\n", want.err)
		}
		fmt.Fprintf(&b, "  state %q\n", d.i.state())
	}

	// Constants, keys, bounds, the constants of SET, the parts of DO UPDATE, and the checks of an update.
	d := newDuo(t, 0,
		"create table t (k int primary key, n int, m int, h text not null default '', u text, r real) strict, without rowid",
		"create index t_n on t (n desc)",
		"create index t_u on t (u)",
		"insert into t (k, n, m, h, u, r) values (1, 1, 10, 'a', 'A', 1.5)",
		"insert into t (k, n, m, h, u, r) values (2, 4, 20, 'b', 'B', 2.5)",
		"insert into t (k, n, m, h, u, r) values (3, null, 30, 'c', null, null)",
		"insert into t (k, n, m, h, u, r) values (4, 16, 40, 'd', 'D', 4.5)",
		"insert into t (k, n, m, h, u, r) values (5, 4, 50, 'e', 'b', 0.0)",
	)
	for _, c := range []struct {
		src  string
		args []any
	}{
		{"select k from t where k = 1 + 1", nil},
		{"select k from t where 1 + 1 = k", nil},
		{"select k from t where k = ? + 1", []any{int64(2)}},
		{"select k from t where k > 1 + 1 and k <= 2 * 2", nil},
		{"select k from t where n = 2 * 2", nil},
		{"select k from t where n >= 2 * 2 and n < ? * 8", []any{int64(2)}},
		{"select k from t where 2 * 2 <= n", nil},
		{"select k from t where u = lower('B')", nil},
		{"select k from t where u = 'B' || ''", nil},
		{"select k from t where u >= lower(?) and u < 'c' || ''", []any{"B"}},
		{"select k from t where k = 9223372036854775807 + 1", nil},
		{"select k from t where k = 9223372036854775807 + 1 order by k limit 0", nil},
		{"select k from t where n = 1 / 0 and k = 99", nil},
		{"select k from t where k = 99 and n = 1 / 0", nil},
		{"select k from t where k + 1 = 1 + 1", nil},
		{"select k from t where n + 0 = 2 * 2 and k = 1 + 1", nil},
		{"select k from t where k = 1 + n", nil},
		{"select k from t where n = k * k", nil},
		{"select k from t where k = (select k from t where n = 2 * 8)", nil},
		{"select k from t where exists (select k from t where k = 1 + 1)", nil},
		{"select k, 1 + 1, lower('X') || u from t where k < 2 + 2 order by k", nil},
		{"select k from t where k = 1 + 1 order by k limit 1", nil},
		{"select k from t where n < 2 * 8 order by n desc, k limit 2", nil},
		{"select n * 2 as a, k from t where n is not null order by a, k", nil},
		{"select k from t where r = 1.0 + 0.5", nil},
		{"select k from t where r < 5.0 / 2.0", nil},
		{"select k from t where h = 'a' and k = 2 - 1", nil},
		{"select k from t where k = 2 and k = 1 + 1", nil},
		{"select k from t where k = 3 and k = 1 + 1", nil},
		{"select k from t where n = 4 and u = lower('B')", nil},
		// Updates: constants of SET once, NOT NULL, the order of errors.
		{"update t set m = 1 + 1 where k = 1", nil},
		{"update t set m = 1 / 0 where k = 99", nil},
		{"update t set m = 1 / 0", nil},
		{"update t set h = null where k = 99", nil},
		{"update t set h = null where k = 1", nil},
		{"update t set h = lower(?) where k >= 1", []any{nil}},
		{"update t set h = lower(?) where k >= 99", []any{nil}},
		{"update t set h = null, m = 1 / (n - 4) where n >= 1", nil},
		{"update t set m = 1 / (n - 4) where n >= 1", nil},
		{"update t set m = 1 / (k - 4), h = u where n >= 1", nil},
		{"update t set m = 100 / (n - 4) where n > 0 and n <> 4", nil},
		{"update t set m = m + 1 where n >= 2 * 2", nil},
		{"update t set u = 'x' || h, m = 2 * 3 where u >= lower('B')", nil},
		{"update t set k = k + 10 where n = 2 + 2", nil},
		{"update t set k = 1 where k = 11 + 1", nil},
		{"update t set k = 1 where k > 2 + 1", nil},
		{"update t set k = k + 1 where k >= 1", nil},
		{"update t set k = k - 1 where k >= 1 returning k, m", nil},
		{"update t set n = n + 1 where n = 2 * 2", nil},
		{"update t set n = 9223372036854775807 + n where n >= 1 + 0", nil},
		{"update t set m = 9223372036854775807 + k where k = 9223372036854775807 + 1", nil},
		{"delete from t where k = 1 + 1", nil},
		{"delete from t where n = 1 / 0", nil},
		{"delete from t where n + 1 = 6 - 1", nil},
		{"delete from t where n = 9223372036854775807 + k and k > 100", nil},
		{"delete from t where k < 9223372036854775807 + k", nil},
		// Upserts: the parts of DO UPDATE.
		{"insert into t (k, n) values (1, 2) on conflict (k) do update set m = 1 + 1", nil},
		{"insert into t (k, n) values (1, 2) on conflict (k) do update set m = 1 / 0", nil},
		{"insert into t (k, n) values (77, 2) on conflict (k) do update set m = 1 / 0", nil},
		{"insert into t (k, n) values (1, 2) on conflict (k) do update set m = excluded.n + (2 * 3) where n = 1 + 0", nil},
		{"insert into t (k, n) values (1, 2) on conflict (k) do update set u = ? || ? || excluded.h where u = lower('A')", []any{"p", "q"}},
		{"insert into t (k, n) values (1, 2) on conflict (k) do update set m = m + (1 / (? - 1)) where k = 99", []any{int64(1)}},
		{"insert into t (k, n) values (78, 2) on conflict (k) do update set m = m + (1 / (? - 1)) where k = 99", []any{int64(1)}},
		{"insert into t (k, n) values (1, 2) on conflict (k) do update set h = null", nil},
		{"insert into t (k, n) values (1, 2) on conflict (k) do update set h = lower(?) where m > 0", []any{nil}},
		{"insert into t (k, n) values (1, 0) on conflict (k) do update set m = 1 / excluded.n", nil},
		{"insert into t (k, n) values (1, 2) on conflict (k) do update set m = excluded.n * 2 where excluded.n = 1 + 1 returning k, m", nil},
	} {
		run(d, c.src, c.args...)
	}

	// Blobs: a blob key, a blob index, order, equality, prefixes, the empty blob, NULL.
	bd := newDuo(t, 0,
		"create table bt (b blob primary key, c blob, n int, s text) strict, without rowid",
		"create index bt_c on bt (c)",
		"create table bu (k int primary key, c blob, d blob) strict, without rowid",
		"create index bu_c on bu (c desc)",
	)
	blobs := []string{"x''", "x'00'", "x'0000'", "x'0001'", "x'01'", "x'0100'", "x'7f'", "x'80'", "x'8000'", "x'ff'", "x'ff00'", "x'ffff'", "x'61'", "x'6162'", "x'41'"}
	for i, bl := range blobs {
		c := blobs[(i*7+3)%len(blobs)]
		if i%5 == 4 {
			c = "null"
		}
		run(bd, fmt.Sprintf("insert into bt (b, c, n, s) values (%v, %v, %v, 's%v')", bl, c, i, i))
		run(bd, fmt.Sprintf("insert into bu (k, c, d) values (%v, %v, %v)", i, c, bl))
	}
	run(bd, "insert into bu (k, c, d) values (100, x'80', x'80')")
	run(bd, "insert into bu (k, c, d) values (101, null, null)")
	for _, v := range []string{"x''", "x'00'", "x'0001'", "x'7f'", "x'80'", "x'ff'", "x'ffff'", "x'ff00'", "x'61'", "x'fe'", "x'000000'"} {
		for _, op := range []string{"=", "<>", "<", "<=", ">", ">="} {
			run(bd, fmt.Sprintf("select b from bt where b %v %v", op, v))
			run(bd, fmt.Sprintf("select b from bt where %v %v b", v, op))
			run(bd, fmt.Sprintf("select b, c from bt where c %v %v", op, v))
			run(bd, fmt.Sprintf("select k from bu where c %v %v", op, v))
			run(bd, fmt.Sprintf("select k from bu where c %v ? and d %v ?", op, op), []byte(mustHex(t, v)), []byte(mustHex(t, v)))
		}
		run(bd, fmt.Sprintf("select b from bt where b > %v and b <= x'80'", v))
		run(bd, fmt.Sprintf("select b from bt where c >= %v and c < x'ff'", v))
		run(bd, fmt.Sprintf("select k from bu where c > %v and c <= x'ff00' order by c desc, k", v))
		run(bd, fmt.Sprintf("insert into bt (b, n) values (%v, 99)", v))
		run(bd, fmt.Sprintf("insert into bt (b, n) values (%v, 98) on conflict (b) do update set n = n + 1000 where b = excluded.b and excluded.b >= x'00'", v))
		run(bd, fmt.Sprintf("insert into bt (b, c, n) values (%v, x'80', 98) on conflict (b) do update set c = excluded.c where c < excluded.c", v))
		run(bd, fmt.Sprintf("insert into bt (b, c, n) values (%v, x'80', 98) on conflict (b) do update set n = 5 where excluded.c = x'80' and excluded.b = %v", v, v))
	}
	for _, src := range []string{
		"select b from bt order by b",
		"select b from bt order by b desc",
		"select b, c from bt order by c, b",
		"select b, c from bt order by c desc, b desc",
		"select b from bt order by b limit 3",
		"select b from bt where b >= x'01' order by b desc limit 4",
		"select k from bu where c = d",
		"select k from bu where c < d",
		"select k from bu where c >= d",
		"select k from bu where d <> c",
		"select k from bu where c is null",
		"select k from bu where c is not null and d > x'7f'",
		"select k from bu where c = null",
		"select b from bt where b = null",
		"select b from bt where b = ?",
		"select b from bt where b = (select d from bu where k = 4)",
		"select b from bt where b > (select c from bu where k = 100)",
		"select b from bt where c = (select c from bu where k = 101)",
		"select hex(b), hex(c) from bt where hex(b) < '8' order by b",
		"select b from bt where hex(b) = hex(c)",
		"select b from bt where lower(hex(b)) > 'ff' || ''",
		"select b = c, b < c, b from bt order by b",
		"select b = x'80', x'7f' < b, b from bt order by b",
		"select k from bu where (c) = x'80'",
		"select k from bu where c = (x'80')",
		"select x'01' = x'01'",
		"select x'01' < x'0100', x'' < x'00', x'ff' > x'7f', x'80' > x'7f00'",
		"update bt set b = x'80' where b = x'7f'",
		"update bt set b = c where n < 3",
		"update bt set c = b where c > b",
		"update bt set c = x'00' where c < x'01' and b >= x'ff'",
		"update bu set c = d where c = x'80' returning k, c",
		"update bu set d = c where c > x'00' and c <= x'7f'",
		"delete from bt where c = x'80'",
		"delete from bu where c < d",
		"delete from bt where b > x'ff'",
		"select b, c, n from bt order by b",
		"select k, c, d from bu order by k",
	} {
		if strings.Contains(src, "?") {
			run(bd, src, []byte{0x80})
			run(bd, src, []byte{})
			run(bd, src, nil)
			continue
		}
		run(bd, src)
	}

	// An update in the order of an index, which is replayed where a row fails.
	rd := newDuo(t, 0,
		"create table t (k int primary key, n int, m int, h text not null default '') strict, without rowid",
		"create index t_n on t (n desc)",
		"insert into t (k, n) values (1, 1)",
		"insert into t (k, n) values (2, 4)",
		"insert into t (k, n) values (3, null)",
		"insert into t (k, n) values (4, 16)",
		"insert into t (k, n) values (5, 8)",
	)
	for _, src := range []string{
		"update t set m = 1 / (n - 4) where n >= 1",
		"update t set m = 1 / (n - 1) where n >= 1",
		"update t set m = 1 / (n - 16) where n >= 1",
		"update t set m = 1 / (n - 4), h = null where n >= 1",
		"update t set h = null where n >= 1",
		"update t set h = null where n >= 100",
		"update t set m = 9223372036854775807 + n where n >= 4",
		"update t set m = 1 / (n - 8) where n >= 1 and 1 / (n - 4) > -5",
		"update t set m = n where n >= 1",
		"begin",
		"update t set m = 7 where n >= 1",
		"update t set m = 1 / (n - 4) where n >= 1",
		"update t set m = m + 1 where n >= 4",
		"commit",
		"select k, n, m, h from t order by k",
	} {
		if src == "begin" || src == "commit" {
			is.Equal(t, "", bothTx(t, rd, src))
			fmt.Fprintf(&b, "TX %v\n", src)
			continue
		}
		run(rd, src)
	}

	fmt.Fprintf(&b, "MISMATCHES %v\n", mismatches)
	is.NotError(t, os.WriteFile(out, []byte(b.String()), 0o644))
	t.Logf("%v mismatches with SQLite", mismatches)
}

func mustHex(t *testing.T, literal string) string {
	t.Helper()
	var b []byte
	_, err := fmt.Sscanf(strings.TrimSuffix(strings.TrimPrefix(literal, "x'"), "'"), "%x", &b)
	if err != nil && literal != "x''" {
		t.Fatal(literal, err)
	}
	return string(b)
}

// bothTx begins or commits a transaction on both sides.
func bothTx(t *testing.T, d *duo, what string) string {
	t.Helper()
	var err error
	switch what {
	case "begin":
		err = d.i.c.Begin(t.Context())
	case "commit":
		err = d.i.c.Commit(t.Context())
	case "rollback":
		err = d.i.c.Rollback(t.Context())
	}
	if err != nil {
		return err.Error()
	}
	if a := d.o.run(t, what); a.err != "" {
		return a.err
	}
	return ""
}
```
