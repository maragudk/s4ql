package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// failsAfter is a writer whose lookups of a table and of its indexes fail after the first left of them, the first that fails with
// errLookUp and those after it with another error.
type failsAfter struct {
	fakeTx
	left *int
}

var errLookUp = errors.New("the lookup fails")

func (f failsAfter) fails() error {
	*f.left--
	switch {
	case *f.left >= 0:
		return nil
	case *f.left == -1:
		return errLookUp
	}
	return errors.New("a lookup after the one that failed")
}

func (f failsAfter) table(ctx context.Context, name string) (*s4qlpb.CreateTable, error) {
	if err := f.fails(); err != nil {
		return nil, err
	}
	return f.fakeTx.table(ctx, name)
}

func (f failsAfter) indexes(ctx context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	if err := f.fails(); err != nil {
		return nil, err
	}
	return f.fakeTx.indexes(ctx, name)
}

func TestKeptRun(t *testing.T) {
	t.Run("should pass on the error of a lookup, whichever it is, in the first run of a statement and in one that takes its names", func(t *testing.T) {
		for _, src := range []string{
			"select v from t where v > 1 order by v",
			"select v from t where k in (select j from u where x = 1) order by v, k",
			"select v, (select max(x) from u where j = t.k) from t order by v, k",
			"update t set v = 2 where k = 1",
			"update t set v = 2 where k in (select j from u where x = 1)",
			"update t set v = 2 where k in (select j from u where x = t.v)",
			"update t set v = (select max(x) from u) where exists (select 1 from u where j = t.k)",
			"delete from t where k in (select j from u where x = 1)",
			"insert into t (k, v) values (3, 4) on conflict (k) do update set v = 5",
			"insert into t select j, x from u order by j",
		} {
			f := newFake().with("t", []string{"k", "v"}, []int64{1, 2}, []int64{2, 3}).with("u", []string{"j", "x"}, []int64{1, 1}).index("t_v", "t", 1).index("u_x", "u", 1)
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			p := NewPlan(s)
			e := &Engine{}
			// build the statement with what its runs before have kept, and lookups of which the first n alone succeed, and
			// report whether one failed. Its error is that of the lookup, or the one of a set of values, which a fake cannot
			// hold.
			build := func(k *keptRun, n int) (bool, error) {
				how := reading{e: e, kept: k, usage: &core.SpoolUsage{}, sets: &[]closer{}, ordered: &[]string{}}
				w := failsAfter{fakeTx: fakeTx{f}, left: &n}
				if q, ok := p.(*Query); ok {
					how.returns = true
					_, err := buildQuery(t.Context(), w, q, nil, 1_000_000_000, expr.Env{}, how)
					return n < 0, err
				}
				_, err := buildSink(t.Context(), w, p, nil, bugs{}, 1_000_000_000, expr.Env{}, how)
				return n < 0, err
			}
			first := &keptRun{e: e, planned: &planned{}}
			_, want := build(first, 1000)
			is.True(t, want == nil || want.Error() == "s4ql: internal error: missing value set", fmt.Sprint(src, ": ", want))
			is.NotNil(t, first.named, src)
			for _, from := range []*resolution{nil, first.named} {
				n := 0
				for ; ; n++ {
					failed, err := build(&keptRun{e: e, planned: &planned{}, from: from}, n)
					if !failed {
						is.Equal(t, fmt.Sprint(want), fmt.Sprint(err), src)
						break
					}
					is.Error(t, errLookUp, err, src)
				}
				is.True(t, n > 0 || from != nil, src)
			}
		}
	})
}
