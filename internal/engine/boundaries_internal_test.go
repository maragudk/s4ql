package engine

import (
	"context"
	"iter"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// savepointTx counts the savepoints that a statement takes.
type savepointTx struct {
	fakeTx
	savepoints *int
}

func (x savepointTx) savepoint(context.Context) error {
	*x.savepoints++
	return nil
}

func TestUpdate_mayReplay(t *testing.T) {
	t.Run("should take a savepoint only for an update that SQLite runs in another order than that of the key", func(t *testing.T) {
		for _, c := range []struct {
			src        string
			savepoints int
		}{
			{src: "update t set w = 9 where k is null"},
			{src: "update t set w = 9 where k = 1"},
			{src: "update t set w = 9 where k > 1"},
			{src: "update t set w = 9"},
			// The index holds the column of SET, so SQLite collects the keys first.
			{src: "update t set i = 9 where i > 1"},
			{src: "update t set w = 9 where i > 1", savepoints: 1},
		} {
			f := newFake().with("t", []string{"k", "i", "w"}, []int64{1, 3, 1}, []int64{2, 2, 2}).index("ti", "t", 1)
			var savepoints int
			w := savepointTx{fakeTx: fakeTx{f}, savepoints: &savepoints}
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			sink, err := buildSink(t.Context(), w, NewPlan(s), nil, bugs{}, 1_000_000_000, expr.Env{}, reading{})
			is.NotError(t, err, c.src)
			_, err = runSavepointed(t.Context(), &report{}, w, sink)
			is.NotError(t, err, c.src)
			is.Equal(t, c.savepoints, savepoints, c.src)
		}
	})
}

func TestBuild_walkConditions(t *testing.T) {
	t.Run("should give the internal error of EXISTS of a subquery that the statement does not have", func(t *testing.T) {
		b := build{subs: &subqueries{list: []*inner{{number: 1}}}}
		_, err := b.walkConditions(t.Context(), []Condition{{Operator: stmt.OpExists, Value: &Exists{Number: 2}}}, nil, nil)
		is.Error(t, ErrInternal, err)
		is.Equal(t, "s4ql: internal error: the subquery 2 of a statement with 1", err.Error())
	})
}

func TestBuildQuery_otherPlans(t *testing.T) {
	name := stmt.Name{Value: "k"}
	// query of the text src, with its plan changed by change.
	query := func(t *testing.T, src string, change func(*Project)) (source, error) {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err)
		q := NewPlan(s).(*Query)
		change(q.Root.(*Project))
		f := newFake().with("t", []string{"k"}, []int64{1})
		return buildQuery(t.Context(), fakeTx{f}, q, nil, 1_000_000_000, expr.Env{}, reading{})
	}
	refused := func(t *testing.T, want, src string, change func(*Project)) {
		t.Helper()
		_, err := query(t, src, change)
		is.Error(t, ErrInternal, err)
		is.Equal(t, "s4ql: internal error: "+want, err.Error())
	}

	t.Run("should give an internal error for EXISTS of another value, of an expression, and of a column", func(t *testing.T) {
		const src = "select k from t where exists (select k from t)"
		where := func(p *Project) *Condition { return &p.Source.(*Filter).Conditions[0] }
		refused(t, "EXISTS of a value of type *engine.Integer", src, func(p *Project) { where(p).Value = &Integer{Value: 1} })
		refused(t, "EXISTS of a value of type *engine.Exists", src, func(p *Project) { where(p).Column = name })
		refused(t, "EXISTS of a value of type *engine.Exists", src, func(p *Project) {
			where(p).Expression = stmt.Expression{Kind: stmt.ExprColumn, Column: name, Span: stmt.Span{Start: 22, End: 23}}
		})
	})

	t.Run("should give an internal error for a column beside an aggregate without GROUP BY", func(t *testing.T) {
		refused(t, "a column in an aggregate projection", "select count(*) from t", func(p *Project) {
			p.Results = append(p.Results, ResultColumn{Column: name})
		})
	})

	t.Run("should give an internal error for an aggregate that the plan does not compute, and for count(*) of an argument", func(t *testing.T) {
		refused(t, "aggregate max missing from plan", "select count(*), max(k) from t", func(p *Project) {
			a := p.Source.(*Aggregate)
			a.Aggregates = a.Aggregates[:1]
		})
		refused(t, "count(*) with an argument", "select count(*) from t", func(p *Project) {
			p.Source.(*Aggregate).Aggregates[0].Argument = stmt.Expression{Kind: stmt.ExprColumn, Column: name, Span: stmt.Span{Start: 13, End: 14}}
		})
	})
}

func TestReadSpool(t *testing.T) {
	t.Run("should give an internal error once without an engine, and with one that has no spool", func(t *testing.T) {
		for _, e := range []*Engine{nil, {}} {
			var errs []error
			for row, err := range readSpool(t.Context(), &reusingSource{}, e, nil, nil, nil) {
				is.True(t, row == nil)
				errs = append(errs, err)
			}
			is.Equal(t, 1, len(errs))
			is.Error(t, ErrInternal, errs[0])
			is.Equal(t, "s4ql: internal error: missing read spool", errs[0].Error())
		}
	})
}

// overwritingSource gives the integers of a column, 0 standing for NULL, each in the same value.
type overwritingSource []int64

func (overwritingSource) scanned() *scan    { return nil }
func (overwritingSource) columns() []Column { return []Column{{Name: "i"}} }

func (o overwritingSource) rows(context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		v := &s4qlpb.Value{}
		for _, i := range o {
			v.SetInteger(i)
			if i == 0 {
				v.SetNull(&s4qlpb.Null{})
			}
			if !yield([]*s4qlpb.Value{v}, nil) {
				return
			}
		}
	}
}

func TestAggregate_groupsOfNull(t *testing.T) {
	t.Run("should keep the group of NULL apart from the next one, whose key comes in the same value", func(t *testing.T) {
		a := &aggregate{src: overwritingSource{0, 0, 7}, group: []int{0}, terms: []aggInput{{agg: stmt.AggCountStar, col: -1}}}
		var counts []int64
		for row, err := range a.rows(t.Context()) {
			is.NotError(t, err)
			counts = append(counts, row[0].GetInteger())
		}
		is.EqualSlice(t, []int64{2, 1}, counts)
	})
}
