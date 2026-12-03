package stmttest_test

import (
	"math/rand/v2"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestGenerator_given(t *testing.T) {
	pools, err := stmttest.NamePools()
	is.NotError(t, err)

	lowerCol := stmt.Expression{
		Kind:     stmt.ExprCall,
		Function: stmt.FuncLower,
		Operands: []stmt.Expression{{Kind: stmt.ExprColumn, Column: stmt.Name{Raw: "s"}}},
	}
	concatText := stmt.Expression{
		Kind: stmt.ExprConcat,
		Operands: []stmt.Expression{
			{Kind: stmt.ExprValue, Value: stmt.Text("a")},
			{Kind: stmt.ExprValue, Value: stmt.Text("b")},
		},
	}
	one := stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Integer(1)}

	t.Run("should panic on text nested inside arithmetic", func(t *testing.T) {
		cases := []struct {
			name string
			expr stmt.Expression
		}{
			{name: "call under negate", expr: stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{lowerCol}}},
			{name: "concat under negate", expr: stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{concatText}}},
			{name: "call as left operand of add", expr: stmt.Expression{Kind: stmt.ExprAdd, Operands: []stmt.Expression{lowerCol, one}}},
			{name: "call as right operand of add", expr: stmt.Expression{Kind: stmt.ExprAdd, Operands: []stmt.Expression{one, lowerCol}}},
			{name: "concat as left operand of multiply", expr: stmt.Expression{Kind: stmt.ExprMultiply, Operands: []stmt.Expression{concatText, one}}},
			{name: "concat as right operand of subtract", expr: stmt.Expression{Kind: stmt.ExprSubtract, Operands: []stmt.Expression{one, concatText}}},
			{name: "call deeply nested under negate and add", expr: stmt.Expression{
				Kind:     stmt.ExprNegate,
				Operands: []stmt.Expression{{Kind: stmt.ExprAdd, Operands: []stmt.Expression{one, lowerCol}}},
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				g := stmttest.NewGenerator(rand.New(rand.NewPCG(1, 2)), pools)
				g.Update = func(stmt.Name) ([]stmt.Assignment, []stmt.Condition) {
					return []stmt.Assignment{{Column: stmt.Name{Raw: "v"}, Value: stmt.Term{Expression: tc.expr}}}, nil
				}
				var recovered any
				func() {
					defer func() { recovered = recover() }()
					g.CallOf(stmttest.KindUpdate)
				}()
				is.Equal(t, "stmttest: text in arithmetic, which the statement pass refuses", recovered)
			})
		}
	})

	t.Run("should allow text at the top of an assignment and inside select list comparisons", func(t *testing.T) {
		g := stmttest.NewGenerator(rand.New(rand.NewPCG(3, 4)), pools)
		g.Update = func(stmt.Name) ([]stmt.Assignment, []stmt.Condition) {
			return []stmt.Assignment{
				{Column: stmt.Name{Raw: "s"}, Value: stmt.Term{Expression: lowerCol}},
				{Column: stmt.Name{Raw: "t"}, Value: stmt.Term{Expression: concatText}},
			}, nil
		}
		src, _, _ := g.CallOf(stmttest.KindUpdate)
		_, err := stmt.Check(src)
		is.NotError(t, err, src)

		g.Results = func(stmt.Name) ([]stmt.ResultColumn, bool) {
			return []stmt.ResultColumn{
				{Value: stmt.Term{Expression: stmt.Expression{
					Kind:     stmt.ExprCompare,
					Operator: stmt.OpEqual,
					Operands: []stmt.Expression{lowerCol, concatText},
				}}},
				{Value: stmt.Term{Expression: stmt.Expression{
					Kind:     stmt.ExprIsNull,
					Operator: stmt.OpIsNull,
					Operands: []stmt.Expression{lowerCol},
				}}},
			}, false
		}
		src, _, _ = g.CallOf(stmttest.KindSelect)
		_, err = stmt.Check(src)
		is.NotError(t, err, src)
	})
}
