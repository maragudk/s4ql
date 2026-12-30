package core

import (
	"encoding/binary"
	"maps"
	"math"
	"slices"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// touchedMemory is the number of bytes, as [heldSize] counts them, that a transaction holds in memory of the
// rows that it touched, before the keys of a table go to temporary tables.
const touchedMemory = 256 << 10

// heldRow is what a transaction did to the row of one key that it touched and holds in memory.
type heldRow struct {
	// start and end are where [txTable.rows] has the row as the transaction wrote it last, or its key if gone
	// says that the transaction deleted it last, as a commit object holds them.
	start, end int
	gone       bool
	// existed is whether the table had a row with the key when the transaction began.
	existed bool
}

// undoneHold is the entry of a key in a map of [txTable.held] before a change of it, or that there was none.
type undoneHold struct {
	held   map[string]heldRow
	key    string
	before heldRow
	was    bool
}

// touch the row of the table t with the given primary key, after the transaction wrote row there, or
// deleted the row with the key for a nil row, if the table existed when the transaction began: the key is
// recorded as touched, unless it is already, and, the first time, also whether the row existed before the
// change. The first record of a key stays, so it says whether the row existed when the transaction began.
//
// The rows are held in memory, as [Tx.hold] says, up to [touchedMemory]. Beyond that, the keys are in temporary
// tables of the cache, as [Tx.touchTemp] says, and the rows are read back from their table for the commit object,
// so that a transaction can change any number of rows. The commit object is the same either way.
func (tx *Tx) touch(t *table, key, row []*s4qlpb.Value, existed bool) error {
	e := tx.changed(t.name)
	if e.created {
		return nil
	}
	key = keyOfZero(key)
	if e.touched == "" {
		if held, err := tx.hold(t, e, key, row, existed); held || err != nil {
			return err
		}
		if err := tx.spillTouched(t, e); err != nil {
			return err
		}
	}
	return tx.touchTemp(t, e, key, existed)
}

// keyOfZero is the key with each zero without its sign, which the key of a delete can have where the row has none.
func keyOfZero(key []*s4qlpb.Value) []*s4qlpb.Value {
	key = slices.Clone(key)
	for i, v := range key {
		if v.HasReal() && v.GetReal() == 0 {
			key[i] = s4qlpb.Value_builder{Real: new(0.0)}.Build()
		}
	}
	return key
}

// touchedLimit is [touchedMemory], or what a test has in its place.
func (tx *Tx) touchedLimit() int {
	if n := tx.d.options.local.memory; n != nil {
		return *n
	}
	return touchedMemory
}

// heldSize is the most that a touched row takes in memory: its bytes in the commit object, at most 13 beside the
// text or the blob of each value, its key as [appendOrdered] writes it, and what the map and the way back to
// a savepoint take for it.
func heldSize(key, row []*s4qlpb.Value) int {
	size := 128
	for _, v := range key {
		size += 8 + 2*(len(v.GetText())+len(v.GetBlob()))
	}
	if row == nil {
		row = key
	}
	for _, v := range row {
		size += 13 + len(v.GetText()) + len(v.GetBlob())
	}
	return size
}

// hold the row of e with the given key, which the transaction wrote last as row, or deleted for a nil row, and
// report whether it did, which it does not where the transaction would then hold more than [touchedMemory].
//
// Every write of a row goes through [Tx.touch], so the row that is held is the one that the cache has, which gives a
// value back as it was written. A change of the columns of a table moves its keys out of memory first, by
// [Tx.spillTouched], since the cache then has other rows.
func (tx *Tx) hold(t *table, e *txTable, key, row []*s4qlpb.Value, existed bool) (bool, error) {
	size := heldSize(key, row)
	if tx.held+size > tx.touchedLimit() {
		return false, nil
	}
	h := heldRow{start: len(e.rows), gone: row == nil, existed: existed}
	var rows []byte
	var err error
	if h.gone {
		rows, err = format.AppendPrimaryKey(e.rows, key)
	} else {
		rows, err = format.AppendRow(e.rows, tx.committed(t, row))
	}
	if err != nil {
		return false, err
	}
	h.end = len(rows)
	if e.held == nil {
		e.held = map[string]heldRow{}
	}
	text := string(orderedKey(key))
	before, was := e.held[text]
	if was {
		h.existed = before.existed
		if tx.d.bugs.heldStale && !h.gone && !before.gone {
			// The planted bug.
			h = before
		}
	}
	if tx.saved != nil {
		tx.undone = append(tx.undone, undoneHold{held: e.held, key: text, before: before, was: was})
	}
	e.held[text], e.rows = h, rows
	e.heldSize += size
	tx.held += size
	return true, nil
}

// undoHolds takes what the transaction holds in memory back to the savepoint that is open. The entries of
// [Tx.order], which the savepoint has copies of, hold the rest.
func (tx *Tx) undoHolds() {
	if tx.d.bugs.heldNotUndone {
		// The planted bug, for [Tx.keepHeld].
		for _, e := range tx.order {
			e.held = maps.Clone(e.held)
		}
	}
	for _, u := range slices.Backward(tx.undone) {
		if u.was {
			u.held[u.key] = u.before
		} else {
			delete(u.held, u.key)
		}
	}
	tx.undone = nil
}

// forgetHeld lets go of the rows of e that are in memory. A savepoint that is open keeps them for a rollback to it.
func (tx *Tx) forgetHeld(e *txTable) {
	tx.held -= e.heldSize
	e.held, e.rows, e.heldSize = nil, nil, 0
}

// spillTouched makes the temporary tables of the keys that the transaction touched in the table t of e, and
// moves those that are in memory there.
func (tx *Tx) spillTouched(t *table, e *txTable) error {
	touched, shape, err := tx.c.takeKeys(t, nil)
	if err != nil {
		return err
	}
	existed, _, err := tx.c.takeKeys(t, nil)
	if err != nil {
		return err
	}
	e.touched, e.existed, e.shape = touched, existed, shape
	texts := e.heldKeys()
	if tx.d.bugs.heldDropped && len(texts) > 0 {
		// The planted bug.
		texts = texts[:len(texts)-1]
	}
	for _, text := range texts {
		h := e.held[text]
		key, err := e.keyOf(t, h)
		if err != nil {
			return err
		}
		if err := tx.touchTemp(t, e, key, h.existed); err != nil {
			return err
		}
	}
	tx.forgetHeld(e)
	return nil
}

// spillHeld is [Tx.spillTouched] for a table that is there, if any of its keys is in memory.
func (tx *Tx) spillHeld(t *table) error {
	e := tx.tables[fold(t.name)]
	if e == nil || len(e.held) == 0 {
		return nil
	}
	return tx.spillTouched(t, e)
}

// touchTemp records the key in the temporary tables of e.
//
// A key is recorded after the change, and only when SQLite took the change, so that a change that
// SQLite refuses leaves no record. A temporary table holds the key alone, and SQLite's record of a
// key is never larger than the record of a row with that key, so SQLite takes the key whenever it
// took the change, and does not refuse it as too big where a row of SQLite's own table would fit. For
// that, a zero is recorded without its sign, since SQLite's record of -0.0 is the longer one.
func (tx *Tx) touchTemp(t *table, e *txTable, key []*s4qlpb.Value, existed bool) error {
	first, err := tx.c.countText(tx.c.text().add("insert or ignore into temp.").name(e.touched).add(" values (").parameters(len(t.key)).add(") returning 1"), values(key)...)
	if err != nil || first == 0 || !existed {
		return err
	}
	return tx.c.execText(tx.c.text().add("insert into temp.").name(e.existed).add(" values (").parameters(len(t.key)).add(")"), values(key)...)
}

// isTouched reports whether the transaction recorded a key of the table.
func (e *txTable) isTouched() bool {
	return e.touched != "" || len(e.held) > 0
}

// heldKeys are the keys of [txTable.held] in the order of the primary key.
func (e *txTable) heldKeys() []string {
	return slices.Sorted(maps.Keys(e.held))
}

// keyOf the row h of e, which is one of the table t.
func (e *txTable) keyOf(t *table, h heldRow) ([]*s4qlpb.Value, error) {
	b := e.rows[h.start:h.end]
	if h.gone {
		var key s4qlpb.PrimaryKey
		err := proto.Unmarshal(b, &key)
		return key.GetValues(), err
	}
	var row s4qlpb.Row
	if err := proto.Unmarshal(b, &row); err != nil {
		return nil, err
	}
	return keyOfZero(t.keyOf(row.GetValues())), nil
}

// spoolHeld writes the net effect of the transaction on the table t of e whose rows are in memory, as
// [Tx.spoolTouched] does, and returns the number of keys and rows.
func (tx *Tx) spoolHeld(w *format.CommitWriter, t *table, e *txTable) (int, error) {
	bugs := tx.d.bugs
	keys, columns := e.heldKeys(), positions(len(t.columns))
	if bugs.heldReversed {
		// The planted bug.
		slices.Reverse(keys)
	}
	var changes int
	writeDeletes := func() error {
		for _, key := range keys {
			h := e.held[key]
			if !h.gone || !h.existed || bugs.forgetDelete {
				// (With forgetDelete, the planted bug.)
				continue
			}
			changes++
			if err := w.DeleteMarshalledRow(t.name, len(t.key), e.rows[h.start:h.end]); err != nil {
				return err
			}
		}
		return nil
	}
	if !bugs.deletesLast {
		if err := writeDeletes(); err != nil {
			return 0, err
		}
	}
	for _, key := range keys {
		h := e.held[key]
		if h.gone {
			continue
		}
		changes++
		n := 1
		if bugs.keyTwice {
			// The planted bug.
			n = 2
		}
		for range n {
			if err := w.UpsertMarshalledRow(t.name, columns, e.rows[h.start:h.end]); err != nil {
				return 0, err
			}
		}
	}
	if bugs.deletesLast {
		// The planted bug.
		if err := writeDeletes(); err != nil {
			return 0, err
		}
	}
	return changes, nil
}

// orderedKey is the key, whose zeros have no sign, in bytes that are the same for the same key and that sort as
// SQLite sorts the keys of a table. The values of one column of a key all have the type of the column, and
// none is NULL, so nothing says the type.
func orderedKey(key []*s4qlpb.Value) []byte {
	var b []byte
	for _, v := range key {
		b = appendOrdered(b, v)
	}
	return b
}

// appendOrdered appends one value of [orderedKey] to b.
func appendOrdered(b []byte, v *s4qlpb.Value) []byte {
	const sign = 1 << 63
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return binary.BigEndian.AppendUint64(b, uint64(v.GetInteger())^sign)
	case s4qlpb.Value_Real_case:
		bits := math.Float64bits(v.GetReal())
		if bits&sign != 0 {
			// The larger the bits of a negative real, the smaller it is.
			return binary.BigEndian.AppendUint64(b, ^bits)
		}
		return binary.BigEndian.AppendUint64(b, bits|sign)
	case s4qlpb.Value_Text_case:
		// A text holds no NUL, so one ends it, and a text comes after every text that it begins with.
		return append(append(b, v.GetText()...), 0)
	default:
		// A NUL of a blob is followed by 255, and the two at its end by none.
		for _, c := range v.GetBlob() {
			if b = append(b, c); c == 0 {
				b = append(b, 255)
			}
		}
		return append(b, 0, 0)
	}
}
