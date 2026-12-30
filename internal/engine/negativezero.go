package engine

import (
	"fmt"
	"math"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// 0.0 and -0.0 are equal and not the same: a query shows which one it is given. Where two equal values stand for
// one, as in a group, which of the two that is would depend on the order in which the rows are read. So a REAL
// column holds no -0.0, and every write of one fails, as [checkNegativeZero] says.

// negativeZeroError is the error of a write of -0.0 into a REAL column: "s4ql: negative zero for the REAL column
// t.r". It matches [ErrNegativeZero] and [expr.ErrEvaluation] with [errors.Is], and is not SQLite's error, which
// stores the value.
type negativeZeroError struct {
	table, column string
}

func (e *negativeZeroError) Error() string {
	return fmt.Sprintf("%v for the REAL column %v.%v", ErrNegativeZero, e.table, e.column)
}

// Is reports whether target is [ErrNegativeZero] or [expr.ErrEvaluation].
func (e *negativeZeroError) Is(target error) bool {
	return target == ErrNegativeZero || target == expr.ErrEvaluation
}

// isNegativeZero reports whether v is -0.0.
func isNegativeZero(v *s4qlpb.Value) bool {
	r := v.GetReal()
	return r == 0 && v.HasReal() && math.Signbit(r)
}

// checkNegativeZero of the row of the table t: the error of the first column, in the order of the table, that has
// -0.0, or an open zero ([openZeroError]).
// The planted bugs let through the columns that planted reports.
func checkNegativeZero(t *s4qlpb.CreateTable, row []*s4qlpb.Value, planted func(position int) bool) error {
	for position, v := range row {
		if expr.IsOpenZero(v) {
			return &openZeroError{table: t.GetTable(), column: t.GetColumns()[position].GetName()}
		}
		if isNegativeZero(v) && !planted(position) {
			return &negativeZeroError{table: t.GetTable(), column: t.GetColumns()[position].GetName()}
		}
	}
	return nil
}
