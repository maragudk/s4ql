package stmttest

import (
	"crypto/sha256"
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestProfilesNamed(t *testing.T) {
	t.Run("should give the profiles that the text names, and every profile for no text", func(t *testing.T) {
		ps, err := ProfilesNamed("windows,cte")
		is.NotError(t, err)
		is.EqualSlice(t, []*Profile{Windows, CTE}, ps)

		ps, err = ProfilesNamed("")
		is.NotError(t, err)
		is.EqualSlice(t, Profiles, ps)
	})

	for _, names := range []string{"window", "windows,", "windows, cte", ","} {
		t.Run(fmt.Sprintf("should refuse %q", names), func(t *testing.T) {
			_, err := ProfilesNamed(names)
			is.True(t, err != nil)
		})
	}
}

// fatal is a t of which only a fatal failure is seen.
type fatal struct {
	testing.TB
	failure string
}

func (f *fatal) Helper() {}

func (f *fatal) Fatalf(format string, args ...any) {
	f.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestChosen(t *testing.T) {
	// chosen gives what Chosen gives, or how it fails, with S4QL_PROFILES set to names.
	chosen := func(t *testing.T, names string, ps ...*Profile) (given []*Profile, failure string) {
		t.Helper()
		t.Setenv(ProfilesVariable, names)
		f := &fatal{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			given = Chosen(f, ps)
		}()
		<-done
		return given, f.failure
	}

	t.Run("should give those of the profiles that S4QL_PROFILES names, in their order, or all without it", func(t *testing.T) {
		ps, failure := chosen(t, "windows,json,cte", CTE, Like, Windows)
		is.Equal(t, "", failure)
		is.EqualSlice(t, []*Profile{CTE, Windows}, ps)
		ps, failure = chosen(t, "", CTE, Like)
		is.Equal(t, "", failure)
		is.EqualSlice(t, []*Profile{CTE, Like}, ps)
	})

	t.Run("should fail for a name that no profile has, and if none of the profiles is left", func(t *testing.T) {
		_, failure := chosen(t, "window", CTE, Windows)
		is.Equal(t, `S4QL_PROFILES: no profile has the name "window"`, failure)
		_, failure = chosen(t, "json", CTE, Windows)
		is.True(t, strings.Contains(failure, "none of these profiles is in this run"), failure)
	})
}

func TestProfileOf(t *testing.T) {
	t.Run("should give each profile the seeds of its slot, and the mixed profile those of a slot that no profile has", func(t *testing.T) {
		is.Equal(t, Mixed, Profiles[0])
		names, taken := map[string]bool{}, map[uint64]bool{}
		for _, p := range Profiles {
			is.True(t, !names[p.Name], p.Name)
			names[p.Name] = true
			first := p.Seed(0)
			is.True(t, !taken[first], p.Name)
			taken[first] = true
			for k := range uint64(5) {
				is.Equal(t, first+k*Slots, p.Seed(k))
				is.Equal(t, p, ProfileOf(p.Seed(k)))
			}
		}
		is.Equal(t, 20, Joins.Seed(0))
		is.Equal(t, 25, Joins3.Seed(0))
		is.Equal(t, 26, Conditional.Seed(0))
		is.Equal(t, 27, CountDistinct.Seed(0))
		is.Equal(t, 28, CTE.Seed(0))
		is.Equal(t, 29, ValuesExprs.Seed(0))
		is.Equal(t, 30, ReturningExprs.Seed(0))
		is.Equal(t, 31, Like.Seed(0))
		is.Equal(t, 1<<62+33-Slots, Keys.Seed(0))
		is.Equal(t, 1<<62+39-Slots, CorrelatedSubqueries.Seed(0))
		is.Equal(t, 1<<62+34-Slots, TextFns.Seed(0))
		is.Equal(t, 1<<62+36-Slots, AddColumns.Seed(0))
		is.Equal(t, 1<<62+37-Slots, Unique.Seed(0))
		is.Equal(t, 1<<62+40-Slots, Union.Seed(0))
		is.Equal(t, 1<<62+50-Slots, Crossed.Seed(0))
		is.Equal(t, 1<<62+58-Slots, Ordered.Seed(0))
		is.Equal(t, 1<<62+35-Slots, Windows.Seed(0))
		is.Equal(t, 1<<62+41-Slots, ForeignKeys.Seed(0))
		is.Equal(t, 1<<62+48-Slots, Schema.Seed(0))
		is.Equal(t, 1<<62+47-Slots, InsertSelect.Seed(0))
		is.Equal(t, 1<<62+42-Slots, BodyJoins.Seed(0))
		is.Equal(t, 1<<62+49-Slots, JSON.Seed(0))
		is.Equal(t, 1<<62+57-Slots, DropColumns.Seed(0))
		is.Equal(t, 1<<62+59-Slots, InsertErrors.Seed(0))
		is.Equal(t, 1<<62+62-Slots, Snapshots.Seed(0))
		is.Equal(t, 1<<62+43-Slots, UniqueOrder.Seed(0))
		is.Equal(t, 1<<62+53-Slots, InLookups.Seed(0))
		is.Equal(t, 1<<62+56-Slots, AlterRename.Seed(0))
		is.Equal(t, 1<<62+55-Slots, KeyUpdates.Seed(0))
		is.Equal(t, 1<<62+51-Slots, Forward.Seed(0))
		is.Equal(t, 1<<62+60-Slots, Nested.Seed(0))
		is.Equal(t, 1<<62+63-Slots, BodyAnswers.Seed(0))
		is.Equal(t, 1<<62+1<<40+65-2*Slots, UnionOrder.Seed(0))
		is.Equal(t, 1<<62+1<<40+66-2*Slots, InsertOrder.Seed(0))
		is.Equal(t, 1<<62+1<<40+67-2*Slots, LimitText.Seed(0))
		is.Equal(t, 1<<62+1<<40+68-2*Slots, BodyChain.Seed(0))
		is.Equal(t, 1<<62+1<<40+69-2*Slots, OrderedSums.Seed(0))
		is.Equal(t, 1<<62+1<<40+70-2*Slots, RowOrder.Seed(0))
		is.Equal(t, 1<<62+1<<40+71-2*Slots, Accesses.Seed(0))
		for slot := range uint64(Slots) {
			if !taken[slot] {
				is.Equal(t, Mixed, ProfileOf(slot+7*Slots))
			}
			for _, first := range []uint64{1 << 62, 1<<62 + 1<<40} {
				if !taken[first+slot] {
					is.Equal(t, Mixed, ProfileOf(first+slot+7*Slots))
				}
			}
			// A seed drawn from all 64 bits has the profile of one of the first slots.
			is.Equal(t, ProfileOf(slot), ProfileOf(1<<62+1<<50+slot))
		}
		// Seeds beyond those of the later slots are of the slots below them, as they were.
		is.Equal(t, Joins, ProfileOf(2*laterSeeds+Joins.slot))
	})

	t.Run("should have no weight for a create index or a drop index in a profile without indexes, odds of a transaction in each, and every area on in the mixed profile", func(t *testing.T) {
		for _, p := range Profiles {
			if p.Indexes == 0 {
				is.Equal(t, 0, p.Weights[KindCreateIndex]+p.Weights[KindDropIndex], p.Name)
			}
			// What runs a sequence in transactions draws a number below Transactions.
			is.True(t, p.Transactions >= 1, p.Name)
		}
		for _, area := range []string{areaNames, areaPlan, areaTables, areaInserts, areaSelects, areaChanges, areaIndexes, areaExists, areaDefaults,
			areaValueFirst, areaArguments, areaOthers, areaOrder, areaReturning, areaSubquery, areaArithmetic, areaSeveral, areaTextFunctions, areaUpserts, areaText, areaRandom} {
			is.True(t, Mixed.on(area), area)
		}
	})
}

func TestPCG(t *testing.T) {
	t.Run("should give the numbers of the PCG of math/rand/v2 with the same seeds, as they are and below every kind of bound", func(t *testing.T) {
		for seed := range uint64(50) {
			p := &pcg{hi: mix(seed), lo: seed * 7}
			r := rand.New(rand.NewPCG(mix(seed), seed*7))
			for i := range 2000 {
				switch i % 4 {
				case 0:
					is.Equal(t, r.Uint64(), p.Uint64())
				case 1:
					// A small bound, as most draws of a sequence have.
					n := 1 + i%61
					is.Equal(t, r.IntN(n), p.IntN(n))
				case 2:
					// A power of two.
					n := 1 << (i % 62)
					is.Equal(t, r.IntN(n), p.IntN(n))
				default:
					// A bound so large that many numbers are drawn again.
					n := math.MaxInt64/2 + 1 + i
					is.Equal(t, r.IntN(n), p.IntN(n))
				}
			}
		}
	})

	t.Run("should panic for a bound that is not above 0", func(t *testing.T) {
		defer func() {
			is.True(t, recover() != nil)
		}()
		(&pcg{}).IntN(0)
	})
}

func TestStepStream(t *testing.T) {
	t.Run("should give a statement the same numbers whatever the statements before it drew, and other numbers than another statement, area, or seed", func(t *testing.T) {
		draw := func(seed uint64, area string, step uint64, before int) [4]uint64 {
			at := uint64(0)
			s := newStepStream(seed, area, &at)
			for at = 1; at < step; at++ {
				for range before {
					s.Uint64()
				}
			}
			at = step
			return [4]uint64{s.Uint64(), s.Uint64(), uint64(s.IntN(1000)), s.Uint64()}
		}
		want := draw(7, areaInserts, 5, 0)
		is.Equal(t, want, draw(7, areaInserts, 5, 3))
		is.Equal(t, want, draw(7, areaInserts, 5, 100))
		is.True(t, want != draw(7, areaInserts, 6, 0), "another statement")
		is.True(t, want != draw(7, areaSelects, 5, 0), "another area")
		is.True(t, want != draw(8, areaInserts, 5, 0), "another seed")
	})

	t.Run("should give the thing of a name the same numbers for a seed and an area, and other numbers than another", func(t *testing.T) {
		draw := func(seed uint64, area, what string) [2]uint64 {
			r := newStream(seed, area, what)
			return [2]uint64{r.Uint64(), r.Uint64()}
		}
		want := draw(7, areaTables, "t")
		is.Equal(t, want, draw(7, areaTables, "t"))
		is.True(t, want != draw(7, areaTables, "u"))
		is.True(t, want != draw(7, areaDefaults, "t"))
		is.True(t, want != draw(8, areaTables, "t"))
	})
}

// digestOf the first n calls of the sequence of the seed with the profile p: their texts, their
// arguments, and how they run.
func digestOf(t *testing.T, seed uint64, p *Profile, n int) string {
	t.Helper()
	q, err := newSequence(seed, p)
	is.NotError(t, err)
	h := sha256.New()
	for range n {
		c := q.Next()
		_, _ = fmt.Fprintf(h, "%q %#v %v %v\n", c.Src, c.Args, c.Query, c.Supported)
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:8])
}

func TestNewSequence(t *testing.T) {
	t.Run("should give the same sequence twice for a seed, with the profile of the seed", func(t *testing.T) {
		for _, p := range Profiles {
			q, err := NewSequence(p.Seed(3))
			is.NotError(t, err)
			is.Equal(t, p, q.Profile())
			is.Equal(t, p.Seed(3), q.Seed())
			again, err := NewSequence(p.Seed(3))
			is.NotError(t, err)
			for range 200 {
				a, b := q.Next(), again.Next()
				is.Equal(t, fmt.Sprintf("%q %#v %v %v", a.Src, a.Args, a.Query, a.Supported), fmt.Sprintf("%q %#v %v %v", b.Src, b.Args, b.Query, b.Supported))
			}
		}
	})

	// The digests of the first 200 calls of the first three seeds of each profile,
	// plus a grouped sequence of aggregates. A change of the
	// generator of an area changes the digests of the profiles that have the area on, and of no
	// other: a profile that has the area off draws nothing from it, and the test below runs each
	// profile with streams that panic for the areas that it has off. So a digest that changes says
	// which profiles a change reaches, and whose least numbers in testdata/reached are to be
	// recounted: make recount PROFILES=<those>.
	t.Run("should give each profile the sequences that its digest pins, which change only with the areas that the profile has on", func(t *testing.T) {
		want := map[string]string{
			"orderedsums": "18dccab66a29ee71", "limittext": "f482a4563d8239d5", "mixed": "29dfa2404fa6c721", "tables": "cb321b537c9ecde4", "where": "76742770bd4131b3", "changes": "fc4cfcb70e5f9b6d", "crossed": "14b0fa2181a4f3b2", "unionorder": "061c6cd3f4d646d0", "insertorder": "41be82c394fcbf58", "bodychains": "76196fc465c90f6c", "ordered": "6907c1db17cba02d",
			"indexes": "2c8478b07af93681", "exists": "5b282871815175b3", "defaults": "9a8e973ea13da4ac", "valuefirst": "20aae04649479c94",
			"access": "4661e70af475bc8d", "transactions": "56aaac1d17827916", "order": "b37885ffb3dec9a8", "returning": "90dc2c18344e1416", "subquery": "e9002238e0f7c677", "arithmetic": "4c3a325bd133794d", "textfunctions": "20efb2e1a17cfe25", "upserts": "119da00d15628d98", "selectlist": "cfd4e900685364de", "computed": "0203b685b1608029", "aggregates": "0b02658bacb09535", "joins": "be73d9a9911bd89b", "distinct": "f6b0fa69a4a22992", "time": "05c54e7a6c94606d", "or": "9c068b0f2c6675b6", "joins3": "df366d491d21e69a", "conditional": "135a7ae6905fbc19", "countdistinct": "cb85a82b9f17839b", "cte": "00f05628174fa3df", "bodyjoins": "74519a85bdcb1bb4", "returningexprs": "ca9a6feea92b49f6", "like": "e5f6e94efbcf65e7", "valuesexprs": "383f052b15059ad8", "insubquery": "47cbcd5c9a27ccab", "keys": "d642882fe18bed91", "windows": "33b0f524f3760bc0", "textfns": "7fd8da87326fca8d", "unique": "dae7650db6aae5f5", "correlated": "01a1f9e4813275d9", "nested": "2153f7aefc43058c", "union": "5a24ba855b858b6b", "schema": "756057ea1a6ed94d", "json": "fc2a4f69ec084d13", "forward": "3de23c7eb2d9066d", "alterdrop": "a88792de63858440", "inserterrors": "b9d094530aa1522f", "snapshots": "3a46325451d467df", "uniqueorder": "d9892aa0442cd27e", "inlookup": "13b0089fd6043297", "arguments": "9e1ff6c26db0033c", "several": "135f55c7a42527d7", "params": "cdc90ee43b33e709", "inserts": "aceb29a2427d9f07", "insertselect": "32f30e12012ab702", "addcolumn": "7843145af592fdff", "alterrename": "22821ae4406ed10e", "foreignkeys": "92899b860f03491e", "fkupdate": "c97e7d0bc462daaf", "bodyanswers": "5cbac8adaf86a1f2", "roworder": "0dbf233184fd0df5",
		}
		is.Equal(t, len(Profiles), len(want))
		for _, p := range Profiles {
			h := sha256.New()
			for k := range uint64(3) {
				_, _ = fmt.Fprintln(h, digestOf(t, p.Seed(k), p, 200))
			}
			if p == Aggregates {
				seed := p.Seed(6)
				q, err := NewSequence(seed)
				is.NotError(t, err)
				is.True(t, strings.Contains(q.Next().Src, "batches"))
				_, _ = fmt.Fprintln(h, digestOf(t, seed, p, 200))
			}
			if got := fmt.Sprintf("%x", h.Sum(nil)[:8]); got != want[p.Name] {
				t.Errorf("the digest of the profile %v is %q, and the test pins %q", p.Name, got, want[p.Name])
			}
		}
	})

	// The digest of the mixed profile with the area of the upserts off, which draws nothing then.
	t.Run("should give the sequences of the profile without the area of the upserts, without an upsert, from NewSequenceWithoutUpserts", func(t *testing.T) {
		h := sha256.New()
		for k := range uint64(3) {
			q, err := NewSequenceWithoutUpserts(Mixed.Seed(k))
			is.NotError(t, err)
			d := sha256.New()
			for range 200 {
				c := q.Next()
				_, _ = fmt.Fprintf(d, "%q %#v %v %v\n", c.Src, c.Args, c.Query, c.Supported)
			}
			_, _ = fmt.Fprintf(h, "%x\n", d.Sum(nil)[:8])
		}
		is.Equal(t, "34408ecf0b0304e7", fmt.Sprintf("%x", h.Sum(nil)[:8]))
		for k := range uint64(5) {
			q, err := NewSequenceWithoutUpserts(Upserts.Seed(k))
			is.NotError(t, err)
			for range 300 {
				c := q.Next()
				if s, err := stmt.Check(c.Src); err == nil {
					insert, ok := s.(*stmt.Insert)
					is.True(t, !ok || !insert.Conflict.Present(), c.Src)
				}
			}
		}
	})

	t.Run("should draw nothing from an area that its profile has off, whose stream panics", func(t *testing.T) {
		for _, p := range Profiles {
			for k := range uint64(20) {
				q, err := NewSequence(p.Seed(k))
				is.NotError(t, err)
				for range 300 {
					c := q.Next()
					// What the driver check draws for another run of a prepared statement.
					for _, a := range c.Args {
						q.Like(a)
					}
				}
			}
		}
		defer func() {
			is.True(t, recover() != nil, "a draw from the stream of an area that is off panics")
		}()
		q, err := newSequence(1, Tables)
		is.NotError(t, err)
		q.rIndexes.IntN(2)
	})

	t.Run("should write the same statements whatever another area draws: with other numbers for the clause of slice 10 or for the value on the left", func(t *testing.T) {
		// other is a sequence of the seed with the mixed profile in which the stream of one area draws
		// other numbers, as it would after a change of the generator of that area.
		perturbed := func(seed uint64, area string) *Sequence {
			q, err := newSequence(seed, Mixed)
			is.NotError(t, err)
			r := newStepStream(seed+1_000_000, area, &q.step)
			switch area {
			case areaExists:
				q.g.clause = r
			case areaValueFirst:
				q.g.turned = r
			}
			return q
		}
		// same reports whether the statement of a call is one that the area has no part in.
		same := map[string]func(s stmt.Statement) bool{
			areaExists: func(s stmt.Statement) bool {
				switch s.(type) {
				case *stmt.CreateTable, *stmt.DropTable, *stmt.CreateIndex, *stmt.DropIndex:
					return false
				}
				return true
			},
			areaValueFirst: func(s stmt.Statement) bool {
				switch s := s.(type) {
				case *stmt.Select:
					return len(s.Where) == 0
				case *stmt.Update:
					return len(s.Where) == 0
				case *stmt.Delete:
					return len(s.Where) == 0
				case *stmt.Insert:
					return len(s.Conflict.Where) == 0
				}
				return true
			},
		}
		for area, same := range same {
			compared, differ := 0, 0
			for seed := range uint64(20) {
				q, err := newSequence(seed, Mixed)
				is.NotError(t, err)
				other := perturbed(seed, area)
				for range 200 {
					a, b := q.Next(), other.Next()
					if !a.Supported || !b.Supported {
						continue
					}
					if a.Src != b.Src {
						differ++
					}
					s, err := stmt.Check(a.Src)
					is.NotError(t, err, a.Src)
					if !same(s) {
						continue
					}
					compared++
					is.Equal(t, fmt.Sprintf("%q %#v %v", a.Src, a.Args, a.Query), fmt.Sprintf("%q %#v %v", b.Src, b.Args, b.Query), area)
				}
			}
			is.True(t, compared > 1000, area)
			is.True(t, differ > 0, fmt.Sprint(area, ": the other numbers change the statements of the area"))
		}
	})
}
