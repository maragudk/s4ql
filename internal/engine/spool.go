package engine

import (
	"context"
	"iter"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// groupKey orders by a table column, a result (numbered from one), or
// an expression computed only for the sort.
type groupKey struct {
	position, result int
	descending       bool
	expression       *stmt.Expression
	bound            *expr.Bound
}

func (r *resultList) spooling() bool {
	return r != nil && len(r.keys) > 0 && len(r.group) > 0
}

// groupKeys separates the order of the input scan from the order of the
// finished groups. Only plain grouping columns count towards a total order.
func (r *resultList) groupKeys(t, outer *s4qlpb.CreateTable, subs *subqueries, o *Order) ([]core.KeyColumn, error) {
	of := columnPositions(t)
	var columns []core.KeyColumn
	var computed bool
	for _, c := range o.Columns {
		k := groupKey{descending: c.Descending, result: c.Result}
		switch {
		case c.Expression.Present():
			names := resolver{allowAgg: true, lookup: func(n stmt.Name, allowAgg bool) error {
				if _, ok := of[n.Fold()]; ok {
					return nil
				}
				if alias, ok := r.aliases[n.Fold()]; ok {
					if !allowAgg && alias.agg {
						return misuseAliasedAggregate(alias.name)
					}
					r.refuseAlias(n, "ORDER BY")
					return nil
				}
				if _, ok := subs.lookupOuter(outer, n); ok {
					return nil
				}
				return noSuchResultColumn(n)
			}}
			if err := names.all(c.Expression); err != nil {
				return nil, err
			}
			if outer != nil {
				r.scope.include(aliasScope(c.Expression, of, r.aliases))
			}
			computed = true
			k.expression = &c.Expression
			for i, it := range r.items {
				if it.arithmetic != nil && it.arithmetic.Expression.Equal(c.Expression) {
					k.result = i + 1
					k.expression = nil
					break
				}
			}
		case c.Result > 0 && r.items[c.Result-1].arithmetic != nil:
			computed = true
		default:
			n := c.Column
			if c.Result > 0 {
				n = r.results[c.Result-1].Column
			}
			pos, ok := of[n.Fold()]
			if !ok {
				if _, found := subs.lookupOuter(outer, n); found {
					continue
				}
				return nil, noSuchResultColumn(n)
			}
			columns = append(columns, core.KeyColumn{Position: pos, Descending: c.Descending})
			k.position = pos
			// A grouping column used by the sort occupies just one field
			// of SQLite's sort record, also when selected without an alias.
			if k.result == 0 {
				for i, it := range r.items {
					if it.position == pos {
						k.result = i + 1
						break
					}
				}
			}
		}
		r.keys = append(r.keys, k)
	}
	if len(o.Columns) > maxResultColumns {
		return nil, tooManyOrderTerms()
	}
	if !computed {
		r.keys = nil
	}
	return columns, nil
}

// spoolGroups reads each group forward. Only the final tie-breakers turn
// with the draw, in the physical key's directions for a delivered order.
func (b build) spoolGroups(src source, s *scan, limited bool, n int64) source {
	r := b.list
	r.keyed = make([]bool, len(r.items))
	for i, k := range r.keys {
		if k.result > 0 {
			r.keyed[k.result-1] = true
		} else if k.expression == nil {
			r.keys[i].position = len(r.aggTerms) + slices.Index(r.group, k.position)
		}
	}
	explicit := len(r.keys)
	for i := b.order.explicit; i < len(b.order.columns); i++ {
		col := b.order.columns[i]
		desc := b.how.backward
		if i < len(s.access.groupKey) {
			desc = desc != s.access.groupKey[i].Descending
		}
		r.keys = append(r.keys, groupKey{position: len(r.aggTerms) + slices.Index(r.group, col.Position), descending: desc})
	}
	return &spooledGroups{source: src, list: r, engine: b.how.e, usage: b.how.usage, explicit: explicit, limit: b.limit, limited: limited, n: n}
}

type spooledGroups struct {
	explicit, limit int
	usage           *core.SpoolUsage
	source
	list    *resultList
	engine  *Engine
	limited bool
	n       int64
}

func (g *spooledGroups) columns() []Column { return g.list.columns }

func (g *spooledGroups) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		dirs := make([]bool, len(g.list.keys))
		for i, k := range g.list.keys {
			dirs[i] = k.descending
		}
		if g.engine == nil || g.engine.newSpool == nil {
			yield(nil, internalError("missing read spool"))
			return
		}
		s, err := g.engine.newSpool(ctx, dirs, g.usage)
		if err != nil {
			yield(nil, err)
			return
		}
		defer func() { _ = s.Close(ctx) }()
		var sequence int64
		for row, err := range g.source.rows(ctx) {
			if err == nil {
				err = g.put(ctx, s, row, sequence)
				sequence++
			}
			if err != nil {
				yield(nil, first(s.Close(ctx), err))
				return
			}
		}
		for {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			row, err := s.Next(ctx)
			if err != nil {
				yield(nil, err)
				return
			}
			if row == nil || !yield(row, nil) {
				return
			}
		}
	}
}

// put evaluates ordinary results before the sort keys. With LIMIT,
// SQLite evaluates the keys first and computes the other results only
// for a group entering the best n seen so far.
func (g *spooledGroups) put(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, sequence int64) error {
	r := g.list
	out := make([]*s4qlpb.Value, len(r.items))
	project := func() error {
		for i, it := range r.items {
			if !r.keyed[i] {
				v, err := it.groupValue(row)
				if err != nil {
					return err
				}
				out[i] = v
			}
		}
		return nil
	}
	if !g.limited {
		if err := project(); err != nil {
			return err
		}
	}
	key := make([]*s4qlpb.Value, len(r.keys))
	for i, k := range r.keys {
		switch {
		case k.result > 0:
			j := k.result - 1
			if out[j] == nil {
				v, err := r.items[j].groupValue(row)
				if err != nil {
					return err
				}
				out[j] = v
			}
			key[i] = out[j]
		case k.bound != nil:
			v, err := k.bound.Eval(row)
			if err != nil {
				return fromExpr(err)
			}
			key[i] = v.Proto()
		default:
			key[i] = row[k.position]
		}
	}
	if g.limited {
		keep, err := s.Candidate(ctx, key, g.n)
		if err != nil {
			return err
		}
		if !keep {
			return nil
		}
		if err := project(); err != nil {
			return err
		}
	}
	if g.recordLength(key[:g.explicit], out, sequence) > int64(g.limit) {
		return tooBig()
	}
	return s.Put(ctx, key, out)
}

func (it *resultItem) groupValue(row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	if it.position >= 0 {
		return row[it.position], nil
	}
	if it.bound == nil {
		return it.value, nil
	}
	v, err := it.bound.Eval(row)
	if err != nil {
		return nil, fromExpr(err)
	}
	return v.Proto(), nil
}

// recordLength counts the fields of SQLite's sorter record. The spool's
// private encoding and the implicit tie-breakers do not enter this limit.
// SQLite stores the sort keys, a sequence under LIMIT, and the remaining
// result columns. Its header holds its own length and one type per field.
func (g *spooledGroups) recordLength(keys, out []*s4qlpb.Value, sequence int64) int64 {
	var header, body int64
	integer := func(n int64) {
		header++
		switch {
		case n == 0 || n == 1:
		case n >= -1<<7 && n < 1<<7:
			body++
		case n >= -1<<15 && n < 1<<15:
			body += 2
		case n >= -1<<23 && n < 1<<23:
			body += 3
		case n >= -1<<31 && n < 1<<31:
			body += 4
		case n >= -1<<47 && n < 1<<47:
			body += 6
		default:
			body += 8
		}
	}
	add := func(v *s4qlpb.Value) {
		switch {
		case v.HasInteger():
			integer(v.GetInteger())
		case v.HasReal():
			header++
			body += 8
		case v.HasNull():
			header++
		default:
			n := len(v.GetBlob()) + len(v.GetText())
			header += int64(expr.InRecordLength(n, v.HasText()) - n - 1)
			body += int64(n)
		}
	}
	for _, v := range keys {
		add(v)
	}
	if g.limited {
		integer(sequence)
	}
	for i, v := range out {
		if !g.list.keyed[i] {
			add(v)
		}
	}
	// The type codes of at most 2,000 results and 999 keys take at
	// most five bytes each. The header length fits in two bytes.
	if header+1 >= 128 {
		header++
	}
	return body + header + 1
}
