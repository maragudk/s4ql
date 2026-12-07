# Review of PR #269 (`strict-stop`), 2026-12-01

Reviewed at 664bf028 against `origin/main`. Verdict: **merge after one small fix**, a test. The code keeps the strict rule on every path I tried. The one gap is a missing test at the layer where the `returning` exemption matters most.

## Findings by severity

### Medium (fix before merging): no driver test pins the `returning` exemption

- Where: root package tests. The code is `rows.Close` in `rows.go`, and the engine's `Rows.stopped` in `internal/engine/engine.go`.
- The exemption exists so that `QueryRow("insert ... returning ...").Scan` does not report a committed insert as failed. Only `TestEngine_query` tests it, on the engine's fake. No root test reads the rows of a committed `returning` through `database/sql` after a stop.
- What shows it: planted fault 7, a driver `rows.Close` that returns `db.Err()` for every rows, which is the same pattern as `prepared.Close`. It passes every root test (`-short`). The engine tests cannot see it. Planted fault 3, the exemption removed in the engine, is also missed by every root test.
- Fix: one root subtest. Before the stop, `db.QueryContext("insert into t1 (v1) values (10) returning v1")`. Stop the instance. Then check that `Next` is true, the scan gives 10, the next `Next` is false, `Err` is nil, and `Close` is nil. Add the contrast case: a `returning` in a write `Tx` gives the stop from `Err`. My throwaway `TestReview_strictStop` did exactly this and caught both faults.

### Low (record as open): engine-only calls after a stop that still give nil

These cannot be reached through `database/sql`, and the driver's own interfaces reach only the third.

1. `Conn.queryText` in `engine.go`: a statement without `returning` run through `Conn.Query` gives `&Rows{done: true}` with no report. Its `Close` returns nil after a stop, also inside a write transaction. The driver turns such rows into `noRows`, whose quiet close is a documented exception. Harmless, because nothing reads from them and the transaction's commit gives the stop.
2. `Rows.All` on rows that have ended yields nothing and no error, also after a stop: `if r.done || r.reading { return }`. A second loop after the stop "succeeds" with no rows. `Close` decides by state, so `All` could do the same. Low value.
3. Driver `rows.Next` after its loop has ended returns `io.EOF`, also after a stop. `database/sql` never calls `Next` again after the end.

### Low (no action): `failed()` in `Conn.nothingToWrite` has no test that tells it apart

- Where: `engine.go`, `nothingToWrite`, `return true, first(rt.end(ctx), c.e.failed())`.
- What shows it: planted fault 6 removed `c.e.failed()` and survived both packages. The fake's test sets only `endFails`. With the real core, `ReadTx` end already gives the stop after a stop, which is what the table says, so `failed()` is redundant there except in a window that no test can place. Not worth a test.

### Info: the open items in the PR's notes are accurate

- `Stmt.Close` of `DB.Prepare` and of `Tx.Stmt` returns nil, because `database/sql` drops the driver's error (I confirmed `Tx.Stmt` too: nil). A statement of `Tx.Prepare` closed after the transaction ended returns the stored `closeErr`, so it gives the stop only if the stop came before the commit.
- `stmt.Close` after a committed `stmt.Exec` gives `ErrStopped` on a `sql.Conn` or a `sql.Tx`. That is the strict reading, and it is up to Markus.
- `Conn.Commit` of a write transaction while a loop reads its rows gives `ErrRowsOpen` without the cause. Only the engine API and the driver's own interfaces reach it, because `database/sql` closes the rows of a `Tx` (with `tx.cancel`) before it calls the driver's `Commit`.
- The stop is checked before the end, in `Rows.read` and `Rows.Close` (`stop := r.stopped()`, then `r.end(stop)`). That race does not matter: with the real core, an end after the stop fails by itself. In a transaction the end does nothing, so there is nothing to race with.

## B(1): can a call misreport a commit?

- `Exec` outside a transaction, with or without `returning`, stop just after the commit: `write` does not check the stop after a commit that succeeded, so `Exec` gives nil and the count. You can tell it committed.
- `Query`/`QueryRow` with `returning` outside a transaction: the rows are `free` only when `write` returned no error and `c.tx == nil`, which means committed. `Next`, `Scan`, `Err`, and `Close` give nil. I checked this through `database/sql` in my own test. A failed commit gives no rows and the error. You can tell.
- The exemption does not leak. `free` is set in one place, `queryText`, after a write that succeeded outside a transaction. Rows of a select, and rows of a `returning` in a transaction (`free=false`, so they give the stop, and the commit fails), are never `free`. No rows of a read have `report == nil`.
- `stmt.Close` after a committed `stmt.Exec`: the stop on a `Conn` or a `Tx`, nil on a `DB`. `Exec` already said "committed", but an application that joins the error of the close to that of the statement would misreport. This is recorded as open, for Markus.
- Before this PR too, a text of several statements (`ExecAll`) that fails on a later statement after an earlier one committed gives an error. That is unchanged.

## B(2): `Rows.Close` decided by state

Consistent with the strict rule: closing rows is a call after the stop, and it is not the close of a connection. Through `database/sql`, rows read to their end are closed by `Next`, so a later `Close` is nil and the stop is in `Err` if the read ended after the stop. Rows that ended before the stop have `Err` nil, and `Close` returns nil. Through the engine, a later `Close` gives the stop. That is harmless: nothing is lost, and the answer already delivered stays correct. The simulator's two loops (`run.read`, `box.query`) join the error of the close after a full read, which now marks such reads as stopped. That is intended, and its tests pass.

## A. Calls after a failure stop

Legend: "stop" means `errors.Is(err, ErrStopped)` and the message carries "local I/O failure". Rows marked † are confirmed by my test `TestReview_strictStop` (deleted again). No error matched `driver.ErrBadConn` anywhere. `database/sql` retries only on `ErrBadConn` (`DB.retry`), and `ResetSession` and `IsValid` never give it.

| Call | Gives | As the rule says |
|---|---|---|
| `DB.Exec`†, `DB.Query`†, `DB.QueryRow.Scan`†, `QueryRow(insert…returning)` after the stop† | stop | yes |
| `DB.Exec` of `create table if not exists` (begin fails)† | stop | yes |
| `DB.Prepare` stmt: `Exec`†, `Query`† / `Close`† | stop / nil | yes / dropped by `database/sql` (open) |
| `Conn.PrepareContext` stmt: `Exec`†, `Close` after a committed `Exec`† | stop | yes |
| `Tx.Prepare` stmt: `Query`†, `Close` before the end of the transaction† | stop | yes |
| `Tx.Stmt`: `Exec`† / `Close`† | stop / nil | yes / dropped by `database/sql` |
| `Tx.Rollback` (write)†, read-only `Tx.Commit`† | stop | yes |
| rows of `returning` in a write `Tx`: `Next` then `Err`† | stop | yes |
| rows of `returning` outside a transaction, committed before the stop† | nil throughout | the exception (pending Markus) |
| `Rows.NextResultSet` then `Err`† | false, stop | yes |
| `Rows.Next`/`Err` after the last row, `Rows.Close` after a break (PR test) | stop | yes |
| `DB.Ping`†, `Conn.Raw` → `Ping`/`Query`/`Exec`/`BeginTx`† | stop | yes |
| `Conn.Raw` → `Prepare` succeeds, then `prepared.Close`† | stop | yes |
| `DB.BeginTx` read-only†, `DB.Begin`†, `Conn.Query`† | stop | yes |
| `DB.Prepare`†, `Connect` | succeed | as claimed |
| `Conn.Close`†, `DB.Close`† | nil | yes (the exception) |
| after `DB.Close` only: rows `Close`, conn stmt `Close`, `Conn.Close`† | nil | yes |
| engine `Conn.Exec`/`Query`/`Begin*`/`ExecAll` | stop | yes |
| engine `Rows.All` end, `Rows.Close` (also during a loop, also after the end) | stop | yes |
| engine `Rows.Close` of a no-`returning` statement via `Query` | nil | low finding 1 |
| engine `Rows.All` on ended rows | nothing, no error | low finding 2 |
| engine `Conn.Rollback`, read-only `Commit` left to rows | stop | yes |
| engine `Commit` (write) left to rows | `ErrRowsOpen`, no cause | documented, not reachable by `database/sql` |
| engine `Conn.Close`, core `Reader.Close` | nil | yes |

## C. Planted faults

Each fault was removed with `git checkout`. Runs: `go test -short -count=1 ./internal/engine/` and `go test -short -count=1 -skip TestReview .`. The last column says whether my throwaway test catches the fault too.

| # | Fault | Engine | Root | Mine |
|---|---|---|---|---|
| 1 | `Rows.Close` returns nil for rows that have ended (`if r.done { return nil }`) | caught (`TestEngine_query`, `TestConn_stop`) | missed | missed |
| 2 | Exemption widened to every rows outside a transaction (`stopped` nil unless `r.tx` is `inTx`/`ending`) | caught (`TestEngine_query`, `TestConn_stop`) | missed (the core's end gives the stop by itself) | missed |
| 3 | Exemption removed (`r.free` dropped from `stopped`) | caught (`TestEngine_query`) | **missed** | caught |
| 4 | `Conn.rollback` left to rows returns nil | caught (`TestConn_stop`) | missed | missed |
| 5 | `prepared.Close` returns bare `ErrStopped` | not run (no engine code) | caught (`TestTx_instance`) | caught |
| 6 | `nothingToWrite` without `c.e.failed()` | missed | missed | missed (equivalent with the real core; see the low finding) |
| 7 | Driver `rows.Close` returns `db.Err()` for every rows | not run | **missed** | caught (the medium finding) |

## D. Tests

- New and changed tests at `-race -count=30`, all pass: `TestConn_stop` (the two subtests on local failures), `TestEngine_query` (3 subtests), `TestEngine_write` (stop), `TestConn` (close with the stop of the reader), root `TestTx_instance`, `TestClose`, and my test. An earlier `-count=30` run without `-race`, over a wider set by mistake (435 s), also passed.
- No timing dependence: the engine tests use the fake, `iter.Pull`, and `faultvfs` on `sim.NewFree`, and the root test follows the existing pattern of `TestTx_instance`.
- `go vet` of the engine and root packages is clean. With tag `s4ql_browser`, the tests of `internal/simulator/...` pass natively, and `GOOS=js GOARCH=wasm go build` of `internal/simulator` and `internal/simulator/engine` succeeds.
- I ran no simulations at nightly sizes.
