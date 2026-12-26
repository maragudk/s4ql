package engine_test

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// typedCall is a call as the tests of the engine run it: with the text src and the arguments args as they
// are, or, for most texts with a plain ?, with the parameters as numbers or as names, whose answer is turned
// into one to the plain text. So every generated check, whose oracle knows the plain text, checks every kind
// of parameters.
type typedCall struct {
	src   string
	names []string
	args  []*s4qlpb.Value
	// typed is the text that runs in place of a plain one, or nil.
	typed *stmttest.Typed
}

// typedOf the text src with args: as it is for one text in four, by the text and the salt alone, and
// otherwise as [stmttest.Retype] writes it. The argument of a number that no parameter has is a value that
// is none of args.
func typedOf(src string, args []*s4qlpb.Value, salt uint64) typedCall {
	c := typedCall{src: src, args: args}
	h := fnv.New64a()
	_, _ = h.Write([]byte(src))
	r := rand.New(rand.NewPCG(h.Sum64(), salt))
	if r.IntN(4) == 0 {
		return c
	}
	typed, ok := stmttest.Retype(r, src, len(args), func(i, j int) bool { return sameValue(args[i], args[j]) }, slices.ContainsFunc(args, refusedValue))
	if !ok {
		return c
	}
	return forcedCall(typed, args)
}

// forcedCall is the call of the typed text with the arguments args of its plain one.
func forcedCall(typed stmttest.Typed, args []*s4qlpb.Value) typedCall {
	c := typedCall{src: typed.Src, names: typed.Names, args: typedArguments(typed, args)}
	if !typed.Direct {
		c.typed = &typed
	}
	return c
}

// typedArguments are the arguments of the typed text for the arguments args of the plain one.
func typedArguments(typed stmttest.Typed, args []*s4qlpb.Value) []*s4qlpb.Value {
	var given []*s4qlpb.Value
	for _, take := range typed.Takes {
		if take < 0 {
			given = append(given, s4qlpb.Value_builder{Text: new(stmttest.UnreadArgument)}.Build())
			continue
		}
		given = append(given, args[take])
	}
	return given
}

// sameValue reports whether a and b are the same value, of the same type.
func sameValue(a, b *s4qlpb.Value) bool {
	if a.WhichKind() != b.WhichKind() || refusedValue(a) {
		return false
	}
	return a.GetInteger() == b.GetInteger() && math.Float64bits(a.GetReal()) == math.Float64bits(b.GetReal()) && a.GetText() == b.GetText() && string(a.GetBlob()) == string(b.GetBlob())
}

// refusedValue reports whether v is an argument that s4ql refuses by its value.
func refusedValue(v *s4qlpb.Value) bool {
	return !v.HasInteger() && !v.HasReal() && !v.HasText() && !v.HasBlob() && !v.HasNull() ||
		math.IsNaN(v.GetReal()) || math.IsInf(v.GetReal(), 0) || !utf8.ValidString(v.GetText()) || strings.ContainsRune(v.GetText(), 0)
}

// err gives the error of the engine for the text of the call as one for the plain text: with its offsets, and
// with a plain ? for each parameter in its message.
func (c typedCall) err(err error) error {
	if err == nil || c.typed == nil {
		return err
	}
	return &plainError{error: err, typed: c.typed}
}

// failedIn says that the errors of the call are those of the statement of the number k, from 0, among those of
// its text, or of none for one below 0.
func (c typedCall) failedIn(k int) {
	if c.typed == nil || k < 0 {
		return
	}
	if parts := sqliteParts(c.src); k < len(parts) {
		c.typed.FailedIn(parts[k].span.Start, parts[k].span.End)
	}
}

// plainError is an error of a statement as one of its plain text, as [typedCall.err] says.
type plainError struct {
	error
	typed *stmttest.Typed
}

func (e *plainError) Error() string { return e.typed.Message(e.error.Error()) }

func (e *plainError) Unwrap() error { return e.error }

func (e *plainError) As(target any) bool {
	switch target := target.(type) {
	case **sqlerr.Error:
		se, ok := errors.AsType[*sqlerr.Error](e.error)
		if !ok {
			return false
		}
		plain := *se
		plain.Message, plain.Advice = e.typed.Text(se.Message), e.typed.Message(se.Advice)
		if se.Offset >= 0 {
			plain.Offset = e.typed.Offset(se.Offset)
		}
		*target = &plain
		return true
	case **expr.Error:
		ee, ok := errors.AsType[*expr.Error](e.error)
		if !ok {
			return false
		}
		if _, ok := errors.AsType[*engine.DefaultError](e.error); ok {
			// Its span is in no text.
			*target = ee
			return true
		}
		plain := *ee
		plain.Span = stmt.Span{Start: e.typed.Offset(ee.Span.Start), End: e.typed.Offset(ee.Span.End)}
		*target = &plain
		return true
	}
	return false
}

// checkTyped gives what differs between the parameters of the statements of the typed text and those that
// SQLite gives them, their count and the name of each, or "". SQLite prepares no statement on a table that it
// does not have, whose parameters are then not checked.
func (o *oracle) checkTyped(t testing.TB, typed *stmttest.Typed) string {
	t.Helper()
	for _, part := range sqliteParts(typed.Src) {
		alone := typed.Src[part.span.Start:part.span.End]
		checked, err := stmt.Check(alone)
		if err != nil || checked == nil {
			continue
		}
		s, _, err := o.c.PrepareFirst(alone)
		if err != nil || s == nil {
			continue
		}
		var names []string
		for i := range s.BindParameterCount() {
			names = append(names, s.BindParameterName(i+1))
		}
		is.NotError(t, s.Finalize())
		if !slices.Equal(names, checked.ParameterNames()) || len(names) != checked.Parameters() {
			return fmt.Sprintf("%q: SQLite gives the parameters %q, and the statement pass %q", alone, names, checked.ParameterNames())
		}
	}
	return ""
}

// checkParams runs the call c of [stmttest.Params] on both instances of the pair with the text and the names
// of its parameters, and in SQLite with a plain ? for each parameter, whose answer [pair.step] judges, and
// gives what differs, or "". Besides, SQLite must give the same for both texts, the rows of a query must be
// SQLite's, in its order if the query says one, and a call whose arguments are not one for each parameter must
// fail as [stmttest.Call.Wrong] says, with an event, and change nothing.
func (p *pair) checkParams(c stmttest.Call) string {
	p.t.Helper()
	count := func(kind string) { p.count("params: " + kind) }
	if c.Wrong != "" {
		return p.checkWrong(c, count)
	}
	p.i.force, p.other.force = c.Typed, c.Typed
	defer func() { p.i.force, p.other.force = nil, nil }()
	var plain, typed answer
	alone := c.Refusal == "" && c.Statements == 0
	if alone {
		plain = p.o.attempt(p.t, c.Src, oracleArgs(c.Args), nil, p.readOnly)
		if y := c.Typed; y != nil {
			typed = p.o.attempt(p.t, y.Src, oracleArgs(c.Args), y, p.readOnly)
			typed.columns, typed.offset = y.Text(typed.columns), y.Offset(max(typed.offset, 0))
			plain.offset = max(plain.offset, 0)
			if fmt.Sprint(typed) != fmt.Sprint(plain) && !y.Direct {
				return fmt.Sprintf("SQLite gives %v for %q, and %v for %q, with %#v", typed, y.Src, plain, c.Src, c.Args)
			}
		}
	}
	if c.Typed != nil && c.Typed.Direct {
		for _, i := range []*instance{p.other, p.i} {
			p.last = i.queryValues(c.Src, values(c.Args))
			if failure := judgeDirect(c, p.last, typed); failure != "" {
				return failure
			}
		}
		stmttest.ParamKinds(c, outcomeKind(p.last), count)
		return ""
	}
	if failure := p.step(c); failure != "" {
		if c.Typed != nil {
			failure = fmt.Sprintf("%v, as %q with the arguments %v of the names %q", failure, c.Typed.Src, c.Typed.Takes, c.Typed.Names)
		}
		return failure
	}
	got := p.last
	if failure := judgeRefusal(c, got.message); got.err == "not supported" && c.Statements == 0 && failure != "" && !p.o.lacksLookup(p.t, got.message) {
		return failure
	}
	if alone && c.Query && got.err == "" {
		a, b := slices.Clone(got.rows), slices.Clone(plain.rows)
		if !c.Ordered {
			slices.Sort(a)
			slices.Sort(b)
		}
		if plain.err != "" || !slices.Equal(a, b) {
			return fmt.Sprintf("%q with %#v: the engine gives the rows %q, and SQLite %v", c.Src, c.Args, got.rows, plain)
		}
	}
	stmttest.ParamKinds(c, outcomeKind(got), count)
	return ""
}

// lacksLookup reports whether the message is the refusal of the join of [stmttest.Params] for want of its index,
// which the database of o does not have: a rollback can take it back, and a run can lose it to a crash.
func (o *oracle) lacksLookup(t testing.TB, message string) bool {
	t.Helper()
	return strings.Contains(message, "join without a lookup on q; create an index on q(p)") && len(o.run(t, "select 1 from sqlite_schema where name = 'q_p'").rows) == 0
}

// refusedArgument is what the refusal of an argument says of it.
var refusedArgument = regexp.MustCompile(`^s4ql: not supported: argument ([0-9]+)(?: in [a-z ]+)?, which is (an integer|text|NULL)`)

// judgeRefusal gives what is wrong with the message of the refusal of the call c, unless the parameters of c
// are ones that s4ql refuses, or "": s4ql refuses nothing else of [stmttest.Params] than an argument for its
// type, or its NULL for a LIMIT, which it names by its number, and which the call says.
func judgeRefusal(c stmttest.Call, message string) string {
	if c.Refusal != "" {
		return ""
	}
	m := refusedArgument.FindStringSubmatch(message)
	if m == nil {
		return fmt.Sprintf("%q with %#v: the engine gives %v", c.Src, c.Args, message)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 || n > len(c.Args) {
		return fmt.Sprintf("%q with %#v: the engine names an argument that it does not have: %v", c.Src, c.Args, message)
	}
	if !slices.Contains(c.Mistyped, n) {
		return fmt.Sprintf("%q with %#v: the engine gives %v, and the arguments that it refuses are %v", c.Src, c.Args, message, c.Mistyped)
	}
	is := "an integer"
	switch c.Args[n-1].(type) {
	case nil:
		is = "NULL"
	case string:
		is = "text"
	}
	if is != m[2] {
		return fmt.Sprintf("%q with %#v: the engine gives %v, and the argument is %v", c.Src, c.Args, message, is)
	}
	return ""
}

// judgeDirect gives what differs between the answer got of the engine to the query c, which no text of plain ?
// says, and the answer want of SQLite to the same text, or "". Its rows are in order, and s4ql refuses the
// argument of a LIMIT that is NULL.
func judgeDirect(c stmttest.Call, got, want answer) string {
	if got.err == "not supported" {
		s, err := stmt.Check(c.Src)
		if err != nil {
			return fmt.Sprintf("%q: the statement pass gives %v", c.Src, err)
		}
		limit := s.(*stmt.Select).Limit
		if limit.Parameter == 0 || c.Args[limit.Parameter-1] != nil {
			return fmt.Sprintf("%q with %#v: the engine gives %v", c.Src, c.Args, got.message)
		}
		if name := s.ParameterNames()[limit.Parameter-1]; got.message != fmt.Sprintf("s4ql: not supported: argument %v, which is NULL, for LIMIT, which takes an integer from 0", strings.TrimPrefix(name, "?")) {
			return fmt.Sprintf("%q with %#v: the engine refuses the LIMIT %v with %v", c.Src, c.Args, name, got.message)
		}
		return ""
	}
	if got.err != want.err || !slices.Equal(got.rows, want.rows) || got.columns != want.columns {
		return fmt.Sprintf("%q with %#v: the engine gives %v, and SQLite %v", c.Src, c.Args, got, want)
	}
	return ""
}

// outcomeKind of the answer a, as [stmttest.ParamKinds] names it.
func outcomeKind(a answer) string {
	switch a.err {
	case "":
		return "ok"
	case "not supported", wrongArguments, evaluationError:
		return a.err
	}
	return "SQLite's error"
}

// attempt gives SQLite's answer to src, which the database then forgets, with the arguments args of the typed
// text y, bound by the numbers and the names that SQLite gives its parameters, or by position if y is nil. In a
// read-only transaction, whose writes fail, its count of changes is that of the statement afterwards.
func (o *oracle) attempt(t testing.TB, src string, args []any, y *stmttest.Typed, readOnly bool) answer {
	t.Helper()
	changes, _ := o.changes(t)
	is.Equal(t, "", o.runAsWritten(t, "savepoint s4ql_params").err)
	defer func() {
		is.Equal(t, "", o.runAsWritten(t, "rollback to s4ql_params").err)
		is.Equal(t, "", o.runAsWritten(t, "release s4ql_params").err)
		if !readOnly {
			o.setChanges(t, changes)
		}
	}()
	if y != nil {
		var given []any
		for _, take := range y.Takes {
			var v any = stmttest.UnreadArgument
			if take >= 0 {
				v = args[take]
			}
			given = append(given, v)
		}
		if args = given; y.Names != nil {
			s, _, err := o.c.PrepareFirst(src)
			if err != nil {
				return sqliteAnswer(t, err)
			}
			args = make([]any, s.BindParameterCount())
			for i := range args {
				args[i] = given[slices.Index(y.Names, s.BindParameterName(i + 1)[1:])]
			}
			is.NotError(t, s.Finalize())
		}
	}
	return o.runAsWritten(t, src, args...)
}

// checkWrong runs the call c, whose arguments are not one for each parameter, as [pair.checkParams] says.
func (p *pair) checkWrong(c stmttest.Call, count func(string)) string {
	p.t.Helper()
	for _, i := range []*instance{p.i, p.other} {
		if i.events != nil {
			i.events.keep(true)
		}
		var err error
		if c.Query {
			_, err = i.c.QueryNamed(p.t.Context(), c.Src, c.Named, values(c.Args)...)
		} else {
			_, err = i.c.ExecNamed(p.t.Context(), c.Src, c.Named, values(c.Args)...)
		}
		if failure := judgeWrong(c, err); failure != "" {
			return failure
		}
		if i.events != nil {
			if event := i.events.keep(false); event == nil || event[engine.AttrOutcome] != "wrong_arguments" {
				return fmt.Sprintf("%q with %#v of the names %q: the engine logs the event %v", c.Src, c.Args, c.Named, event)
			}
		}
	}
	p.last = answer{err: wrongArguments}
	stmttest.ParamKinds(c, wrongArguments, count)
	return ""
}

// judgeWrong gives what is wrong with the error err of the engine for the call c, whose arguments are not one
// for each parameter, or "".
func judgeWrong(c stmttest.Call, err error) string {
	if err == nil || err.Error() != c.Wrong || !errors.Is(err, engine.ErrArguments) || errors.Is(err, stmt.ErrNotSupported) {
		return fmt.Sprintf("%q with %#v of the names %q: the engine gives the error %v, and the rule is %v", c.Src, c.Args, c.Named, err, c.Wrong)
	}
	return ""
}

func TestTypedOf(t *testing.T) {
	t.Run("should leave some texts plain, and write the others with parameters of each kind, whose statement gives the rows of the plain one", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range []string{"create table t1 (v1 int primary key) strict, without rowid", "insert into t1 (v1) values (1), (2), (3)"} {
			_, err := i.c.Exec(t.Context(), src)
			is.NotError(t, err)
		}
		args := values([]any{1, 1, 3})
		reached := map[string]int{}
		for salt := range uint64(200) {
			c := typedOf("select v1, ? from t1 where v1 = ? or v1 = ? order by v1", args, salt)
			kind := "plain"
			if c.typed != nil {
				kind = c.typed.Kind
			}
			reached[kind]++
			rows, err := i.c.QueryNamed(t.Context(), c.src, c.names, c.args...)
			is.NotError(t, err, c.src)
			var got []int64
			for row, err := range rows.All() {
				is.NotError(t, err, c.src)
				got = append(got, row[0].GetInteger(), row[1].GetInteger())
			}
			is.NotError(t, rows.Close())
			is.EqualSlice(t, []int64{1, 1, 3, 1}, got, c.src)
		}
		for _, kind := range append([]string{"plain"}, stmttest.TypedKinds...) {
			is.True(t, reached[kind] >= 20, fmt.Sprint("the texts reach ", kind, " too rarely: ", reached))
		}
	})
}

func TestConn_ExecNamed(t *testing.T) {
	setUp := []string{
		"create table t (k int primary key, n int, s text) strict, without rowid",
		"create table u (k int primary key, n int) strict, without rowid",
		"insert into t values (1, 10, 'a'), (2, 20, 'b'), (3, 30, 'c'), (4, null, null)",
		"insert into u values (1, 2), (2, 3), (3, 3)",
	}

	t.Run("should give SQLite's rows and changes for numbered and named parameters in every place, repeated, out of order, and with a gap", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		one, two, three := int64(1), int64(2), int64(3)
		for _, tc := range []struct {
			src  string
			args []any
		}{
			{"select ?2, k + ?1, ?2 || s, -?1 from t where k > ?1 order by k limit ?1", []any{one, "x"}},
			{"select k from t where k in (?3, ?1) or n = ?2 order by k", []any{one, int64(20), three}},
			{"select k from t where k = ?1 or k = ?4 order by k", []any{one, "unread", nil, three}},
			{"select n + :a, count(*) from t group by n + :a having count(*) >= :b order by n + :a", []any{int64(5), one}},
			{"select distinct :a, n * 0 + :a from t order by 1, 2", []any{two}},
			{"select t.k, u.n from t join u on u.k = t.k and u.n > $n where t.k >= $k and t.n <> $n order by t.k", []any{two, one}},
			{"select t.k, u.n from t left join u on u.k = t.k and u.n = $n order by t.k", []any{three}},
			{"with x as (select k from t where n > @n), y as (select @unread) select k from x where k <> @k and k < @n order by k", []any{int64(9), "u", two}},
			{"select k from t where k > ?2 union all select n from u where n = ?1 order by 1", []any{three, two}},
			{"select k from t where s like :p escape :e or s = :s order by k", []any{"!a", "!", "b"}},
			{"select k, case when k = ?1 then ?2 when k = ?2 then ?1 end, coalesce(n, ?2) from t order by k", []any{one, two}},
			{"select k from t where exists (select * from u where u.k = t.k and u.n > ?2 and t.n > ?1) order by k", []any{int64(15), two}},
			{"select k, (select max(n) + :a from u where u.k <= t.k and u.n <> :b) from t where k <> :b order by k", []any{int64(100), two}},
			{"select k from t where n > (select min(n) * ?2 from u where u.k = t.k and ?1 < u.n) order by k", []any{one, three}},
			{"insert into t values (?2, ?3, ?1), (?4, ?3, ?1)", []any{"z", int64(5), int64(50), int64(6)}},
			{"insert into t (k, n) values (:k, :n) on conflict (k) do update set n = excluded.n + :n, s = :s where n < :k + :n", []any{int64(5), int64(60), "y"}},
			{"update t set n = @a, s = s || @s where k = @a or k = @b", []any{int64(6), "+", int64(5)}},
			{"update t set n = (select max(n) + ?2 from u where u.k <= t.k and u.n > ?1) where k < ?3", []any{one, int64(1000), three}},
			{"delete from t where k > $1 and n > $2 or s = $3", []any{int64(4), int64(6), "a"}},
			{"delete from t where k = ?3", []any{nil, nil, two}},
		} {
			d.run(tc.src, tc.args...).ok()
			d.same()
		}
	})

	t.Run("should check the length of the argument of a number that no parameter has, as SQLite binds it", func(t *testing.T) {
		d := newDuo(t, 1000, setUp...)
		long := strings.Repeat("x", 1001)
		for _, src := range []string{
			"select k from t where k = ?1 and k = ?3", "with x as (select ?1) select k from t where k = ?3", "select * from (select k from t where k = ?3) as x",
			"select count(*) from t where k = ?3 and k = ?1", "select k from t where k = ?1 union select ?3 from u",
			"insert into t (k, n) values (?1, ?3)", "update t set n = ?1 where k = ?3", "delete from t where k = ?1 or n = ?3",
			"create table if not exists t (k int primary key, v int default (?3)) strict, without rowid",
		} {
			d.run(src, int64(1), long, int64(1)).is("18/18: string or blob too big")
		}
		d.same()
	})

	t.Run("should write the advice of a refusal in the kind of the statement's parameters, and give what SQLite gives", func(t *testing.T) {
		// The correlated subquery reads the table that the update changes.
		const src = "update t set n = (select max(n) + :a from t as x where x.k <= t.k) where k < :b"
		d := newDuo(t, 0, setUp...)
		a := d.i.execValues(src, values([]any{int64(1), int64(3)}))
		is.Equal(t, "not supported", a.err)
		_, advice, found := strings.Cut(a.message, "; a statement has parameters of one kind, so where this one keeps its own, write for a ? of this advice ")
		is.True(t, found, a.message)
		is.True(t, strings.HasPrefix(advice, "a name that it does not have, such as :value"), advice)
		// SQLite's rows of the select are the values for the update.
		d.run("select k, (select max(n) + :a from t as x where x.k <= t.k) from t where k < :b order by k", int64(1), int64(3)).ok()
		d.run("update t set n = case k when :value then :value2 when :value3 then :value4 end where k in (:value, :value3)", int64(1), int64(11), int64(2), int64(21)).ok()
		d.same()
	})

	t.Run("should resolve arguments by name and refuse those that are not one for each parameter, also in Query and Check", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec(setUp[0]).err)
		args := integers([]int64{20, 2})
		res, err := i.c.ExecNamed(t.Context(), "insert into t (k, n) values (:k, :n)", []string{"n", "k"}, args...)
		is.NotError(t, err)
		is.Equal(t, int64(1), res.Changes)
		rows, err := i.c.QueryNamed(t.Context(), "select k, n from t where n = $n and k = $k", []string{"k", "n"}, integers([]int64{2, 20})...)
		is.NotError(t, err)
		count := 0
		for row, err := range rows.All() {
			is.NotError(t, err)
			is.Equal(t, int64(2), row[0].GetInteger())
			count++
		}
		is.Equal(t, 1, count)
		for _, tc := range []struct {
			src   string
			names []string
			want  string
		}{
			{"select k from t where k = :a", []string{"b"}, `s4ql: wrong arguments: the argument named "b", and no parameter of that name; the names, whose case counts, are :a`},
			{"select k from t where k = :a or k = :c", []string{"a"}, `s4ql: wrong arguments: no argument named "c" for the parameter :c`},
			{"select k from t where k = :a or k = :_c", []string{"a"}, `s4ql: wrong arguments: no argument named "_c" for the parameter :_c; database/sql takes a name that begins with a letter, so rename the parameter, or pass every argument by position`},
			{"select k from t where k = :a", []string{""}, `s4ql: wrong arguments: argument 1 has an empty name`},
			{"select k from t where k in (:a, :b, :c, :d, :e, :f, :g, :h, :i, :j, :k, :l)", []string{"x"}, `s4ql: wrong arguments: the argument named "x", and no parameter of that name; the names, whose case counts, are :a, :b, :c, :d, :e, :f, :g, :h, :i, :j, and 2 more`},
		} {
			args := make([]*s4qlpb.Value, len(tc.names))
			for i := range args {
				args[i] = integers([]int64{1})[0]
			}
			_, err := i.c.ExecNamed(t.Context(), tc.src, tc.names, args...)
			is.Equal(t, tc.want, fmt.Sprint(err))
			is.True(t, errors.Is(err, engine.ErrArguments) && !errors.Is(err, stmt.ErrNotSupported))
			_, err = i.c.QueryNamed(t.Context(), tc.src, tc.names, args...)
			is.Equal(t, tc.want, fmt.Sprint(err))
			_, err = i.c.ExecAllNamed(t.Context(), tc.src, tc.names, args...)
			is.Equal(t, tc.want, fmt.Sprint(err))
			is.Equal(t, tc.want, fmt.Sprint(engine.CheckNamed(tc.src, tc.names, len(tc.names))))
			is.Equal(t, tc.want, fmt.Sprint(engine.CheckAllNamed(tc.src, tc.names, len(tc.names))))
		}
		// The names are judged before the statements run, also before one that is no SQL.
		is.Equal(t, `s4ql: wrong arguments: two arguments named "a"`, fmt.Sprint(engine.CheckAllNamed("delete from t where k = :a; delete frm t", []string{"a", "a"}, 2)))
		for _, src := range []string{"select k from t where k = :a", "delete from t where k = :a; delete from t where n = :a"} {
			for _, n := range []int{0, 2} {
				is.Equal(t, fmt.Sprintf("s4ql: wrong arguments: 1 names for %v arguments", n), fmt.Sprint(engine.CheckAllNamed(src, []string{"a"}, n)))
			}
		}
	})

	t.Run("should name a refused argument by its parameter, alone, in a transaction, and in a text of several statements", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec(setUp[0]).err)
		one := integers([]int64{1, 1})
		check := func(place string) {
			t.Helper()
			for _, tc := range []struct{ src, want string }{
				{"select k from t where k = :k and s = :s", "s4ql: not supported: argument :s, which is an integer, compared with the column t.s of type TEXT"},
				{"update t set n = :k where s = :s returning k", "s4ql: not supported: argument :s, which is an integer, compared with the column t.s of type TEXT"},
				{"insert into t (k, s) values (:k, :s)", "s4ql: not supported: argument :s, which is an integer, for the column t.s of type TEXT"},
			} {
				_, err := i.c.QueryNamed(t.Context(), tc.src, []string{"s", "k"}, one...)
				is.Equal(t, tc.want, fmt.Sprint(err), place)
				_, err = i.c.ExecNamed(t.Context(), tc.src, []string{"s", "k"}, one...)
				is.Equal(t, tc.want, fmt.Sprint(err), place)
				_, err = i.c.ExecAllNamed(t.Context(), "delete from t where k = :k; "+tc.src, []string{"s", "k"}, one...)
				is.Equal(t, tc.want, fmt.Sprint(err), place)
			}
		}
		check("alone")
		is.NotError(t, i.c.Begin(t.Context()))
		check("in a transaction")
		is.NotError(t, i.c.Rollback(t.Context()))
	})
}
