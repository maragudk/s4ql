package core

import "strconv"

// sqlText is the text of a statement of the cache while it is built, in memory that the next text of the
// connection uses again: see [conn.text]. Its methods write to its end, and give it back.
type sqlText struct {
	b []byte
}

// text gives the empty text of the connection, for [conn.prepareText], [conn.execText], and the others that
// take one. It takes the memory of the text before it, so a text is built to its end and handed over before
// another one is begun. A statement that was prepared has a text of its own, and is not affected.
func (c *conn) text() *sqlText {
	c.built.b = c.built.b[:0]
	return &c.built
}

// add the parts as they are.
func (q *sqlText) add(parts ...string) *sqlText {
	for _, part := range parts {
		q.b = append(q.b, part...)
	}
	return q
}

// name of a table, an index, or a column, as [quote] quotes it.
func (q *sqlText) name(name string) *sqlText {
	q.b = appendQuoted(q.b, name)
	return q
}

// number n in decimal.
func (q *sqlText) number(n int) *sqlText {
	q.b = strconv.AppendInt(q.b, int64(n), 10)
	return q
}

// parameters from the first to the n-th, separated by commas: ?1, ?2, and so on.
func (q *sqlText) parameters(n int) *sqlText {
	for i := range n {
		if i > 0 {
			q.add(", ")
		}
		q.add("?").number(i + 1)
	}
	return q
}

// numbered names of the columns of a temporary table, separated by commas: k0, k1, and so on for the prefix k,
// as many as n.
func (q *sqlText) numbered(prefix string, n int) *sqlText {
	for i := range n {
		if i > 0 {
			q.add(", ")
		}
		q.add(prefix).number(i)
	}
	return q
}

// columns of the table t at positions, quoted and separated by commas.
func (q *sqlText) columns(t *table, positions []int) *sqlText {
	for i, position := range positions {
		if i > 0 {
			q.add(", ")
		}
		q.name(t.columns[position].name)
	}
	return q
}

// allColumns of the table t, as [sqlText.columns] writes them.
func (q *sqlText) allColumns(t *table) *sqlText {
	for i, c := range t.columns {
		if i > 0 {
			q.add(", ")
		}
		q.name(c.name)
	}
	return q
}

// keyIs compares the primary-key columns of the table t under the alias t with the parameters from the first
// on, in key order.
func (q *sqlText) keyIs(t *table) *sqlText {
	return q.columnsAre(t, t.key)
}

// columnsAre compares the columns of the table t under the alias t at positions with the parameters from the
// first on, in their order.
func (q *sqlText) columnsAre(t *table, positions []int) *sqlText {
	for i, position := range positions {
		if i > 0 {
			q.add(" and ")
		}
		q.add("t.").name(t.columns[position].name).add(" = ?").number(i + 1)
	}
	return q
}

// source of an insert of one row, whose parameters are the values of row: VALUES, or a SELECT where the row
// may be too big, for the reason that [conn.mayBeTooBig] gives. The condition keeps an ON CONFLICT after it
// from being read as one of a join.
func (q *sqlText) source(n int, mayBeTooBig bool) *sqlText {
	if mayBeTooBig {
		return q.add("select ").parameters(n).add(" where true")
	}
	return q.add("values (").parameters(n).add(")")
}

// appendQuoted appends the name to b as [quote] quotes it.
func appendQuoted(b []byte, name string) []byte {
	b = append(b, '"')
	for i := range len(name) {
		if name[i] == '"' {
			b = append(b, '"')
		}
		b = append(b, name[i])
	}
	return append(b, '"')
}
