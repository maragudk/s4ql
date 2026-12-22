package engine

import (
	"context"
	"iter"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// returning holds the rows that an insert, an update, or a delete with RETURNING gives: for each row
// that the statement inserts, updates, or deletes, the values of the columns of its RETURNING, as
// the table stores them. Its sink adds each row once it has written it, so a row is held only for a
// change that succeeded, and the statement drops them all if it fails. The spool shares the budget
// of the statement and its subqueries.
type returning struct {
	// table whose rows the statement changes, for the columns of the rows that it gives.
	table *s4qlpb.CreateTable
	// positions of the columns of RETURNING in the table, in their order, each as often as the clause
	// names it.
	positions []int
	// report supplies the spool factory and statement budget. Only the
	// test engines without a storage core use rows instead of a spool.
	report *report
	spool  *core.ReadSpool
	rows   [][]*s4qlpb.Value
}

// returningMemory is the size, in the bytes that count against the limit of the statement, up to
// which the rows of a RETURNING stay in memory. Opening the database of a spool costs about as much
// as writing one row in a transaction, which no longer shows for a result of this size.
const returningMemory = 64 << 10

// buildReturning for a statement with the RETURNING r on the table t: the positions of its columns,
// which SQLite resolves in the order of the text once it has resolved every other name of the
// statement, with SQLite's `no such column` for the first that the table does not have, as for a
// select list. It gives nil for a statement without RETURNING. The bugs b are those planted in the
// statement.
func buildReturning(t *s4qlpb.CreateTable, r *Returning, b bugs) (*returning, error) {
	if r == nil {
		return nil, nil
	}
	ret := &returning{table: t}
	columns := t.GetColumns()
	switch {
	case r.Star && b.starKeyFirst:
		// The planted bug: the key first, and then the other columns in the order of the table.
		key := int(t.GetPrimaryKey()[0])
		ret.positions = append(ret.positions, key)
		for i := range columns {
			if i != key {
				ret.positions = append(ret.positions, i)
			}
		}
	case r.Star:
		for i := range columns {
			ret.positions = append(ret.positions, i)
		}
	case len(r.Columns) == 0:
		return nil, internalError("a RETURNING of no columns")
	default:
		names := make([]string, len(columns))
		for i, c := range columns {
			names[i] = c.GetName()
		}
		of := positionsOf(names)
		for _, name := range r.Columns {
			position, ok := of[name.Fold()]
			if !ok {
				return nil, noSuchResultColumn(name)
			}
			ret.positions = append(ret.positions, position)
		}
	}
	return ret, nil
}

// add the row, which the statement has written into its table or deleted from it, with a value for
// each column of the table, to the rows that it gives. A real that is -0.0 is given as 0.0, which
// is what the table stores for it. It does nothing on a nil returning, of a statement without
// RETURNING.
func (r *returning) add(ctx context.Context, row []*s4qlpb.Value) error {
	if r == nil {
		return nil
	}
	out := make([]*s4qlpb.Value, len(r.positions))
	for i, position := range r.positions {
		v := row[position]
		if f := v.GetReal(); v.HasReal() && f == 0 && math.Signbit(f) {
			v = s4qlpb.Value_builder{Real: new(0.0)}.Build()
		}
		out[i] = v
	}
	if r.report == nil || r.report.e.newReturning == nil {
		r.rows = append(r.rows, out)
		return nil
	}
	if r.spool == nil {
		s, err := r.report.e.newReturning(&r.report.spool, r.report.e.returningMemory)
		if err != nil {
			return err
		}
		r.spool = s
	}
	return r.spool.Put(ctx, nil, out)
}

// discard closes the spool on failure, including a failed commit or a
// panic. On success [newReturned] takes ownership.
func (r *returning) discard(ctx context.Context) {
	if r.spool != nil {
		_ = r.spool.Close(ctx)
	}
}

func (r *returning) seal(ctx context.Context, backward bool) error {
	if r == nil || r.spool == nil {
		return nil
	}
	return r.spool.SealReturning(ctx, backward)
}

// columns of the rows: the names as the table stores them, and the declared types, as a select of
// the same columns gives them.
func (r *returning) columns() []Column {
	all := r.table.GetColumns()
	cs := make([]Column, len(r.positions))
	for i, position := range r.positions {
		c := all[position]
		cs[i] = Column{Name: c.GetName(), DeclType: typeName(c.GetType())}
	}
	return cs
}

// returnsOf the sink s: the rows of its RETURNING, or nil for a statement without one.
func returnsOf(s sink) *returning {
	switch s := s.(type) {
	case *insert:
		return s.ret
	case *upsert:
		return s.ret
	case *update:
		return s.ret
	case *remove:
		return s.ret
	}
	return nil
}

// dropReturns of the sink s, whose rows of RETURNING no one takes, as for [Conn.Exec]: it holds none
// of them, and a delete reads no row again to give its values. The columns of its RETURNING are
// resolved all the same, when the sink is built, so the statement fails as through [Conn.Query].
func dropReturns(s sink) {
	switch s := s.(type) {
	case *insert:
		s.ret = nil
	case *upsert:
		s.ret = nil
	case *update:
		s.ret = nil
	case *remove:
		s.ret = nil
	}
}

// returned owns the completed statement's private spool until the rows end.
type returned struct {
	// tx is the explicit transaction, if any, and db its database. The lease
	// task or a stop of the instance may end the transaction independently of
	// the connection while the spool is open.
	tx       writeTx
	db       database
	data     [][]*s4qlpb.Value
	spool    *core.ReadSpool
	cols     []Column
	backward bool
	dropLast bool
}

func newReturned(r *returning, how reading) *returned {
	out := &returned{spool: r.spool, data: r.rows, cols: r.columns(), backward: how.backward, dropLast: how.bugs.dropLast}
	r.spool = nil
	if out.backward {
		slices.Reverse(out.data)
	}
	return out
}

func (r *returned) end(ctx context.Context) error {
	r.data = nil
	if r.spool != nil {
		return r.spool.Close(ctx)
	}
	return nil
}

func (r *returned) columns() []Column {
	return r.cols
}

// scanned is nil: the rows read no table.
func (r *returned) scanned() *scan {
	return nil
}

// ended is the error of the end of the explicit transaction of the rows by a stop of the instance or
// by the loss of its lease, in the order in which a scan of the transaction looks at them. The rows
// of a statement of its own belong to a commit, which neither takes back.
func (r *returned) ended() error {
	if r.tx == nil {
		return nil
	}
	return first(r.db.stopped(), r.tx.lost())
}

// rows remain readable when the statement's context ends. The statement
// has already run, and the scan needs no access to the cache. No row comes
// after [returned.ended], which is also the last error after every row.
func (r *returned) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		n := int64(len(r.data))
		if r.spool != nil {
			n = r.spool.Rows()
		}
		for i := range n {
			var row []*s4qlpb.Value
			if r.spool != nil {
				var err error
				row, err = r.spool.Next(ctx)
				if err != nil {
					yield(nil, err)
					return
				}
			} else {
				row = r.data[i]
			}
			// The planted bug omits the last row in change order.
			if r.dropLast && n > 1 && (r.backward && i == 0 || !r.backward && i == n-1) {
				continue
			}
			if err := r.ended(); err != nil {
				yield(nil, err)
				return
			}
			if !yield(row, nil) {
				return
			}
		}
		if err := r.ended(); err != nil {
			yield(nil, err)
		}
	}
}
