package engine

import (
	"bytes"
	"context"
	"fmt"
	"iter"
	"math"
	"path/filepath"
	"slices"
	"testing"

	"hegel.dev/go/hegel"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/store/simstore"
)

func TestBuild_groupedRows(t *testing.T) {
	b := build{
		list:  &resultList{inputs: &groupInputs{}},
		order: orderBy{columns: []core.KeyColumn{{Descending: true}}, explicit: 1},
	}
	_, err := b.groupedRows(t.Context(), &scan{})
	is.NotError(t, err)
	b.order.columns[0].Descending = false
	_, err = b.groupedRows(t.Context(), &scan{})
	is.NotError(t, err)
	is.EqualSlice(t, []bool{false}, b.list.inputs.dirs)
}

func TestWideRowKey(t *testing.T) {
	key := []*s4qlpb.Value{
		s4qlpb.Value_builder{Integer: new(int64(0))}.Build(),
		s4qlpb.Value_builder{Text: new("a\x00")}.Build(),
		s4qlpb.Value_builder{Blob: []byte{0, 0}}.Build(),
	}
	dirs := []bool{false, true, false}
	// Include presence bytes, both terminators, and three escaped zero bytes.
	is.Equal(t, 22, len(wideRowKey(key, dirs, 100).GetBlob()))
	is.Equal(t, 21, len(wideRowKey(key, dirs, 21).GetBlob()))
}

// wideKeys by the kind of a term: values at the edges of the encoding, and NULL first.
var wideKeys = func() [][]*s4qlpb.Value {
	null := s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
	kinds := [][]*s4qlpb.Value{{null}, {null}, {null}, {null}}
	for _, v := range []int64{0, 1, -1, 2, 255, 256, -256, math.MaxInt64, math.MinInt64, math.MinInt64 + 1} {
		kinds[0] = append(kinds[0], s4qlpb.Value_builder{Integer: new(v)}.Build())
	}
	for _, v := range []float64{0, math.Copysign(0, -1), 1, -1, 1.5, -1.5, math.SmallestNonzeroFloat64, -math.SmallestNonzeroFloat64,
		0x1p-1022, -0x1p-1022, 0x1p-1023, -0x1p-1023, math.MaxFloat64, -math.MaxFloat64, math.Inf(1), math.Inf(-1)} {
		kinds[1] = append(kinds[1], s4qlpb.Value_builder{Real: new(v)}.Build())
	}
	// The bytes that the encoding escapes and ends with. Many are prefixes of others.
	for _, v := range []string{"", "\x00", "\x00\x00", "\x00\x01", "\x00\xff", "\x01", "a", "a\x00", "a\x00\x00", "a\x00\xff", "a\x01", "aa", "a\xff", "\xfe", "\xff", "\xff\x00", "\xff\xff"} {
		kinds[2] = append(kinds[2], s4qlpb.Value_builder{Text: new(v)}.Build())
		kinds[3] = append(kinds[3], s4qlpb.Value_builder{Blob: []byte(v)}.Build())
	}
	return kinds
}()

// checkWideKeys packs the keys a and b, and requires that their bytes order as their terms do, one by
// one, each in its direction, and that a limit cuts a key to its start.
func checkWideKeys(t interface{ Fatalf(string, ...any) }, a, b []*s4qlpb.Value, dirs []bool) {
	want := 0
	for i := 0; i < len(dirs) && want == 0; i++ {
		c, err := compareKey(a[i], b[i])
		if err != nil {
			t.Fatalf("%v and %v: %v", a[i], b[i], err)
		}
		if want = c; dirs[i] {
			want = -c
		}
	}
	var packed [2][]byte
	for i, key := range [][]*s4qlpb.Value{a, b} {
		packed[i] = wideRowKey(key, dirs, 1000).GetBlob()
	}
	for i, key := range [][]*s4qlpb.Value{a, b} {
		for limit := range len(packed[i]) + 1 {
			if start := wideRowKey(key, dirs, int64(limit)).GetBlob(); !bytes.Equal(start, packed[i][:limit]) {
				t.Fatalf("%v with %v and at most %v bytes gives %x, and whole %x", key, dirs, limit, start, packed[i])
			}
			// A start as long as the other key orders as the whole key does.
			if other := packed[1-i]; limit >= len(other) && bytes.Compare(packed[i][:limit], other) != bytes.Compare(packed[i], other) {
				t.Fatalf("%x and its first %v bytes order otherwise against %x", packed[i], limit, other)
			}
		}
	}
	if got := bytes.Compare(packed[0], packed[1]); got != want {
		t.Fatalf("%v and %v with %v compare as %v, and packed %x and %x as %v", a, b, dirs, want, packed[0], packed[1], got)
	}
}

// TestWideRowKey_pairs checks every pair of values of each kind in both directions, alone and with a
// second term after it, whose bytes must not decide for the first.
func TestWideRowKey_pairs(t *testing.T) {
	for _, kind := range wideKeys {
		for _, a := range kind {
			for _, b := range kind {
				for _, desc := range []bool{false, true} {
					checkWideKeys(t, []*s4qlpb.Value{a}, []*s4qlpb.Value{b}, []bool{desc})
					for _, next := range wideKeys {
						last := next[len(next)-1]
						for _, desc2 := range []bool{false, true} {
							checkWideKeys(t, []*s4qlpb.Value{a, next[0]}, []*s4qlpb.Value{b, last}, []bool{desc, desc2})
							checkWideKeys(t, []*s4qlpb.Value{a, last}, []*s4qlpb.Value{b, next[1]}, []bool{desc, desc2})
						}
					}
				}
			}
		}
	}
}

// TestHegel_wideRowKey checks keys of several terms, with any value of each type.
func TestHegel_wideRowKey(t *testing.T) {
	hegel.Test(t, func(ht *hegel.T) {
		var dirs []bool
		var keys [2][]*s4qlpb.Value
		for range hegel.Draw(ht, hegel.Integers(1, 5)) {
			dirs = append(dirs, hegel.Draw(ht, hegel.Booleans()))
			kind := hegel.Draw(ht, hegel.Integers(0, 3))
			for j := range keys {
				v := hegel.Draw(ht, hegel.SampledFrom(wideKeys[kind]))
				switch {
				case j == 1 && hegel.Draw(ht, hegel.Booleans()):
					// Equal terms let the next one decide.
					v = keys[0][len(keys[0])-1]
				case hegel.Draw(ht, hegel.Booleans()):
				case kind == 0:
					v = s4qlpb.Value_builder{Integer: new(hegel.Draw(ht, hegel.Integers[int64](math.MinInt64, math.MaxInt64)))}.Build()
				case kind == 1:
					if f := math.Float64frombits(hegel.Draw(ht, hegel.Integers[uint64](0, math.MaxUint64))); !math.IsNaN(f) {
						v = s4qlpb.Value_builder{Real: new(f)}.Build()
					}
				default:
					raw := hegel.Draw(ht, hegel.Lists(hegel.SampledFrom([]byte{0, 1, 'a', 0xfe, 0xff})).MaxSize(6))
					v = s4qlpb.Value_builder{Blob: append([]byte{}, raw...)}.Build()
					if kind == 2 {
						v = s4qlpb.Value_builder{Text: new(string(raw))}.Build()
					}
				}
				keys[j] = append(keys[j], v)
			}
		}
		checkWideKeys(ht, keys[0], keys[1], dirs)
	}, hegelOptions(2000)...)
}

// valueRows is a source of rows of one column.
type valueRows []*s4qlpb.Value

func (valueRows) scanned() *scan    { return nil }
func (valueRows) columns() []Column { return []Column{{Name: "c"}} }
func (v valueRows) rows(context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for _, c := range v {
			if !yield([]*s4qlpb.Value{c}, nil) {
				return
			}
		}
	}
}

// TestSpooledRows_types gives a sort a term of two types, which no statement can write. The orders in
// Go and in SQLite would differ, so the sort must fail, wherever its rows are.
func TestSpooledRows_types(t *testing.T) {
	null := s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
	one := s4qlpb.Value_builder{Integer: new(int64(1))}.Build()
	half := s4qlpb.Value_builder{Real: new(0.5)}.Build()
	text := s4qlpb.Value_builder{Text: new("1")}.Build()
	blob := s4qlpb.Value_builder{Blob: []byte("1")}.Build()
	h := sim.NewFree(sim.Buggify{})
	d, err := core.Open(t.Context(), h, simstore.New(h, simstore.Options{}).Client("a", nil), filepath.Join(t.TempDir(), "a.db"), "db", coretest.SyncOff(core.Options{}))
	is.NotError(t, err)
	defer func() { is.NotError(t, d.Close(t.Context())) }()
	is.NotError(t, d.Wait(t.Context()))
	e := New(d, h, Options{})
	sort := func(n int64, width int, vs ...*s4qlpb.Value) error {
		r := &spooledRows{source: valueRows(vs), keys: slices.Repeat([]sortKey{{}}, width), dirs: make([]bool, width), n: n, how: reading{e: e}}
		for _, err := range r.rows(t.Context()) {
			if err != nil {
				return err
			}
		}
		return nil
	}
	for _, buffer := range []int64{0, 20, math.MaxInt64} {
		e.sortBuffer = buffer
		for _, n := range []int64{0, 1} {
			for _, width := range []int{1, core.MaxSpoolKeys + 1} {
				for _, vs := range [][]*s4qlpb.Value{{one, null, half}, {null, one, text}, {text, blob}, {blob, null, null, one}} {
					is.Error(t, ErrInternal, sort(n, width, vs...))
				}
				is.NotError(t, sort(n, width, null, one, null, one))
			}
		}
	}
	is.NotError(t, d.Err())
}

func TestCompareStored(t *testing.T) {
	t.Run("should order any two values as SQLite does", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		s, err := c.Prepare("select ?1 < ?2, ?1 = ?2, ?1 is null, ?2 is null")
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Finalize()) }()

		values := []*s4qlpb.Value{s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()}
		for _, i := range []int64{math.MinInt64, math.MinInt64 + 1, -1 << 53, -2, -1, 0, 1, 2, 1<<53 - 1, 1 << 53, 1<<53 + 1, math.MaxInt64 - 1, math.MaxInt64} {
			values = append(values, s4qlpb.Value_builder{Integer: new(i)}.Build())
		}
		for _, r := range []float64{-math.MaxFloat64, -1 << 63, -1<<63 - 2048, -1 << 53, -1.5, -1, -0.5, math.Copysign(0, -1), 0, 5e-324, 0.5, 1, 1.5, 1 << 53, 1<<53 + 2, 1 << 62, 1 << 63, math.Nextafter(1<<63, 0), math.MaxFloat64} {
			values = append(values, s4qlpb.Value_builder{Real: new(r)}.Build())
		}
		for _, text := range []string{"", "a", "ab", "b", "å", "1"} {
			values = append(values, s4qlpb.Value_builder{Text: new(text)}.Build(), s4qlpb.Value_builder{Blob: []byte(text)}.Build())
		}
		for _, a := range values {
			for _, b := range values {
				for i, v := range []*s4qlpb.Value{a, b} {
					switch v.WhichKind() {
					case s4qlpb.Value_Integer_case:
						err = s.BindInt64(i+1, v.GetInteger())
					case s4qlpb.Value_Real_case:
						err = s.BindDouble(i+1, v.GetReal())
					case s4qlpb.Value_Text_case:
						err = s.BindText(i+1, v.GetText())
					case s4qlpb.Value_Blob_case:
						err = s.BindBlob(i+1, v.GetBlob())
					default:
						err = s.BindNull(i + 1)
					}
					is.NotError(t, err)
				}
				_, err := s.Step()
				is.NotError(t, err)
				expected := 1
				switch {
				case s.ColumnInt64(2) == 1 && s.ColumnInt64(3) == 1, s.ColumnInt64(1) == 1:
					expected = 0
				case s.ColumnInt64(2) == 1, s.ColumnInt64(0) == 1:
					// NULL comes first, and SQLite does not compare it.
					expected = -1
				}
				is.NotError(t, s.Reset())
				got, err := compareStored(a, b)
				is.NotError(t, err)
				is.Equal(t, expected, got, fmt.Sprint(a, " and ", b))
			}
		}
	})
}
