package expr

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The instants that SQLite's date and time functions take, as a Julian day number times 86,400,000,
// which SQLite calls iJD: from the first millisecond after noon of -4713-11-24, Julian day 0, to the
// last of 9999-12-31. SQLite's 'now' is NULL at and before Julian day 0, and strftime of 'now' after
// the last is NULL too.
const (
	// unixEpochMillis is 1970-01-01 00:00:00 UTC.
	unixEpochMillis = 24405875 * 8640000
	dayMillis       = 86400000
)

// julianMillis of the instant t, as SQLite's VFS for Unix reads the clock of the system: the Julian
// day number times 86,400,000, from the milliseconds since the Unix epoch, rounded down.
func julianMillis(t time.Time) int64 {
	return unixEpochMillis + t.UnixMilli()
}

// date of an instant, as SQLite's DateTime has it once it has computed the date and the time of
// day from its Julian day number in milliseconds.
type date struct {
	// jd is the instant, as a Julian day number times 86,400,000.
	jd int64
	// year, month, and day of the proleptic Gregorian calendar.
	year, month, day int
	// hour, minute, and millis, the milliseconds into the minute.
	hour, minute, millis int
}

// dateOf the instant jd, as computeYMD and computeHMS of SQLite compute it, with the same arithmetic
// of C's int and double, which Go's int and float64 copy: a conversion of a float64 to an int
// truncates toward zero in both.
func dateOf(jd int64) date {
	d := date{jd: jd}
	d.year, d.month, d.day = ymd(jd)
	dayMs := int((jd + dayMillis/2) % dayMillis)
	d.millis = dayMs % 60000
	d.minute = dayMs / 60000 % 60
	d.hour = dayMs / 60000 / 60
	return d
}

// ymd of the instant jd: the year, the month, and the day, by computeYMD of SQLite.
func ymd(jd int64) (year, month, day int) {
	z := int((jd + dayMillis/2) / dayMillis)
	alpha := int((float64(z)+32044.75)/36524.25) - 52
	a := z + 1 + alpha - ((alpha + 100) / 4) + 25
	b := a + 1524
	c := int((float64(b) - 122.1) / 365.25)
	d := (36525 * (c & 32767)) / 100
	e := int(float64(b-d) / 30.6001)
	x1 := int(30.6001 * float64(e))
	day = b - d - x1
	month = e - 13
	if e < 14 {
		month = e - 1
	}
	year = c - 4715
	if month > 2 {
		year = c - 4716
	}
	return year, month, day
}

// daysAfterJan01 of d: 0 for January 1 of its year, by daysAfterJan01 of SQLite, which computes the
// instant of January 1 at the same time of day by computeJD, and counts the days between the two.
func (d date) daysAfterJan01() int {
	y, m := d.year-1, 13
	a := (y + 4800) / 100
	b := 38 - a + a/4
	x1 := 36525 * (y + 4716) / 100
	x2 := 306001 * (m + 1) / 10000
	// (x1 + x2 + 1 + b - 1524.5) * 86400000, which is an integer, without the double.
	jan01 := int64(2*(x1+x2+1+b)-3049)*(dayMillis/2) + int64(d.hour*3600000+d.minute*60000+d.millis)
	return int((d.jd - jan01 + dayMillis/2) / dayMillis)
}

// daysAfterMonday of d: 0 for a Monday to 6 for a Sunday.
func (d date) daysAfterMonday() int {
	return int((d.jd + dayMillis/2) / dayMillis % 7)
}

// daysAfterSunday of d: 0 for a Sunday to 6 for a Saturday.
func (d date) daysAfterSunday() int {
	return int((d.jd + 3*dayMillis/2) / dayMillis % 7)
}

// thursday of the week of d, which begins on a Monday, as SQLite finds it for %G, %g, and %V.
func (d date) thursday() date {
	return dateOf(d.jd + int64(3-d.daysAfterMonday())*dayMillis)
}

// strftime of the format at the instant jd, as strftimeFunc of SQLite writes it, whether the text
// is as long as limit or longer, and true, or false where SQLite gives NULL: for a % before a byte
// that is no specifier, or at the end of the format, also after a text that is too long. A text that
// is too long is not kept, so the text never grows much past limit.
// The specifiers, each as SQLite writes it, are %d, %e, %f, %F, %G, %g, %H, %k, %I, %l, %j, %J, %m,
// %M, %p, %P, %R, %s, %S, %T, %u, %w, %U, %V, %W, %Y, and %%. Every other byte is copied.
func strftime(format string, jd int64, limit int) (text string, long, ok bool) {
	d := dateOf(jd)
	var s strings.Builder
	s.Grow(min(len(format)+16, limit))
	for i := 0; i < len(format); i++ {
		if s.Len()+1 > limit {
			long = true
			s.Reset()
		}
		if format[i] != '%' {
			s.WriteByte(format[i])
			continue
		}
		i++
		if i == len(format) {
			return "", false, false
		}
		switch format[i] {
		case 'd':
			fmt.Fprintf(&s, "%02d", d.day)
		case 'e':
			fmt.Fprintf(&s, "%2d", d.day)
		case 'f':
			// SQLite writes the seconds, a double of whole milliseconds, with "%06.3f", which gives
			// the milliseconds exactly.
			fmt.Fprintf(&s, "%02d.%03d", d.millis/1000, d.millis%1000)
		case 'F':
			fmt.Fprintf(&s, "%04d-%02d-%02d", d.year, d.month, d.day)
		case 'G':
			fmt.Fprintf(&s, "%04d", d.thursday().year)
		case 'g':
			fmt.Fprintf(&s, "%02d", d.thursday().year%100)
		case 'H':
			fmt.Fprintf(&s, "%02d", d.hour)
		case 'k':
			fmt.Fprintf(&s, "%2d", d.hour)
		case 'I', 'l':
			h := d.hour
			if h > 12 {
				h -= 12
			}
			if h == 0 {
				h = 12
			}
			if format[i] == 'I' {
				fmt.Fprintf(&s, "%02d", h)
			} else {
				fmt.Fprintf(&s, "%2d", h)
			}
		case 'j':
			fmt.Fprintf(&s, "%03d", d.daysAfterJan01()+1)
		case 'J':
			// SQLite writes the Julian day number with "%.16g", which Go's 'g' with a precision of 16
			// writes alike: the shortest of %e and %f, without zeros at the end.
			s.WriteString(strconv.FormatFloat(float64(jd)/dayMillis, 'g', 16, 64))
		case 'm':
			fmt.Fprintf(&s, "%02d", d.month)
		case 'M':
			fmt.Fprintf(&s, "%02d", d.minute)
		case 'p', 'P':
			half := "AM"
			if d.hour >= 12 {
				half = "PM"
			}
			if format[i] == 'P' {
				half = strings.ToLower(half)
			}
			s.WriteString(half)
		case 'R':
			fmt.Fprintf(&s, "%02d:%02d", d.hour, d.minute)
		case 's':
			fmt.Fprintf(&s, "%d", jd/1000-unixEpochMillis/1000)
		case 'S':
			fmt.Fprintf(&s, "%02d", d.millis/1000)
		case 'T':
			fmt.Fprintf(&s, "%02d:%02d:%02d", d.hour, d.minute, d.millis/1000)
		case 'u':
			w := d.daysAfterSunday()
			if w == 0 {
				w = 7
			}
			fmt.Fprintf(&s, "%d", w)
		case 'w':
			fmt.Fprintf(&s, "%d", d.daysAfterSunday())
		case 'U':
			fmt.Fprintf(&s, "%02d", (d.daysAfterJan01()-d.daysAfterSunday()+7)/7)
		case 'V':
			fmt.Fprintf(&s, "%02d", d.thursday().daysAfterJan01()/7+1)
		case 'W':
			fmt.Fprintf(&s, "%02d", (d.daysAfterJan01()-d.daysAfterMonday()+7)/7)
		case 'Y':
			fmt.Fprintf(&s, "%04d", d.year)
		case '%':
			s.WriteByte('%')
		default:
			return "", false, false
		}
	}
	return s.String(), long || s.Len()+1 > limit, true
}
