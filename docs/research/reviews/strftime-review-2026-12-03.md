# Review of pull request #311, `strftime` of the current time

Reviewed on 2026-12-03 at `origin/strftime-now`, against `origin/main`. Reviewer: an independent agent that did not write the code, with two sub-reviewers that read the diff apart from each other and from me (the method of the code-review skill). Nothing on the branch was changed.

**Verdict: merge after fixes.** One wrong answer in `%J` that a caller meets at one millisecond in every 337.5 seconds, and one place where s4ql gives a text and SQLite an error, which needs a result within 25 bytes of the length limit. Both have a small, checked fix. The rest of the port, the clock rule, the refusals, and the oracle's clock are sound: 7.5 million comparisons of my own found nothing else.

## 1. Wrong answer or broken rule

### 1.1 `%J` rounds a tie to even, SQLite rounds it up

- **Shows it:** `select strftime('%J')` with the clock at 2026-12-03T12:01:24.375Z (Unix ms 1796299284375).
- **s4ql:** `2461378.000976562`. **SQLite 3.54.1:** `2461378.000976563`. Checked in the evaluator and through the engine against the oracle (`TestReviewAnswers` of my scratch tests failed on exactly this statement).
- **Smallest instant:** Julian ms 86400000084375, -1975-10-21T12:01:24.375Z: s4ql `1000000.000976562`, SQLite `1000000.000976563`. Below 1,000,000 days the number has fewer than 17 digits and there is no tie.
- **How often:** the Julian day number is an exact multiple of 1/1024 every 84.375 s. For every date after about 1976 BC such a number has 17 significant digits ending in 5. Of the 1,024 such instants of a day, 256 differ (measured). That is one millisecond in every 337.5 s.
- **Where:** `internal/expr/strftime.go:157-160`. `strconv.FormatFloat(x, 'g', 16, 64)` rounds half to even. SQLite's `sqlite3FpDecode` (`sqlite3.c:38227`) takes 17 digits cut off, not rounded, and rounds up when the 17th is 5 or more. The comment "which Go's 'g' with a precision of 16 writes alike" is false.
- **Rule broken:** "SQLite's answer or an error, never a different answer."
- **Fix, checked:** the exact decimal digits of the double, cut to 17, rounded half up to 16, then written as `%g` writes them. `sqliteJ` in the appendix does this; it agreed with SQLite at 2,799,997 instants: random, the first 200,000 ms, the ties, and every multiple of 1/1024 of a day in a range.
- **Consensus:** both sub-reviewers found it independently, and my differential run found it without knowing of theirs.

### 1.2 Below the length limit, SQLite fails at `%f` and `%J` where s4ql gives the text

- **Shows it:** at a length limit of 1000, a format of 981 `x` and `%f`. s4ql gives the text of 987 bytes. SQLite gives `string or blob too big`. The same for 975 `x` and `%J` (text of 992 bytes). Measured at limits of 100, 1000, and 100,000: with `%f` from 19 bytes below the limit, with `%J` from 25 below.
- **Where:** `strftime` in `internal/expr/strftime.go` counts only the length of the result (`s.Len()+1 > limit`). SQLite's `printf` writes a float straight into the result's buffer and first asks for `MAX(e2,0)+precision+width+10` bytes and one more (`sqlite3.c:33371-33384`): 19 or 20 for `%06.3f`, 25 or 26 for `%.16g`. If that passes the limit, the result fails although the text would fit.
- **Rule broken:** "Errors match SQLite's": where SQLite gives an error, s4ql gives the same. `docs/todo/date-functions.md`, the roadmap, and `internal/expr/README.md` describe the limit as exact but for the one byte at the limit ("Beyond the limit it always fails").
- **What a caller sees:** nothing at the production limit unless a result is within 25 bytes of 1,000,000,000 bytes. Only tests lower the limit (`core.Options.LengthLimit` is not in the public options). So this is true by the letter and all but unreachable. I rank it here because the fix is three lines and the same shape as the rule the builder already chose at the limit.
- **Fix, checked:** at a `%f` or a `%J`, fail if the text so far plus the reserve plus one passes the limit. This is SQLite with an allocator that gives no more than asked. Over 300,000 random formats and limits of 30 to 329 it was SQLite's answer in 287,530, failed where SQLite gave the text in 67 (the allocator's spare room, never more than 16 bytes below, the same excuse as today's at-the-limit case), and never gave a text where SQLite failed (`TestReviewLimitRule` in the appendix).
- **Both sub-reviewers read the code and concluded the opposite** ("s4ql never returns a text where SQLite fails"). Only the run showed it.

## 2. Gaps in the tests

### 2.1 Nothing checks `%J` at a tie
`TestBound_Eval_strftime` draws 100,000 random instants (`strftime_test.go:221`), which hit a differing instant with a chance of about one in four, and its swept minute holds none. A loop over `84375*k` for a day would have caught 1.1.

### 2.2 The length-limit test builds its formats from `%F` and `x` only
`strftime_test.go:272-302`. No `%f` or `%J`, so it cannot see 1.2. Accepting either answer of SQLite at exactly the limit is sound as far as it goes, because the test still demands s4ql's error there. My planted fault "text at the limit" was caught.

### 2.3 `FuzzExpr` and the evaluator's `TestDifferential` count every expression with `strftime` as "not a case"
`internal/expr/differential_test.go:703-708`. The seed added at `:948` therefore runs nothing. What hides: refusals, `Bound.Type`, NULL, and above all the length limit of `strftime` nested in `||`, `lower`, and `hex`, with fuzzed bytes of format. `FuzzExpr` already fuzzes the limit as a `uint16`, so it is the one target that would have found 1.2. **It can be compared exactly:** open its SQLite through `clockvfs`, hand `Bind` the same instant, and add the instant as a fuzzed `int64`. The Go reference needs no clock if cases with `strftime` are judged against SQLite alone.

### 2.4 The driver check's `pair.withoutClock` is wide
`drivercheck_test.go:1856-1883`.
- A write with `strftime`, or a text of several statements, runs on neither side. So an evaluator refusal inside a write, such as `update t4 set at = strftime(?)` with an integer, is never compared with SQLite. `docs/todo/date-functions.md` says "Refusals and evaluation errors are compared as any other", which holds only for selects and for refusals of the pass.
- A select loses all its rows, its row count, NULL, and "no rows", also for columns and conditions that read no clock.
- **None of my 36 planted faults was caught by `TestSequences`.** The driver's path for `strftime` rests on the hand-written `TestStrftime` alone.
- **Could be exact:** a format without a specifier of time (`strftime('%%x')`, `strftime('%q')`, a column that holds such formats) gives the same text at any time, so selects and writes with such formats can be compared in full. A select can also be bracketed: run SQLite before and after s4ql, and compare exactly when SQLite's two answers agree.

### 2.5 The rule "one read for the statement" is checked for three shapes of statement only
The fuzz targets and the pairs run with clocks that stand still, so a second read of the clock is invisible to them. Only the tick test in `TestEngine_strftime` can see one, and it covers a select (list, `where` value, scalar subquery), an update with `strftime` in `set` only, a text of several statements, and a transaction. Five planted second reads passed every test of the pull request:

| Fault | Seen by a caller as |
|---|---|
| The `do update` of an upsert reads the clock again | a row whose timestamp is not the statement's |
| `set` and `where` of a `do update` each read it | two instants in one upsert |
| The `where` of an `exists` subquery reads it again | the subquery judged at another instant than the statement |
| The `set` of an update reads another instant than its `where` | goqite's shape, `set timeout = strftime(..) where timeout <= strftime(..)`, with two instants |
| An expression on the left of a comparison in a `where` reads it again | as above |

`TestReviewClock` in the appendix (a ticking clock, one read asserted for each shape) catches the first four; the fifth needs one more statement with `strftime` on the left of a comparison.

### 2.6 A test of `clockvfs` passes for a reason other than the one it names
`clockvfs_test.go:86`, "should keep the time of a statement until its run ends". SQLite reads its clock once for each `sqlite3_step`, not once for each run (`sqlite3.c:97232`, `p->iCurrentTime = 0` at the start of `sqlite3VdbeExec`). The test passes only because SQLite computes the constant `strftime('%f')` once. With a format from a column, three steps gave `03.000`, `04.000`, `05.000` (my `TestReviewStep`). See 3.1.

## 3. Minor

1. **SQLite's clock is per step, the docs say per run.** `internal/engine/telemetry.go:254-257`, `internal/engine/README.md` ("as SQLite reads its clock once in each run of a statement"), `clockvfs.go:3-5` and the comment of `Set`. s4ql's one instant for a statement is the spec's rule and I would keep it. But for a select with a format from a column whose rows are fetched while time passes, SQLite gives each step its own instant and s4ql gives one. No test can see this, since every clock stands. Worth a sentence to Markus, and the comments should say what SQLite does.
2. **The evaluator alone differs on a NUL byte in a format.** SQLite stops at it (`"%Y\x00%d"` gives `2026`), `expr` copies it. No caller can reach it: the engine refuses a text argument with NUL or invalid UTF-8 (checked through the driver), and no function makes one. The comment at `strftime.go:100-105` ("Every other byte is copied") is false for NUL.
3. **The public comment of `s4ql.ErrEvaluation` is stale** (`errors.go:44-54`): it names arithmetic and subqueries and says the error matches one of four kinds. A time out of range matches `ErrEvaluation` and no kind.
4. **"A statement without `strftime` does not read the clock"** (todo, roadmap, engine README) is not true with a tracer: `internal/engine/trace.go:50` reads `host.Wall()` for every span. The rule for `'now'` holds.
5. **A refused write in a read-only transaction reads the clock** before SQLite's `attempt to write a readonly database` (measured, one read). Harmless.
6. **The statement's time lives on the telemetry `report`.** That is why `telemetry.go` changed: `report` is the one object that every path of a statement already carries. No telemetry was added, and a test pins that the time is on neither span nor event. Query semantics now hang on a telemetry struct; a name or a small struct of its own would say so.
7. **Comments** (both sub-reviewers): the comment of the const block at `strftime.go:10-13` describes a range that the block does not hold; `recognize.go:1664` says SQLite reads `'now'` "without parentheses", but SQLite does take `('now')` and s4ql refuses it; `clockvfs.go:69-71` leans on a build option of the binding it wraps.
8. **Constant:** `var clock` in `internal/sql/stmt/stmt_test.go:48` is used in one place. A judgement call, since the once needs package scope.
9. `README.md` gets a new line under "As of 2026-11-26".
10. `julianMillis` wraps for a clock some 292 million years off. On paper only.

## 4. Planted faults

36 faults, one at a time, each run against `internal/expr`, the engine's `strftime|Strftime|^FuzzSQL`, the root's `TestStrftime`, the drivercheck's `TestSequences`, and `internal/sql/stmt` for faults in the pass. **31 caught, 5 not.**

| # | Fault | Caught by |
|---|---|---|
| 1 | `%e` without its space | expr `TestBound_Eval_strftime`; engine `TestEngine_strftime`, `FuzzSQL`, `FuzzSQL_core` |
| 2 | `%k` padded with a zero | expr |
| 3 | `%l` gives 0 at midnight | expr |
| 4 | `%p`/`%P` AM in the hour of noon | expr; engine |
| 5 | `%U` with +6 for +7 | expr |
| 6 | `%W` week 53 as 00 | expr |
| 7 | `%u` 0 on a Sunday | expr; engine |
| 8 | `%g` positive for negative years | expr |
| 9 | `%G` the calendar year in December | expr; engine |
| 10 | `%s` rounded toward the epoch before 1970 | expr; engine |
| 11 | `%J` with 17 digits | expr; engine |
| 12 | `%J` with 15 digits | expr; engine |
| 13 | A text exactly at the limit given | expr |
| 14 | Unknown specifier after a too-long text is an error | expr |
| 15 | `%` at the end gives the text so far | expr |
| 16 | `%F` wrong for years below -999 | expr |
| 17 | `%j` one more in the year -4713 | expr |
| 18 | Julian ms 0 taken | expr |
| 19 | The last millisecond of 9999 refused | expr; engine |
| 20 | A NULL format typed as text | expr |
| 21 | Upsert's `do update` 1 ms later | engine |
| 22 | Scalar subquery 1 ms later | engine |
| 23 | `exists` subquery 1 ms later | engine |
| 24 | Select list 1 ms later | engine; root `TestStrftime` |
| 25 | A transaction keeps its first clock | engine; root |
| 26 | `set` 1 ms later than `where` | engine; root |
| 27 | `' now '` taken as `'now'` | stmt `TestCheck`, `FuzzCheck`; engine; root |
| 28 | A blob literal taken as the format | stmt |
| 29 | Scalar subquery reads the clock again | engine tick test |
| 30 | Select list reads it again | engine tick test |
| 31 | A value of a `where` reads it again | engine tick test |
| 32 | **Upsert's `do update` reads it again** | **nothing** |
| 33 | **`set` and `where` of a `do update` each read it** | **nothing** |
| 34 | **`exists` subquery reads it again** | **nothing** |
| 35 | **`set` of an update reads another instant than its `where`** | **nothing** |
| 36 | **Left side of a comparison in a `where` reads it again** | **nothing** |

Faults 21 to 26 shift the time, which a standing clock shows; 29 to 36 read the host again, which only a moving clock shows.

## 5. Checked and found sound

- **The port.** 7.5 million comparisons with SQLite's `'now'` through the oracle's clock, value, NULL, and type: every specifier at 274,200 fixed edges (the first and last 3,000 ms of the range, the epoch, every second of a day), 1,015,128 instants at the turn of every year from -4713 to 9999 and the end of every February, 1.5 million random and edge instants, 4 million for `%J %s %f`, 600,000 random formats (unknown letters, every byte after `%`, `%` at the end, `%%`, multi-byte and invalid UTF-8 between specifiers, formats of 200 to 3,000 pieces), 188,100 fixed formats, and seven formats of 1 to 4 MB. The only differences were those of 1.1.
- **The oracle's clock.** `clockvfs` at 400,000 instants gives what SQLite gives for the same instant written as text by Go's `time` package, also for negative years, and Go's own day of year, weekday, and ISO week agree for the years 0 to 9999. SQLite's real `'now'` lay between two readings through the wrapper 2,000 times.
- **The clock rule.** One `report` for each `Exec`, `Query`, part of a text, and statement of a transaction, and every bind gets its `clock`. With a ticking clock: one read for list, `where`, `exists`, and scalar subquery together; for an update with `returning`; for an upsert; for a delete; rows fetched while the clock moved kept their instant; a statement that failed or was refused left nothing for the next; the replay of a failed update read nothing again. Through `database/sql`: a prepared statement whose first run failed for the range gave the new time on the next, and three statements of one text had three times.
- **Lazy read.** The clock is read at the first bind with `strftime`, inside the write transaction (read from the code), so after the wait for the writer's place, as SQLite reads it after its lock. A caller cannot tell it from "at the start" except by that wait, where the lazy read is the better answer.
- **No real clock.** `time.Now` is only in `host.production`. The simulation's `Wall` reads simulated time and draws nothing, so runs stay deterministic. The browser build gets the same simulated clock; `clockvfs` is in no browser package.
- **Refusals and errors.** 67 statements against the oracle at two instants: every form of the time value but the literal `'now'` in any case is refused (`"now"`, `` `now` ``, `[now]`, `x'6e6f77'`, a parameter that holds `now`, `+'now'`, `'now' || ''`, `'n''ow'`); syntax errors are SQLite's exactly; `select strftime` gives SQLite's `no such column`; NULL results of unknown specifiers behave as SQLite's in comparisons, `not null` columns, and upserts.
- **`clockvfs`'s cgo.** C memory only, the real VFS handed to the real methods, an atomic clock, a name from the address, unregistered before it is freed, and the tests close connections before their VFS. A depguard rule denies it outside tests, as for `faultvfs`. CI's `asan` job ran its tests under the sanitizer (`ok maragu.dev/s4ql/internal/sqlite/clockvfs 0.060s` in the job's log), so I did not repeat that.

## 6. Not checked

- The builder's long runs: `TestDifferential` at 400 sequences, `TestSimulation`, the fuzz runs.
- `make check-browser` and lint locally; CI's `browser` and `lint` jobs passed on the pull request.
- The untested `strftime` branch of `stmttest`'s `tooLong` (`arithmetic.go:1229`), which no workload reaches yet.
- Linux: every comparison ran on macOS, where SQLite's allocator has spare room. The counts of 1.2 differ by allocator; the rule does not.

## Appendix: the scratch tests

Three files, removed from the worktree. The first is worth keeping in some form: `TestReviewDifferential`, `sqliteJ` with `TestReviewJulianRule`, and `reserved` with `TestReviewLimitRule`.

### `internal/expr/zz_review_test.go`

```go
package expr_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

const (
	reviewMaxJD   = int64(464269060799999)
	reviewEpochJD = int64(24405875 * 8640000)
	reviewDay     = int64(86400000)
)

// reviewer compares s4ql's strftime with SQLite's 'now' through the clock VFS.
type reviewer struct {
	t        *testing.T
	o        *clockOracle
	x        *expr.Program
	limit    int
	failures map[string]int
	checked  int
}

func newReviewer(t *testing.T) *reviewer {
	e, _, err := parse("strftime(?, 'now')")
	is.NotError(t, err)
	x, err := expr.Check(e, resolve)
	is.NotError(t, err)
	return &reviewer{t: t, o: newClockOracle(t), x: x, limit: 1_000_000_000, failures: map[string]int{}}
}

func (r *reviewer) s4ql(format string, at time.Time) string {
	b, err := r.x.Bind([]*s4qlpb.Value{text(format)}, r.limit, func() time.Time { return at })
	if err != nil {
		return "bind: " + err.Error()
	}
	v, err := b.Eval(nil)
	switch {
	case err != nil:
		return "error: " + err.Error()
	case v.Null():
		return "NULL"
	}
	s, ok := v.Text()
	if !ok {
		return "not text"
	}
	return "text:" + s
}

func (r *reviewer) sqlite(format string, at time.Time) string {
	r.o.vfs.Set(at)
	is.NotError(r.t, r.o.now.BindText(1, format))
	ok, err := r.o.now.Step()
	defer func() { _ = r.o.now.Reset() }()
	if err != nil {
		return "error: " + err.Error()
	}
	is.True(r.t, ok)
	switch r.o.now.ColumnType(0) {
	case sqlite.TypeNull:
		return "NULL"
	case sqlite.TypeText:
		return "text:" + r.o.now.ColumnText(0)
	}
	return fmt.Sprint("type ", r.o.now.ColumnType(0))
}

func (r *reviewer) compare(section, format string, jd int64) {
	at := instant(jd)
	want, got := r.sqlite(format, at), r.s4ql(format, at)
	r.checked++
	if want != got {
		r.failures[section]++
		if r.failures[section] <= 15 {
			f := format
			if len(f) > 200 {
				f = f[:200] + "..."
			}
			r.t.Errorf("%v: jd %v (%v) format %q:\n sqlite %.300q\n s4ql   %.300q", section, jd, at, f, want, got)
		}
	}
}

func reviewScale() int {
	if s := os.Getenv("REVIEW_SCALE"); s != "" {
		n, _ := strconv.Atoi(s)
		return n
	}
	return 1
}

const reviewSpecifiers = "dfFGgHkIljJmMpPRsSTuwUVWYe%"

func reviewEvery() string {
	var b strings.Builder
	for _, c := range reviewSpecifiers {
		fmt.Fprintf(&b, "<%%%c>", c)
	}
	return b.String()
}

// reviewEdge gives an instant near an edge.
func reviewEdge(r *rand.Rand) int64 {
	small := r.Int64N(4001) - 2000
	var jd int64
	switch r.IntN(8) {
	case 0:
		jd = 1 + r.Int64N(4000)
	case 1:
		jd = reviewMaxJD - r.Int64N(4000)
	case 2:
		jd = reviewEpochJD + small
	case 3:
		// A midnight.
		jd = (1+r.Int64N(reviewMaxJD/reviewDay-1))*reviewDay + reviewDay/2 + small
	case 4:
		// A noon, where the Julian day number turns.
		jd = (1+r.Int64N(reviewMaxJD/reviewDay-1))*reviewDay + small
	case 5:
		// The turn of a year.
		year := -4712 + r.IntN(9999+4712+1)
		jd = julian(time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)) + small + int64(r.IntN(15)-7)*reviewDay
	case 6:
		// The end of February.
		year := -4712 + r.IntN(9999+4712+1)
		jd = julian(time.Date(year, 3, 1, 0, 0, 0, 0, time.UTC)) + small + int64(r.IntN(5)-2)*reviewDay
	default:
		// An hour's turn.
		jd = (1+r.Int64N(reviewMaxJD/3600000-1))*3600000 + small
	}
	return min(max(jd, 1), reviewMaxJD)
}

func reviewInstant(r *rand.Rand) int64 {
	if r.IntN(2) == 0 {
		return reviewEdge(r)
	}
	return 1 + r.Int64N(reviewMaxJD)
}

func reviewFormat(r *rand.Rand, nulls bool) string {
	var b strings.Builder
	literals := []string{"a", "Z", " ", "-", ":", "T", "0", "é", "日本", "😀", "\xff", "\xc3", "%%", "e", "f", "'", "\"", "\n", "\t"}
	n := r.IntN(12)
	if r.IntN(50) == 0 {
		n = 200 + r.IntN(3000)
	}
	for range n {
		switch k := r.IntN(100); {
		case k < 60:
			b.WriteByte('%')
			b.WriteByte(reviewSpecifiers[r.IntN(len(reviewSpecifiers))])
		case k < 95:
			b.WriteString(literals[r.IntN(len(literals))])
		case k < 97 && nulls:
			b.WriteByte('%')
			b.WriteString([]string{"q", "E", "y", "c", "Z", "é", " ", "1", "n", "D", "h", "L", "K", "i", "v", "x", "X", "\xff"}[r.IntN(18)])
		case k < 98 && nulls:
			// Every byte after a %.
			b.WriteByte('%')
			b.WriteByte(byte(1 + r.IntN(255)))
		default:
			b.WriteString("x")
		}
	}
	if nulls && r.IntN(40) == 0 {
		b.WriteByte('%')
	}
	return b.String()
}

func TestReviewDifferential(t *testing.T) {
	scale := reviewScale()
	every := reviewEvery()

	t.Run("fixed edges", func(t *testing.T) {
		r := newReviewer(t)
		var jds []int64
		for i := int64(0); i < 3000; i++ {
			jds = append(jds, 1+i, reviewMaxJD-i, reviewEpochJD-1500+i, reviewDay/2-1500+i, reviewDay-1500+i)
		}
		// Each second's turn of a minute, and each minute's of a day.
		for i := int64(0); i < 86400; i++ {
			jds = append(jds, reviewEpochJD+123*reviewDay+i*1000-1, reviewEpochJD+123*reviewDay+i*1000, reviewEpochJD-7000*reviewDay+i*1000+999)
		}
		for _, jd := range jds {
			r.compare("edges", every, jd)
		}
		t.Log("checked ", r.checked, " failures ", r.failures)
	})

	t.Run("every day at the turn of every year and at the end of February", func(t *testing.T) {
		r := newReviewer(t)
		times := []time.Duration{0, 12*time.Hour - time.Millisecond, 12 * time.Hour, 24*time.Hour - time.Millisecond}
		for year := -4713; year <= 9999; year++ {
			for day := -7; day <= 8; day++ {
				for _, d := range times {
					jd := julian(time.Date(year, 1, day, 0, 0, 0, 0, time.UTC).Add(d))
					if jd < 1 || jd > reviewMaxJD {
						continue
					}
					r.compare("years", every, jd)
				}
			}
			for day := -2; day <= 2; day++ {
				jd := julian(time.Date(year, 3, day, 0, 0, 0, 0, time.UTC).Add(times[day&3]))
				if jd < 1 || jd > reviewMaxJD {
					continue
				}
				r.compare("february", every, jd)
			}
		}
		t.Log("checked ", r.checked, " failures ", r.failures)
	})

	t.Run("random instants, every specifier", func(t *testing.T) {
		r := newReviewer(t)
		rnd := rand.New(rand.NewPCG(20261203, 1))
		for range 1_500_000 * scale {
			r.compare("random", every, reviewInstant(rnd))
		}
		t.Log("checked ", r.checked, " failures ", r.failures)
	})

	t.Run("random instants, the Julian day number and the seconds", func(t *testing.T) {
		r := newReviewer(t)
		rnd := rand.New(rand.NewPCG(20261203, 2))
		for range 4_000_000 * scale {
			r.compare("J", "%J %s %f", reviewInstant(rnd))
		}
		t.Log("checked ", r.checked, " failures ", r.failures)
	})

	t.Run("random formats", func(t *testing.T) {
		r := newReviewer(t)
		rnd := rand.New(rand.NewPCG(20261203, 3))
		for range 600_000 * scale {
			r.compare("formats", reviewFormat(rnd, true), reviewInstant(rnd))
		}
		t.Log("checked ", r.checked, " failures ", r.failures)
	})

	t.Run("single specifiers and fixed formats", func(t *testing.T) {
		r := newReviewer(t)
		rnd := rand.New(rand.NewPCG(20261203, 4))
		formats := []string{"", "%", "%%", "%%%", "%%%%", "% ", " %", "%Y%", "%%Y", "%\xff", "\xff", "%é", "é%", "日本%d日本", "%-d", "%02d", "%E", "%O", "%:z", "%z", "%Z", "%c", "%x", "%X", "%y", "%b", "%B", "%a", "%A", "%h", "%n", "%t", "%D", "%r", "%C", "%+"}
		for _, c := range reviewSpecifiers {
			formats = append(formats, "%"+string(c), "%"+string(c)+"%"+string(c), "x%"+string(c)+"y")
		}
		for c := 1; c < 256; c++ {
			formats = append(formats, "%"+string([]byte{byte(c)}), "a%"+string([]byte{byte(c)})+"b")
		}
		for range 300 * scale {
			jd := reviewInstant(rnd)
			for _, f := range formats {
				r.compare("fixed", f, jd)
			}
		}
		t.Log("checked ", r.checked, " failures ", r.failures)
	})

	t.Run("very long formats", func(t *testing.T) {
		r := newReviewer(t)
		rnd := rand.New(rand.NewPCG(20261203, 5))
		for _, f := range []string{
			strings.Repeat("%J", 500_000), strings.Repeat("x", 3_000_000), strings.Repeat("%Y-%m-%dT%H:%M:%fZ ", 200_000),
			strings.Repeat("é", 1_000_000) + "%f", strings.Repeat("%%", 1_000_000), strings.Repeat("%F", 100_000) + "%q", strings.Repeat("%s", 100_000) + "%",
		} {
			r.compare("long", f, reviewInstant(rnd))
		}
		t.Log("checked ", r.checked, " failures ", r.failures)
	})

	t.Run("the length limit", func(t *testing.T) {
		r := newReviewer(t)
		rnd := rand.New(rand.NewPCG(20261203, 6))
		atLimit, atLimitText, other := 0, 0, 0
		for range 300_000 * scale {
			limit := 30 + rnd.IntN(300)
			if rnd.IntN(10) == 0 {
				limit = 1 + rnd.IntN(60)
			}
			is.NotError(t, r.o.conn.SetLengthLimit(limit))
			r.limit = limit
			var format string
			for {
				format = reviewFormat(rnd, rnd.IntN(4) == 0)
				if len(format) <= max(limit, 30) {
					break
				}
			}
			jd := reviewInstant(rnd)
			at := instant(jd)
			want, got := r.sqlite(format, at), r.s4ql(format, at)
			r.checked++
			if want == got {
				continue
			}
			tooBig := "error: sqlite: string or blob too big (code 18)"
			tooLong := strings.HasPrefix(got, "error: s4ql: text or blob longer than the length limit")
			switch {
			case want == tooBig && tooLong:
				atLimit++
			case strings.HasPrefix(want, "text:") && len(want)-5 == max(limit, 30) && tooLong:
				atLimitText++
			default:
				other++
				if other <= 15 {
					t.Errorf("limit %v jd %v format %q:\n sqlite %.300q\n s4ql   %.300q", limit, jd, format, want, got)
				}
			}
		}
		t.Log("checked ", r.checked, " both too big ", atLimit, " SQLite's text at the limit, s4ql's error ", atLimitText, " other differences ", other)
	})
}

// TestReviewWrapper checks the clock VFS itself: SQLite's 'now' through it against SQLite's own
// reading of a time value that Go's time package writes, which shares no code with JulianMillis.
func TestReviewWrapper(t *testing.T) {
	o := newClockOracle(t)
	rnd := rand.New(rand.NewPCG(20261203, 7))
	const format = "%Y-%m-%d %H:%M:%f %J %s %j %u %w %G %V %U %W"
	failures, checked, negative := 0, 0, 0
	for range 400_000 * reviewScale() {
		jd := reviewInstant(rnd)
		at := instant(jd)
		y, m, d := at.Date()
		sign := ""
		if y < 0 {
			sign, y = "-", -y
			negative++
		}
		iso := fmt.Sprintf("%s%04d-%02d-%02d %02d:%02d:%02d.%03d", sign, y, int(m), d, at.Hour(), at.Minute(), at.Second(), at.Nanosecond()/1_000_000)
		o.vfs.Set(at)
		is.NotError(t, o.now.BindText(1, format))
		now := answer(t, o.now)
		is.NotError(t, o.explicit.BindText(1, format))
		is.NotError(t, o.explicit.BindText(2, iso))
		explicit := answer(t, o.explicit)
		checked++
		if now != explicit {
			failures++
			if failures <= 15 {
				t.Errorf("jd %v iso %v:\n now      %v\n explicit %v", jd, iso, now, explicit)
			}
		}
		// And Go's own calendar, for the years that it writes as SQLite does.
		if sign == "" {
			isoYear, isoWeek := at.ISOWeek()
			wd := int(at.Weekday())
			u := wd
			if u == 0 {
				u = 7
			}
			want := fmt.Sprintf("%v %v %v %03d %d %d %04d %02d", iso, strings.Fields(now)[2], at.Unix(), at.YearDay(), u, wd, isoYear, isoWeek)
			if !strings.HasPrefix(now, want) {
				failures++
				if failures <= 15 {
					t.Errorf("jd %v:\n now %v\n go  %v", jd, now, want)
				}
			}
		}
	}
	t.Log("checked ", checked, " negative years ", negative, " failures ", failures)

	// The real clock: SQLite's own 'now' on its default VFS lies between two readings through the
	// clock VFS of Go's clock before and after it.
	plain, err := sqlite.OpenVFS(":memory:", "")
	is.NotError(t, err)
	defer func() { _ = plain.Close() }()
	s, err := plain.Prepare("select strftime('%s%f', 'now')")
	is.NotError(t, err)
	defer func() { _ = s.Finalize() }()
	ms := func(text string) int64 {
		// seconds since the epoch, then SS.SSS
		n := len(text) - 6
		sec, err := strconv.ParseInt(text[:n], 10, 64)
		is.NotError(t, err)
		frac, err := strconv.ParseInt(text[n+3:], 10, 64)
		is.NotError(t, err)
		return sec*1000 + frac
	}
	for range 2000 {
		before := time.Now()
		got := answer(t, s)
		after := time.Now()
		lo, hi := ms(o.nowAt("%s%f", before)), ms(o.nowAt("%s%f", after))
		if g := ms(got); g < lo || g > hi {
			t.Errorf("SQLite's now %v outside %v..%v", g, lo, hi)
		}
		is.Equal(t, before.UnixMilli(), lo)
	}
}

// TestReviewJulianTie finds the instants where %J differs: the Julian day number is a multiple of
// 1/1024 with 17 significant digits, which SQLite rounds half up and Go half to even.
func TestReviewJulianTie(t *testing.T) {
	r := newReviewer(t)
	show := func(what string, from int64, step int64, n int) {
		found := 0
		for j := from; found < n && j > 0 && 84375*j <= reviewMaxJD; j += step {
			jd := 84375 * j
			at := instant(jd)
			want, got := r.sqlite("%J", at), r.s4ql("%J", at)
			if want != got {
				found++
				t.Logf("%v: jd %v %v unix ms %v: sqlite %v s4ql %v", what, jd, at.Format("2006-01-02T15:04:05.000Z"), at.UnixMilli(), want, got)
			}
		}
	}
	show("below 1,000,000 days, none", 1024*1000000-200000, 1, 3)
	now := julian(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)) / 84375
	show("after 2026-12-03 12:00", now, 1, 6)
	// How often: the share of the multiples of 84.375 s in a day of 2026 that differ.
	differ, all := 0, 0
	for j := now; j < now+1024; j++ {
		at := instant(84375 * j)
		all++
		if r.sqlite("%J", at) != r.s4ql("%J", at) {
			differ++
		}
	}
	t.Log("of ", all, " multiples of 84.375 s in a day, ", differ, " differ")
}

// TestReviewFloatReserve shows where SQLite fails below the length limit.
func TestReviewFloatReserve(t *testing.T) {
	r := newReviewer(t)
	at := time.Date(2026, 12, 3, 1, 2, 3, 4_000_000, time.UTC)
	for _, limit := range []int{100, 1000, 100000} {
		is.NotError(t, r.o.conn.SetLengthLimit(limit))
		r.limit = limit
		for _, spec := range []string{"%f", "%J", "%s", "%F"} {
			var differ []int
			for n := limit - 40; n+len(spec) <= limit; n++ {
				format := strings.Repeat("x", n) + spec
				want, got := r.sqlite(format, at), r.s4ql(format, at)
				if want != got {
					differ = append(differ, n)
					if len(differ) == 1 {
						t.Logf("limit %v, %v x and %v: sqlite %.60q, s4ql a text of %v bytes (%.20q...)", limit, n, spec, want, len(got)-5, got)
					}
				}
			}
			t.Logf("limit %v %v: differs for these numbers of x: %v", limit, spec, differ)
		}
	}
}

// sqliteJ writes the Julian day number of jd as SQLite's "%.16g" does: the exact decimal digits of
// the double, cut to 17, and rounded half up to 16.
func sqliteJ(jd int64) string {
	e := strconv.FormatFloat(float64(jd)/86400000, 'e', 150, 64)
	mant, expText, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expText)
	digits := []byte(strings.Replace(mant, ".", "", 1)[:17])
	up := digits[16] >= '5'
	digits = digits[:16]
	if up {
		i := 15
		for ; i >= 0 && digits[i] == '9'; i-- {
			digits[i] = '0'
		}
		if i < 0 {
			digits = append([]byte{'1'}, digits[:15]...)
			exp++
		} else {
			digits[i]++
		}
	}
	text := string(digits)
	if exp < -4 || exp >= 16 {
		m := strings.TrimRight(text[:1]+"."+text[1:], "0")
		m = strings.TrimSuffix(m, ".")
		sign := "+"
		if exp < 0 {
			sign, exp = "-", -exp
		}
		return fmt.Sprintf("%s%s%s%02d", m, "e", sign, exp)
	}
	if exp < 0 {
		text = "0." + strings.Repeat("0", -exp-1) + text
	} else {
		text = text[:exp+1] + "." + text[exp+1:]
	}
	return strings.TrimSuffix(strings.TrimRight(text, "0"), ".")
}

// TestReviewJulianRule checks that sqliteJ is SQLite's rule, at random instants and at the ties.
func TestReviewJulianRule(t *testing.T) {
	r := newReviewer(t)
	rnd := rand.New(rand.NewPCG(20261203, 8))
	failures, checked := 0, 0
	check := func(jd int64) {
		checked++
		if want, got := r.sqlite("%J", instant(jd)), "text:"+sqliteJ(jd); want != got {
			failures++
			if failures < 15 {
				t.Errorf("jd %v: sqlite %v, the rule %v", jd, want, got)
			}
		}
	}
	for range 2_000_000 {
		check(reviewInstant(rnd))
	}
	for jd := int64(1); jd < 200_000; jd++ {
		check(jd)
	}
	for j := int64(1); j < 300_000; j++ {
		check(84375 * (1 + rnd.Int64N(reviewMaxJD/84375)))
		check(86400000 * j / 1024)
	}
	t.Log("checked ", checked, " failures ", failures)
}

// reserved reports whether SQLite, with an allocator that gives no more than it is asked for, fails
// for the format below the limit: at a %f or a %J, it wants room for 19 to 26 bytes and one more.
func (r *reviewer) reserved(format string, jd int64, limit int) bool {
	at := instant(jd)
	keep := r.limit
	r.limit = 1_000_000_000
	defer func() { r.limit = keep }()
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		if i == len(format) {
			return false
		}
		var need int
		switch format[i] {
		case 'f':
			need = 19
			if (jd+reviewDay/2)%60000 >= 10000 {
				need = 20
			}
		case 'J':
			need = 25
			if jd < reviewDay && jd >= reviewDay/10000 {
				// 0.0001 to 1: a digit more for each zero after the point.
				need = 25 + len(fmt.Sprint(reviewDay/(jd+1)))
			}
		default:
			continue
		}
		before := r.s4ql(format[:i-1], at)
		if !strings.HasPrefix(before, "text:") {
			return false
		}
		if len(before)-5+need+1 > limit {
			return true
		}
	}
	return false
}

// TestReviewLimitRule sorts the differences under a length limit, and checks the rule of reserved.
func TestReviewLimitRule(t *testing.T) {
	r := newReviewer(t)
	rnd := rand.New(rand.NewPCG(20261203, 6))
	counts := map[string]int{}
	for range 300_000 * reviewScale() {
		limit := 30 + rnd.IntN(300)
		is.NotError(t, r.o.conn.SetLengthLimit(limit))
		r.limit = limit
		var format string
		for {
			format = reviewFormat(rnd, rnd.IntN(4) == 0)
			if len(format) <= limit {
				break
			}
		}
		jd := reviewInstant(rnd)
		at := instant(jd)
		want, got := r.sqlite(format, at), r.s4ql(format, at)
		tooBig := want == "error: sqlite: string or blob too big (code 18)"
		tooLong := strings.HasPrefix(got, "error: s4ql: text or blob longer than the length limit")
		float := strings.Contains(strings.ReplaceAll(format, "%%", ""), "%f") || strings.Contains(strings.ReplaceAll(format, "%%", ""), "%J")
		var kind string
		switch {
		case want == got:
			kind = "same"
		case tooBig && tooLong:
			kind = "both fail"
		case strings.HasPrefix(want, "text:") && tooLong && len(want)-5 == limit:
			kind = "SQLite's text at the limit, s4ql fails"
		case tooBig && strings.HasPrefix(got, "text:") && float:
			kind = "SQLite fails below the limit with %f or %J, s4ql's text"
		default:
			kind = "OTHER"
			if counts[kind] < 10 {
				t.Errorf("limit %v jd %v format %q:\n sqlite %.200q\n s4ql   %.200q", limit, jd, format, want, got)
			}
		}
		counts[kind]++
		// The rule: s4ql's failure, or SQLite's reserve.
		if want != "NULL" {
			rule := tooLong || r.reserved(format, jd, limit)
			switch {
			case rule == tooBig:
				counts["rule: as SQLite"]++
			case rule && !tooBig:
				counts["rule: fails where SQLite gives the text"]++
				if strings.HasPrefix(want, "text:") && len(want)-5 < limit-16 {
					counts["rule: fails more than 16 bytes below"]++
					if counts["rule: fails more than 16 bytes below"] < 6 {
						t.Logf("rule fails, SQLite's text of %v bytes at limit %v: jd %v format %q", len(want)-5, limit, jd, format)
					}
				}
			default:
				counts["rule: MISSES a failure of SQLite"]++
				if counts["rule: MISSES a failure of SQLite"] < 10 {
					t.Errorf("the rule misses: limit %v jd %v format %q:\n sqlite %.200q\n s4ql   %.200q", limit, jd, format, want, got)
				}
			}
		}
	}
	t.Log(counts)
}

// TestReviewStep shows when SQLite reads its clock: at each step, or once for a run.
func TestReviewStep(t *testing.T) {
	o := newClockOracle(t)
	at := time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC)
	for _, src := range []string{"create table t (k integer primary key, f text)", "insert into t values (1, '%f'), (2, '%f'), (3, '%f')"} {
		s, err := o.conn.Prepare(src)
		is.NotError(t, err)
		_, err = s.Step()
		is.NotError(t, err)
		is.NotError(t, s.Finalize())
	}
	for _, src := range []string{"select strftime(f, 'now'), strftime('%f', 'now') from t", "select strftime(f) from t", "select k from t where strftime(f) = '03.000'", "update t set f = strftime(f) returning f"} {
		s, err := o.conn.Prepare(src)
		is.NotError(t, err)
		var got []string
		for i := 0; ; i++ {
			o.vfs.Set(at.Add(time.Duration(i) * time.Second))
			ok, err := s.Step()
			is.NotError(t, err)
			if !ok {
				break
			}
			row := s.ColumnText(0)
			if s.ColumnCount() > 1 {
				row += "|" + s.ColumnText(1)
			}
			got = append(got, row)
		}
		is.NotError(t, s.Finalize())
		t.Logf("%v: %v", src, got)
	}
}

func TestReviewNUL(t *testing.T) {
	o := newClockOracle(t)
	at := time.Date(2026, 12, 3, 1, 2, 3, 4_000_000, time.UTC)
	for _, format := range []string{"%Y\x00%d", "abc\x00def", "ab\x00%q", "%\x00", "\x00", "%Y\xff%d", "\xc3%d"} {
		want := o.nowAt(format, at)
		got := strftimeOf(t, format, at, 1_000_000_000)
		t.Logf("%q: sqlite %q s4ql %q same=%v", format, want, got, want == got)
	}
}
```

### `internal/engine/zz_review_test.go`

```go
package engine_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

func TestReviewClock(t *testing.T) {
	for name, i := range map[string]*instance{"core": newInstance(t, engine.Options{}), "memory": newMemoryInstance(t)} {
		t.Run(name, func(t *testing.T) {
			is.Equal(t, "", i.exec("create table t (k int primary key, s text, n int, a text not null default '', b text not null default '') strict, without rowid").err)
			for k := range int64(20) {
				is.Equal(t, "", i.exec("insert into t (k, s, n) values (?, 'x', ?)", k, k).err)
			}
			i.clock.set(standing)
			i.clock.tick(time.Millisecond)
			reads := i.clock.count()
			read := func() int {
				n := i.clock.count() - reads
				reads += n
				return n
			}
			// same reports the rows of a, each of which must be one value in every column.
			same := func(a answer, columns int) string {
				t.Helper()
				is.Equal(t, "", a.err, a.message)
				is.True(t, len(a.rows) > 0, "no rows")
				first := strings.Split(a.rows[0], ",")[0]
				for _, row := range a.rows {
					fields := strings.Split(row, ",")
					for _, f := range fields[:columns] {
						is.Equal(t, first, f, fmt.Sprint(a.rows))
					}
				}
				return first
			}

			a := i.query("select strftime('%f'), lower(strftime('%f', 'now')), k from t where a <= strftime('%s%f') and exists (select k from t where a <= strftime('%f'))")
			is.Equal(t, 20, len(a.rows))
			v := same(a, 2)
			is.Equal(t, 1, read(), "outer, list, and exists")
			is.Equal(t, `"56.789"`, v)

			a = i.query("select strftime('%f'), exists (select k from t where a <= strftime('%f')), k from t where k = (select k from t where a <= strftime('%f') and k = 3)")
			is.Equal(t, `["\"56.790\",1,3"]`, fmt.Sprintf("%q", a.rows))
			is.Equal(t, 1, read(), "list, exists in the list, and scalar subquery")

			a = i.query("update t set a = strftime('%f'), b = strftime('%f') || '' where a <= strftime('%f') returning a, b")
			is.Equal(t, 20, len(a.rows))
			is.Equal(t, `"56.791"`, same(a, 2))
			is.Equal(t, 1, read(), "update with returning")

			for k := range int64(3) {
				a = i.exec("insert into t (k, s) values (?, 'y') on conflict (k) do update set a = strftime('%f'), b = strftime('%f', 'now') where a > strftime('%s') and excluded.s <> strftime('%f')", k)
				is.Equal(t, "", a.err, a.message)
				is.Equal(t, 1, read(), "upsert")
			}
			a = i.query("select a, b, k from t where k < 3 order by k")
			is.Equal(t, `["\"56.792\",\"56.792\",0" "\"56.793\",\"56.793\",1" "\"56.794\",\"56.794\",2"]`, fmt.Sprintf("%q", a.rows))
			is.Equal(t, 0, read())

			// An upsert that inserts, and computes nothing of its DO UPDATE.
			a = i.exec("insert into t (k, s) values (100, 'y') on conflict (k) do update set a = strftime('%f')")
			is.Equal(t, "", a.err, a.message)
			t.Log("an upsert that inserts reads the clock ", read(), " times")

			// A statement that fails after it has read the clock leaves nothing for the next.
			a = i.exec("update t set a = strftime('%f') where n / (n - n) = 1")
			is.Equal(t, evaluationError, a.err, a.message)
			failed := read()
			t.Log("a statement that fails with an evaluation error reads the clock ", failed, " times")
			a = i.query("select strftime('%f')")
			want := 796 + failed
			is.Equal(t, fmt.Sprintf(`["\"56.%v\""]`, want), fmt.Sprintf("%q", a.rows))
			is.Equal(t, 1, read())

			// A statement that fails for its second row, which the engine replays.
			a = i.exec("update t set k = 5, a = strftime('%f') where k >= 4 and k <= 6")
			t.Log("an update that fails for a row: ", a.err, " ", a.message, ", reads ", read())
			a = i.query("select a from t where k >= 4 and k <= 6")
			is.Equal(t, `"56.791"`, same(a, 1))
			read()

			// A delete with strftime in its WHERE and RETURNING.
			a = i.query("delete from t where k >= 18 and a > strftime('%s') returning k")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 2, len(a.rows))
			is.Equal(t, 1, read(), "delete")

			// The rows of a query come over time, and keep the time of the statement.
			rows, err := i.c.Query(t.Context(), "select strftime('%s%f'), k from t")
			is.NotError(t, err)
			var texts []string
			n := 0
			for row, err := range rows.All() {
				is.NotError(t, err)
				texts = append(texts, valueText(t, row[0]))
				n++
				i.clock.set(standing.Add(time.Duration(n) * time.Hour))
			}
			is.True(t, len(texts) > 10)
			for _, text := range texts {
				is.Equal(t, texts[0], text)
			}
			i.clock.set(standing.Add(time.Second))
			read()

			// In a transaction: each statement its own time, a refused one and a failed one between.
			is.NotError(t, i.c.Begin(t.Context()))
			a = i.exec("update t set a = strftime('%f') where k = 0")
			is.Equal(t, "", a.err, a.message)
			a = i.exec("update t set a = strftime('%f', 'now', 'utc') where k = 1")
			is.Equal(t, "not supported", a.err)
			a = i.exec("update t set a = strftime(?) where k = 1", 1)
			is.Equal(t, "not supported", a.err)
			a = i.exec("update t set a = strftime('%f') where k = 1 and n / (n - n) = 1")
			is.Equal(t, evaluationError, a.err, a.message)
			inTx := read()
			a = i.exec("update t set a = strftime('%f') where k = 2")
			is.Equal(t, "", a.err, a.message)
			a = i.query("select a, k from t where k <= 2 order by k")
			is.NotError(t, i.c.Commit(t.Context()))
			t.Log("in the transaction: reads before the last update ", inTx, ", rows ", a.rows)
			is.Equal(t, fmt.Sprintf(`["\"57.789\",0" "\"56.793\",1" "\"57.%03d\",2"]`, 789+inTx), fmt.Sprintf("%q", a.rows))

			// A read-only transaction refuses the write, and the next statement has a time of its own.
			is.NotError(t, i.c.BeginReadOnly(t.Context()))
			read()
			a = i.exec("update t set a = strftime('%f') where a < strftime('%f')")
			t.Log("a write in a read-only transaction: ", a.err, " ", a.message, ", reads ", read())
			a = i.query("select strftime('%f') from t where k = 0")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 1, read())
			is.NotError(t, i.c.Rollback(t.Context()))
		})
	}
}

// TestReviewAnswers compares statements with strftime with SQLite, with both clocks at one time.
func TestReviewAnswers(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, s text, n int, r real, x blob, a text not null default '') strict, without rowid",
		"insert into t (k, s, n, r, x) values (1, '%Y', 1, 1.5, x'2559')",
		"insert into t (k, s, n, r, x) values (2, null, 2, 2.5, null)",
		"insert into t (k, s, n, r, x) values (3, '%q', 3, 3.5, x'')",
		"insert into t (k, s, n, r, x) values (4, '', 4, 4.5, x'00')",
		"insert into t (k, s, n, r, x) values (5, '%', 5, 5.5, x'ff')",
		"insert into t (k, s, n, r, x) values (6, '%%', 6, 6.5, x'ff')",
	)
	for _, at := range []time.Time{standing, time.Date(1969, 12, 31, 23, 59, 59, 999_000_000, time.UTC), time.Date(2026, 12, 3, 12, 1, 24, 375_000_000, time.UTC)} {
		d.setClock(at)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select k, strftime(s) from t", nil},
			{"select k, strftime(s) is null, strftime(s) = '', strftime(s) = s from t", nil},
			{"select k from t where strftime(s) is null", nil},
			{"select k from t where strftime(s) = '%'", nil},
			{"select k from t where strftime(s) < strftime('%Y')", nil},
			{"select strftime(?)", []any{nil}},
			{"select strftime(?)", []any{""}},
			{"select strftime(?)", []any{"%"}},
			{"select strftime(?)", []any{[]byte("%Y")}},
			{"select strftime(?)", []any{1.5}},
			{"select strftime(?, 'now')", []any{"é%Yé"}},
			{"select strftime(? || ?)", []any{"%", "Y"}},
			{"select strftime(? || ?)", []any{"%Y", nil}},
			{"select strftime('%' || s) from t", nil},
			{"select strftime(strftime('%%Y')), strftime(lower('%Y')), strftime(hex(x)) from t", nil},
			{"select strftime(lower(s) || hex(x), 'now') from t", nil},
			{"select strftime('%J'), strftime('%s'), strftime('%f')", nil},
			{"select k from t where n = strftime('%s')", nil},
			{"select k from t where s = strftime('%Y')", nil},
			{"select k from t where x = strftime('%Y')", nil},
			{"select strftime('%Y') = 2026", nil},
			{"select strftime('%Y') < x from t", nil},
			{"update t set a = strftime(s)", nil},
			{"update t set a = strftime(s) where k <> 2 and k <> 3 and k <> 5", nil},
			{"update t set n = strftime('%s')", nil},
			{"update t set s = strftime(s), a = strftime('%f') where k = 3", nil},
			{"update t set a = strftime('%Y-%m-%dT%H:%M:%fZ') where a <= strftime('%Y-%m-%dT%H:%M:%fZ') returning a", nil},
			{"insert into t (k) values (1) on conflict (k) do update set a = strftime(excluded.s || t.s) where strftime(t.s) is not null", nil},
			{"insert into t (k) values (2) on conflict (k) do update set a = strftime(t.s)", nil},
			{"select strftime('%Y', 'now') as strftime, strftime('%Y') strftime", nil},
			{"select strftime('%Y', 'now'), STRFTIME('%Y','NOW'), \"strftime\"('%d' , 'now' )", nil},
			{"select strftime('%Y', 'now' /* c */)", nil},
			{"select strftime('%Y', -- c\n 'now')", nil},
			{"select strftime('%Y', 'n''ow')", nil},
			{"select strftime('%Y', 'now', )", nil},
			{"select strftime('%Y',, 'now')", nil},
			{"select strftime(, 'now')", nil},
			{"select strftime('%Y' 'now')", nil},
			{"select strftime('%Y', 'now'))", nil},
			{"select strftime('%Y', now)", nil},
			{"select strftime('%Y', \"now\")", nil},
			{"select strftime('%Y', `now`)", nil},
			{"select strftime('%Y', [now])", nil},
			{"select strftime('%Y', x'6e6f77')", nil},
			{"select strftime('%Y', ?)", []any{"now"}},
			{"select strftime('%Y', +'now')", nil},
			{"select strftime('%Y', 'now' collate nocase)", nil},
			{"select strftime('%Y', 'now' || '')", nil},
			{"select strftime(*)", nil},
			{"select strftime(distinct '%Y', 'now')", nil},
			{"select strftime('%Y') filter (where 1)", nil},
			{"select strftime('%Y') over ()", nil},
			{"select strftime('%Y' order by 1)", nil},
			{"select strftime", nil},
			{"select strftime from t", nil},
			{"select strftime.x from t", nil},
			{"select main.strftime('%Y')", nil},
			{"select strftime('%Y')('x')", nil},
			{"select current_timestamp, current_date, current_time", nil},
			{"select date(), time(), datetime(), julianday(), unixepoch(), timediff('now','now')", nil},
			{"select strftime('%Y', 'now', 'subsec'), strftime('%s', 'subsec')", nil},
			{"select -strftime('%Y')", nil},
			{"select strftime('%Y') + 1", nil},
			{"select strftime('%Y') collate nocase", nil},
			{"select cast(strftime('%Y') as int)", nil},
			{"select k from t order by strftime(s)", nil},
			{"select k from t where k = 1 limit strftime('%d')", nil},
		} {
			got := d.run(c.src, c.args...)
			if strings.Contains(got.got.err, "internal") {
				t.Errorf("%v: %v %v", c.src, got.got.err, got.got.message)
			}
			t.Logf("%-70q %v -> s4ql: %.150v", c.src, c.args, got.got.String()+" "+got.got.message)
		}
		d.same()
	}
}
```

### `zz_review_test.go`

```go
package s4ql_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql"
)

func TestReviewDriver(t *testing.T) {
	start := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	ms := time.Millisecond
	w := newWorld(t)
	h := &clockHost{Free: w.host}
	h.set(start)
	db, err := s4ql.OpenStore(t.Context(), h, w.client(), w.options("a"), coreOptions())
	is.NotError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t (id text primary key, a text not null default '', n int not null default 0) strict, without rowid")
	for i := range 30 {
		exec(t, db, fmt.Sprintf("insert into t (id) values ('m_%02d')", i))
	}

	// A text parameter with a NUL byte, which SQLite would cut the format at.
	_, err = db.QueryContext(t.Context(), "select strftime(?)", "%Y\x00%d")
	t.Log("a format with a NUL byte: ", err)
	is.True(t, err != nil)
	_, err = db.QueryContext(t.Context(), "select strftime(?)", "%Y\xff%d")
	t.Log("a format that is not UTF-8: ", err)
	is.True(t, err != nil)

	// A prepared statement whose first run fails for the range, and whose second does not.
	p, err := db.PrepareContext(t.Context(), "select strftime(?), strftime('%f', 'now')")
	is.NotError(t, err)
	h.set(time.Date(-4714, 1, 1, 0, 0, 0, 0, time.UTC))
	var a, b string
	err = p.QueryRowContext(t.Context(), "%Y").Scan(&a, &b)
	is.Error(t, s4ql.ErrEvaluation, err)
	h.set(start.Add(-5 * ms))
	is.NotError(t, p.QueryRowContext(t.Context(), "%Y").Scan(&a, &b))
	is.Equal(t, "2026 59.995", a+" "+b)
	h.set(start.Add(-6 * ms))
	is.NotError(t, p.QueryRowContext(t.Context(), "%H").Scan(&a, &b))
	is.Equal(t, "11 59.994", a+" "+b)
	is.NotError(t, p.Close())

	// The rows of a query, read while the clock moves.
	h.set(start.Add(-7 * ms))
	rows, err := db.QueryContext(t.Context(), "select strftime('%f'), id from t")
	is.NotError(t, err)
	n := 0
	for rows.Next() {
		var f, id string
		is.NotError(t, rows.Scan(&f, &id))
		is.Equal(t, "59.993", f)
		n++
		h.set(start.Add(time.Duration(-100-n) * ms))
	}
	is.NotError(t, rows.Err())
	is.NotError(t, rows.Close())
	is.Equal(t, 30, n)

	// A text of several statements: each its own time. The clock goes back by 1 ms at each read.
	back := &backHost{clockHost: h, at: start.Add(-time.Second)}
	db2, err := s4ql.OpenStore(t.Context(), back, w.client(), w.options("b"), coreOptions())
	is.NotError(t, err)
	t.Cleanup(func() { _ = db2.Close() })
	is.NotError(t, db.Close())
	h.set(start.Add(-2 * time.Second))
	is.NotError(t, db2.PingContext(t.Context()))
	_, err = db2.ExecContext(t.Context(), "update t set a = strftime('%f') where id = 'm_00'; update t set a = strftime('%f') where id = 'm_01'; update t set a = strftime('%f') || strftime('%f') where id >= 'm_02'")
	is.NotError(t, err)
	got := rowsText(t, db2, "select id, a from t where id <= 'm_03' order by id")
	t.Log(got)
	var a0, a1, a2, a3 string
	is.NotError(t, db2.QueryRowContext(t.Context(), "select a from t where id = 'm_00'").Scan(&a0))
	is.NotError(t, db2.QueryRowContext(t.Context(), "select a from t where id = 'm_01'").Scan(&a1))
	is.NotError(t, db2.QueryRowContext(t.Context(), "select a from t where id = 'm_02'").Scan(&a2))
	is.NotError(t, db2.QueryRowContext(t.Context(), "select a from t where id = 'm_03'").Scan(&a3))
	is.True(t, a0 != a1 && a1 != a2[:6] && a0 != a2[:6], got)
	is.Equal(t, a2[:6], a2[6:])
	is.Equal(t, a2, a3)
}

// backHost is a host whose wall clock goes back by a millisecond at each read.
type backHost struct {
	*clockHost
	mu sync.Mutex
	at time.Time
}

func (h *backHost) Wall() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.at = h.at.Add(-time.Millisecond)
	return h.at
}
```

