package stmt_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// checkForeignKeys of a statement in src, whose names it gives: the offset of each is that of its REFERENCES
// or its FOREIGN, they come in the order of the text, and each names no column twice.
func checkForeignKeys(t testing.TB, src string, keys []stmt.ForeignKey) []stmt.Name {
	t.Helper()
	var names []stmt.Name
	last := -1
	for _, k := range keys {
		word := "foreign"
		if k.OfColumn {
			word = "references"
			is.Equal(t, 1, len(k.Columns), src)
		}
		if k.Offset <= last || !strings.HasPrefix(strings.ToLower(src[k.Offset:]), word) {
			t.Fatalf("%q: a foreign key at %v after one at %v", src, k.Offset, last)
		}
		last = k.Offset
		if len(k.Columns) == 0 || len(k.ParentColumns) == 0 {
			t.Fatalf("%q: a foreign key of %v columns to %v", src, len(k.Columns), len(k.ParentColumns))
		}
		for _, columns := range [][]stmt.Name{k.Columns, k.ParentColumns} {
			seen := map[string]bool{}
			for _, n := range columns {
				is.True(t, !seen[n.Fold()], src)
				seen[n.Fold()] = true
			}
		}
		names = slices.Concat(names, k.Columns, []stmt.Name{k.Parent}, k.ParentColumns)
	}
	return names
}

// keyTexts of the keys, as "a,b -> p(x,y) CASCADE", with a star for one of a column.
func keyTexts(keys []stmt.ForeignKey) []string {
	texts := []string{}
	for _, k := range keys {
		values := func(names []stmt.Name) string {
			var all []string
			for _, n := range names {
				all = append(all, n.Value)
			}
			return strings.Join(all, ",")
		}
		star := ""
		if k.OfColumn {
			star = "*"
		}
		text := fmt.Sprintf("%v%v -> %v(%v) %v", values(k.Columns), star, k.Parent.Value, values(k.ParentColumns), k.OnDelete)
		if k.OnUpdate == stmt.UpdateCascade {
			text += ", ON UPDATE CASCADE"
		}
		texts = append(texts, text)
	}
	return texts
}

func TestCheck_foreignKeys(t *testing.T) {
	const tail = ") strict, without rowid"
	for _, test := range []struct {
		src  string
		want []string
	}{
		{"create table c (k int primary key, a int references p (x)" + tail, []string{"a* -> p(x) NO ACTION"}},
		{"create table c (k int primary key references p (x)" + tail, []string{"k* -> p(x) NO ACTION"}},
		{`create table c (k int primary key, a int not null default 1 REFERENCES "p q" ("X y") On Delete Cascade references q (y)` + tail, []string{"a* -> p q(X y) CASCADE", "a* -> q(y) NO ACTION"}},
		{"create table c (k int primary key, a int references p (x) on delete set null default null, b int references p (x) on delete no action" + tail, []string{"a* -> p(x) SET NULL", "b* -> p(x) NO ACTION"}},
		{"create table c (k int primary key, a int, b int, foreign key (a, B) references p (x, y) on delete cascade, foreign key (b) references c (k)" + tail, []string{"a,B -> p(x,y) CASCADE", "b -> c(k) NO ACTION"}},
		{"create table c (k int, a int unique references c (k), foreign key (k) references p (x), primary key (k), foreign key (a) references p (y)" + tail, []string{"a* -> c(k) NO ACTION", "k -> p(x) NO ACTION", "a -> p(y) NO ACTION"}},
		{"create table c (k int primary key, a int, unique (a) foreign key (a) references p (x)" + tail, []string{"a -> p(x) NO ACTION"}},
		{"create table c (k int primary key references p (x) On Update Cascade, a int not null references c (k) on delete cascade on update no action" + tail, []string{"k* -> p(x) NO ACTION, ON UPDATE CASCADE", "a* -> c(k) CASCADE"}},
		{"create table c (k int primary key, a int, foreign key (a, k) references p (x, y) on update cascade on delete no action, foreign key (a) references p (x) on update cascade" + tail, []string{"a,k -> p(x,y) NO ACTION, ON UPDATE CASCADE", "a -> p(x) NO ACTION, ON UPDATE CASCADE"}},
	} {
		t.Run("should read the keys of "+test.src, func(t *testing.T) {
			o, s := verify(t, test.src)
			is.Equal(t, supported, o)
			is.EqualSlice(t, test.want, keyTexts(s.(*stmt.CreateTable).ForeignKeys))
		})
	}

	t.Run("should read the keys of an added column", func(t *testing.T) {
		o, s := verify(t, "alter table c add a int references p (x) on delete set null references c (k) on update cascade default null;")
		is.Equal(t, supported, o)
		is.EqualSlice(t, []string{"a* -> p(x) SET NULL", "a* -> c(k) NO ACTION, ON UPDATE CASCADE"}, keyTexts(s.(*stmt.AddColumn).ForeignKeys))
	})

	// SQLite's errors of the columns, which verify compares with SQLite, with the canonical text too.
	for _, test := range []struct{ src, message string }{
		{"create table c (k int primary key, a int references p (x, y)" + tail, "foreign key on a should reference only one column of table p"},
		{`create table c (k int primary key, "a b" int references "p q" (x, y)` + tail, `foreign key on a b should reference only one column of table "p q"`},
		{"create table c (k int primary key, a int references p (x, y) default (k)" + tail, "foreign key on a should reference only one column of table p"},
		{"create table c (k int primary key, a int default (k) references p (x, y)" + tail, "default value of column [a] is not constant"},
		{"create table c (k int primary key, a int references p (x, y), A int" + tail, "foreign key on a should reference only one column of table p"},
		{"create table c (k int primary key, a int, A int references p (x, y)" + tail, "duplicate column name: A"},
		{"create table c (k int primary key, a int, foreign key (a) references p (x, y)" + tail, "number of columns in foreign key does not match the number of columns in the referenced table"},
		{"create table c (k int primary key, a int, foreign key (zz, a) references p (x)" + tail, "number of columns in foreign key does not match the number of columns in the referenced table"},
		{`create table c (k int primary key, a int, foreign key (a, "z z", y) references p (x, y, z)` + tail, `unknown column "z z" in foreign key definition`},
		{"create table c (k int primary key, a int, foreign key (zz) references p (x), unique (yy)" + tail, `unknown column "zz" in foreign key definition`},
		{"create table c (k int primary key, a int, unique (yy), foreign key (zz) references p (x)" + tail, "no such column: yy"},
		{"create table c (k int, a int, unique (a), foreign key (zz) references p (x), primary key (yy)" + tail, `unknown column "zz" in foreign key definition`},
		{"create table c (k int, a int, primary key (yy), foreign key (zz) references p (x)" + tail, "no such column: yy"},
		{"create table c (k integer primary key, a int, foreign key (zz) references p (x), unique (yy)" + tail, `unknown column "zz" in foreign key definition`},
	} {
		t.Run("should give SQLite's error for "+test.src, func(t *testing.T) {
			o, s := verify(t, test.src)
			is.Equal(t, supported, o)
			e := s.(*stmt.CreateTable).ColumnsError()
			is.True(t, e != nil)
			is.Equal(t, test.message, e.Message)
		})
	}

	for _, test := range []struct{ src, message string }{
		{"alter table c add a int references p (x, y)", "foreign key on a should reference only one column of table p"},
		{"alter table c add a int primary key references p (x, y)", "foreign key on a should reference only one column of table p"},
		{"alter table c add a int default (?) references p (x, y)", "default value of column [a] is not constant"},
	} {
		t.Run("should give SQLite's error for "+test.src, func(t *testing.T) {
			_, s := verify(t, test.src)
			e := s.(*stmt.AddColumn).ColumnError("c", []string{"k"})
			is.True(t, e != nil)
			is.Equal(t, test.message, e.Message)
		})
	}

	// SQLite's errors of an added column on a table with a row.
	for _, test := range []struct{ src, message string }{
		{"alter table c add a int references p (x) default 1", "Cannot add a REFERENCES column with non-NULL default value"},
		{"alter table c add a int not null default (1 + 1) references p (x)", "Cannot add a column with non-constant default"},
		{"alter table c add a int default (cast(1 as int)) references p (x)", "Cannot add a REFERENCES column with non-NULL default value"},
		{"alter table c add a int not null default (cast(null as int)) references p (x)", "Cannot add a NOT NULL column with default value NULL"},
		{"alter table c add a int not null references p (x)", "Cannot add a NOT NULL column with default value NULL"},
		{"alter table c add a int not null default null references p (x)", "Cannot add a NOT NULL column with default value NULL"},
		{"alter table c add a int references p (x) default null", ""},
	} {
		t.Run("should give SQLite's error on a table with a row for "+test.src, func(t *testing.T) {
			o, s := verify(t, test.src)
			is.Equal(t, supported, o)
			got := ""
			if e := s.(*stmt.AddColumn).RowsError(); e != nil {
				got = e.Message
			}
			is.Equal(t, test.message, got)
		})
	}

	columns := func(n int) string {
		var names []string
		for i := range n {
			names = append(names, fmt.Sprint("c", i))
		}
		return strings.Join(names, ", ")
	}
	for _, test := range []struct{ keys, what, at string }{
		{"a int references p", "REFERENCES without the columns of the parent; name them, as in REFERENCES p (id)", ") strict"},
		{"a int references p on delete cascade", "REFERENCES without the columns of the parent; name them, as in REFERENCES p (id)", "on delete"},
		{"a int references p (x) on delete restrict", "ON DELETE RESTRICT; ", "on delete"},
		{"a int references p (x) on delete set default", "ON DELETE SET DEFAULT; ", "on delete"},
		{"a int references p (x) on update restrict", "ON UPDATE RESTRICT; ", "on update"},
		{"a int references p (x) on update cascade on delete cascade on UPDATE no action", "second ON UPDATE of a FOREIGN KEY; ", "on UPDATE"},
		{"a int references p (x) on update set null", "ON UPDATE SET NULL; ", "on update"},
		{"a int references p (x) on update set default", "ON UPDATE SET DEFAULT; ", "on update"},
		{"a int references p (x) on insert cascade", "ON INSERT of a FOREIGN KEY; ", "on insert"},
		{"a int references p (x) on delete cascade on DELETE no action", "second ON DELETE of a FOREIGN KEY; ", "on DELETE"},
		{"a int references p (x) match full", "MATCH; ", "match"},
		{"a int references p (x) deferrable initially deferred", "DEFERRABLE INITIALLY DEFERRED; ", "deferrable"},
		{"a int references p (x) deferrable", "DEFERRABLE without INITIALLY DEFERRED; ", "deferrable"},
		{"a int references p (x) deferrable initially immediate", "DEFERRABLE without INITIALLY DEFERRED; ", "deferrable"},
		{"a int references p (x) not deferrable initially deferred", "NOT DEFERRABLE; ", "not deferrable"},
		{"a int, foreign key (a) references p (x) deferrable initially deferred", "DEFERRABLE INITIALLY DEFERRED; ", "deferrable"},
		{"a int constraint c references p (x)", "CONSTRAINT name of a FOREIGN KEY; ", "constraint"},
		{"a int, constraint c foreign key (a) references p (x)", "CONSTRAINT name of a FOREIGN KEY; ", ", constraint"},
		{"a int, foreign key (a, A) references p (x, y)", "column named twice in a FOREIGN KEY; ", "A)"},
		{"a int, b int, foreign key (a, b) references p (x, X)", "column named twice in a FOREIGN KEY; ", "X)"},
		{"a int, foreign key (" + columns(251) + ") references p (x)", "more than 250 columns in a FOREIGN KEY", "c250"},
		{"a int, foreign key ([a]) references p (x)", "name in brackets", "[a]"},
		{"a int, foreign key (a) references main.p (x)", "", ""},
		{"a int references sqlite_schema (x)", "reserved table name", "sqlite_schema"},
		{"a int not null references p (x) on delete set null", "ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY; ", "references"},
		{"a int references p (x) on delete set null not null", "ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY; ", "references"},
		{"a int, foreign key (a, k) references p (x, y) on delete set null", "ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY; ", "foreign"},
		{"a int references p (x) on delete set null REFERENCES q (x) on delete cascade", "ON DELETE SET NULL and another action of two FOREIGN KEYs with the same column; leave ON DELETE SET NULL out, and if no DELETE reaches a row by both, before a DELETE that does not read its columns, in the same transaction, set them to NULL in the rows that reference a deleted row by that FOREIGN KEY, with an UPDATE", "REFERENCES"},
		{"a int references p (x) on delete cascade, b int, foreign key (b, A) references q (x, y) on delete set null", "ON DELETE SET NULL and another action of two FOREIGN KEYs with the same column; leave ON DELETE SET NULL out, and if no DELETE reaches a row by both, before a DELETE that does not read its columns, in the same transaction, set them to NULL in the rows that reference a deleted row by that FOREIGN KEY, with an UPDATE", "foreign"},
	} {
		t.Run("should refuse "+test.keys[:min(len(test.keys), 100)], func(t *testing.T) {
			src := "create table c (k int primary key, " + test.keys + tail
			_, _ = verify(t, src)
			_, err := stmt.Check(src)
			if test.what == "" {
				is.True(t, err != nil)
				return
			}
			e, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok, fmt.Sprint(err))
			is.True(t, strings.HasPrefix(e.What, test.what), e.What)
			is.Equal(t, strings.Index(src, test.at), e.Offset)
		})
	}

	t.Run("should take keys with a column in common that both cascade, or of which one does nothing", func(t *testing.T) {
		for _, keys := range []string{
			"a int references p (x) on delete cascade references q (x) on delete cascade",
			"a int references p (x) on delete set null references q (x)",
			"a int references p (x) references q (x) on delete set null",
			"a int references p (x) on delete set null, b int references p (x) on delete set null",
		} {
			o, _ := verify(t, "create table c (k int primary key, "+keys+tail)
			is.Equal(t, supported, o, keys)
		}
	})

	t.Run("should do what SQLite does for random foreign keys among the other constraints", func(t *testing.T) {
		r := rand.New(rand.NewPCG(*seed, 7))
		c := counts{}
		n := 3000
		if slow() {
			n = 300
		}
		pick := func(of ...string) string { return of[r.IntN(len(of))] }
		list := func() string {
			names := []string{"k", "a", `"b"`, "zz", "A"}
			r.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
			return strings.Join(names[:1+r.IntN(2)], ", ")
		}
		references := func() string {
			return fmt.Sprint("references ", pick("p", `"p q"`, "c", "C"), " (", list(), ")", pick("", "", " on delete cascade", " on delete set null", " on delete no action", " on delete restrict", " on update cascade", " on update no action", " on update set null"))
		}
		for range n {
			var parts []string
			for _, name := range []string{"k", "a", "b"} {
				column := name + " " + pick("int", "integer", "text")
				for range r.IntN(3) {
					column += " " + pick("not null", "unique", "default null", references(), references(), references())
				}
				parts = append(parts, column)
			}
			constraints := []string{"primary key (" + pick("k", "k", "k", "k, a", "yy") + ")"}
			for range r.IntN(3) {
				constraints = append(constraints, pick("unique ("+list()+")", "foreign key ("+list()+") "+references(), "foreign key ("+list()+") "+references()))
			}
			r.Shuffle(len(constraints), func(i, j int) { constraints[i], constraints[j] = constraints[j], constraints[i] })
			o, s := verify(t, "create table c ("+strings.Join(append(parts, constraints...), ", ")+tail)
			c[o]++
			if ct, ok := s.(*stmt.CreateTable); ok && ct.ColumnsError() == nil && ct.ForeignKeys != nil {
				c[-1]++
			}
		}
		t.Logf("%v, and %v tables with foreign keys and no error", c, c[-1])
		// 147 of the 3,000 are such tables. Most others have a form that is refused.
		is.True(t, c[-1] > n/30, c.String())
		is.True(t, c[supported]-c[-1] > n/20, c.String())
	})
}
