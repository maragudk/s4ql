package stmt_test

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// rewriteOf the refusal of src.
func rewriteOf(t *testing.T, src string) stmt.Rewrite {
	t.Helper()
	_, err := stmt.Check(src)
	refused, ok := errors.AsType[*stmt.NotSupportedError](err)
	is.True(t, ok, src)
	return refused.Rewrite
}

func TestCheck_rewrite(t *testing.T) {
	for _, test := range []struct {
		name, src string
		want      stmt.Rewrite
	}{
		{"should write every refused form of the statement at once", "SELECT k FROM t WHERE k BETWEEN 1 AND 2 AND NOT s IS 'x'",
			stmt.Rewrite{SQL: "SELECT k FROM t WHERE k >= 1 AND k <= 2 AND (s <> 'x' OR s IS NULL)"}},
		{"should name the arguments of the statement by their numbers", "select k from t where k = ?2 and n = ?1",
			stmt.Rewrite{SQL: "select k from t where k = ? and n = ?", Arguments: "2, 1"}},
		{"should name the arguments of the statement by their names", "select k from t where k = :id or n = :id",
			stmt.Rewrite{SQL: "select k from t where k = ? or n = ?", Arguments: ":id, :id"}},
		{"should say what the statement is refused for in turn", "select k from t where k between 1 and 2 and s in ((select 'x'), 'y')",
			stmt.Rewrite{SQL: "select k from t where k >= 1 and k <= 2 and s in ((select 'x'), 'y')", Then: "subquery in an IN list; " + stmt.RefusalOf("subquery in an IN list").Advice}},
		{"should say what must hold for the statement", "select k from t where done is true",
			stmt.Rewrite{SQL: "select k from t where done <> 0", If: "if no table of it has a column named true or false"}},
		{"should give no statement where no rule changes the text", "select k from t where s glob 'x'", stmt.Rewrite{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, rewriteOf(t, test.src))
		})
	}

	t.Run("should keep the space around the commas of a select list", func(t *testing.T) {
		is.Equal(t, "select k , s\n, n from t where k = ?", rewriteOf(t, "select k , s\n, n from t where k = :id").SQL)
	})

	t.Run("should give a statement that parses, for drawn statements and for the example of every refusal", func(t *testing.T) {
		check := func(src string) {
			_, err := stmt.Check(src)
			if refused, ok := errors.AsType[*stmt.NotSupportedError](err); ok {
				is.NotError(t, stmt.RespellError(src, refused), src)
			}
		}
		for _, r := range stmt.Refusals {
			check(r.Example)
		}
		r := rand.New(rand.NewPCG(1, 0x4ef05a1))
		for range 5000 {
			check(stmttest.DrawRefused(r).Src)
		}
	})

	t.Run("should give no statement of more than 20,000 bytes", func(t *testing.T) {
		long := strings.Repeat(" ", 20_000)
		is.Equal(t, stmt.Rewrite{}, rewriteOf(t, "select k from t"+long+"where k between 1 and 2"))
	})
}

func TestRewrite_String(t *testing.T) {
	for _, test := range []struct {
		name    string
		rewrite stmt.Rewrite
		want    string
	}{
		{"should give nothing without a statement", stmt.Rewrite{If: "if x"}, ""},
		{"should give the statement on a line of its own", stmt.Rewrite{SQL: "select 1"}, "write this statement, which gives the same rows:\nselect 1\n"},
		{"should give what goes with the statement before it", stmt.Rewrite{SQL: "select 1", Arguments: "2, 1", If: "if x", Then: "y"},
			"write this statement, which gives the same rows if x, with the arguments in the order 2, 1; it is refused in turn for y:\nselect 1\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, test.rewrite.String())
		})
	}
}

func TestPlantRewrite(t *testing.T) {
	const between = "select k from t where k between 1 and 2"
	for _, test := range []struct {
		name, src, want string
		bug             stmt.RewriteBug
	}{
		{"should leave out the upper end of BETWEEN", between, "select k from t where k >= 1 and k < 2", stmt.RewriteBetweenOpen},
		{"should keep the statement that the bug does not touch", between, "select k from t where k >= 1 and k <= 2", stmt.RewriteRightInner},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := stmt.Check(test.src)
			refused, ok := errors.AsType[*stmt.NotSupportedError](stmt.PlantRewrite(test.src, err, test.bug))
			is.True(t, ok)
			is.Equal(t, test.want, refused.Rewrite.SQL)
		})
	}

	t.Run("should leave another error as it is", func(t *testing.T) {
		_, err := stmt.Check("select from")
		is.Equal(t, err, stmt.PlantRewrite("select from", err, stmt.RewriteBetweenOpen))
	})
}
