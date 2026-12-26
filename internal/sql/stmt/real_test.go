package stmt_test

import (
	"math"
	"math/big"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// realText at random, the text of a real literal of SQLite without a sign, made to be hard to round:
// many digits, more than the 19 that SQLite reads, digits halfway between two floats and just beside
// that, runs of nines and zeros, and exponents at and beyond the limits of float64.
func realText(r *rand.Rand) string {
	digits := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteByte(byte('0' + r.IntN(10)))
		}
		return b.String()
	}
	switch r.IntN(6) {
	case 0:
		// Digits of any length, with a point anywhere, and maybe an exponent.
		whole, frac := digits(r.IntN(30)), digits(r.IntN(30))
		if whole == "" && frac == "" {
			frac = "5"
		}
		text := whole + "." + frac
		if r.IntN(2) == 0 {
			text += []string{"e", "E", "e+", "E-", "e-"}[r.IntN(5)] + strconv.Itoa(r.IntN(400))
		}
		return text
	case 1:
		// A float's exact value halfway to the next one, cut to between 15 and 40 significant digits, and
		// with one more or one less in its last digit.
		f := math.Float64frombits(r.Uint64() >> 1)
		if math.IsInf(f, 0) || math.IsNaN(f) || f == math.MaxFloat64 {
			f = 1
		}
		a := new(big.Float).SetPrec(2200).SetFloat64(f)
		b := new(big.Float).SetPrec(2200).SetFloat64(math.Nextafter(f, math.Inf(1)))
		mid := new(big.Float).SetPrec(2200).Add(a, b)
		mid.Quo(mid, big.NewFloat(2))
		mantissa, exp, _ := strings.Cut(mid.Text('e', 15+r.IntN(25)), "e")
		if r.IntN(3) == 0 {
			last := mantissa[len(mantissa)-1]
			if last > '0' && last < '9' {
				mantissa = mantissa[:len(mantissa)-1] + string(last+byte(r.IntN(3))-1)
			}
		}
		return mantissa + "e" + exp
	case 2:
		// Runs of nines or zeros.
		run := strings.Repeat([]string{"9", "0"}[r.IntN(2)], 1+r.IntN(30))
		return "1" + run + "." + run + "1e" + strconv.Itoa(r.IntN(700)-350)
	case 3:
		// Around the largest float and the smallest ones.
		return []string{"1.7976931348623157", "1.7976931348623158", "1.7976931348623159", "2.4703282292062327",
			"2.4703282292062328", "4.9406564584124654", "2.2250738585072011", "2.2250738585072014"}[r.IntN(8)] +
			digits(r.IntN(10)) + "e" + []string{"308", "-324", "-308", "-323", "309", "-325"}[r.IntN(6)]
	case 4:
		// Leading zeros, and digits that start beyond the 19th place after them.
		return strings.Repeat("0", r.IntN(30)) + "." + strings.Repeat("0", r.IntN(30)) + digits(1+r.IntN(25)) +
			"e" + strconv.Itoa(r.IntN(100)-50)
	}
	// An exponent far out of range, or with many digits.
	return digits(1+r.IntN(5)) + "." + digits(r.IntN(5)) + "e" + []string{"", "+", "-"}[r.IntN(3)] +
		strings.Repeat("0", r.IntN(10)) + strconv.Itoa(r.IntN([]int{20000, 1e9}[r.IntN(2)]))
}

// realOfLiteral checks the real literal lit, with an optional sign, against SQLite, on the database d:
// the pass gives the value that SQLite gives for `select lit`, bit for bit, or rejects a literal that
// SQLite reads as an infinity, and gives how it answered.
func realOfLiteral(t testing.TB, d *db, lit string) string {
	t.Helper()
	src := "insert into t (v) values (" + lit + ")"
	s, err := stmt.Check(src)
	sqlite := d.value("select " + lit)
	if err != nil {
		f, ok := sqlite.(stmt.Real)
		if !ok || !math.IsInf(float64(f), 0) || !strings.Contains(err.Error(), "infinite real number") {
			t.Fatalf("%q: gives %v, and SQLite %v", lit, err, show(sqlite))
		}
		return "infinite"
	}
	got := s.(*stmt.Insert).Values[0].Value
	if show(got) != show(sqlite) {
		t.Fatalf("%q: gives %v, and SQLite %v", lit, show(got), show(sqlite))
	}
	return "real"
}

// realEdges are texts of real literals at the bounds of sqlite3AtoF, where a port that moved a bound
// by one would give another float for some of them, and which random texts do not reach.
var realEdges = func() []string {
	// The digits of the mantissa at which SQLite stops reading them, (2^64 - 1 - 9) / 10, and
	// another one below it.
	const stop, below = "1844674407370955160", "16769767339735956015"
	// 10,000 digits after the point, with the value 1 times 10^-10000, so that the exponent 10000,
	// at which SQLite stops reading the exponent, gives the value 1.
	small := "0." + strings.Repeat("0", 9999) + "1e"
	return []string{
		stop + "598.e-194", stop + "1.e-30", "184467440737095516197.e250", below + ".e154",
		"184467440737.0955160629e-184", "." + stop + "197e32", ".167697673397359560184e-260",
		small + "10000", small + "9999", small + "10001", small + "99990", small + "100000", small + "123456",
		"1e" + strings.Repeat("9", 25), "1e-" + strings.Repeat("9", 25),
		// Exponents whose product with a constant of pwr10to2 is beyond 64 bits.
		"1e100000000000000", "1e-100000000000000", "1e169456000000000", "1e-169456000000000",
		// Products with 10^p whose bits below the 53rd are nearly zero, where sqlite3Fp10Convert2
		// decides by the 32 bits after them; the last is 10^-1, which has its own entry.
		"115787124.915219669e12", "5808351833673036289e0", "2303716194659627680000000000000000000e-19",
		// Products with an exact power of 10 that are a tie of the rounding, or a few units in the
		// last of those 32 bits from one.
		"15931884261748570403e16", "16638669360040085079e16",
		// A tie with 10^27, which its table holds exactly.
		"17679410011640714626e27",
		// 2^54 - 1, a tie whose rounding up carries into the next power of two.
		"18014398509481983e0", "18014398509481983.0",
	}
}()

// TestCheck_reals checks the value of real literals against SQLite: those of [realEdges], and texts
// made to be hard to round. The routine of SQLite is not Go's, which rounds every text to the
// nearest float, and the test logs for how many texts they differ.
func TestCheck_reals(t *testing.T) {
	n := 100000
	if slow() {
		n /= 10
	}
	r := rand.New(rand.NewPCG(*seed, 0x5ea1))
	d := open(t)
	// The arithmetic of SQLite wraps these exponents to a small one, and the pass refuses them.
	for lit, sqlite := range map[string]float64{"1e228951821647872": 1, "1e228951821647873": 10, "1e-228951821647873": 0.1} {
		is.Equal(t, show(stmt.Real(sqlite)), show(d.value("select "+lit)), lit)
		_, err := stmt.Check("insert into t (v) values (" + lit + ")")
		is.True(t, err != nil && strings.Contains(err.Error(), "infinite real number"), lit)
		is.True(t, math.IsInf(stmt.RealOf(lit), 1), lit)
	}
	is.Equal(t, 0.0, stmt.RealOf("0e228951821647873"))
	for _, lit := range realEdges {
		realOfLiteral(t, d, lit)
		realOfLiteral(t, d, "-"+lit)
	}
	answers := map[string]int{}
	differs := 0
	for range n {
		text := realText(r)
		lit := text
		if r.IntN(3) == 0 {
			lit = "-" + text
		}
		answers[realOfLiteral(t, d, lit)]++
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			if v, ok := d.value("select " + text).(stmt.Real); ok && math.Float64bits(float64(v)) != math.Float64bits(f) {
				differs++
			}
		}
	}
	t.Logf("%v texts: %v real, %v infinite; on %v of them SQLite gives another float than Go's strconv.ParseFloat",
		n, answers["real"], answers["infinite"], differs)
	is.True(t, answers["real"] > n/2 && answers["infinite"] > 0)
}

// randomReal draws a finite real that is hard to write in few digits: of any bits, a short decimal and
// its neighbours, one half between two decimals, an integer near a power of ten, and a subnormal.
func randomReal(r *rand.Rand) float64 {
	f := 0.0
	switch r.IntN(6) {
	case 0:
		f = math.Float64frombits(r.Uint64())
	case 1:
		f = float64(r.Int64N(1e6)) / math.Pow(10, float64(r.IntN(12)))
	case 2:
		f = (float64(r.Int64N(1e6)) + 0.5) / math.Pow(10, float64(r.IntN(8)))
	case 3:
		f = math.Pow(10, float64(r.IntN(40)-18)) + float64(r.IntN(7)-3)
	case 4:
		f = math.Float64frombits(r.Uint64() >> (11 + r.IntN(53)))
	default:
		f = float64(r.Int64()) / float64(1+r.Int64N(1000))
	}
	switch r.IntN(4) {
	case 0:
		f = math.Nextafter(f, math.Inf(1))
	case 1:
		f = -f
	}
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return 1
	}
	return f
}

// TestRealText checks what the port of SQLite's conversions between a real and text gives against SQLite:
// the text of a real, and a real rounded to a number of digits.
func TestRealText(t *testing.T) {
	d := open(t)
	s, err := d.c.Prepare("select cast(?1 as text), round(?1, ?2)")
	is.NotError(t, err)
	t.Cleanup(func() { _ = s.Finalize() })
	n := 200000
	if slow() {
		n /= 10
	}
	r := rand.New(rand.NewPCG(*seed, 0x7e87))
	edges := []float64{0, math.Copysign(0, -1), 1, -1, 0.1, 49.47, 1e16, 1e17, 99999999999999999, 123456789012345678, 1e-4, 1e-5, 9.9999999999999995e-5,
		math.MaxFloat64, math.SmallestNonzeroFloat64, 0x1p-1022, 1e100, 1e-100, 0.5, 2.5, 0.05, 0.95, 9.95, 99999.99999999999, 1e22, 1e23}
	for i := range n + len(edges) {
		f, digits := randomReal(r), 1+r.IntN(30)
		if i < len(edges) {
			f = edges[i]
		}
		is.NotError(t, s.BindDouble(1, f))
		is.NotError(t, s.BindInt64(2, int64(digits)))
		_, err := s.Step()
		is.NotError(t, err)
		text, rounded := s.ColumnText(0), s.ColumnDouble(1)
		if got := stmt.RealText(f); got != text {
			t.Fatalf("the text of %x is %q, and SQLite gives %q", f, got, text)
		}
		if got := stmt.RoundReal(f, digits); math.Abs(f) <= 1<<52 && math.Float64bits(got) != math.Float64bits(rounded) {
			t.Fatalf("%x rounded to %v digits is %x, and SQLite gives %x", f, digits, got, rounded)
		}
		is.NotError(t, s.Reset())
	}
}

// TestRealOf checks what the port of SQLite's conversion of a text to a real gives for texts that begin
// with a number, or do not, against SQLite's cast.
func TestRealOf(t *testing.T) {
	d := open(t)
	s, err := d.c.Prepare("select cast(?1 as real)")
	is.NotError(t, err)
	t.Cleanup(func() { _ = s.Finalize() })
	n := 100000
	if slow() {
		n /= 10
	}
	r := rand.New(rand.NewPCG(*seed, 0x7e88))
	pieces := []string{" ", "\t", "\n", "\v", "\f", "\r", "-", "+", ".", "e", "E", "0", "1", "9", "0x1f", "Inf", "nan", "_", ",", "é", "\u00a0", "1.5", "12e3", "\x85"}
	for range n {
		text := ""
		for range r.IntN(7) {
			text += pieces[r.IntN(len(pieces))]
		}
		if r.IntN(3) == 0 {
			text += realText(r) + text
		}
		is.NotError(t, s.BindText(1, text))
		_, err := s.Step()
		is.NotError(t, err)
		if got, want := stmt.RealOf(text), s.ColumnDouble(0); math.Float64bits(got) != math.Float64bits(want) {
			t.Fatalf("%q is the real %v, and SQLite gives %v", text, got, want)
		}
		is.NotError(t, s.Reset())
	}
}

// FuzzLiteral checks the value of any literal that the pass supports as a value of an insert, of a
// condition of WHERE on either side of its column, or of an assignment of an update, against the
// value that SQLite gives it. A text with commas is several values of an insert, or several
// assignments, and a text with AND several conditions.
func FuzzLiteral(f *testing.F) {
	for _, c := range checkCases {
		switch s := c.want.(type) {
		case *stmt.Insert:
			for _, v := range slices.Concat(s.Rows()...) {
				if v.Parameter == 0 {
					f.Add(c.src[v.Span.Start:v.Span.End])
				}
			}
		case *stmt.Select:
			for _, w := range s.Where {
				if w.Value.Value != nil {
					f.Add(c.src[w.Value.Span.Start:w.Value.Span.End])
				}
			}
			if s.Limit.Value != nil {
				f.Add(c.src[s.Limit.Span.Start:s.Limit.Span.End])
			}
		case *stmt.Update:
			for _, a := range s.Set {
				if a.Value.Parameter == 0 {
					f.Add(c.src[a.Value.Span.Start:a.Value.Span.End])
				}
			}
		}
	}
	r := rand.New(rand.NewPCG(1, 0x5ea1))
	for range 100 {
		f.Add(realText(r))
		for _, t := range stmttest.Types[1:] {
			text, _ := stmttest.Literal(r, stmttest.ValueOf(r, t))
			f.Add(text)
		}
	}
	nullText, _ := stmttest.Literal(r, stmt.Null{})
	f.Add(nullText)
	f.Fuzz(func(t *testing.T, lit string) {
		var d *db
		defer func() {
			if d != nil {
				_ = d.c.Close()
			}
		}()
		// check the value of each literal of terms in src against the value that SQLite gives its text.
		check := func(src string, terms []stmt.Term) {
			for _, v := range terms {
				if v.Parameter > 0 || v.Value == nil {
					continue
				}
				if d == nil {
					d = openUnmanaged(t)
				}
				value := src[v.Span.Start:v.Span.End]
				if got, want := show(v.Value), show(d.value("select "+value)); got != want {
					t.Fatalf("%q: gives %v, and SQLite %v", value, got, want)
				}
			}
		}
		src := "insert into t (v) values (" + lit + ")"
		if s, err := stmt.Check(src); err == nil {
			if insert, ok := s.(*stmt.Insert); ok {
				check(src, insert.Values)
			}
		}
		src = "select * from t where v = " + lit
		if s, err := stmt.Check(src); err == nil {
			if sel, ok := s.(*stmt.Select); ok {
				check(src, conditionValues(sel.Where))
			}
		}
		src = "select * from t where " + lit + " < v"
		if s, err := stmt.Check(src); err == nil {
			if sel, ok := s.(*stmt.Select); ok {
				check(src, conditionValues(sel.Where))
			}
		}
		// The number of LIMIT is a ? or an integer from 0, whose value is SQLite's.
		src = "select * from t limit " + lit
		if s, err := stmt.Check(src); err == nil {
			if sel, ok := s.(*stmt.Select); ok {
				if v, ok := sel.Limit.Value.(stmt.Integer); sel.Limit.Parameter == 0 && (!ok || v < 0) {
					t.Fatalf("%q: gives the limit %#v", src, sel.Limit)
				}
				check(src, []stmt.Term{sel.Limit})
			}
		}
		src = "update t set v = " + lit
		if s, err := stmt.Check(src); err == nil {
			if u, ok := s.(*stmt.Update); ok {
				var terms []stmt.Term
				for _, a := range u.Set {
					terms = append(terms, a.Value)
				}
				check(src, terms)
			}
		}
		src = "delete from t where v = " + lit
		if s, err := stmt.Check(src); err == nil {
			if del, ok := s.(*stmt.Delete); ok {
				check(src, conditionValues(del.Where))
			}
		}
	})
}
