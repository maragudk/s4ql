package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
)

// Uniqueness is judged by the storage, whose write of a row fails for a row that has the values of
// another in the columns of the primary key, of a constraint of uniqueness, or of a unique index, and
// says which one, in SQLite's order. The engine decides the rest: which rows a statement writes and in
// which order, what an upsert does with a conflict, and what to write in place of an update whose own
// order of rows makes it fail.

// uniqueSet is the columns that no two rows of a table have the same values in: those of its primary
// key, of a constraint of uniqueness, or of a unique index. A row with NULL in one of them has the
// values of no other row.
type uniqueSet struct {
	// index is the name of the index that holds the columns, and empty for the primary key.
	index string
	// columns holds their positions in the table, in the order of the index.
	columns []int
}

// uniqueSets of the table t: its primary key, and then those of its indexes, in the order of
// [reader.indexes].
func uniqueSets(ctx context.Context, r reader, t *s4qlpb.CreateTable) ([]uniqueSet, error) {
	sets := []uniqueSet{{columns: primaryKey(t)}}
	indexes, err := r.indexes(ctx, t.GetTable())
	if err != nil {
		return nil, err
	}
	for _, ix := range indexes {
		if !ix.GetUnique() {
			continue
		}
		set := uniqueSet{index: ix.GetIndex()}
		for _, c := range ix.GetColumns() {
			set.columns = append(set.columns, int(c.GetColumn()))
		}
		sets = append(sets, set)
	}
	return sets, nil
}

// failure is the message of SQLite for a row of the table t that has the values of another row in the
// columns of the set.
func (s uniqueSet) failure(t *s4qlpb.CreateTable) string {
	names := make([]string, len(s.columns))
	for i, position := range s.columns {
		names[i] = t.GetTable() + "." + t.GetColumns()[position].GetName()
	}
	return "UNIQUE constraint failed: " + strings.Join(names, ", ")
}

// holder is the row of the table t that has the values of row in the columns of the set, or nil if
// there is none.
func (s uniqueSet) holder(ctx context.Context, r reader, t *s4qlpb.CreateTable, row []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	values := valuesAt(row, s.columns)
	if s.index == "" {
		return r.get(ctx, t.GetTable(), values)
	}
	for _, v := range values {
		if v.HasNull() {
			return nil, nil
		}
	}
	for found, err := range r.scan(ctx, t.GetTable(), core.IndexScan{Index: s.index, Equal: values}) {
		return found, err
	}
	return nil, nil
}

// uniqueFailed is err, an error of the storage for a row that has the unique values of another row, as
// SQLite's error.
func uniqueFailed(err *core.UniqueError) error {
	code := sqlerr.CodeConstraintUnique
	if err.PrimaryKey {
		code = sqlerr.CodeConstraintPrimaryKey
	}
	return &sqlerr.Error{Code: sqlerr.CodeConstraint, ExtendedCode: code, Message: err.Message, Offset: -1}
}

// collided gives the error of [uniqueFailed] in err, or nil if there is none.
func collided(err error) *sqlerr.Error {
	if e, ok := errors.AsType[*sqlerr.Error](err); ok && (e.ExtendedCode == sqlerr.CodeConstraintPrimaryKey || e.ExtendedCode == sqlerr.CodeConstraintUnique) {
		return e
	}
	return nil
}

// updateCollision is the error of an update for a row that it gives the unique values of another row,
// whose primary key is holder. If the update changes that row too, after the one that fails, then its
// order of rows made it fail, and [updateCollision.later] says what to write instead.
type updateCollision struct {
	failed *sqlerr.Error
	holder []*s4qlpb.Value
	// integers reports whether the update sets an integer among the columns of the values.
	integers bool
	// keyed is what to write instead where a foreign key has or references one of the columns that the update
	// sets, or "": the values that no row has, of the other advice, would break it.
	keyed string
}

func (c *updateCollision) Error() string { return c.failed.Error() }

// later is the error where the update changes the row of the holder after the one that fails.
func (c *updateCollision) later() error {
	e := *c.failed
	e.Advice = "the UPDATE changes the row that has these values after this one; write one in a transaction that gives each row values that no row has, and then one for each row, by its key, with its new values"
	switch {
	case c.keyed != "":
		e.Advice = "the UPDATE changes the row that has these values after this one, and a foreign key holds for them at the end of each statement; " + c.keyed
	case c.integers:
		e.Advice = "the UPDATE changes the row that has these values after this one; write two in one transaction: where no value is negative before or after, SET n = -1 - (n + 1) in place of SET n = n + 1, and then SET n = -1 - n WHERE n < 0; otherwise give each row values that no row has, and then each row its new values, by its key"
	}
	return &e
}

// collision of err, an error of the write of the new row of an update, as an [updateCollision] if it
// is one of uniqueness that another order of the rows may avoid, and err as it is otherwise: also where
// the update gives the row that has the values the same ones, so that the two collide in every order, and
// for an update that draws, since the values of that row would be another draw.
func (u *update) collision(ctx context.Context, row []*s4qlpb.Value, err error) error {
	failed := collided(err)
	if failed == nil || u.draws {
		return err
	}
	for _, s := range u.unique {
		if s.failure(u.table) != failed.Message {
			continue
		}
		holder, readErr := s.holder(ctx, u.w, u.table, row)
		if readErr != nil {
			return readErr
		}
		if holder == nil {
			return err
		}
		moved, moveErr := u.newRow(holder)
		if moveErr != nil {
			return err
		}
		// A NULL is no value that two rows share.
		if after := valuesAt(moved, s.columns); !slices.ContainsFunc(after, (*s4qlpb.Value).HasNull) && slices.EqualFunc(after, valuesAt(row, s.columns), equalValues) {
			return err
		}
		set := slices.DeleteFunc(slices.Clone(s.columns), func(position int) bool { return !slices.Contains(u.positions, position) })
		integers := slices.ContainsFunc(set, func(position int) bool { return row[position].HasInteger() })
		c := &updateCollision{failed: failed, holder: valuesAt(holder, u.key), integers: integers}
		// Another unique column that the update sets can collide too, once this one does not.
		unique := slices.DeleteFunc(slices.Clone(u.positions), func(position int) bool {
			return !slices.ContainsFunc(u.unique, func(s uniqueSet) bool { return slices.Contains(s.columns, position) })
		})
		keyed, keyErr := setsForeignKey(ctx, u.w, u.table, unique)
		if keyErr != nil {
			return keyErr
		}
		if keyed {
			c.keyed = u.keyedAdvice()
		}
		return c
	}
	return err
}

// keyedAdvice says what to write in place of an update whose own order of rows made it fail, where a foreign
// key has the columns: an upsert, whose rows come in the order of its text, and which gives them all their
// values in one statement. It finds a row by a key that the update does not set and that is never NULL.
func (u *update) keyedAdvice() string {
	target := slices.IndexFunc(u.unique, func(s uniqueSet) bool {
		return !slices.ContainsFunc(s.columns, func(position int) bool {
			return slices.Contains(u.positions, position) || !slices.Contains(u.key, position) && u.table.GetColumns()[position].GetNullable()
		})
	})
	if target < 0 {
		return "no rewrite as one statement is known, as the table has no other primary key or unique NOT NULL column by which an INSERT with ON CONFLICT finds the row"
	}
	names := func(positions []int) string {
		var list []string
		for _, position := range positions {
			list = append(list, identifier(u.table.GetColumns()[position].GetName()))
		}
		return strings.Join(list, ", ")
	}
	var set []string
	for _, position := range u.positions {
		name := identifier(u.table.GetColumns()[position].GetName())
		set = append(set, name+" = excluded."+name)
	}
	return fmt.Sprintf("write INSERT with every column of each row and its new values, ON CONFLICT (%v) DO UPDATE SET %v, and put a row that gives values up before the one that takes them; where rows exchange values, put one of them before the others too, with values that no row has", names(u.unique[target].columns), strings.Join(set, ", "))
}

// setsUnique reports whether the update sets a column of a set of unique columns, so that whether it
// fails depends on the order in which it changes its rows.
func (u *update) setsUnique() bool {
	return slices.ContainsFunc(u.unique, func(s uniqueSet) bool {
		return slices.ContainsFunc(s.columns, func(position int) bool { return slices.Contains(u.positions, position) })
	})
}

// uniqueConstraints of the plan p of a create table, whose names [columnsError] has checked, as the
// commit format holds them, and how many of them come before the index of the primary key.
func uniqueConstraints(p *CreateTable) (constraints []*s4qlpb.UniqueConstraint, before *uint32, err error) {
	names := make([]string, len(p.Columns))
	for i, c := range p.Columns {
		names[i] = c.Name.Value
	}
	of := positionsOf(names)
	var n uint32
	for _, u := range p.Unique {
		var constraint s4qlpb.UniqueConstraint_builder
		for _, name := range u.Columns {
			position, ok := of[name.Fold()]
			if !ok {
				return nil, nil, internalError("a constraint of uniqueness of the column %v, which its table does not have", name.Value)
			}
			constraint.Columns = append(constraint.Columns, uint32(position))
		}
		constraints = append(constraints, constraint.Build())
		if u.BeforePrimaryKey {
			n++
		}
	}
	if n > 0 {
		// Only when there are some, as the storage gives the table back.
		before = new(n)
	}
	return constraints, before, nil
}

// constraintIndex reports whether name is that of the index that SQLite makes for the primary key or
// for a constraint of uniqueness of a table of r, sqlite_autoindex_t_1 and so on, one for each.
func constraintIndex(ctx context.Context, r reader, name string) (bool, error) {
	rest, ok := strings.CutPrefix(fold(name), "sqlite_autoindex_")
	at := strings.LastIndexByte(rest, '_')
	if !ok || at < 0 {
		return false, nil
	}
	t, err := r.table(ctx, rest[:at])
	if err != nil || t == nil {
		return false, err
	}
	for n := 1; n <= 1+len(t.GetUnique()); n++ {
		if rest[at+1:] == fmt.Sprint(n) {
			return true, nil
		}
	}
	return false, nil
}
