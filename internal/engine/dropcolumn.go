package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// dropColumn drops the column at a position of a table.
type dropColumn struct {
	w        writer
	table    string
	position int
}

func (d *dropColumn) check(context.Context) error { return nil }

func (d *dropColumn) run(ctx context.Context) (int64, error) {
	return 0, d.w.dropColumn(ctx, d.table, d.position)
}

// buildDropColumn is the sink of the plan p of an ALTER TABLE DROP COLUMN, in the transaction of w. It fails
// with SQLite's errors in SQLite's order, for a table that does not exist, for a column that the table does
// not have, and for one of its primary key, and then with [heldColumn]. SQLite writes the rows of the table
// again when it steps the statement, so its error for a row that is too big comes when the sink runs.
func buildDropColumn(ctx context.Context, w writer, p *DropColumn, b bugs) (sink, error) {
	t, err := w.table(ctx, p.Table.Value)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, noSuchTable(p.Table.Value)
	}
	position, ok := columnPositions(t)[p.Column.Fold()]
	if !ok {
		return nil, noSuchColumnToDrop(p.Column)
	}
	if slices.Contains(primaryKey(t), position) {
		return nil, primaryKeyDropped(p.Column.Value)
	}
	held, err := columnHolders(ctx, w, t, position)
	if err != nil {
		return nil, err
	}
	if b.dropFirstHeld {
		if held.indexes, err = firstHeld(ctx, w, t, position, held.indexes); err != nil {
			return nil, err
		}
	}
	if err := heldColumn(t, position, held, p.Column); err != nil {
		return nil, err
	}
	if b.dropByPlace {
		key := primaryKey(t)
		position -= len(slices.DeleteFunc(slices.Clone(key), func(k int) bool { return k > position }))
	}
	return &dropColumn{w: w, table: t.GetTable(), position: position}, nil
}

// noSuchColumnToDrop is `no such column: "%s"`, with the name as the statement writes it, also with quotes of
// its own.
func noSuchColumnToDrop(name stmt.Name) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: fmt.Sprintf(`no such column: "%v"`, name.Raw), Offset: name.Offset}
}

// primaryKeyDropped is `cannot drop PRIMARY KEY column: "%s"`, with the name as the statement writes it,
// without quotes of its own.
func primaryKeyDropped(name string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: fmt.Sprintf(`cannot drop PRIMARY KEY column: "%v"`, name), Offset: -1}
}

// holders of a column, without which it cannot be dropped.
type holders struct {
	// constraint of the table that holds the column: "PRIMARY KEY", "UNIQUE", or "FOREIGN KEY" for one that
	// is written after the columns, or "".
	constraint string
	// indexes holds the names of the indexes that hold the column, in the order in which they were created.
	indexes []string
	// child is a table with a foreign key that references the column, which is then in one of the indexes if
	// no constraint holds it, or "".
	child string
}

// columnHolders gives what holds the column at the position of the table t. A foreign key that is written
// with its column holds nothing, since it goes with the column. A column that a foreign key references is in
// the primary key, in a UNIQUE, or in a unique index, which cannot be dropped while the key is there.
func columnHolders(ctx context.Context, w writer, t *s4qlpb.CreateTable, position int) (holders, error) {
	var held holders
	at := uint32(position)
	switch {
	case slices.Contains(t.GetPrimaryKey(), at):
		held.constraint = "PRIMARY KEY"
	case slices.ContainsFunc(t.GetUnique(), func(u *s4qlpb.UniqueConstraint) bool { return slices.Contains(u.GetColumns(), at) }):
		held.constraint = "UNIQUE"
	case slices.ContainsFunc(t.GetForeignKeys(), func(k *s4qlpb.ForeignKey) bool { return k.GetTableConstraint() && slices.Contains(k.GetColumns(), at) }):
		held.constraint = "FOREIGN KEY"
	}
	indexes, err := w.indexes(ctx, t.GetTable())
	if err != nil {
		return holders{}, err
	}
	for _, ix := range indexes {
		// The index of a constraint goes by the constraint.
		if !strings.HasPrefix(ix.GetIndex(), "sqlite_") && slices.ContainsFunc(ix.GetColumns(), func(c *s4qlpb.IndexColumn) bool { return c.GetColumn() == at }) {
			held.indexes = append(held.indexes, ix.GetIndex())
		}
	}
	keys, err := keysOn(ctx, w, t, position)
	if err != nil {
		return holders{}, err
	}
	if len(keys) > 0 {
		held.child = keys[0].Child
	}
	return held, nil
}

// keysOn gives the foreign keys that reference the column at the position of the table t.
func keysOn(ctx context.Context, w writer, t *s4qlpb.CreateTable, position int) ([]core.Reference, error) {
	references, err := w.references(ctx, t.GetTable())
	return slices.DeleteFunc(references, func(r core.Reference) bool { return !slices.Contains(r.Parent, position) }), err
}

// heldColumn is s4ql's "not supported" for a DROP COLUMN of the column at the position of the table t, which
// held holds, at the name of the statement, or nil. SQLite gives an error for each of them too. For a UNIQUE
// that is written with its one column it is `cannot drop UNIQUE column: "a"`, and for the others `error in
// table t after drop column: no such column: A`, `error in table t after drop column: unknown column "A" in
// foreign key definition`, or `error in index i after drop column: no such column: A`, with the column as the
// CREATE statement writes it. Neither the table nor its indexes say how that was, nor where a UNIQUE was
// written. SQLite finds what holds the column when it steps the statement, but for a UNIQUE that is written
// with its column, so in a read-only transaction the others give its error for that.
func heldColumn(t *s4qlpb.CreateTable, position int, held holders, name stmt.Name) error {
	column := t.GetColumns()[position].GetName()
	by := ""
	switch {
	case held.constraint != "":
		by = fmt.Sprintf("a %v of the table holds", held.constraint)
	case held.child != "":
		by = fmt.Sprintf("a FOREIGN KEY of %v references", held.child)
	case held.indexes != nil:
		return &stepError{err: &stmt.NotSupportedError{Offset: name.Offset, What: fmt.Sprintf("ALTER TABLE DROP COLUMN of the column %v, which an index holds; first write %v", column, dropIndexes(held.indexes))}}
	default:
		return nil
	}
	err := &stmt.NotSupportedError{Offset: name.Offset, What: fmt.Sprintf("ALTER TABLE DROP COLUMN of the column %v, which %v; in one transaction, read all rows, drop the table, create it without the column and the constraints that hold or reference it, insert the rows without its value, and create its other indexes again"+
		", and if a FOREIGN KEY of another table references this one, drop that table first and make it again last, in the same way, and without the FOREIGN KEY if it references the column, and if one references the table itself, insert all rows in one INSERT", column, by)}
	if held.constraint == "UNIQUE" {
		return err
	}
	return &stepError{err: err}
}

// dropIndexes gives the statements that drop the indexes with the names, for an advice.
func dropIndexes(names []string) string {
	drops := make([]string, len(names))
	for i, name := range names {
		drops[i] = "DROP INDEX " + identifier(name)
	}
	return strings.Join(drops, " and ")
}
