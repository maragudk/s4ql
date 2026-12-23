package expr

import (
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
	"time"
)

// SQLite's date and time functions hold an instant as a Julian day number times 86,400,000, which
// SQLite calls iJD, and so do these constants and the functions of this file.
const (
	// unixEpochMillis is 1970-01-01 00:00:00 UTC.
	unixEpochMillis = 24405875 * 8640000
	dayMillis       = 86400000
)

// julianMillis of the instant t, as SQLite's VFS for Unix reads the clock of the system: the Julian
// day number times 86,400,000, from the milliseconds since the Unix epoch, rounded down, or a value
// outside 1 to 464,269,060,799,999 if t is outside that range.
func julianMillis(t time.Time) int64 {
	const maxJulianMillis = 464269060799999
	sec := t.Unix()
	if sec < -unixEpochMillis/1000 {
		return 0
	}
	if sec > (maxJulianMillis-unixEpochMillis)/1000 {
		return maxJulianMillis + 1
	}
	return unixEpochMillis + sec*1000 + int64(t.Nanosecond())/1_000_000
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

// unixepoch of the instant jd: the whole seconds since 1970-01-01 00:00:00 UTC, as SQLite computes
// them for unixepoch() and for %s, rounded down from an instant after year -4713.
func unixepoch(jd int64) int64 {
	return jd/1000 - unixEpochMillis/1000
}

// dateText of d as date() of SQLite writes it, YYYY-MM-DD. A year before 0 is a - and four digits, so
// that it is a byte longer than %Y of strftime: -0005 where that writes -005.
func dateText(d date) string {
	sign := ""
	year := d.year
	if year < 0 {
		sign, year = "-", -year
	}
	return fmt.Sprintf("%v%04d-%02d-%02d", sign, year, d.month, d.day)
}

// timeText of d as time() of SQLite writes it, HH:MM:SS, with the milliseconds cut off.
func timeText(d date) string {
	return fmt.Sprintf("%02d:%02d:%02d", d.hour, d.minute, d.millis/1000)
}

// strftime of the format at the instant jd, from 1 to 464269060799999, as strftimeFunc of SQLite
// writes it; whether SQLite's buffer of the text fails for the length limit, limit, as it does where
// its allocator gives no more room than it asks for; and true, or false where SQLite gives NULL: for
// a % before a byte that is no specifier, or at the end of the format, also after a text that is too
// long. The buffer fails where it must hold a byte more than limit: for a text as long as limit or
// longer, since it holds the NUL after the text, and at a %f or a %J, before which SQLite's printf
// asks for room for the longest number it may write, and a byte more, also where the number would
// fit. A text that is too long is not kept, so the text never grows much past limit.
// The specifiers, each as SQLite writes it, are %d, %e, %f, %F, %G, %g, %H, %k, %I, %l, %j, %J, %m,
// %M, %p, %P, %R, %s, %S, %T, %u, %w, %U, %V, %W, %Y, and %%. Every other byte is copied, also NUL,
// at which SQLite's format ends, since SQLite reads it as a C string: a format must hold no NUL.
func strftime(format string, jd int64, limit int) (text string, long, ok bool) {
	d := dateOf(jd)
	var s strings.Builder
	s.Grow(min(len(format)+16, limit))
	// tooLong stops formatting once SQLite's buffer cannot hold more, scanning the rest of format
	// only for a trailing % or an unknown specifier, which still give NULL.
	tooLong := func(rest string) (string, bool, bool) {
		if !validStrftimeFormat(rest) {
			return "", false, false
		}
		return "", true, true
	}
	for i := 0; i < len(format); i++ {
		if s.Len()+1 > limit {
			return tooLong(format[i:])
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
			// the milliseconds exactly. Its printf asks for room for the digits before the point but
			// one, the precision, the width, and 10 bytes: 19 below 10 seconds, and 20 from 10.
			reserve := 19
			if d.millis >= 10000 {
				reserve = 20
			}
			if s.Len()+reserve+1 > limit {
				return tooLong(format[i+1:])
			}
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
			text, reserve := julianDay(jd)
			if s.Len()+reserve+1 > limit {
				return tooLong(format[i+1:])
			}
			s.WriteString(text)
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
			fmt.Fprintf(&s, "%d", unixepoch(jd))
		case 'S':
			fmt.Fprintf(&s, "%02d", d.millis/1000)
		case 'T':
			s.WriteString(timeText(d))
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
	if s.Len()+1 > limit {
		return "", true, true
	}
	return s.String(), false, true
}

// validStrftimeFormat reports whether every % in format is followed by a specifier of [strftime].
func validStrftimeFormat(format string) bool {
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		if i == len(format) {
			return false
		}
		switch format[i] {
		case 'd', 'e', 'f', 'F', 'G', 'g', 'H', 'k', 'I', 'l', 'j', 'J', 'm', 'M', 'p', 'P', 'R', 's', 'S', 'T', 'u', 'w', 'U', 'V', 'W', 'Y', '%':
		default:
			return false
		}
	}
	return true
}

// julianDay of the instant jd, from 1 to 464269060799999, the double jd/86,400,000, as SQLite writes
// it with "%.16g", and the room in bytes that SQLite's printf asks for before it writes it.
// sqlite3FpDecode takes the first 17 digits of the double, cut off, which are its exact digits,
// since for such a jd it multiplies by a power of ten no greater than 10^25, which its table holds
// exactly. It rounds them to 16 by the 17th alone, up from 5, so that a tie goes up, where
// [strconv.FormatFloat] would round it to even. "%.16g" then writes them as %e for a number below
// 10^-4, and as %f otherwise, without zeros at the end of the fraction, nor a point without one. The
// room is the precision, 15 digits after the point of %e, and 15 less the exponent for %f; the digits
// before the point of %f but one; and 10 bytes.
func julianDay(jd int64) (string, int) {
	x := float64(jd) / dayMillis
	// x is m*2^e exactly, and its first 17 digits are those of m*10^p*2^e, rounded down, for the p at
	// which that has 17 digits before the point: m*5^p shifted right by -(e+p), which is positive for
	// every such jd.
	frac, e2 := math.Frexp(x)
	m, e := uint64(math.Ldexp(frac, 53)), e2-53
	p := 16 - int(math.Floor(math.Log10(x)))
	var digits uint64
	for {
		hi, lo := bits.Mul64(m, pow5(p))
		// The shift is from 19 to 56 for every such jd.
		shift := uint(-(e + p))
		digits = lo>>shift | hi<<(64-shift)
		if digits < 1e16 {
			p++
			continue
		}
		if digits >= 1e17 {
			p--
			continue
		}
		break
	}
	// exp is the exponent of the first digit, which a carry of the rounding raises.
	exp := 16 - p
	up := digits%10 >= 5
	digits /= 10
	if up {
		digits++
	}
	if digits == 1e16 {
		digits, exp = 1e15, exp+1
	}
	sig := strings.TrimRight(strconv.FormatUint(digits, 10), "0")
	switch {
	case exp < -4:
		text := sig[:1]
		if len(sig) > 1 {
			text += "." + sig[1:]
		}
		return fmt.Sprintf("%ve-%02d", text, -exp), 25
	case exp < 0:
		return "0." + strings.Repeat("0", -exp-1) + sig, 25 - exp
	case len(sig) <= exp+1:
		return sig + strings.Repeat("0", exp+1-len(sig)), 25
	}
	return sig[:exp+1] + "." + sig[exp+1:], 25
}

// pow5 is 5^p, for p from 0 to 27, which a uint64 holds.
func pow5(p int) uint64 {
	n := uint64(1)
	for range p {
		n *= 5
	}
	return n
}
