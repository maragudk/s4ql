package stmt_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// parametersIn the text src, each as the text writes it, in order.
func parametersIn(src string) []string {
	var texts []string
	for _, tk := range token.Tokens(src) {
		if tk.Kind == token.Variable {
			texts = append(texts, tk.Text(src))
		}
	}
	return texts
}

// plain is src with a ? in place of each parameter, and spaces up to the length of the parameter, so that
// everything else keeps its offset.
func plain(src string) string {
	b := []byte(src)
	for _, tk := range token.Tokens(src) {
		if tk.Kind == token.Variable {
			copy(b[tk.Offset:], "?"+strings.Repeat(" ", tk.Len-1))
		}
	}
	return string(b)
}

// sqliteParameters are the numbers that SQLite gives the parameters of the texts, in their order, and the names
// by their number less one, as sqlite3_bind_parameter_name gives them, or its error.
func sqliteParameters(t testing.TB, texts []string) ([]int, []string, error) {
	t.Helper()
	d := openUnmanaged(t)
	defer func() { _ = d.c.Close() }()
	numbers := make([]int, len(texts))
	var names []string
	s, err := d.c.Prepare("select 1 where 0 in (" + strings.Join(texts, ", ") + ")")
	if err != nil {
		return nil, nil, err
	}
	for i := range s.BindParameterCount() {
		names = append(names, s.BindParameterName(i+1))
	}
	is.NotError(t, s.Finalize())
	// SQLite numbers a parameter by those before it alone, so each has the number that a select of those up to
	// it gives it: the one whose argument it is.
	for i := range texts {
		s, err := d.c.Prepare("select 0 in (" + strings.Join(texts[:i+1], ", ") + "), " + texts[i])
		if texts[i] == "?" {
			_ = s.Finalize()
			s, err = d.c.Prepare("select 0 in (" + strings.Join(texts[:i], ", ") + "), ?")
		}
		is.NotError(t, err)
		for n := range s.BindParameterCount() {
			is.NotError(t, s.BindInt64(n+1, int64(n+1)))
		}
		ok, err := s.Step()
		is.NotError(t, err)
		is.True(t, ok)
		numbers[i] = int(s.ColumnInt64(1))
		is.NotError(t, s.Finalize())
	}
	return numbers, names, nil
}

// numbersOf the parameters of a typed statement, by the offset of each.
func numbersOf(s stmt.Statement) map[int]int {
	numbers := map[int]int{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Slice:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Struct:
			switch x := v.Interface().(type) {
			case stmt.Term:
				if x.Parameter > 0 {
					numbers[x.Span.Start] = x.Parameter
				}
			case stmt.Expression:
				if x.Parameter > 0 {
					numbers[x.Span.Start] = x.Parameter
				}
			}
			for i := range v.NumField() {
				if v.Type().Field(i).IsExported() {
					walk(v.Field(i))
				}
			}
		}
	}
	walk(reflect.ValueOf(s))
	return numbers
}

// checkParameters of the statement s of src, whose parameters have names: they have the numbers and the names
// that SQLite gives them. It gives the statement of [plain], or nil where a parameter that is there twice makes
// two terms one, and so the statement of plain ones another that is not supported.
func checkParameters(t testing.TB, src string, s stmt.Statement) (string, stmt.Statement) {
	t.Helper()
	bounds := s.Bounds()
	texts := parametersIn(src[bounds.Start:bounds.End])
	numbers, names, err := sqliteParameters(t, texts)
	is.NotError(t, err, src)
	is.EqualSlice(t, names, s.ParameterNames(), src)
	is.Equal(t, len(names), s.Parameters(), src)

	var offsets []int
	for _, tk := range token.Tokens(src) {
		if tk.Kind == token.Variable && tk.Offset < bounds.End {
			offsets = append(offsets, tk.Offset)
		}
	}
	for at, number := range numbersOf(s) {
		i := slices.Index(offsets, at)
		if i < 0 || numbers[i] != number {
			t.Fatalf("%q: the parameter at %v has the number %v, SQLite gives the numbers %v at %v", src, at, number, numbers, offsets)
		}
	}

	p := plain(src)
	of, err := stmt.Check(p)
	if err != nil {
		var refused *stmt.NotSupportedError
		if !errors.As(err, &refused) || !strings.Contains(refused.What, "GROUP BY") && !strings.Contains(refused.What, "ORDER BY") && !strings.Contains(refused.What, "DISTINCT") && len(texts) <= 32766 {
			t.Fatalf("%q: is supported, and with a ? for each parameter %v", src, err)
		}
		return p, nil
	}
	is.True(t, of.ParameterNames() == nil, src)
	is.Equal(t, len(texts), of.Parameters(), src)
	is.Equal(t, len(numbersOf(s)), len(numbersOf(of)), src)
	return p, of
}

func TestCheck_parameters(t *testing.T) {
	t.Run("should give each parameter the number and the name that SQLite gives it, in every place of a ?", func(t *testing.T) {
		for _, tc := range []struct {
			src   string
			names []string
		}{
			{"insert into t (a, b, c) values (?1, ?2, ?1)", []string{"?1", "?2"}},
			{"insert into t (a, b, c) values (?3, ?1, ?2)", []string{"?1", "?2", "?3"}},
			{"insert into t (a, b) values (?1, ?3)", []string{"?1", "", "?3"}},
			{"insert into t (a) values (?32766)", append(make([]string, 32765), "?32766")},
			{"insert into t (a, b, c, d) values (:a, :b, :A, :a)", []string{":a", ":b", ":A"}},
			{"insert into t (a, b) values (@b, @a), (@a, @b)", []string{"@b", "@a"}},
			{"insert into t (a, b) values ($1, $2), ($2, $1)", []string{"$1", "$2"}},
			{"insert into t (a, b) values (:_, :1a)", []string{":_", ":1a"}},
			{"insert into t (a, b) values (:k, :v) on conflict (a) do update set b = :v + excluded.b where b < :w returning a, :k", []string{":k", ":v", ":w"}},
			{"update t set a = ?2, b = b + ?1 where c = ?2 returning b || ?3", []string{"?1", "?2", "?3"}},
			{"delete from t where a = :a or b in (:b, :a) or :c > c", []string{":a", ":b", ":c"}},
			{"select :x, a + :x, -:x from t where a = :y and b like :z escape :e order by k limit :n", []string{":x", ":y", ":z", ":e", ":n"}},
			{"select a from t where b = (select b from u where a = ?2 and c = ?1) and c = ?2", []string{"?1", "?2"}},
			{"select a from t where exists (select * from u where u.a = t.a and u.b = :b) and c in (select c from u where b = :b)", []string{":b"}},
			{"with x as (select a from t where b = :b), y as (select :c, :b) select a from x where a = :d and a > :b", []string{":b", ":c", ":d"}},
			{"select a from t where a = ?2 union all select b from t where b = ?1 order by 1 limit ?3", []string{"?1", "?2", "?3"}},
			{"select t.a from t join u on u.a = t.a and u.b = $b where t.b = $b", []string{"$b"}},
			{"select a + ?1, count(*) from t group by a + ?1 having count(*) > ?1", []string{"?1"}},
			{"create table t (k int primary key, v int default (?2), w int default (?2 + ?1)) strict, without rowid", []string{"?1", "?2"}},
			{"alter table t add v int default (:a)", []string{":a"}},
			{"insert into t (a, b) values (- ?1, 'x' || ?2)", []string{"?1", "?2"}},
			{"select * from t where ?2 = a and ?1 is null limit ?2", []string{"?1", "?2"}},
			{"select ?1 from t union select ?2, ?1 from t", []string{"?1", "?2"}},
			{"with x as (select :b), x as (select :a) select * from x", []string{":b", ":a"}},
			{"select 1 from t where a = ? and b = ?", nil},
			{"select 1 from t", nil},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			is.EqualSlice(t, tc.names, s.ParameterNames(), tc.src)
			if tc.names != nil {
				is.Equal(t, len(tc.names), s.Parameters(), tc.src)
				checkParameters(t, tc.src, s)
			}
		}
	})

	t.Run("should give the parameters that nothing reads to the select, each with its number", func(t *testing.T) {
		s, err := stmt.Check("with x as (select ?3, ?1 from t where a = ?3) select ?2")
		is.NotError(t, err)
		is.EqualSlice(t, []int{3, 1, 3}, s.(*stmt.Select).Unread)
	})

	t.Run("should refuse a mix of kinds, a name or a number that s4ql does not read, and name what to write", func(t *testing.T) {
		const kinds = "; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name"
		const outside = "parameter with a number outside 1 to 32766; number the parameters from ?1"
		const other = "parameter with another name than ASCII letters, digits, and _; write one such as %vname, which no other parameter has"
		position := func(text string, number int) string {
			return fmt.Sprintf("parameter %v, which is number %v for SQLite, since it numbers names in the order of the text; write ?1 for the first argument, ?2 for the second, and so on, in place of every parameter", text, number)
		}
		for _, tc := range []struct {
			parameters []string
			what       string
			// follow are the parameters that the advice writes.
			follow []string
		}{
			{[]string{"?", "?1"}, "parameters of two kinds, ? and ?1" + kinds, []string{"?1", "?1"}},
			{[]string{"?2", "?"}, "parameters of two kinds, ?2 and ?" + kinds, []string{"?2", "?3"}},
			{[]string{":a", "?"}, "parameters of two kinds, :a and ?" + kinds, []string{":a", ":b"}},
			{[]string{":a", "?1"}, "parameters of two kinds, :a and ?1" + kinds, []string{":a", ":a"}},
			{[]string{":a", ":b", "@a"}, "parameters of two kinds, :a and @a" + kinds, []string{":a", ":b", ":c"}},
			{[]string{"$a", ":a"}, "parameters of two kinds, $a and :a" + kinds, []string{"$a", "$b"}},
			{[]string{"?0"}, outside, []string{"?1"}},
			{[]string{"?1", "?32767"}, outside, []string{"?1", "?2"}},
			{[]string{"?99999999999999999999"}, outside, []string{"?1"}},
			{[]string{"?1", "?01"}, "parameter with a number that starts with 0; write ?1", []string{"?1", "?1"}},
			{[]string{"#a"}, "parameter that starts with #; write : in its place, before a name that no other parameter has", []string{":a"}},
			{[]string{"$a::b"}, fmt.Sprintf(other, "$"), []string{"$name"}},
			{[]string{"$a(b)"}, fmt.Sprintf(other, "$"), []string{"$name"}},
			{[]string{":a$b"}, fmt.Sprintf(other, ":"), []string{":name"}},
			{[]string{"@é"}, fmt.Sprintf(other, "@"), []string{"@name"}},
			{[]string{"@a", "@é"}, fmt.Sprintf(other, "@"), []string{"@a", "@name"}},
			// The advice of the first refusal is a kind that the other parameters have.
			{[]string{"@a", "#b"}, "parameters of two kinds, @a and #b" + kinds, []string{"@a", "@b"}},
			{[]string{"@a", ":é"}, "parameters of two kinds, @a and :é" + kinds, []string{"@a", "@b"}},
			{[]string{":a", "?01"}, "parameters of two kinds, :a and ?01" + kinds, []string{":a", ":b"}},
			{[]string{"$2", "$1"}, position("$2", 1), []string{"?2", "?1"}},
			{[]string{":1", ":a", ":2"}, position(":2", 3), []string{"?1", "?3", "?2"}},
			{[]string{"@0"}, position("@0", 1), []string{"?1"}},
			{[]string{"@01"}, position("@01", 1), []string{"?1"}},
		} {
			for _, form := range []string{"select a from t where b in (%v)", "insert into t values (%v)", "update t set a = coalesce(1, %v)", "select a from t where b = (select b from u where a in (%v))"} {
				src := fmt.Sprintf(form, strings.Join(tc.parameters, ", "))
				_, err := stmt.Check(src)
				var refused *stmt.NotSupportedError
				is.True(t, errors.As(err, &refused), src)
				is.Equal(t, tc.what, refused.What, src)
				last := tc.parameters[len(tc.parameters)-1]
				if strings.HasPrefix(tc.what, "parameter $2") {
					last = "$2"
				}
				is.Equal(t, strings.LastIndex(src, last), refused.Offset, src)

				_, err = stmt.Check(fmt.Sprintf(form, strings.Join(tc.follow, ", ")))
				is.NotError(t, err, src)
			}
		}
	})

	t.Run("should count the parameters of SQLite's limit by their numbers", func(t *testing.T) {
		var names []string
		for i := range 32766 {
			names = append(names, fmt.Sprint(":p", i))
		}
		src := "insert into t values (" + strings.Join(names, ", ")
		s, err := stmt.Check(src + ", :p7, :p32765)")
		is.NotError(t, err)
		is.Equal(t, 32766, s.Parameters())
		_, err = stmt.Check(src + ", :one)")
		is.Equal(t, fmt.Sprintf("s4ql: not supported: parameter beyond SQLite's limit; insert the rows in several statements, in one transaction (at offset %v)", len(src)+2), err.Error())
	})

	t.Run("should not write a number for a ? of its advice where the statement has all", func(t *testing.T) {
		names := make([]string, 32766)
		for i := range names {
			names[i] = fmt.Sprint("?", i+1)
		}
		refused := &stmt.NotSupportedError{What: "%; write a ?"}
		is.Equal(t, refused.Error(), stmt.InKind(refused, names).Error())
	})

	t.Run("should say how to write a ? of its advice in a statement whose parameters are of another kind", func(t *testing.T) {
		const note = "; a statement has parameters of one kind, so where this one keeps its own, write for a ? of this advice "
		for _, tc := range []struct{ src, want string }{
			{"insert into t values (?, 7 % 4)", ""},
			{"insert into t values (7 % 4)", ""},
			{"insert into t values (?4, 7 % 4)", note + "a number that it does not have, such as ?5"},
			{"insert into t values (?32766, ?1, 7 % 4)", note + "a number that it does not have, such as ?2"},
			// A parameter after the refusal can be one that s4ql refuses.
			{"insert into t values (7 % 4, ?32767)", note + "a number that it does not have, such as ?1"},
			{"insert into t values (7 % 4, ?3, :40000)", note + "a number that it does not have, such as ?4"},
			{"insert into t values (7 % 4, ?99999999999999999999, ?32766)", note + "a number that it does not have, such as ?1"},
			{"insert into t values (7 % 4, #a)", note + "a name that it does not have, such as :value"},
			{"insert into t values (7 % 4, :a)", note + "a name that it does not have, such as :value"},
			{"insert into t values (7 % 4, @value, @value2)", note + "a name that it does not have, such as @value3"},
			{"insert into t values ($1, 7 % 4)", note + "?1, ?2, and so on, also in place of every parameter of the statement"},
			{"select a from t where b glob :a", ""},
			{"select a from t where b between :a and :b", ""},
		} {
			_, err := stmt.Check(tc.src)
			var refused *stmt.NotSupportedError
			is.True(t, errors.As(err, &refused), tc.src)
			_, got, _ := strings.Cut(refused.What, "; a statement has")
			_, want, _ := strings.Cut(tc.want, "; a statement has")
			is.Equal(t, want, got, tc.src)
		}
	})
}

// TestBody_besideNames checks what the statement that replaces one with a body beside another table says of
// arguments, whose order can change with the text only for names.
func TestBody_besideNames(t *testing.T) {
	const around = "select x.k from u join (select k from t where v > %v) as x on x.k = u.k and u.k2 < %v where u.v = %v"
	for _, tc := range []struct {
		parameters []any
		says       string
	}{
		{[]any{"?", "?", "?"}, ", with the arguments in the order 2, 1, 3"},
		{[]any{"?1", "?2", "?3"}, ""},
		{[]any{":a", ":b", ":c"}, ", with the arguments by name, or by position in the order :b, :a, :c"},
		{[]any{":a", ":a", ":c"}, ""},
		// SQLite numbers these by their place, so the statement to write has them as numbers.
		{[]any{"$1", "$2", "$3"}, ""},
	} {
		src := fmt.Sprintf(around, tc.parameters...)
		_, err := stmt.Check(src)
		is.True(t, err != nil, src)
		_, after, found := strings.Cut(err.Error(), "with each column named as its table spells it")
		is.True(t, found, err.Error())
		says, rest, _ := strings.Cut(after, "; each JOIN")
		is.Equal(t, tc.says, says, src)
		_, rest, _ = strings.Cut(rest, ":\n")
		sql, _, _ := strings.Cut(rest, "\n")
		s, err := stmt.Check(sql)
		is.NotError(t, err, sql)
		if s.ParameterNames() != nil {
			checkParameters(t, sql, s)
		}
	}
}

// TestBody_besideMisnumbered checks that a statement with names of digits that SQLite gives other numbers, some
// of them after the body, gets no statement to write, which would take its arguments in another order.
func TestBody_besideMisnumbered(t *testing.T) {
	const around = "select x.k from u join (select k from t where v > %v) as x on x.k = u.k and u.k2 < %v where u.v > %v"
	for _, parameters := range [][]any{{"$1", "$3", "$2"}, {"$1", "$3", "$1"}, {"$1", ":1", "$2"}, {"$1", "$02", "$3"}, {"$a", "$3", "$b"}} {
		src := fmt.Sprintf(around, parameters...)
		_, err := stmt.Check(src)
		is.True(t, err != nil && strings.Contains(err.Error(), "; no rewrite as one statement is known"), fmt.Sprint(src, ": ", err))
	}
}

func TestPlantMix(t *testing.T) {
	names := func(src string, prefixes bool) string {
		_, err := stmt.Check(src)
		s, err := stmt.PlantMix(src, err, prefixes)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("%q", s.ParameterNames())
	}

	t.Run("should take parameters of any kinds with the numbers that SQLite gives them", func(t *testing.T) {
		for _, src := range []string{"select ?1, ?", "select :a, ?1, ?", "select @a, :a, ?5, $b, ?"} {
			_, want, err := sqliteParameters(t, parametersIn(src))
			is.NotError(t, err)
			is.Equal(t, fmt.Sprintf("%q", want), names(src, false), src)
		}
	})

	t.Run("should take only names of several prefixes, and one name for one parameter, where asked to", func(t *testing.T) {
		is.Equal(t, `[":a" ":b"]`, names("select :a, @b, $a", true))
		_, err := stmt.Check("select :a, ?1")
		is.Equal(t, err.Error(), names("select :a, ?1", true))
	})

	t.Run("should give back the error of any other text", func(t *testing.T) {
		is.Equal(t, `near "selec": syntax error`, names("selec", false))
		is.Equal(t, "s4ql: not supported: VACUUM (at offset 0)", names("vacuum", false))
	})
}
