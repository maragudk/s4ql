package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"iter"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// spooledRows orders a non-aggregate query by expression aliases.
// Each row carries the values of the computed keys for [resultRows].
// [resultRows] evaluates the remaining expressions as it yields each row.
type spooledRows struct {
	source
	keys []sortKey
	dirs []bool
	n    int64
	// ties, or nil, is told of the rows that a sort of n leaves out.
	ties *openTies
	how  reading
	// check refuses a row with its keys, or is nil.
	check func(key, row []*s4qlpb.Value) error
	// compare the values of a key in Go, or nil for [compareKey].
	compare func(a, b *s4qlpb.Value) (int, error)
}

func (b build) spoolRows(src source, s *scan, keys []sortKey, n int64, ties *openTies) source {
	dirs := make([]bool, len(keys))
	for i, k := range keys {
		// The planted bug descAscends takes descending keys ascending.
		dirs[i] = k.descending && !b.how.bugs.descAscends
	}
	// A primary scan already arrives in the order of the key. A secondary
	// scan can visit equal keys in a different order. Keep that visit
	// order for errors and calls of randomblob, and break ties only in the spool.
	// Under LIMIT the explicit order is total, or the rows that tie show the same but for the signs of zeros.
	if n == 0 && s.access.index != "" {
		for _, pos := range s.table.GetPrimaryKey() {
			keys, dirs = append(keys, sortKey{position: int(pos)}), append(dirs, false)
		}
	}
	// The planted bug keeps arrival order even for unequal keys.
	if b.how.bugs.unsortedAlias {
		dirs = nil
	}
	return &spooledRows{source: src, keys: keys, dirs: dirs, n: n, ties: ties, how: b.how}
}

// defaultSortBuffer is the number of bytes that the rows of a sort take in Go before the sort moves
// them to a temporary database, as [core.ReadSpool.Bytes] counts them.
const defaultSortBuffer = 1 << 20

func (r *spooledRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return cursorRows(r.cursor(ctx))
}

func (r *spooledRows) cursor(ctx context.Context) *spoolCursor {
	readAhead(r.source, everyRow)
	dirs := r.dirs
	if len(dirs) > core.MaxSpoolKeys {
		dirs = []bool{false}
	}
	open := func() (*core.ReadSpool, error) {
		e := r.how.e
		if e == nil || e.newBufferedSpool == nil {
			return nil, internalError("missing read spool")
		}
		compare := compareKey
		if r.compare != nil {
			compare = r.compare
		}
		return e.newBufferedSpool(ctx, dirs, r.how.usage, e.sortBuffer, compare)
	}
	// types of the terms, each from its first value that is not NULL.
	types := make([]expr.Type, len(r.keys))
	return &spoolCursor{ctx: ctx, src: r.source, open: open, put: func(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, _ int64) error {
		return r.put(ctx, s, row, types)
	}}
}

func (r *spooledRows) put(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, types []expr.Type) error {
	key := make([]*s4qlpb.Value, len(r.keys))
	body := slices.Clip(row)
	for i, k := range r.keys {
		if k.item == nil {
			key[i] = row[k.position]
			// The storage would stop the instance for it.
			if err := asked(key[i], k.position); err != nil {
				return err
			}
		} else {
			v, err := k.item.compute(row)
			if err != nil {
				if r.how.bugs.keyFailsLate {
					// The planted bug drains the partial spool before the error.
					return lateKeyError{err}
				}
				return err
			}
			key[i] = v
			body = append(body, key[i])
		}
		// [compareKey], [wideRowKey], and SQLite order a term alike only
		// if all its values have one type.
		if key[i].HasNull() {
			continue
		}
		typ := exprTypeOfValue(key[i])
		if types[i] == 0 {
			types[i] = typ
		}
		if types[i] != typ {
			return internalError("a sort by values of type %v and type %v in one term", types[i], typ)
		}
	}
	if r.check != nil {
		if err := r.check(key, row); err != nil {
			return err
		}
	}
	tied := false
	if r.n > 0 && r.ties != nil {
		var err error
		if tied, err = r.ties.bound(ctx, s, r.n, key); err != nil {
			return err
		}
	}
	switch {
	case r.how.bugs.unsortedAlias:
		key = nil
	case len(key) > core.MaxSpoolKeys:
		// A key that is cut at the limit still decides for Candidate, since
		// every key that the spool holds is shorter and none is a prefix of
		// another. Put refuses it, since the row passes the limit with it.
		key = []*s4qlpb.Value{wideRowKey(key, r.dirs, s.KeyLimit(r.n))}
	}
	if r.n > 0 {
		keep, err := s.Candidate(ctx, key, r.n)
		switch {
		case err != nil:
			return err
		case !keep && tied:
			return r.ties.leave(body)
		case !keep:
			return nil
		case r.ties != nil:
			if err := r.ties.evicted(); err != nil {
				return err
			}
		}
	}
	return s.Put(ctx, key, body)
}

// wideRowKey packs an order wider than the spool table into one BINARY
// key. Each term has one bound type plus NULL. A presence byte sorts
// NULL first. Numbers have fixed width, strings and blobs escape zero
// as 00 ff and end in 00 00, so a prefix always sorts first. Inverting
// a whole field reverses its order, including NULL and the terminator.
// It gives at most the first limit bytes of the key.
func wideRowKey(key []*s4qlpb.Value, dirs []bool, limit int64) *s4qlpb.Value {
	size := int64(len(key))
	for _, v := range key {
		switch {
		case v.HasText():
			s := v.GetText()
			size += int64(len(s)) + int64(strings.Count(s, "\x00")) + 2
		case v.HasBlob():
			b := v.GetBlob()
			size += int64(len(b)) + int64(bytes.Count(b, []byte{0})) + 2
		case !v.HasNull():
			size += 8
		}
	}
	// The last number can pass the limit by its width before it is cut.
	data := make([]byte, 0, min(size, limit+9))
	const sign = uint64(1) << 63
	for i, v := range key {
		if int64(len(data)) >= limit {
			break
		}
		start := len(data)
		data = append(data, 1)
		switch {
		case v.HasNull():
			data[start] = 0
		case v.HasInteger():
			data = binary.BigEndian.AppendUint64(data, uint64(v.GetInteger())^sign)
		case v.HasReal():
			// Map both signs of zero to the same key. Negative values
			// have their magnitudes in the opposite order.
			f := v.GetReal()
			bits := math.Float64bits(f)
			if f == 0 {
				bits = 0
			}
			if f < 0 {
				bits = ^bits
			} else {
				bits ^= sign
			}
			data = binary.BigEndian.AppendUint64(data, bits)
		case v.HasText():
			data = appendEscaped(data, v.GetText(), limit)
		default:
			data = appendEscaped(data, v.GetBlob(), limit)
		}
		if dirs[i] {
			for j := start; j < len(data); j++ {
				data[j] = ^data[j]
			}
		}
	}
	return s4qlpb.Value_builder{Blob: data[:min(size, limit)]}.Build()
}

// appendEscaped appends raw to data as [wideRowKey] packs it, and stops once data has limit bytes.
func appendEscaped[T string | []byte](data []byte, raw T, limit int64) []byte {
	for i := 0; i < len(raw) && int64(len(data)) < limit; i++ {
		data = append(data, raw[i])
		if raw[i] == 0 {
			data = append(data, 255)
		}
	}
	return append(data, 0, 0)
}

// groupKey orders by a table column, a result (numbered from one), or
// an expression computed only for the sort.
type groupKey struct {
	position, result, group int
	// repeated is the [stmt.OrderColumn.Repeated] of the term.
	repeated   int
	descending bool
	expression *stmt.Expression
	bound      *expr.Bound
}

func (r *resultList) spooling() bool {
	return r != nil && len(r.keys) > 0 && len(r.group) > 0
}

// groupKeys separates the order of the input scan from the order of the
// finished groups. Only whole grouping terms count towards a total order.
func (r *resultList) groupKeys(t, outer *s4qlpb.CreateTable, subs *subqueries, o *Order) ([]core.KeyColumn, error) {
	of := columnPositions(t)
	var columns []core.KeyColumn
	for i, c := range o.Columns {
		if c.Position != 0 {
			if err := o.misplaced(i); err != nil {
				return nil, err
			}
			continue
		}
		k := groupKey{group: c.Group, descending: c.Descending, result: c.Result, repeated: c.Repeated}
		switch {
		case c.Expression.Present():
			if err := r.orderNames(of, outer, subs, c.Expression); err != nil {
				return nil, err
			}
			if outer != nil {
				r.scope.include(aliasScope(c.Expression, of, r.aliases))
			}
			if c.Result == 0 && c.Group == 0 {
				k.expression = &c.Expression
			}
		case c.Result > 0 && (r.items[c.Result-1].plain != nil || r.items[c.Result-1].subquery != nil):
			// The groups are not what SQLite takes, and have its error.
			continue
		case c.Result > 0 && r.items[c.Result-1].arithmetic != nil:
			// The result supplies this key.
			if r.bugs.groupRankAlias && c.Group == 0 {
				// The planted bug binds the alias to the first result.
				k.result = 1
			}
		default:
			n := c.Column
			if c.Result > 0 {
				n = r.results[c.Result-1].Column
			}
			pos, ok := subs.lookup(of, outer, n)
			if !ok {
				return nil, missingScopedColumn(of, outer, n)
			}
			if pos < 0 {
				continue
			}
			columns = append(columns, core.KeyColumn{Position: pos, Descending: c.Descending})
			k.position = pos
			// A grouping column used by the sort occupies just one field
			// of SQLite's sort record, also when selected without an alias.
			if k.result == 0 {
				for i, it := range r.items {
					if it.position == pos {
						k.result = i + 1
					}
				}
			}
		}
		r.keys = append(r.keys, k)
	}
	if len(o.Columns) > maxResultColumns {
		return nil, tooManyOrderTerms()
	}
	return columns, o.beyond()
}

// orderNames gives SQLite's error for the first name of the expression e of ORDER BY that is neither a
// column of the table whose columns are of, nor an alias, nor a column of outer.
func (r *resultList) orderNames(of map[string]int, outer *s4qlpb.CreateTable, subs *subqueries, e stmt.Expression) error {
	names := resolver{allowAgg: true, columns: r.replaced, lookup: func(n stmt.Name, allowAgg bool) error {
		if _, ok := of[n.Fold()]; ok {
			return nil
		}
		if ambiguousColumn(of, n) {
			return missingColumn(of, n)
		}
		if alias, ok := r.aliases[n.Fold()]; ok {
			if !allowAgg && alias.window {
				return misuseAliasedWindow(alias.name)
			}
			if !allowAgg && alias.agg {
				return misuseAliasedAggregate(alias.name)
			}
			if alias.window {
				r.refuse(&stmt.NotSupportedError{What: stmt.WindowAliasInOrder, Offset: n.Offset})
				return nil
			}
			r.refuseAlias(n, "ORDER BY")
			return nil
		}
		if _, ok := subs.lookupOuter(outer, n); ok {
			return nil
		}
		return missingScopedColumn(of, outer, n)
	}}
	return names.all(e)
}

// spoolGroups sorts the groups, and those that tie by the other grouping terms, in the physical key's directions for a
// delivered order.
func (b build) spoolGroups(src source, s *scan, limited bool, n int64) source {
	r := b.list
	r.keyed = make([]bool, len(r.items))
	for i, k := range r.keys {
		// The planted bugs change explicit terms independently of
		// the tie-breakers supplied below.
		switch {
		case r.bugs.groupRankReverse && k.group == 0:
			r.keys[i].descending = !k.descending
		case r.bugs.groupRankSecond && i == 1:
			r.keys[i].descending = false
		}
		if k.result > 0 {
			r.keyed[k.result-1] = true
		} else if k.expression == nil {
			r.keys[i].position = len(r.aggTerms) + slices.Index(r.group, k.position)
		}
	}
	explicit := len(r.keys)
	for i := b.order.explicit; i < len(b.order.columns); i++ {
		col := b.order.columns[i]
		desc := i < len(s.access.groupKey) && s.access.groupKey[i].Descending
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
	// ties, or nil, is told of the rows that a LIMIT leaves out, and makes it give the values of the keys after those of the results.
	ties *openTies
	// out and key are the memory of the result and the key of the row that it puts.
	out, key []*s4qlpb.Value
}

// resultSorter is a source of rows that a [spooledGroups] sorts.
type resultSorter interface{ sorter() *spooledGroups }

func (g *spooledGroups) sorter() *spooledGroups { return g }

func (g *spooledGroups) columns() []Column { return g.list.columns }

func (g *spooledGroups) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return cursorRows(g.cursor(ctx))
}

func (g *spooledGroups) cursor(ctx context.Context) *spoolCursor {
	readAhead(g.source, everyRow)
	return bufferedSpool(ctx, g.source, g.engine, g.usage, g.dirs(), g.put)
}

// dirs tells which keys are descending.
func (g *spooledGroups) dirs() []bool {
	dirs := make([]bool, len(g.list.keys))
	for i, k := range g.list.keys {
		dirs[i] = k.descending
	}
	return dirs
}

// bufferedSpool is the cursor of a spool with the rows in Go up to the limit of [Engine.sortBuffer], and in a temporary
// database beyond it, which it fills before its first row. All spools share the budget of the statement and close on an early
// stop. The spool counts the bytes of the values that put gives it, so they
// must hold no more than that, as those of [cloneValues] do: a value of a row can hold the whole row.
func bufferedSpool(ctx context.Context, src rowSource, engine *Engine, usage *core.SpoolUsage, dirs []bool, put func(context.Context, *core.ReadSpool, []*s4qlpb.Value, int64) error) *spoolCursor {
	return &spoolCursor{ctx: ctx, src: src, open: func() (*core.ReadSpool, error) {
		if engine == nil || engine.newBufferedSpool == nil {
			return nil, internalError("missing read spool")
		}
		return engine.newBufferedSpool(ctx, dirs, usage, engine.sortBuffer, compareStored)
	}, put: put}
}

// compareStored compares two values as SQLite orders those of a column without a type: NULL first, then the
// numbers, an integer and a real by their exact values, then the texts, and then the blobs.
func compareStored(a, b *s4qlpb.Value) (int, error) {
	if a.WhichKind() == b.WhichKind() {
		return compareKey(a, b)
	}
	if a.HasInteger() && b.HasReal() {
		return compareIntegerReal(a.GetInteger(), b.GetReal()), nil
	}
	if a.HasReal() && b.HasInteger() {
		return -compareIntegerReal(b.GetInteger(), a.GetReal()), nil
	}
	rank := func(v *s4qlpb.Value) int {
		switch v.WhichKind() {
		case s4qlpb.Value_Null_case:
			return 0
		case s4qlpb.Value_Integer_case, s4qlpb.Value_Real_case:
			return 1
		case s4qlpb.Value_Text_case:
			return 2
		}
		return 3
	}
	return cmp.Compare(rank(a), rank(b)), nil
}

// compareIntegerReal compares i with r, which is not NaN, without rounding i to a real.
func compareIntegerReal(i int64, r float64) int {
	switch {
	case r < -(1 << 63):
		return 1
	case r >= 1<<63:
		return -1
	}
	whole := math.Trunc(r)
	if c := cmp.Compare(i, int64(whole)); c != 0 {
		return c
	}
	return cmp.Compare(whole, r)
}

// put evaluates ordinary results before the sort keys. With LIMIT,
// SQLite evaluates the keys first and computes the other results only
// for a group entering the best n seen so far. A row that does not enter them and counts
// for its zeros has no error of its own: one that ties with it has the same.
func (g *spooledGroups) put(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, sequence int64) error {
	r := g.list
	out := room(g.out, len(r.items))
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
	key := room(g.key, len(r.keys))
	if g.engine == nil || !g.engine.bugs.aliasSorted {
		// The spool gets copies.
		g.out, g.key = out, key
	}
	for i, k := range r.keys {
		switch {
		case k.result > 0:
			j := k.result - 1
			// Each occurrence can draw fresh random bytes. The last
			// occurrence supplies the value of the result column.
			v, err := r.items[j].groupValue(row)
			if err != nil {
				return err
			}
			out[j], key[i] = v, v
		case r.bugs.groupRankExpr && k.bound != nil && k.expression.Kind != stmt.ExprAggregate:
			// The planted bug uses the first aggregate term for the entire sort expression.
			key[i] = row[0]
		case k.bound != nil:
			v, err := k.bound.Eval(row)
			if err != nil {
				return fromExpr(err)
			}
			key[i] = v.Proto()
		default:
			key[i] = row[k.position]
			if err := asked(key[i], k.position); err != nil {
				return err
			}
		}
		if r.bugs.groupRankNull && i < g.explicit && k.group == 0 && key[i].HasNull() {
			// The planted bug ranks a NULL above the numeric scores.
			key[i] = s4qlpb.Value_builder{Real: new(math.MaxFloat64)}.Build()
		}
	}
	enters := true
	if g.limited {
		tied, err := false, error(nil)
		if g.ties != nil {
			if tied, err = g.ties.bound(ctx, s, g.n, key); err != nil {
				return err
			}
		}
		if enters, err = s.Candidate(ctx, key, g.n); err != nil {
			return err
		}
		if !enters && !tied {
			return nil
		}
		if enters && g.ties != nil {
			if err := g.ties.evicted(); err != nil {
				return err
			}
		}
		if err := project(); err != nil {
			if !enters {
				return nil
			}
			return err
		}
	}
	if !enters {
		return g.ties.leave(cloneValues(append(out, key...)))
	}
	fields := key[:g.explicit:g.explicit]
	for i, k := range r.keys[:g.explicit] {
		if !k.several(r.repeatedTerms) {
			fields = append(fields, slices.Repeat(key[i:i+1], k.repeated)...)
		}
	}
	if g.recordLength(fields, out, sequence) > int64(g.limit) {
		return &stepError{err: tooBig()}
	}
	if r.repeatedTerms != nil {
		fields := slices.Clone(out)
		for i, k := range r.keys[:g.explicit] {
			fields = append(fields, slices.Repeat(key[i:i+1], k.copies(r.repeatedTerms))...)
		}
		if sorterLength(fields, nil, nil, g.limited, math.MaxInt64) > int64(g.limit) {
			return &stepError{err: tooBig()}
		}
	}
	if g.ties != nil {
		out = append(out, key...)
	}
	if g.engine == nil || !g.engine.bugs.aliasSorted {
		// The planted bug leaves the borrowed values in the spool.
		key, out = cloneRecord(key, out)
	}
	return s.Put(ctx, key, out)
}

func (it *resultItem) groupValue(row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	if it.position >= 0 {
		return row[it.position], asked(row[it.position], it.position)
	}
	if it.carried {
		return row[it.key], nil
	}
	if it.bound == nil && it.lateral() == nil {
		return it.value, nil
	}
	return it.compute(row)
}

// recordLength counts the fields of SQLite's sorter record. The spool's
// private encoding and the implicit tie-breakers do not enter this limit.
// SQLite stores the sort keys, a sequence under LIMIT, and the remaining
// result columns. Its header holds its own length and one type per field.
func (g *spooledGroups) recordLength(keys, out []*s4qlpb.Value, sequence int64) int64 {
	return sorterLength(keys, out, g.list.keyed, g.limited, sequence)
}

func sorterLength(keys, out []*s4qlpb.Value, keyed []bool, limited bool, sequence int64) int64 {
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
	if limited {
		integer(sequence)
	}
	for i, v := range out {
		if keyed == nil || !keyed[i] {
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

// groupResultRecord checks the length of SQLite's ORDER BY record
// when the engine can stream the groups without sorting them again. SQLite may need no sort either, or a shorter record,
// for some order of the groups that it chooses. A record that is too long for another gives its error all the same: only
// the data tells the length, and groups before this one have been given by then.
type groupResultRecord struct {
	keys    []groupKey
	limit   int
	limited bool
	// repeated is the [stmt.Select.GroupRepeated] of the groups if one of their terms has several names, or nil.
	repeated []int
	// refused is set for the planted bug longGroupsRefused.
	refused bool
}

func (r *groupResultRecord) check(group, out []*s4qlpb.Value, sequence int64) error {
	fields := slices.Clone(out)
	for _, k := range r.keys {
		if k.result == 0 {
			fields = append(fields, group[k.group-1])
		}
		if k.group > 0 && !k.several(r.repeated) {
			fields = append(fields, slices.Repeat(group[k.group-1:][:1], k.repeated)...)
		}
	}
	if sorterLength(fields, nil, nil, r.limited, sequence) > int64(r.limit) {
		return r.tooLong()
	}
	if r.repeated != nil {
		fields = slices.Clone(out)
		for _, k := range r.keys {
			if k.group > 0 {
				fields = append(fields, slices.Repeat(group[k.group-1:][:1], k.copies(r.repeated))...)
			}
		}
		if sorterLength(fields, nil, nil, r.limited, math.MaxInt64) > int64(r.limit) {
			return r.tooLong()
		}
	}
	return nil
}

// tooLong is the error of a record over the length limit.
func (r *groupResultRecord) tooLong() error {
	if r.refused {
		// The planted bug refuses groups after it gave others.
		return &stmt.NotSupportedError{What: "grouping record over the length limit within SQLite lookaside"}
	}
	return &stepError{err: tooBig()}
}

// copies gives the most fields that SQLite's record of a finished group has for the term beside the result columns, where
// repeated is the [stmt.Select.GroupRepeated] of the groups. A term whose value has several names is a result column of
// one of them alone, and does not say of which.
func (k groupKey) copies(repeated []int) int {
	if k.result == 0 || k.several(repeated) {
		return 1 + k.repeated
	}
	return k.repeated
}

// several reports whether the value of the term is that of several terms of the groups, by their
// [stmt.Select.GroupRepeated].
func (k groupKey) several(repeated []int) bool {
	return k.group > 0 && repeated != nil && repeated[k.group-1] > 0
}

// groupInputs sorts rows before aggregation. Each payload starts with
// the keys in GROUP BY order, preserving even the sign of a real zero.
// Only columns used by aggregate arguments need to follow the keys.
type groupInputs struct {
	source
	keys       []stmt.Expression
	bound      []*expr.Bound
	width      int
	sortKeys   []groupKey
	recordOnly []int
	// repeated is the [stmt.Select.GroupRepeated] of the keys.
	repeated []int
	// positions are those of the keys that are a column.
	positions []int
	// computed are the columns of the grouping terms that are no plain column, and longest the most
	// bytes of their values in a row, which a window function can have beside each group.
	computed []int
	longest  int64
	// carried are the values that the row that stands for a group computes before a window function. failures are
	// their errors, each once, and the value after the keys of a row says which of them it has, from 1, or 0.
	carried  []carried
	failures []error
	extra    []int
	restore  map[int]int
	order    []core.KeyColumn
	dirs     []bool
	engine   *Engine
	usage    *core.SpoolUsage
	limit    int
	having   []*expr.Bound
}

func (g *groupInputs) bind(b build, t *s4qlpb.CreateTable, a *Aggregate, of map[string]int, r *resultList) error {
	g.restore = map[int]int{}
	for i, key := range g.keys {
		bound, err := b.how.kept.bindExpression(t, b.positions(t), key, b.args, b.limit, b.env)
		if err != nil {
			return err
		}
		if expressionClass(key, bound).several() {
			return severalIn("GROUP BY", key.Span.Start)
		}
		g.bound = append(g.bound, bound)
		if key.Kind == stmt.ExprColumn {
			g.restore[of[key.Column.Fold()]] = i
			g.positions = append(g.positions, of[key.Column.Fold()])
		}
	}
	for _, c := range r.carried {
		if c.constant != nil {
			g.carried = append(g.carried, c)
			continue
		}
		var err error
		if c.bound, err = b.how.kept.bindExpression(t, b.positions(t), c.expression, b.args, b.limit, b.env); err != nil {
			return err
		}
		g.carried = append(g.carried, c)
	}
	seen := map[int]bool{}
	var need func(stmt.Expression)
	need = func(e stmt.Expression) {
		if e.Kind == stmt.ExprColumn {
			pos := of[e.Column.Fold()]
			if _, ok := g.restore[pos]; !ok && !seen[pos] {
				seen[pos] = true
				g.extra = append(g.extra, pos)
			}
		}
		for _, o := range e.Operands {
			need(o)
		}
	}
	if r.windowed() {
		var columns func(stmt.Expression)
		columns = func(e stmt.Expression) {
			if e.Kind == stmt.ExprColumn && !slices.Contains(g.computed, of[e.Column.Fold()]) {
				g.computed = append(g.computed, of[e.Column.Fold()])
			}
			for _, o := range e.Operands {
				columns(o)
			}
		}
		for _, key := range g.keys {
			if key.Kind != stmt.ExprColumn {
				columns(key)
			}
		}
	}
	for _, term := range a.Aggregates {
		need(term.Argument)
		for _, e := range term.Order {
			need(e)
		}
	}
	for i, pos := range g.extra {
		g.restore[pos] = len(g.keys) + i
	}
	// SQLite includes the source columns of result, sort, and residual
	// HAVING expressions in the sorter record even if it then uses the
	// saved key. Count them for the length limit without storing them.
	n := len(g.extra)
	for _, it := range r.items {
		if it.arithmetic != nil {
			need(it.arithmetic.Expression)
		}
	}
	for _, k := range g.sortKeys {
		if k.expression != nil {
			need(*k.expression)
		}
		if k.group != 0 {
			need(g.keys[k.group-1])
		}
	}
	for _, e := range a.Having {
		if e.HasAggregate() || e.Random() || e.HasSet() {
			need(e)
		}
	}
	if g.repeated = a.GroupRepeated; b.how.bugs.groupRepeatedOnce {
		g.repeated = nil
	}
	g.recordOnly = g.extra[n:]
	g.extra = g.extra[:n]
	return nil
}

func (b build) groupedRows(ctx context.Context, src source) (*aggregate, error) {
	// A grouping copies the group key, winners, and ordered arguments. A group input
	// spool copies its whole record.
	r := b.list
	// Groups that the select does not sort or number come as their rows are read, and whoever reads them can stop at any group, until
	// [readAhead] says more of that.
	early := len(r.group) > 0 && r.inputs == nil && !r.spooling() && !r.windowed()
	if !b.how.bugs.groupCarry {
		a := everyRow
		if early {
			a = oneByOne
		}
		lend(src, a)
	}
	g := r.inputs
	if g == nil {
		a, err := b.orderingSums(ctx, b.countingDistinct(r.aggregate(src, b.how.bugs)), src)
		if err != nil {
			return nil, err
		}
		if s := src.scanned(); s != nil {
			a.one = s.access.end != nil
		}
		a.early = early && !b.how.bugs.groupCarry
		return a, nil
	}
	g.source, g.engine, g.usage, g.limit = src, b.how.e, b.how.usage, b.limit
	if b.joined && b.how.bugs.joinUncharged {
		// The planted bug leaves the pairs out of the budget of the statement.
		g.usage = &core.SpoolUsage{}
	}
	g.order = b.order.columns
	g.dirs = make([]bool, len(g.order))
	for i, c := range g.order {
		desc := c.Descending
		if i >= b.order.explicit && !r.spooling() {
			desc = false
		}
		g.dirs[i] = desc
	}
	if r.bugs.groupUnstable {
		// The planted bug adds a descending arrival number to the key.
		g.dirs = append(g.dirs, true)
	}
	// The rows of a group leave the spool in the order in which they come.
	a, err := b.orderingSums(ctx, b.countingDistinct(r.aggregate(g, b.how.bugs)), src)
	if err != nil {
		return nil, err
	}
	if g.carried != nil {
		a.inputs = g
	}
	if r.bugs.groupHavingIgnored {
		// The planted bug loses the predicate on the completed group.
		a.having.group = nil
	}
	g.having, a.having.row = a.having.row, nil
	return a, nil
}

func (g *groupInputs) columns() []Column {
	return append(slices.Clone(g.source.columns()), make([]Column, len(g.keys))...)
}

func (g *groupInputs) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return cursorRows(g.cursor(ctx))
}

func (g *groupInputs) cursor(ctx context.Context) *inputCursor {
	return &inputCursor{spoolCursor: bufferedSpool(ctx, g.source, g.engine, g.usage, g.dirs, g.put), g: g}
}

// inputCursor is the cursor of a [groupInputs], over its spool.
type inputCursor struct {
	*spoolCursor
	g *groupInputs
}

func (c *inputCursor) next() ([]*s4qlpb.Value, error) {
	body, err := c.spoolCursor.next()
	if err != nil || body == nil {
		return nil, err
	}
	g := c.g
	// Restore only the positions read by bound aggregate arguments.
	row := make([]*s4qlpb.Value, g.width+len(g.keys))
	for pos, i := range g.restore {
		row[pos] = body[i]
	}
	copy(row[g.width:], body[:len(g.keys)])
	if g.carried != nil {
		row = append(row, body[len(body)-1])
	}
	return row, nil
}

// lateKeyError marks only errors from evaluating input keys.
type lateKeyError struct{ error }

// check refuses row by the length of SQLite's record of it, where body has the keys and the columns of extra.
func (g *groupInputs) check(body, row []*s4qlpb.Value) error {
	record := body
	for _, pos := range g.recordOnly {
		record = append(record, row[pos])
	}
	// SQLite's record has a value once for each term of the text.
	for i, n := range g.repeated {
		record = append(record, slices.Repeat(body[i:i+1], n)...)
	}
	if size := sorterLength(record, nil, nil, false, 0); size > int64(g.limit) {
		// SQLite checks the record limit only when it needs to grow
		// the output register. Its 1,200-byte lookaside slots can
		// hide an overrun of a small test limit, depending on reuse.
		if size <= 1200 {
			return &stmt.NotSupportedError{What: "grouping record over the length limit within SQLite lookaside", Offset: g.keys[0].Span.Start}
		}
		return &stepError{err: tooBig()}
	}
	return nil
}

// checkStored is [groupInputs.check] of a row whose keys are all columns of a table.
func (g *groupInputs) checkStored(row []*s4qlpb.Value) error {
	body := make([]*s4qlpb.Value, 0, len(g.keys)+len(g.extra)+len(g.recordOnly))
	for _, pos := range slices.Concat(g.positions, g.extra) {
		body = append(body, row[pos])
	}
	return g.check(body, row)
}

func (g *groupInputs) put(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, sequence int64) error {
	for _, condition := range g.having {
		v, err := condition.Eval(row)
		if err != nil {
			return fromExpr(err)
		}
		if n, ok := v.Integer(); !ok || n == 0 {
			return nil
		}
	}
	body := make([]*s4qlpb.Value, 0, len(g.keys)+len(g.extra)+len(g.recordOnly))
	for _, bound := range g.bound {
		v, err := bound.Eval(row)
		if err != nil {
			if g.engine != nil && g.engine.bugs.groupKeyLate {
				// The planted bug defers this error until the input spool drains.
				return lateKeyError{fromExpr(err)}
			}
			return fromExpr(err)
		}
		body = append(body, v.Proto())
	}
	for _, pos := range g.extra {
		body = append(body, row[pos])
	}
	if err := g.check(body, row); err != nil {
		return err
	}
	if g.computed != nil {
		g.longest = max(g.longest, g.columnsLength(row))
	}
	if g.engine == nil || !g.engine.bugs.aliasSpool {
		// The planted bug leaves the borrowed values in the spool.
		body = cloneValues(body)
	}
	key := make([]*s4qlpb.Value, len(g.order))
	for i, c := range g.order {
		key[i] = body[c.Position-g.width]
	}
	if len(g.dirs) > len(g.order) {
		key = append(key, s4qlpb.Value_builder{Integer: new(sequence)}.Build())
	}
	if g.carried != nil {
		body = append(body[:len(body):len(body)], integerValue(g.failed(row)))
	}
	return s.Put(ctx, key, body)
}

// failed computes the values of carried for the row, and gives the number of the first of their errors in
// failures, or 0.
func (g *groupInputs) failed(row []*s4qlpb.Value) int64 {
	var values []*s4qlpb.Value
	for i := range g.carried {
		if of := g.carried[i].of; of > 0 {
			values = append(values, values[of-1])
			continue
		}
		v, err := g.carried[i].compute(row)
		if err == nil {
			values = append(values, v)
			continue
		}
		// An error of an expression names its place and no value, so there are few.
		n := slices.IndexFunc(g.failures, func(e error) bool { return e.Error() == err.Error() })
		if n < 0 {
			n = len(g.failures)
			g.failures = append(g.failures, err)
		}
		return int64(n) + 1
	}
	g.longest = max(g.longest, sorterLength(values, nil, nil, false, 0)+g.columnsLength(row))
	return 0
}

// columnsLength is the bytes of the columns of the row that computed names.
func (g *groupInputs) columnsLength(row []*s4qlpb.Value) int64 {
	var values []*s4qlpb.Value
	for _, pos := range g.computed {
		values = append(values, row[pos])
	}
	return sorterLength(values, nil, nil, false, 0)
}
