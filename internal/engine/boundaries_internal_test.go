package engine

import (
	"context"
	"fmt"
	"iter"
	"math"
	"testing"

	"google.golang.org/protobuf/proto"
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

	t.Run("should give an internal error for an aggregate of nothing, and for a projection of rows other than those of a scan", func(t *testing.T) {
		refused(t, "an aggregate of []", "select 1 from t", func(p *Project) { p.Source = &Aggregate{Source: p.Source} })
		refused(t, "a projection of a node of type *engine.Project", "select k from t", func(p *Project) { p.Source = &Project{Source: p.Source, Star: true} })
		refused(t, "a projection of a node of type *engine.Values", "select k from t where k = 1", func(p *Project) { p.Source.(*Filter).Source = &Values{} })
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
			for row, err := range cursorRows(bufferedSpool(t.Context(), &reusingSource{}, e, nil, nil, nil)) {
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

func TestAggInput_eval(t *testing.T) {
	t.Run("should give the internal error of an argument that has no source, and of a column that the row does not have", func(t *testing.T) {
		row := []*s4qlpb.Value{integer(1)}
		for _, c := range []struct {
			a   aggInput
			err string
		}{
			{a: aggInput{agg: stmt.AggCount, col: -1}, err: "an aggregate argument without a source"},
			{a: aggInput{agg: stmt.AggCount, col: 1}, err: "the column at 1 of a row of 1 values"},
			{a: aggInput{agg: stmt.AggCount, col: 2}, err: "the column at 2 of a row of 1 values"},
		} {
			v, err := c.a.eval(row)
			is.True(t, v == nil, c.err)
			is.Error(t, ErrInternal, err)
			is.Equal(t, "s4ql: internal error: "+c.err, err.Error())
		}
	})
}

func TestCloneValue(t *testing.T) {
	t.Run("should keep a blob of no bytes a blob, whichever way it was made", func(t *testing.T) {
		set := &s4qlpb.Value{}
		set.SetBlob(nil)
		encoded, err := proto.Marshal(set)
		is.NotError(t, err)
		read := &s4qlpb.Value{}
		is.NotError(t, proto.Unmarshal(encoded, read))
		for _, v := range []*s4qlpb.Value{set, read, s4qlpb.Value_builder{Blob: []byte{}}.Build()} {
			c := cloneValue(v)
			is.True(t, c != v)
			is.True(t, c.HasBlob())
			is.Equal(t, 0, len(c.GetBlob()))
		}
	})
}

func TestAggregate_sameGroup(t *testing.T) {
	t.Run("should give the internal error of keys of two types, and not take them for one group", func(t *testing.T) {
		a := &aggregate{group: []int{0}}
		text, blob := s4qlpb.Value_builder{Text: new("a")}.Build(), s4qlpb.Value_builder{Blob: []byte("a")}.Build()
		same, err := a.sameGroup([]*s4qlpb.Value{text}, []*s4qlpb.Value{blob})
		is.True(t, !same)
		is.Error(t, ErrInternal, err)
		is.Equal(t, "s4ql: internal error: a comparison of a value of kind text with one of kind blob", err.Error())
	})
}

func TestCondition_in(t *testing.T) {
	t.Run("should give the internal error of IN of a column that the row does not have, and of a value of no kind", func(t *testing.T) {
		for _, c := range []struct {
			c   condition
			err string
		}{
			{c: condition{position: 1}, err: "a condition of the column at 1 of a row of 1 values"},
			{c: condition{fixed: true, tested: &s4qlpb.Value{}}, err: "a value of kind not set in a comparison of an expression"},
		} {
			for _, op := range []stmt.Operator{stmt.OpIn, stmt.OpNotIn} {
				c.c.op, c.c.list = op, []condition{{position: 0, op: stmt.OpEqual, value: integer(2)}}
				ok, err := c.c.holds([]*s4qlpb.Value{integer(1)}, 1000)
				is.True(t, !ok, c.err)
				is.Error(t, ErrInternal, err)
				is.Equal(t, "s4ql: internal error: "+c.err, err.Error())
			}
		}
	})
}

func TestGroupInputs_columns(t *testing.T) {
	t.Run("should give the columns of the source and then one without a name for each key, as its rows hold them", func(t *testing.T) {
		g := &groupInputs{source: overwritingSource{}, width: 1, keys: make([]stmt.Expression, 2)}
		is.EqualSlice(t, []Column{{Name: "i"}, {}, {}}, g.columns())
	})
}

func TestSplitInteger(t *testing.T) {
	t.Run("should split an integer from 2^52 on in either direction, and no smaller one, as SQLite's kahanBabuskaNeumaierInit does", func(t *testing.T) {
		for _, c := range []struct {
			x      int64
			hi, lo float64
		}{
			{0, 0, 0}, {1, 1, 0}, {-1, -1, 0}, {16385, 16385, 0}, {-16385, -16385, 0},
			{1<<52 - 1, 1<<52 - 1, 0}, {-(1<<52 - 1), -(1<<52 - 1), 0},
			{1 << 52, 1 << 52, 0}, {-1 << 52, -1 << 52, 0},
			{1<<52 + 1, 1 << 52, 1}, {-(1<<52 + 1), -1 << 52, -1},
			{math.MaxInt64, 1<<63 - 16384, 16383}, {math.MinInt64, -1 << 63, 0},
		} {
			hi, lo := splitInteger(c.x)
			is.Equal(t, c.hi, hi, fmt.Sprint(c.x))
			is.Equal(t, c.lo, lo, fmt.Sprint(c.x))
		}
	})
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
