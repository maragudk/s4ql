package expr_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/clockvfs"
)

// specifiers of strftime in SQLite 3.54.1, as strftimeFunc in internal/sqlite/c/sqlite3.c has them.
const specifiers = "dfFGgHkIljJmMpPRsSTuwUVWYe%"

// everySpecifier is a format with every specifier, each between two bytes that are no specifier.
var everySpecifier = func() string {
	var b strings.Builder
	for _, c := range specifiers {
		fmt.Fprintf(&b, "<%%%c>", c)
	}
	return b.String()
}()

// clockOracle gives SQLite's strftime at an instant, which it passes as a Julian day number, a real,
// and, on a connection through a VFS whose clock it sets, as 'now'.
type clockOracle struct {
	t        testing.TB
	explicit *sqlite.Stmt
	vfs      *clockvfs.VFS
	now      *sqlite.Stmt
	conn     *sqlite.Conn
}

func newClockOracle(t testing.TB) *clockOracle {
	t.Helper()
	vfs, err := clockvfs.New(time.Time{})
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, vfs.Close()) })
	conn, err := sqlite.OpenVFS(":memory:", vfs.Name())
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, conn.Close()) })
	explicit, err := conn.Prepare("select strftime(?1, ?2)")
	is.NotError(t, err)
	t.Cleanup(func() { _ = explicit.Finalize() })
	now, err := conn.Prepare("select strftime(?1, 'now')")
	is.NotError(t, err)
	t.Cleanup(func() { _ = now.Finalize() })
	return &clockOracle{t: t, explicit: explicit, vfs: vfs, now: now, conn: conn}
}

// answer of SQLite: the text, or "NULL", or the message of its error.
func answer(t testing.TB, s *sqlite.Stmt) string {
	t.Helper()
	ok, err := s.Step()
	// Reset gives the error of the step again, which the answer holds.
	defer func() { _ = s.Reset() }()
	if err != nil {
		return err.Error()
	}
	is.True(t, ok)
	if s.ColumnType(0) == sqlite.TypeNull {
		return "NULL"
	}
	return s.ColumnText(0)
}

// at gives SQLite's strftime of the format at the instant jd, a Julian day number times 86,400,000.
func (o *clockOracle) at(format string, jd int64) string {
	o.t.Helper()
	is.NotError(o.t, o.explicit.BindText(1, format))
	is.NotError(o.t, o.explicit.BindDouble(2, float64(jd)/86400000))
	return answer(o.t, o.explicit)
}

// nowAt gives SQLite's strftime of the format, with 'now' at the time t of the clock.
func (o *clockOracle) nowAt(format string, t time.Time) string {
	o.t.Helper()
	o.vfs.Set(t)
	is.NotError(o.t, o.now.BindText(1, format))
	return answer(o.t, o.now)
}

// strftimeOf the format at t, as s4ql gives it: the text, "NULL", or the message of the error.
func strftimeOf(t testing.TB, format string, at time.Time, limit int) string {
	t.Helper()
	e, _, err := parse("strftime(?, 'now')")
	is.NotError(t, err)
	x, err := expr.Check(e, resolve)
	is.NotError(t, err)
	b, err := x.Bind([]*s4qlpb.Value{text(format)}, limit, clockAt(at))
	is.NotError(t, err)
	is.Equal(t, expr.TypeText, b.Type())
	v, err := b.Eval(nil)
	switch {
	case err != nil:
		return err.Error()
	case v.Null():
		return "NULL"
	}
	text, _ := v.Text()
	return text
}

// clockAt gives a clock that stands at t.
func clockAt(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

// julian of the instant t, as SQLite reads it from the clock.
func julian(t time.Time) int64 {
	return clockvfs.JulianMillis(t)
}

// instant of the Julian day number jd times 86,400,000.
func instant(jd int64) time.Time {
	return time.UnixMilli(jd - julian(time.Unix(0, 0))).UTC()
}

func TestBound_Eval_strftime(t *testing.T) {
	ms := time.Millisecond
	instants := []time.Time{
		time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(1969, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC),
		time.Date(2000, 2, 29, 0, 0, 0, 1_000_000, time.UTC),
		time.Date(1900, 2, 28, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(2100, 3, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		// The first week of a year: Thursday 2020-12-31 is in week 53 of 2020, and so are Friday
		// 2021-01-01 to Sunday 2021-01-03; Monday 2021-01-04 starts week 1; Monday 2024-12-30 is in
		// week 1 of 2025; 2008-12-29 in week 1 of 2009; 2010-01-03 in week 53 of 2009.
		time.Date(2020, 12, 31, 12, 0, 0, 0, time.UTC),
		time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2021, 1, 3, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(2021, 1, 4, 0, 0, 0, 0, time.UTC),
		time.Date(2024, 12, 30, 0, 0, 0, 0, time.UTC),
		time.Date(2008, 12, 29, 6, 0, 0, 0, time.UTC),
		time.Date(2010, 1, 3, 18, 0, 0, 0, time.UTC),
		time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(-1, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(9999, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC),
		// The first instant that SQLite takes, and one where %J is no longer in the form of %e.
		instant(1),
		instant(8_640_000),
		instant(8_640_001),
		// Milliseconds whose seconds have no exact double, and the hours that %I, %l, and %p turn.
		time.Date(2026, 6, 1, 0, 0, 1, 5_000_000, time.UTC),
		time.Date(2026, 6, 1, 0, 30, 0, 15_000_000, time.UTC),
		time.Date(2026, 6, 1, 11, 59, 0, 335_000_000, time.UTC),
		time.Date(2026, 6, 1, 12, 0, 59, 999_000_000, time.UTC),
		time.Date(2026, 6, 1, 13, 1, 2, 3_000_000, time.UTC),
		time.Date(2026, 6, 1, 23, 0, 0, 1_000_000, time.UTC),
		// The time is read to the millisecond, rounded down, also before 1970.
		time.Date(2026, 6, 1, 0, 0, 0, 999_999, time.UTC),
		time.Date(1969, 6, 1, 0, 0, 0, 1_999_999, time.UTC),
		time.Date(2026, 6, 1, 1, 0, 0, 0, time.FixedZone("CET", 3600)),
	}
	formats := []string{
		"%Y-%m-%dT%H:%M:%fZ", everySpecifier, "", "no specifier", "100%%", "%%%Y%%", "é%dé", "%F %T",
		"%Y%m%d%H%M%S", "%J", "%s", "%G-W%V-%u", "%g %U %W %w %j", "%e|%k|%l|%I|%p|%P|%R",
	}
	for _, c := range specifiers {
		formats = append(formats, "%"+string(c))
	}

	t.Run("should give SQLite's text for every specifier and format at each instant", func(t *testing.T) {
		o := newClockOracle(t)
		for _, at := range instants {
			for _, format := range formats {
				want := o.nowAt(format, at)
				is.Equal(t, want, o.at(format, julian(at)), fmt.Sprint("SQLite's 'now' and the instant passed as a real, ", at, " ", format))
				is.Equal(t, want, strftimeOf(t, format, at, 1_000_000_000), fmt.Sprint(at, " ", format))
			}
		}
	})

	t.Run("should give NULL for a % before a byte that is no specifier, or at the end, as SQLite does", func(t *testing.T) {
		o := newClockOracle(t)
		at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		for _, format := range []string{"%", "%Y%", "%q", "%E", "%Ex", "%y", "%c", "% ", "%é", "%Z", "%" + strings.Repeat("Y", 100) + "%", strings.Repeat("%J", 100) + "%n"} {
			is.Equal(t, "NULL", o.nowAt(format, at), format)
			is.Equal(t, "NULL", strftimeOf(t, format, at, 1_000_000_000), format)
		}
	})

	t.Run("should give SQLite's text for each specifier at every millisecond of a minute and every hour of a day", func(t *testing.T) {
		o := newClockOracle(t)
		start := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		for i := range 60_000 {
			at := start.Add(time.Duration(i) * ms)
			is.Equal(t, o.at("%f %S %s %J", julian(at)), strftimeOf(t, "%f %S %s %J", at, 1_000_000_000), fmt.Sprint(at))
		}
		for i := range 24 * 60 {
			at := start.Add(time.Duration(i)*time.Minute + 59_999*ms)
			is.Equal(t, o.at("%H %k %I %l %p %P %M %R %T", julian(at)), strftimeOf(t, "%H %k %I %l %p %P %M %R %T", at, 1_000_000_000), fmt.Sprint(at))
		}
	})

	t.Run("should give SQLite's text for the days at the edges of every year that SQLite takes", func(t *testing.T) {
		o := newClockOracle(t)
		format := "%Y %F %G %g %V %U %W %j %u %w %d %e %m"
		for year := -4712; year <= 9999; year++ {
			for day := -3; day <= 4; day++ {
				at := time.Date(year, 1, day, 23, 59, 59, 999_000_000, time.UTC)
				if year == 9999 && day > 0 {
					at = time.Date(year, 12, 27+day, 0, 0, 0, 0, time.UTC)
				}
				is.Equal(t, o.at(format, julian(at)), strftimeOf(t, format, at, 1_000_000_000), fmt.Sprint(at))
			}
		}
	})

	t.Run("should give SQLite's text at instants drawn over the whole range", func(t *testing.T) {
		o := newClockOracle(t)
		r := rand.New(rand.NewPCG(1, 2))
		for range 100_000 {
			jd := 1 + r.Int64N(464269060799999)
			is.Equal(t, o.at(everySpecifier, jd), strftimeOf(t, everySpecifier, instant(jd), 1_000_000_000), fmt.Sprint(jd))
		}
	})

	t.Run("should fail with the error of the range outside the instants that SQLite takes, where SQLite gives NULL for 'now'", func(t *testing.T) {
		o := newClockOracle(t)
		for _, at := range []time.Time{instant(0), instant(-1), instant(464269060800000), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-5000, 1, 1, 0, 0, 0, 0, time.UTC)} {
			is.Equal(t, "NULL", o.nowAt("%Y", at), fmt.Sprint(at))
			is.Equal(t, "s4ql: time outside the range of the date and time functions in strftime (at offset 17)", strftimeOf(t, "%Y", at, 1_000_000_000), fmt.Sprint(at))
		}
		e, _, err := parse("strftime(?)")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		b, err := x.Bind([]*s4qlpb.Value{text("%Y")}, 1000, clockAt(instant(0)))
		is.NotError(t, err)
		_, err = b.Eval(nil)
		is.True(t, errors.Is(err, expr.ErrTimeRange))
		is.True(t, errors.Is(err, expr.ErrEvaluation))
		b, err = x.Bind([]*s4qlpb.Value{null()}, 1000, clockAt(instant(0)))
		is.NotError(t, err)
		v, err := b.Eval(nil)
		is.NotError(t, err)
		is.True(t, v.Null(), "a format that is NULL gives NULL before the time is looked at")
	})

	t.Run("should give NULL for a format that is NULL, from an argument or a column", func(t *testing.T) {
		at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		for src, typ := range map[string]expr.Type{
			"strftime(?)": expr.TypeNull, "strftime(?, 'now')": expr.TypeNull, "strftime(? || 'x')": expr.TypeNull,
			// A column of type TEXT may be NULL, where an argument that is NULL always is.
			"strftime(s, 'now')": expr.TypeText, "strftime('x' || s)": expr.TypeText, "lower(strftime(s))": expr.TypeText,
		} {
			e, _, err := parse(src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			b, err := x.Bind([]*s4qlpb.Value{null()}, 1000, clockAt(at))
			is.NotError(t, err)
			is.Equal(t, typ, b.Type(), src)
			v, err := b.Eval(textRow(null(), null(), null(), null()))
			is.NotError(t, err)
			is.True(t, v.Null(), src)
		}
	})

	t.Run("should fail with string or blob too big where SQLite does, and for a text as long as the limit, where SQLite may", func(t *testing.T) {
		o := newClockOracle(t)
		at := time.Date(2026, 12, 3, 1, 2, 3, 4_000_000, time.UTC)
		for _, limit := range []int{30, 100, 1000} {
			is.NotError(t, o.conn.SetLengthLimit(limit))
			for _, n := range []int{limit - 2, limit - 1, limit, limit + 1, limit + 9} {
				// Each %F is 10 bytes, and the rest is padding, so that the text has n bytes.
				format := strings.Repeat("%F", n/10) + strings.Repeat("x", n%10)
				want := o.nowAt(format, at)
				got := strftimeOf(t, format, at, limit)
				switch {
				case n < limit:
					is.Equal(t, n, len(want), format)
					is.Equal(t, want, got, format)
					continue
				case n == limit:
					// SQLite's buffer fails where it must grow past the limit for the byte after the
					// text; its allocator may have given it room for that byte already, as it does on
					// macOS, so SQLite gives the text or the error.
					is.True(t, want == "sqlite: string or blob too big (code 18)" || len(want) == n, format)
				default:
					is.Equal(t, "sqlite: string or blob too big (code 18)", want, format)
				}
				is.Equal(t, "s4ql: text or blob longer than the length limit in strftime (at offset 17)", got, format)
			}
			// A specifier that SQLite does not know gives NULL, also after a text that is too long.
			format := strings.Repeat("%F", limit/10+1) + "%q"
			is.Equal(t, "NULL", o.nowAt(format, at), format)
			is.Equal(t, "NULL", strftimeOf(t, format, at, limit), format)
		}
	})

	t.Run("should refuse a format of a type other than text, from a column or an argument, where SQLite writes it as text, before it reads the clock", func(t *testing.T) {
		unread := func() time.Time {
			t.Error("the clock is read")
			return time.Time{}
		}
		for _, c := range []struct {
			src  string
			args []*s4qlpb.Value
			want string
		}{
			{"strftime(a)", nil, "s4ql: not supported: column of type INT in a call of strftime (at offset 26)"},
			{"strftime(c, 'now')", nil, "s4ql: not supported: column of type REAL in a call of strftime (at offset 26)"},
			{"strftime(x)", nil, "s4ql: not supported: column of type BLOB in a call of strftime (at offset 26)"},
			{"strftime(?)", []*s4qlpb.Value{integer(1)}, "s4ql: not supported: argument 1 in a call of strftime, which is an integer (at offset 26)"},
			{"strftime(?, 'now')", []*s4qlpb.Value{float(1.5)}, "s4ql: not supported: argument 1 in a call of strftime, which is a real (at offset 26)"},
			{"strftime(s || ?)", []*s4qlpb.Value{blob([]byte("%Y"))}, "s4ql: not supported: argument 1 in a concatenation, which is a blob (at offset 31)"},
		} {
			e, _, err := parse(c.src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			if err == nil {
				_, err = x.Bind(c.args, 1000, unread)
			}
			is.True(t, err != nil, c.src)
			is.Equal(t, c.want, err.Error(), c.src)
		}
	})

	t.Run("should read the clock once in Bind for an expression with strftime, and never for one without", func(t *testing.T) {
		for src, want := range map[string]int{"strftime(s) || strftime(?, 'now') || lower(strftime(t))": 1, "lower(s) || ?": 0} {
			e, _, err := parse(src)
			is.NotError(t, err)
			x, err := expr.Check(e, resolve)
			is.NotError(t, err)
			reads := 0
			b, err := x.Bind([]*s4qlpb.Value{text("%f")}, 1000, func() time.Time {
				reads++
				return time.Date(2026, 12, 3, 0, 0, 1, 2_000_000, time.UTC)
			})
			is.NotError(t, err)
			for range 3 {
				_, err := b.Eval(textRow(text("%S"), null(), text("%f"), null()))
				is.NotError(t, err)
			}
			is.Equal(t, want, reads, src)
		}
		e, _, err := parse("strftime(s)")
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		_, err = x.Bind(nil, 1000, nil)
		is.True(t, errors.Is(err, expr.ErrInternal), fmt.Sprint(err))
	})
}
