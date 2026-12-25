package expr_test

import (
	"errors"
	"fmt"
	"math"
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

// clockOracle gives SQLite's strftime at an instant, which it passes as a Julian day number, a real,
// and, on a connection through a VFS whose clock it sets, as 'now'.
type clockOracle struct {
	t        testing.TB
	explicit *sqlite.Stmt
	vfs      *clockvfs.VFS
	now      *sqlite.Stmt
	conn     *sqlite.Conn
	// texts holds the texts of [clockOracle.specifiers], by instant.
	texts map[time.Time]map[byte]string
}

func newClockOracle(t testing.TB) *clockOracle {
	t.Helper()
	vfs, err := clockvfs.New(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sqlite.OpenVFS(":memory:", vfs.Name())
	if err != nil {
		if closeErr := vfs.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close connection: %v", err)
			return
		}
		if err := vfs.Close(); err != nil {
			t.Errorf("close VFS: %v", err)
		}
	})
	explicit, err := conn.Prepare("select strftime(?1, ?2)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = explicit.Finalize() })
	now, err := conn.Prepare("select strftime(?1, 'now')")
	if err != nil {
		t.Fatal(err)
	}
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
	b, err := x.Bind([]*s4qlpb.Value{text(format)}, limit, expr.Env{Now: clockAt(at)})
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

// specifiers gives SQLite's text of each specifier alone at t, under no length limit, or "" for a
// byte that is no specifier. It asks SQLite once for each instant.
func (o *clockOracle) specifiers(t time.Time) func(c byte) string {
	o.t.Helper()
	if o.texts == nil {
		o.texts = map[time.Time]map[byte]string{}
	}
	texts, ok := o.texts[t]
	if !ok {
		texts = map[byte]string{}
		for c := range 256 {
			if text := o.nowAt("%"+string([]byte{byte(c)}), t); text != "NULL" && c != 0 {
				texts[byte(c)] = text
			}
		}
		o.texts[t] = texts
	}
	return func(c byte) string { return texts[c] }
}

// sqliteBuffer is a model of SQLite's buffer of the text of strftime, a sqlite3_str of
// sqlite3_str_new, whose largest allocation is the length limit: of sqlite3StrAccumEnlarge, which
// asks for room for the bytes to append, a NUL, and once it can also for the bytes it holds, and
// fails where that is more than the limit, and of sqlite3_str_append, which enlarges the buffer where
// it cannot hold the bytes and a NUL. The pinned build of SQLite allocates through its own wrapper
// of malloc, which rounds each request up to a multiple of 8 bytes and keeps that size, and not the
// size of the system's allocator; round has the buffer do so.
type sqliteBuffer struct {
	limit  int
	round  bool
	n      int
	size   int
	failed bool
}

// enlarge the buffer for n bytes more, or fail it.
func (b *sqliteBuffer) enlarge(n int) bool {
	if b.failed {
		return false
	}
	size := b.n + n + 1
	if size+b.n <= b.limit {
		size += b.n
	}
	if size > b.limit {
		b.failed, b.n, b.size = true, 0, 0
		return false
	}
	if b.round {
		size = (size + 7) / 8 * 8
	}
	b.size = size
	return true
}

// append n bytes.
func (b *sqliteBuffer) append(n int) {
	if b.n+n >= b.size && !b.enlarge(n) {
		return
	}
	b.n += n
}

// float appends a number of n bytes as SQLite's printf writes a real into the buffer, for which it
// asks first for reserve bytes of room.
func (b *sqliteBuffer) float(reserve, n int) {
	if b.n+reserve >= b.size && !b.enlarge(reserve) {
		return
	}
	b.n += n
}

// tooBig reports whether SQLite gives `string or blob too big` for the text of the buffer: where it
// failed, or holds more than the limit, which the result refuses.
func (b *sqliteBuffer) tooBig() bool {
	return b.failed || b.n > b.limit
}

// strftimeModel is the outcome of a model of SQLite's strftime of a format under a length limit.
type strftimeModel struct {
	// text of the format, as SQLite writes it without a limit, and null where SQLite gives NULL.
	text string
	null bool
	// strict reports whether the buffer fails with an allocator that gives no more than it is asked
	// for, and rounded whether it fails with SQLite's, which rounds up to 8 bytes.
	strict, rounded bool
}

// answer of the model, as [answer] and [strftimeOf] give it, with the buffer failed or not, and the
// message of its error.
func (m strftimeModel) answer(failed bool, message string) string {
	switch {
	case m.null:
		return "NULL"
	case failed:
		return message
	}
	return m.text
}

// modelStrftime of the format under the limit, as strftimeFunc of SQLite writes it into its buffer:
// the bytes between two specifiers, or after the last, in one append, and each specifier as
// sqlite3_str_appendf writes it, from its text alone, which spec gives. A number of "%02d" is one
// append; one of "%2d", for %e, %k, and %l, a space and a digit, or two digits; a year
// before 0, for %Y, %G, and %F, a - and its digits; %F, %R, and %T a number and a separator in turn; %f a real of "%06.3f", for which printf asks for room for 19 bytes
// below 10 seconds and 20 from 10; and %J a real of "%.16g", for which it asks for 25, and for a
// number from 10^-4 to 1, which it writes as %f with zeros after the point, 26 to 29.
func modelStrftime(format string, limit int, spec func(byte) string) strftimeModel {
	strict, rounded := &sqliteBuffer{limit: limit}, &sqliteBuffer{limit: limit, round: true}
	pieces := func(f func(b *sqliteBuffer)) {
		f(strict)
		f(rounded)
	}
	appendAll := func(ns ...int) {
		for _, n := range ns {
			pieces(func(b *sqliteBuffer) { b.append(n) })
		}
	}
	appendYear := func(year string) {
		if digits, ok := strings.CutPrefix(year, "-"); ok {
			appendAll(1, len(digits))
			return
		}
		appendAll(len(year))
	}
	var text strings.Builder
	j := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		if j < i {
			appendAll(i - j)
			text.WriteString(format[j:i])
		}
		i++
		j = i + 1
		if i == len(format) {
			return strftimeModel{null: true}
		}
		c := format[i]
		s := spec(c)
		if s == "" {
			return strftimeModel{null: true}
		}
		text.WriteString(s)
		switch c {
		case 'e', 'k', 'l':
			if s[0] == ' ' {
				appendAll(1, 1)
			} else {
				appendAll(2)
			}
		case 'F':
			appendYear(s[:len(s)-6])
			appendAll(1, 2, 1, 2)
		case 'Y', 'G':
			appendYear(s)
		case 'R':
			appendAll(2, 1, 2)
		case 'T':
			appendAll(2, 1, 2, 1, 2)
		case 'f':
			reserve := 19
			if s >= "10" {
				reserve = 20
			}
			pieces(func(b *sqliteBuffer) { b.float(reserve, len(s)) })
		case 'J':
			reserve := 25
			if rest, ok := strings.CutPrefix(s, "0."); ok && !strings.Contains(s, "e") {
				reserve += len(rest) - len(strings.TrimLeft(rest, "0")) + 1
			}
			pieces(func(b *sqliteBuffer) { b.float(reserve, len(s)) })
		default:
			appendAll(len(s))
		}
	}
	if j < len(format) {
		appendAll(len(format) - j)
		text.WriteString(format[j:])
	}
	return strftimeModel{text: text.String(), strict: strict.tooBig(), rounded: rounded.tooBig()}
}

// randomFormat of pieces at random, at most about limit bytes long: specifiers, two of them as
// often as the others, %f and %J, bytes that are no specifier, %%, and now and then a % before a
// byte that is no specifier, or at the end.
func randomFormat(r *rand.Rand, limit int) string {
	const specifiers = "dfFGgHkIljJmMpPRsSTuwUVWYe%fJ"
	literals := []string{"a", "Z", " ", "-", ":", "T", "0", "é", "日本", "😀", "\xff", "'", "\n", strings.Repeat("x", 1+r.IntN(40))}
	var b strings.Builder
	n := r.IntN(30)
	for range n {
		switch k := r.IntN(100); {
		case k < 55:
			b.WriteByte('%')
			b.WriteByte(specifiers[r.IntN(len(specifiers))])
		case k < 98:
			b.WriteString(literals[r.IntN(len(literals))])
		default:
			b.WriteByte('%')
			b.WriteString([]string{"q", "E", "y", "c", " ", "é", ""}[r.IntN(7)])
		}
		if b.Len() > limit {
			break
		}
	}
	return b.String()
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
	// The specifiers of strftime in SQLite 3.55.0, as strftimeFunc in internal/sqlite/c/sqlite3.c has
	// them, and a format with every one, each between two bytes that are no specifier.
	const specifiers = "dfFGgHkIljJmMpPRsSTuwUVWYe%"
	var b strings.Builder
	for _, c := range specifiers {
		fmt.Fprintf(&b, "<%%%c>", c)
	}
	everySpecifier := b.String()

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
		// Instants far outside the range whose milliseconds since the Unix epoch wrap int64 back
		// into [1, 464269060799999], and boundary instants next to the edges.
		for _, at := range []time.Time{
			instant(0),
			time.Unix(-210_866_760_000, 999_999).UTC(),
			time.Unix(-210_866_760_001, 999_999_999).UTC(),
			time.Unix(253_402_300_800, 0).UTC(),
			time.Date(584_556_020, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(-584_552_080, 1, 1, 0, 0, 0, 0, time.UTC),
		} {
			b, err := x.Bind([]*s4qlpb.Value{text("%Y")}, 1000, expr.Env{Now: clockAt(at)})
			is.NotError(t, err, fmt.Sprint(at))
			_, err = b.Eval(nil)
			is.True(t, errors.Is(err, expr.ErrTimeRange), fmt.Sprint(at))
			is.True(t, errors.Is(err, expr.ErrEvaluation), fmt.Sprint(at))
		}
		b, err := x.Bind([]*s4qlpb.Value{null()}, 1000, expr.Env{Now: clockAt(instant(0))})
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
			b, err := x.Bind([]*s4qlpb.Value{null()}, 1000, expr.Env{Now: clockAt(at)})
			is.NotError(t, err)
			is.Equal(t, typ, b.Type(), src)
			v, err := b.Eval(textRow(null(), null(), null(), null()))
			is.NotError(t, err)
			is.True(t, v.Null(), src)
		}
	})

	t.Run("should give SQLite's %J at the instants whose 17th digit is a 5 that ends it, which SQLite rounds up", func(t *testing.T) {
		o := newClockOracle(t)
		r := rand.New(rand.NewPCG(3, 4))
		// Every 84.375 seconds the Julian day number is a multiple of 1/1024, whose digits end in 5 at
		// the 17th from 1,000,000 days on: 1024 of a day of 2026, those after Julian day 1,000,000, and
		// 30,000 drawn over the whole range.
		const tie = 84375
		var jds []int64
		day := julian(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)) / tie
		for k := range int64(1024) {
			jds = append(jds, (day+k)*tie)
		}
		for k := range int64(1024) {
			jds = append(jds, 1_000_000*86_400_000+(k-512)*tie)
		}
		for range 30_000 {
			jds = append(jds, tie*(1+r.Int64N(464269060799999/tie)))
		}
		ties := 0
		for _, jd := range jds {
			want := o.nowAt("%J", instant(jd))
			is.Equal(t, want, strftimeOf(t, "%J", instant(jd), 1_000_000_000), fmt.Sprint(jd))
			if len(strings.ReplaceAll(want, ".", "")) == 16 && jd%tie == 0 && jd > 1_000_000*86_400_000 {
				ties++
			}
		}
		is.True(t, ties > 10_000, fmt.Sprint(ties, " ties"))
		// And the Julian day numbers below 1, whose digits begin after zeros, and below 10^-4, which
		// SQLite writes as %e.
		for jd := int64(1); jd < 200_000; jd++ {
			is.Equal(t, o.nowAt("%J", instant(jd)), strftimeOf(t, "%J", instant(jd), 1_000_000_000), fmt.Sprint(jd))
		}
	})

	t.Run("should fail with string or blob too big where SQLite does, which reserves room at %f and %J, and where its allocator alone gives the text", func(t *testing.T) {
		o := newClockOracle(t)
		r := rand.New(rand.NewPCG(5, 6))
		const tooBig = "sqlite: string or blob too big (code 18)"
		tally := map[string]int{}
		check := func(format string, at time.Time, limit int) {
			t.Helper()
			if len(format) > limit {
				// SQLite refuses to bind it.
				return
			}
			m := modelStrftime(format, limit, o.specifiers(at))
			is.NotError(t, o.conn.SetLengthLimit(limit))
			want := o.nowAt(format, at)
			is.NotError(t, o.conn.SetLengthLimit(1_000_000_000))
			got := strftimeOf(t, format, at, limit)
			is.Equal(t, want, m.answer(m.rounded, tooBig), fmt.Sprint("the model of SQLite's buffer and SQLite, at the limit ", limit, " and ", at, ": ", format))
			is.Equal(t, m.answer(m.strict, "s4ql: text or blob longer than the length limit in strftime (at offset 17)"), got, fmt.Sprint("the model of the buffer without the rounding and s4ql, at the limit ", limit, " and ", at, ": ", format))
			switch {
			case m.null:
				tally["NULL"]++
			case m.strict && !m.rounded:
				tally["s4ql fails where SQLite's allocator gives room"]++
			case m.strict && len(m.text) < limit:
				tally["both fail for the room of %f or %J"]++
			case m.strict:
				tally["both fail"]++
			default:
				tally["both give the text"]++
			}
		}
		// Seconds below 10 and from 10, for the room of %f; and Julian day numbers that SQLite writes
		// with 7 digits before the point, with one, as 0.0001, and as 9.99e-05, for the room of %J.
		instants := []time.Time{
			time.Date(2026, 12, 3, 1, 2, 3, 4_000_000, time.UTC),
			time.Date(2026, 12, 3, 1, 2, 13, 4_000_000, time.UTC),
			instant(1), instant(86_399_999), instant(8_639), instant(8_640), instant(864_000),
		}
		limits := []int{30, 37, 64, 100, 1003}
		draws := 50_000
		if testing.Short() {
			instants, limits, draws = instants[:4], limits[:3], 5_000
		}
		// Every specifier, an unknown specifier, and a trailing %, after a text of each length that
		// puts its end, or the room of %f and %J, at every distance from the limit that matters, also
		// past it, and before such a text.
		specs := make([]string, 0, len(specifiers)+2)
		for _, c := range specifiers + "q" {
			specs = append(specs, "%"+string(c))
		}
		specs = append(specs, "%")
		for _, limit := range limits {
			for _, at := range instants {
				for _, spec := range specs {
					for n := max(0, limit-45); n <= limit+1; n++ {
						check(strings.Repeat("x", n)+spec, at, limit)
						// %F writes 10 bytes, so that the text before spec has n bytes.
						check(strings.Repeat("%F", n/10)+strings.Repeat("x", n%10)+spec, at, limit)
						check(spec+strings.Repeat("x", n), at, limit)
						check(spec+strings.Repeat("%F", n/10)+strings.Repeat("x", n%10), at, limit)
					}
				}
			}
		}
		// After an over-limit prefix, or after a %f or %J whose reserve exceeds the limit, a trailing %
		// or unknown specifier still gives NULL, while valid specifiers give ErrTooLong.
		for _, prefix := range []string{strings.Repeat("%F", 4), strings.Repeat("x", 12) + "%f", strings.Repeat("x", 12) + "%J"} {
			for _, suffix := range []string{"%", "%%%", "%q", "%n", "%Y", "%%", "%Y%f%J"} {
				check(prefix+suffix, instants[0], 30)
			}
		}
		for c := 1; c < 256; c++ {
			check(strings.Repeat("%F", 4)+"%"+string([]byte{byte(c)}), instants[0], 30)
		}
		// Formats of pieces drawn at random under limits drawn at random, at 200 instants drawn over the
		// whole range.
		for range 200 {
			instants = append(instants, instant(1+r.Int64N(464269060799999)))
		}
		for range draws {
			limit := 30 + r.IntN(300)
			format := randomFormat(r, limit)
			for len(format) > limit {
				format = randomFormat(r, limit)
			}
			check(format, instants[r.IntN(len(instants))], limit)
		}
		t.Log(tally)
		for _, kind := range []string{"s4ql fails where SQLite's allocator gives room", "both fail for the room of %f or %J", "both fail", "both give the text", "NULL"} {
			is.True(t, tally[kind] > 100, kind)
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
				_, err = x.Bind(c.args, 1000, expr.Env{Now: unread})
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
			b, err := x.Bind([]*s4qlpb.Value{text("%f")}, 1000, expr.Env{Now: func() time.Time {
				reads++
				return time.Date(2026, 12, 3, 0, 0, 1, 2_000_000, time.UTC)
			}})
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
		_, err = x.Bind(nil, 1000, expr.Env{})
		is.True(t, errors.Is(err, expr.ErrInternal), fmt.Sprint(err))
	})
}

func TestBound_Eval_current(t *testing.T) {
	const last = 464269060799999

	// valueAt gives what s4ql gives for the form of the program x at the time at, as SQLite prints it, or
	// the message of its error.
	valueAt := func(t *testing.T, x *expr.Program, at time.Time) string {
		t.Helper()
		b, err := x.Bind(nil, 1_000_000_000, expr.Env{Now: clockAt(at)})
		is.NotError(t, err)
		v, err := b.Eval(nil)
		if err != nil {
			return err.Error()
		}
		p := v.Proto()
		switch p.WhichKind() {
		case s4qlpb.Value_Integer_case:
			return fmt.Sprint("integer ", p.GetInteger())
		case s4qlpb.Value_Real_case:
			return fmt.Sprintf("real %x", math.Float64bits(p.GetReal()))
		}
		return "text " + p.GetText()
	}
	program := func(t *testing.T, src string) *expr.Program {
		t.Helper()
		e, _, err := parse(src)
		is.NotError(t, err)
		x, err := expr.Check(e, resolve)
		is.NotError(t, err)
		return x
	}

	t.Run("should give SQLite's value and type at the edges of the range, of the years, and of the days, and at instants drawn over the whole range", func(t *testing.T) {
		o := newClockOracle(t)
		instants := []int64{1, 2, 499, 500, 501, 86_400_000 / 2, last - 1, last}
		for year := -4712; year <= 9999; year += 7 {
			instants = append(instants, julian(time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)), julian(time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC))-1)
		}
		for ms := range int64(3000) {
			instants = append(instants, julian(time.Date(2026, 12, 23, 23, 59, 58, 0, time.UTC))+ms, julian(time.Unix(-1, 0))+ms)
		}
		r := rand.New(rand.NewPCG(3, 4))
		for range 20_000 {
			instants = append(instants, 1+r.Int64N(last))
		}
		for _, src := range []string{
			"current_timestamp", "current_date", "current_time", "datetime('now')", "date()", "date('now')", "time()", "time('now')",
			"unixepoch()", "unixepoch('now')", "julianday()", "julianday('now')", "date() || 'T' || time()", "unixepoch() - 86400", "-julianday()",
		} {
			x := program(t, src)
			ps, err := o.conn.Prepare("select " + src)
			is.NotError(t, err)
			for _, jd := range instants {
				o.vfs.Set(instant(jd))
				ok, err := ps.Step()
				is.NotError(t, err)
				is.True(t, ok)
				var want string
				switch ps.ColumnType(0) {
				case sqlite.TypeInteger:
					want = fmt.Sprint("integer ", ps.ColumnInt64(0))
				case sqlite.TypeFloat:
					want = fmt.Sprintf("real %x", math.Float64bits(ps.ColumnDouble(0)))
				default:
					want = "text " + ps.ColumnText(0)
				}
				is.NotError(t, ps.Reset())
				if got := valueAt(t, x, instant(jd)); got != want {
					t.Fatalf("%v at %v: s4ql gives %v, and SQLite %v", src, instant(jd), got, want)
				}
			}
			is.NotError(t, ps.Finalize())
		}
	})

	t.Run("should cut the time to the millisecond, as SQLite's clock does, before it cuts it to the second", func(t *testing.T) {
		at := time.Date(1969, 12, 31, 23, 59, 59, 999_999_999, time.UTC)
		is.Equal(t, "integer -1", valueAt(t, program(t, "unixepoch()"), at))
		is.Equal(t, "text 1969-12-31 23:59:59", valueAt(t, program(t, "current_timestamp"), at))
	})

	t.Run("should fail with the error of the range outside the instants that SQLite takes, where SQLite gives NULL for 'now'", func(t *testing.T) {
		for _, src := range []string{"date()", "time()", "datetime()", "unixepoch()", "julianday()"} {
			x := program(t, src)
			for _, at := range []time.Time{instant(0), instant(-1), instant(last + 1), time.Date(584_556_020, 1, 1, 0, 0, 0, 0, time.UTC)} {
				is.Equal(t, "s4ql: time outside the range of the date and time functions in "+strings.TrimSuffix(src, "()")+" (at offset 17)", valueAt(t, x, at), fmt.Sprint(src, " ", at))
			}
		}
	})

	t.Run("should read the clock once in Bind for an expression with several forms", func(t *testing.T) {
		x := program(t, "current_timestamp || date() || strftime('%f') || time('now') || hex(current_date)")
		reads := 0
		b, err := x.Bind(nil, 1000, expr.Env{Now: func() time.Time {
			reads++
			return time.Date(2026, 12, 23, 0, 0, reads, 0, time.UTC)
		}})
		is.NotError(t, err)
		for range 3 {
			v, err := b.Eval(nil)
			is.NotError(t, err)
			got, _ := v.Text()
			is.Equal(t, "2026-12-23 00:00:012026-12-2301.00000:00:01323032362D31322D3233", got)
		}
		is.Equal(t, 1, reads)
		_, err = x.Bind(nil, 1000, expr.Env{})
		is.True(t, errors.Is(err, expr.ErrInternal), fmt.Sprint(err))
	})
}
