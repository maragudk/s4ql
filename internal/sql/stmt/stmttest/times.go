package stmttest

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// timeSequence draws the calls of [Profile.Time]: statements that read the time of their statement by
// current_timestamp, current_date, current_time, date, time, datetime, unixepoch, and julianday, in every
// place that takes an expression, on two tables whose defaults read it too. Each call has a time of its
// own, [Call.At], the last millisecond of a second, a minute, an hour, or a day more often than not, so
// that a clock that moves by a millisecond within the statement gives another text and another number at
// its second read.
type timeSequence struct {
	at    time.Time
	setup []string
	// queue holds the calls that follow the advice of a refusal.
	queue []Call
}

// timeColumns are the columns of the table events that hold the time, each named as the class of its
// values in [timeDraw.form].
var timeColumns = []string{"at", "day", "hms", "sec", "jd"}

// timeStarts are the times from which a sequence starts: today's, the epoch, both sides of the year 0,
// whose date has a sign, a leap day, and the first and the last day of SQLite's range.
var timeStarts = []time.Time{
	time.Date(2026, 12, 3, 12, 34, 56, 789_000_000, time.UTC),
	time.Date(2026, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
	time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
	time.Date(1969, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
	time.Date(2024, 2, 28, 23, 59, 59, 999_000_000, time.UTC),
	time.Date(1900, 2, 28, 23, 59, 59, 999_000_000, time.UTC),
	time.Date(0, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
	time.Date(-5, 3, 1, 1, 2, 3, 4_000_000, time.UTC),
	timeFirst,
	time.Date(9999, 12, 30, 23, 59, 59, 999_000_000, time.UTC),
}

// timeFirst is the first time of the range of SQLite's date and time functions, in which every call of a
// sequence runs: outside it s4ql fails where SQLite gives NULL, so that no comparison would hold.
var timeFirst = time.Date(-4713, 11, 24, 12, 0, 0, 1_000_000, time.UTC)

// timeDraw draws the parts of one call.
type timeDraw struct {
	r    Rand
	args []any
	// change is set for the conditions of an update.
	change bool
}

func (d *timeDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// param is the ? of the argument v.
func (d *timeDraw) param(v any) string {
	d.args = append(d.args, v)
	return "?"
}

// form that reads the time, bare, of the class: at, the text of a timestamp, day, of a date, and hms, of
// a time, sec, an integer, and jd, a real.
func (d *timeDraw) form(class string) string {
	return d.pick(map[string][]string{
		"at":  {"current_timestamp", "Current_Timestamp", "datetime()", "datetime('now')"},
		"day": {"current_date", "CURRENT_DATE", "date()", "date('now')"},
		"hms": {"current_time", "current_TIME", "time()", "time('NOW')"},
		"sec": {"unixepoch()", "unixepoch('now')"},
		"jd":  {"julianday()", "julianday('now')"},
	}[class]...)
}

// text, integer, and real give an expression of their type that reads the time, often more than once.
func (d *timeDraw) text() string {
	switch d.r.IntN(8) {
	case 0:
		return d.form("day") + " || 'T' || " + d.form("hms")
	case 1:
		return "lower(" + d.form("at") + ")"
	case 2:
		return "hex(" + d.form(d.pick("at", "day", "hms")) + ")"
	case 3:
		return "strftime(" + d.pick("'%s'", "'%Y-%m-%d'", "'%f', 'now'", "'%H:%M:%S'") + ")"
	case 4:
		return "'<' || " + d.form("at")
	}
	return d.form(d.pick("at", "day", "hms"))
}

func (d *timeDraw) integer() string {
	switch d.r.IntN(6) {
	case 0:
		return d.form("sec") + d.pick(" - 86400", " + 1", " / 60", " * 1000")
	case 1:
		return "-" + d.form("sec")
	case 2:
		return "(" + d.form("sec") + " - 1) / 3600"
	}
	return d.form("sec")
}

func (d *timeDraw) real() string {
	switch d.r.IntN(6) {
	case 0:
		return d.form("jd") + d.pick(" - 0.5", " + 1", " * 24.0")
	case 1:
		return "-" + d.form("jd")
	case 2:
		return d.form("sec") + " + " + d.form("jd")
	case 3:
		return d.form("sec") + " * 0.5"
	}
	return d.form("jd")
}

// of gives an expression of the class of the column of events with the name class: its plain form three
// times in four, so that a comparison with the column can hold.
func (d *timeDraw) of(class string) string {
	switch {
	case d.r.IntN(4) > 0:
		return d.form(class)
	case class == "sec":
		return d.integer()
	case class == "jd":
		return d.real()
	}
	return d.text()
}

// condition compares a column of events, named after the prefix ref, with an expression that reads the
// time, or an expression that reads it with a value.
func (d *timeDraw) condition(ref string) string {
	op := d.pick(" = ", " = ", " <= ", " >= ", " < ", " > ", " <> ")
	class := d.pick(timeColumns...)
	switch d.r.IntN(15) {
	case 0:
		return d.of(class) + op + ref + class
	case 7, 8, 9:
		// The time of the statement on both sides of the comparison, once in a subquery.
		return ref + "sec - " + d.form("sec") + d.pick(" = ", " <= ", " <> ") + "(select " + d.pick("min", "max") + "(sec - " + d.form("sec") + ") from events)"
	case 1:
		return ref + "sec - " + d.form("sec") + op + d.param(int64(d.r.IntN(5)-2))
	case 2:
		return ref + "s || " + d.form(d.pick("day", "hms")) + op + ref + d.pick("at", "day")
	case 3:
		return ref + "day in (" + d.form("day") + ", " + d.pick("'2026-12-03'", "'x'", "null") + ")"
	case 4:
		if d.change {
			// A change has no condition between values without a column.
			return "k > 1 and k < 9"
		}
		return d.form("at") + op + "'2000-01-01'"
	case 5:
		return ref + "at = (select max(at) from events where at <= " + d.form("at") + ")"
	case 6:
		return "exists (select k from events where day = " + d.form("day") + " and sec <= " + d.form("sec") + ")"
	}
	return ref + class + op + d.of(class)
}

func (d *timeDraw) where(ref string) string {
	switch d.r.IntN(4) {
	case 0:
		return ""
	case 1:
		return " where " + d.condition(ref) + " and " + d.condition(ref)
	case 2:
		return " where " + ref + "k <= " + d.param(int64(1+d.r.IntN(12))) + " and " + d.condition(ref)
	}
	return " where " + d.condition(ref)
}

// set gives one to three assignments to columns that hold the time.
func (d *timeDraw) set() string {
	var set []string
	first := d.r.IntN(len(timeColumns))
	for i := range 1 + d.r.IntN(3) {
		class := timeColumns[(first+i)%len(timeColumns)]
		set = append(set, class+" = "+d.of(class))
	}
	return strings.Join(set, ", ")
}

func (d *timeDraw) call(src string) Call {
	return Call{Src: src, Args: d.args, Supported: true, Query: strings.HasPrefix(src, "select") || strings.Contains(src, " returning ")}
}

// newTimeSequence draws the time, the defaults, and the indexes of the tables.
func newTimeSequence(r Rand) *timeSequence {
	d := &timeDraw{r: r}
	s := &timeSequence{at: timeStarts[0]}
	if r.IntN(3) > 0 {
		s.at = timeStarts[r.IntN(len(timeStarts))]
	}
	// A keyword can stand in DEFAULT without parentheses, and a call cannot.
	dflt := func(class string) string {
		if e := d.of(class); !strings.HasPrefix(strings.ToLower(e), "current_") || strings.Contains(e, " ") || r.IntN(2) == 0 {
			return " default (" + e + ")"
		} else {
			return " default " + e
		}
	}
	s.setup = []string{
		"create table if not exists events (k int primary key, at text not null" + dflt("at") + ", day text" + dflt("day") + ", hms text" + dflt("hms") +
			", sec " + d.pick("integer", "int") + dflt("sec") + ", jd real" + dflt("jd") + ", s text) strict, without rowid",
		"create table if not exists latest (at text primary key" + dflt(d.pick("at", "day", "hms")) + ", n int not null) strict, without rowid",
		"create index if not exists events_at on events (" + d.pick("at", "at desc", "at, k desc") + ")",
		"create index if not exists events_sec on events (" + d.pick("sec", "sec desc", "sec, at") + ")",
		"create index if not exists events_day on events (" + d.pick("day, hms", "day desc", "day, sec desc") + ")",
	}
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, "create index if not exists events_jd on events (jd)")
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	for k := range 4 {
		s.queue = append(s.queue, Call{Src: "insert into events (k, s) values (?, ?) on conflict (k) do nothing", Args: []any{int64(k + 1), d.pick("a", "", "2026-12-03")}, Supported: true})
	}
	return s
}

// next call: one that follows advice, a write, a select, a refused form, or a part of the setup again,
// since a transaction can roll it back, each at the next time.
func (s *timeSequence) next(r Rand) Call {
	s.advance(r)
	var c Call
	if len(s.queue) > 0 {
		c, s.queue = s.queue[0], s.queue[1:]
	} else {
		c = s.draw(&timeDraw{r: r})
	}
	c.At = s.at
	return c
}

// advance the clock: not at all, by a millisecond or to the last one of a second, a minute, an hour, or a
// day, or to a time of [timeStarts].
func (s *timeSequence) advance(r Rand) {
	const last = time.Millisecond
	at := s.at
	switch r.IntN(12) {
	case 0, 1:
	case 2:
		at = at.Add(time.Millisecond)
	case 3, 4, 5:
		at = at.Add(time.Second).Truncate(time.Second).Add(time.Second - last)
	case 6:
		at = at.Truncate(time.Minute).Add(2*time.Minute - last)
	case 7:
		at = at.Truncate(time.Hour).Add(2*time.Hour - last)
	case 8, 9:
		at = time.Date(at.Year(), at.Month(), at.Day()+1, 23, 59, 59, 999_000_000, time.UTC)
	case 10:
		at = at.Add(time.Duration(r.IntN(100_000_000)) * time.Millisecond)
	default:
		at = timeStarts[r.IntN(len(timeStarts))]
	}
	if at.Before(timeFirst) || !at.Before(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)) || at.IsZero() {
		// The range ends with the year 9999, and the zero time stands for no time in [Call.At].
		at = timeStarts[0]
	}
	s.at = at
}

func (s *timeSequence) draw(d *timeDraw) Call {
	r := d.r
	key := func() string { return d.param(int64(1 + r.IntN(12))) }
	returning := func() string {
		return d.pick("", " returning *", " returning at, day, hms", " returning k, sec, jd")
	}
	limit := func() string {
		if r.IntN(2) == 0 {
			return ""
		}
		return " limit " + d.param(int64(r.IntN(4)))
	}
	switch r.IntN(32) {
	case 0, 25, 26:
		// The tables first, since every other call fails without them.
		return d.call(s.setup[[]int{0, 0, 0, 0, 1, 1, 2, 3, 4, len(s.setup) - 1}[r.IntN(10)]])
	case 1, 2, 3:
		return d.call("insert into events (k, s) values (" + key() + ", " + d.pick("'a'", "''", "null") + ")" + returning())
	case 4:
		return d.call("insert into events (k, day, sec) values (" + key() + ", " + d.pick("'2026-12-03'", "null") + ", " + d.pick("0", "9223372036854775807", "null") + ")" + returning())
	case 5, 6:
		return d.call("insert into events (k, s) values (" + key() + ", 'b') on conflict (k) do update set " + d.set() + d.pick("", " where excluded.at <> "+d.form("at"), " where excluded.day = "+d.form("day"), " where sec <= "+d.form("sec")) + returning())
	case 7:
		return d.call("insert into events (k) values (" + key() + ") on conflict (k) do update set at = excluded.at, day = excluded.day, sec = excluded.sec, s = " + d.text() + " where " + d.pick("excluded.sec = ", "sec < ") + d.form("sec") + returning())
	case 8, 9:
		return d.call("insert into latest (n) values (" + d.pick("1", "2") + ")" + d.pick("", " on conflict (at) do nothing", " on conflict (at) do update set n = n + 1 returning n", " returning at"))
	case 10:
		return d.call("delete from " + d.pick("latest where at < "+d.form(d.pick("at", "day", "hms")), "events where at = "+d.form("at")+" and k > 6", "events where day <> "+d.form("day")+" and k > 8 returning k, day"))
	case 11, 12, 13, 14:
		d.change = true
		return d.call("update events set " + d.set() + d.where("") + returning())
	case 15:
		return d.call("select " + d.text() + ", " + d.integer() + d.pick(" as n", "") + ", " + d.real() + ", " + d.form("at") + " = " + d.text() + d.pick("", " from events", " from events where k = 1"))
	case 16:
		return d.call("select k, " + d.text() + ", s || " + d.form("day") + ", sec - " + d.form("sec") + ", jd - " + d.form("jd") + " from events" + d.where(""))
	case 17:
		return d.call("select count(*), max(at), min(" + d.form("at") + "), sum(sec - " + d.form("sec") + "), avg(jd - " + d.form("jd") + ") from events" + d.where(""))
	case 18:
		return d.call("select day, count(*), max(sec) from events" + d.where("") + " group by day having " + d.pick("max(at) <= "+d.form("at"), "day = "+d.form("day"), "min(sec) < "+d.form("sec")) + d.pick("", " order by day"))
	case 19:
		return d.call("select e.k, o.k, " + d.form("at") + " from events e " + d.pick("join", "left join") + " events o on o.k = e.k and o.day = " + d.form("day") + d.where("e."))
	case 20:
		// An integer overflow or a division by zero, for some rows, of an expression that reads the time.
		return d.call("select k, " + d.pick("sec + "+d.form("sec"), "1 / (sec - "+d.form("sec")+")", "1 / ("+d.form("sec")+" - "+d.form("sec")+")", "sec * "+d.form("sec")) + " from events" + d.where(""))
	case 21, 22, 23:
		return s.refused(d)
	case 24:
		return d.call("select k, at from events" + d.where("") + " order by " + d.pick("at", "at desc", "sec", "day desc") + ", k" + limit())
	}
	return d.call("select " + d.pick("k", "*", "k, at", "k, sec, jd") + " from events" + d.where(""))
}

// refused gives a form that s4ql refuses with advice, and puts the calls that follow the advice in the
// queue, or an update that returns a time.
func (s *timeSequence) refused(d *timeDraw) Call {
	refuse := func(src, why, advice string, then ...string) Call {
		for _, src := range then {
			c := (&timeDraw{}).call(src)
			c.Follows = why
			s.queue = append(s.queue, c)
		}
		c := d.call(src)
		c.Supported, c.Refusal, c.Advice = false, why, advice
		return c
	}
	k := fmt.Sprint(1 + d.r.IntN(12))
	app := "compute the value in the application and pass it as a ?"
	switch d.r.IntN(10) {
	case 0:
		class := d.pick("day", "jd")
		f := map[string]string{"day": "date", "jd": "julianday"}[class]
		return refuse("select "+f+"('now', "+d.pick("'subsec'", "'subsecond'")+")", "leave the modifier out", "modifier of a date and time function; leave it out, which gives the same value", "select "+f+"('now')")
	case 1:
		return refuse("select time('now', 'subsec')", "write strftime for time", "modifier of a date and time function; write strftime('%H:%M:%f')", "select strftime('%H:%M:%f')")
	case 2:
		return refuse("select datetime('now', 'subsecond')", "write strftime for datetime", "modifier of a date and time function; write date() || ' ' || strftime('%H:%M:%f')", "select date() || ' ' || strftime('%H:%M:%f')")
	case 3:
		return refuse("select k from events where sec > unixepoch('now', '-1 day')", "subtract seconds", "modifier of a date and time function; add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or "+app, "select k from events where sec > unixepoch() - 86400")
	case 4:
		return refuse("select k from events where day < date('now', '+1 month')", "pass the value of a modifier", "modifier of a date and time function; "+app)
	case 5:
		return refuse("select date("+d.pick("'2024-02-29'", "0", "'today'")+")", "pass the value of another time", "time value other than 'now'; "+app)
	case 6:
		return refuse("select unixepoch(at) from events", "select the column", "time value other than 'now'; select the column and compute the value in the application", "select at from events")
	case 7:
		// A form is drawn and not used, so that what the sequence draws after it stays.
		d.form(d.pick("at", "day", "hms"))
		return refuse("insert into events default values", "leave the column out of an insert", "DEFAULT VALUES; name one column and give its default in VALUES, and leave the others out",
			"insert into events (k) values ("+k+")")
	case 8:
		return refuse("select k from events where at <= (select "+d.form("at")+")", "write the time in place of a subquery", "date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM",
			"select k from events where at <= "+d.form("at"))
	}
	// An update that runs, which has the place of a refused form, so that no sequence of a seed changes.
	form := d.form(d.pick("at", "sec"))
	s.queue = append(s.queue, (&timeDraw{}).call("update events set s = 'r' where k = "+k), (&timeDraw{}).call("select "+form))
	c := d.call("update events set s = 'r' where k = " + k + " returning " + form)
	c.Supported = false
	return c
}

// TimeKinds of the statement s, which ran: for each form of its text that reads the time of the
// statement, the function, by its name in s4ql, in the place that holds it, and whether the statement
// reads the time more than once.
func TimeKinds(s stmt.Statement) []string {
	kinds, reads := map[string]bool{}, 0
	var walk func(place string, e stmt.Expression)
	walk = func(place string, e stmt.Expression) {
		if e.Kind == stmt.ExprCall && e.Function.Current() {
			kinds[e.Function.String()+" in "+place] = true
			reads++
		}
		if e.Kind == stmt.ExprAggregate {
			place = "the argument of an aggregate"
		}
		for _, o := range e.Operands {
			walk(place, o)
		}
	}
	conditions := func(place string, cs []stmt.Condition) {
		for _, c := range cs {
			walk(place, c.Expression)
			walk(place, c.Tested.Expression)
			walk(place, c.Value.Expression)
			for _, t := range c.List {
				walk("a list of IN", t.Expression)
			}
		}
	}
	set := func(place string, as []stmt.Assignment) {
		for _, a := range as {
			walk(place, a.Value.Expression)
		}
	}
	where, subs := whereOf(s)
	conditions("WHERE", where)
	for _, q := range subs {
		for _, r := range q.Results {
			walk("a subquery", r.Value.Expression)
		}
		conditions("a subquery", q.Where)
	}
	switch s := s.(type) {
	case *stmt.CreateTable:
		for _, c := range s.Columns {
			walk("DEFAULT", c.Default.Expression)
		}
	case *stmt.Insert:
		set("DO UPDATE SET", s.Conflict.Set)
		conditions("the WHERE of DO UPDATE", s.Conflict.Where)
	case *stmt.Update:
		set("SET", s.Set)
	case *stmt.Select:
		for _, r := range s.Results {
			walk("the select list", r.Value.Expression)
		}
		conditions("ON", s.On())
		for _, e := range s.Having {
			walk("HAVING", e)
		}
	}
	if reads > 1 {
		kinds["statement that reads the time more than once"] = true
	}
	return slices.Sorted(maps.Keys(kinds))
}

// InstantKind names the edge of the calendar that at is the last millisecond of, a year before 0, or "".
func InstantKind(at time.Time) string {
	next := at.Add(time.Millisecond)
	switch {
	case at.Year() < 0:
		return "a year before 0"
	case next.Year() != at.Year():
		return "the last millisecond of a year"
	case next.Day() != at.Day():
		return "the last millisecond of a day"
	case next.Hour() != at.Hour():
		return "the last millisecond of an hour"
	case next.Minute() != at.Minute():
		return "the last millisecond of a minute"
	case next.Second() != at.Second():
		return "the last millisecond of a second"
	}
	return ""
}
