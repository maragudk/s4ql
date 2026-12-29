package core_test

import (
	"context"
	"math"
	"runtime"
	"slices"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestReadTx_Table_definitions(t *testing.T) {
	// seen is what a transaction gives of a table.
	type seen struct {
		table   *s4qlpb.CreateTable
		indexes []*s4qlpb.CreateIndex
	}
	type tables interface {
		Table(context.Context, string) (*s4qlpb.CreateTable, error)
		Indexes(context.Context, string) ([]*s4qlpb.CreateIndex, error)
	}
	see := func(t *testing.T, tx tables, name string) seen {
		t.Helper()
		ct, err := tx.Table(t.Context(), name)
		is.NotError(t, err)
		cis, err := tx.Indexes(t.Context(), name)
		is.NotError(t, err)
		return seen{ct, cis}
	}
	same := func(a, b seen) bool { return a.table == b.table && slices.Equal(a.indexes, b.indexes) }
	// readAt starts a reader of its own, whose connection has read nothing.
	readAt := func(t *testing.T, d *core.DB, name string) seen {
		t.Helper()
		r, err := startRead(t, d)
		is.NotError(t, err)
		s := see(t, r, name)
		is.NotError(t, r.Close(t.Context()))
		return s
	}

	t.Run("should give every connection one message for one definition of a table and of its indexes, and another once it changes", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), tableOf("t", 1, "k", "v")))
			is.NotError(t, tx.CreateTable(t.Context(), tableOf("u", 1, "k", "v")))
			is.NotError(t, tx.CreateIndex(t.Context(), indexOf("i", "t", 1)))
		})
		first := readAt(t, d, "t")
		is.True(t, same(first, readAt(t, d, "T")))
		is.True(t, !same(first, readAt(t, d, "u")))
		write(t, d, func(tx *core.Tx) {
			is.True(t, same(first, see(t, tx, "t")))
			is.NotError(t, tx.CreateIndex(t.Context(), indexOf("j", "u", 1)))
			// Of another table.
			is.True(t, same(first, see(t, tx, "t")))
		})
		is.True(t, same(first, readAt(t, d, "t")))

		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.DropIndex(t.Context(), "i"))
			dropped := see(t, tx, "t")
			is.True(t, dropped.table == first.table)
			is.Equal(t, 0, len(dropped.indexes))
			is.NotError(t, tx.AddColumn(t.Context(), s4qlpb.AddColumn_builder{Table: new("t"), Column: nullColumn("w")}.Build()))
			is.True(t, see(t, tx, "t").table != first.table)
		})
		is.True(t, readAt(t, d, "t").table != first.table)
	})

	t.Run("should give the message of the definition before a change that is rolled back", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		write(t, d, func(tx *core.Tx) { is.NotError(t, tx.CreateTable(t.Context(), tableOf("t", 1, "k", "v"))) })
		first := readAt(t, d, "t")
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		is.NotError(t, tx.Savepoint(t.Context()))
		is.NotError(t, tx.CreateIndex(t.Context(), indexOf("i", "t", 1)))
		is.True(t, !same(first, see(t, tx, "t")))
		is.NotError(t, tx.RollbackTo(t.Context()))
		is.True(t, same(first, see(t, tx, "t")))
		is.NotError(t, tx.DropTable(t.Context(), "t"))
		is.NotError(t, tx.CreateTable(t.Context(), tableOf("t", 1, "k", "w")))
		is.True(t, !same(first, see(t, tx, "t")))
		is.NotError(t, tx.Rollback(t.Context()))
		is.True(t, same(first, readAt(t, d, "t")))
	})

	t.Run("should tell apart definitions that differ in the sign of a zero, while the message of the first is held", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		of := func(value, operand float64) *s4qlpb.CreateTable {
			ct := withDefault(typedTable("t", s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_REAL), 1, value)
			return withExpression(ct, 2, operation(s4qlpb.Operator_OPERATOR_NEGATE, constant(operand)))
		}
		zero, negative := 0.0, math.Copysign(0, -1)
		var held []seen
		for _, test := range [][2]float64{{zero, zero}, {negative, zero}, {zero, negative}, {negative, negative}} {
			write(t, d, func(tx *core.Tx) {
				if held != nil {
					is.NotError(t, tx.DropTable(t.Context(), "t"))
				}
				is.NotError(t, tx.CreateTable(t.Context(), of(test[0], test[1])))
			})
			s := readAt(t, d, "t")
			for _, other := range held {
				is.True(t, s.table != other.table)
			}
			is.Equal(t, math.Signbit(test[0]), math.Signbit(s.table.GetColumns()[1].GetDefault().GetLiteral().GetReal()))
			held = append(held, s)
		}
		runtime.KeepAlive(held)
	})
}
