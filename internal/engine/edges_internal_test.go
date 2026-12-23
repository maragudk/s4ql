package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestExpandStars(t *testing.T) {
	t.Run("should write the columns of no star after the one that passes the limit of result columns", func(t *testing.T) {
		table := s4qlpb.CreateTable_builder{}
		for i := range maxResultColumns {
			table.Columns = append(table.Columns, s4qlpb.Column_builder{Name: new(fmt.Sprint("a\x00c", i))}.Build())
		}
		star := ResultColumn{Star: true}
		for _, c := range []struct {
			stars, columns int
		}{
			{stars: 1, columns: maxResultColumns},
			{stars: 2, columns: 2 * maxResultColumns},
			{stars: 5, columns: 2 * maxResultColumns},
		} {
			p := &Project{}
			for range c.stars {
				p.Results = append(p.Results, star)
			}
			p, _, missing := expandStars(p, nil, table.Build())
			is.NotError(t, missing)
			is.Equal(t, c.columns, len(p.Results), fmt.Sprint(c.stars))
		}
	})
}

// indexesTx fails to read the indexes of the table of a name, and records the call as [fakeTx] does.
type indexesTx struct {
	fakeTx
	name string
	err  error
}

func (x indexesTx) indexes(ctx context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	if name == x.name {
		x.f.calls = append(x.f.calls, "indexes "+name)
		return nil, x.err
	}
	return x.fakeTx.indexes(ctx, name)
}

func TestNestedLoop_withoutLookup(t *testing.T) {
	// build the query of src over tables whose indexes cannot be read for the one that fails names, and
	// give the reads of indexes that it makes and its error.
	build := func(t *testing.T, src, fails string, err error) ([]string, error) {
		t.Helper()
		s, checkErr := stmt.Check(src)
		is.NotError(t, checkErr, src)
		f := newFake().with("a", []string{"k", "x"}).with("b", []string{"k", "x"})
		_, err = buildQuery(t.Context(), indexesTx{fakeTx: fakeTx{f}, name: fails, err: err}, NewPlan(s).(*Query), nil, 1_000_000_000, expr.Env{}, reading{})
		return slices.DeleteFunc(f.calls, func(c string) bool { return !strings.HasPrefix(c, "indexes ") }), err
	}
	failure := errors.New("the store is on holiday")

	t.Run("should give the error of the read of the indexes of the outer table, which the advice depends on", func(t *testing.T) {
		const src = "select a.x from a join b on a.x = b.x"
		reads, err := build(t, src, "", nil)
		is.Error(t, stmt.ErrNotSupported, err)
		is.EqualSlice(t, []string{"indexes b", "indexes a"}, reads)
		_, err = build(t, src, "a", failure)
		is.Error(t, failure, err)
	})

	t.Run("should not read the indexes of the left table of a left join, whose advice does not depend on them", func(t *testing.T) {
		reads, err := build(t, "select a.x from a left join b on a.x = b.x", "a", failure)
		is.Error(t, stmt.ErrNotSupported, err)
		is.EqualSlice(t, []string{"indexes b"}, reads)
	})
}

func TestCondition_in_limit(t *testing.T) {
	t.Run("should take an element whose record is as long as the limit, none that is longer, and any for a limit of 0, as the check of a constant element does", func(t *testing.T) {
		in := func(v *s4qlpb.Value, limit int) (bool, error) {
			return condition{op: stmt.OpIn, list: []condition{{position: 0, value: v}}}.in([]*s4qlpb.Value{v}, limit)
		}
		for _, v := range []*s4qlpb.Value{s4qlpb.Value_builder{Text: new("a")}.Build(), s4qlpb.Value_builder{Blob: []byte("a")}.Build()} {
			for limit, ok := range []bool{0: true, 1: false, 2: false, 3: true, 4: true} {
				found, err := in(v, limit)
				is.Equal(t, ok, found, fmt.Sprint(limit))
				is.Equal(t, ok, checkInRecordLength(v, limit) == nil, fmt.Sprint(limit))
				if ok {
					is.NotError(t, err, fmt.Sprint(limit))
				} else {
					is.True(t, err != nil && strings.Contains(err.Error(), "string or blob too big"), fmt.Sprint(limit))
				}
			}
		}
	})
}

func TestBuildQuery_misplacedNodes(t *testing.T) {
	refused := func(t *testing.T, want, src string, change func(*Project)) {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err)
		q := NewPlan(s).(*Query)
		change(q.Root.(*Project))
		_, err = buildQuery(t.Context(), fakeTx{newFake().with("t", []string{"k"}, []int64{1})}, q, nil, 1_000_000_000, expr.Env{}, reading{})
		is.Error(t, ErrInternal, err)
		is.Equal(t, "s4ql: internal error: "+want, err.Error())
	}

	t.Run("should give an internal error for a LIMIT over an aggregate without GROUP BY, which the pass after the parser refuses", func(t *testing.T) {
		refused(t, "an aggregate of a node of type *engine.Scan", "select count(*) from t", func(p *Project) {
			p.Source = &Limit{Source: p.Source, Count: &Integer{Value: 1}}
		})
	})

	t.Run("should give an internal error for a star beside an aggregate, which the pass after the parser refuses", func(t *testing.T) {
		refused(t, "* in an aggregate projection", "select count(*) from t", func(p *Project) {
			p.Results = append(p.Results, ResultColumn{Star: true})
		})
	})
}
