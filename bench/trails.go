package bench

import (
	"fmt"
	"iter"
	"math/rand/v2"
)

// trails looks after the signposts of hiking trails. A trail passes many posts, and a post stands on
// any number of trails; a waymark is one passing. A post has faults, one row for each kind, which are
// open or mended. Most operations read, from either end of the relation, and the rest write a few rows.
var trails = &workload{
	name:   "trails",
	tables: []string{"posts", "trails", "waymarks", "faults"},
	schema: []string{
		`create table posts (id int primary key, east int not null, north int not null, lean int not null, inspected int, wood text not null) strict, without rowid`,
		`create table trails (code text primary key, name text not null, metres int not null) strict, without rowid`,
		`create table waymarks (trail text not null references trails (code), leg int not null, post int not null references posts (id), paint text not null, primary key (trail, leg)) strict, without rowid`,
		`create table faults (post int not null references posts (id), what text not null, reports int not null, seen int not null, mended int, primary key (post, what)) strict, without rowid`,
		`create index waymarks_post on waymarks (post)`,
	},
	statements: []*statement{
		insertPost, insertTrail, insertWaymark, insertFault, readPost, readTrailsAtPost, readStretch, readOpenFaults, reportFault, mendPost, inspectPost, repaintStretch,
	},
	operations: []operation{
		{"post", 9}, {"trails-at-post", 11}, {"stretch", 8}, {"open-faults", 6}, {"report-fault", 7}, {"mend-post", 5}, {"inspect", 4}, {"repaint", 3},
	},
	sizes: map[Scale]size{ScaleTiny: {45, 400}, ScaleSmall: {900, 5_000}, ScaleMedium: {45_000, 20_000}},
	generate: func(r *rand.Rand, rows int) generator {
		return &signposts{r: r, posts: rows, legs: make([]int, 1+rows/15)}
	},
}

var (
	insertPost    = &statement{sql: `insert into posts (id, east, north, lean, inspected, wood) values (?, ?, ?, ?, ?, ?)`}
	insertTrail   = &statement{sql: `insert into trails (code, name, metres) values (?, ?, ?)`}
	insertWaymark = &statement{sql: `insert into waymarks (trail, leg, post, paint) values (?, ?, ?, ?)`}
	insertFault   = &statement{sql: `insert into faults (post, what, reports, seen, mended) values (?, ?, ?, ?, ?)`}

	readPost         = &statement{sql: `select east, north, lean, inspected, wood from posts where id = ?`}
	readTrailsAtPost = &statement{sql: `select t.code, t.name, w.leg from waymarks as w join trails as t on t.code = w.trail where w.post = ? order by t.code, w.leg`}
	readStretch      = &statement{sql: `select w.leg, w.paint, p.east, p.north from waymarks as w join posts as p on p.id = w.post where w.trail = ? and w.leg >= ? and w.leg < ? order by w.leg`}
	readOpenFaults   = &statement{sql: `select w.leg, f.what, f.reports from waymarks as w join faults as f on f.post = w.post where w.trail = ? and f.mended is null order by w.leg, f.what`}
	// A fault that is reported again is open again.
	reportFault    = &statement{sql: `insert into faults (post, what, reports, seen, mended) values (?, ?, 1, ?, null) on conflict (post, what) do update set reports = reports + 1, seen = excluded.seen, mended = null`}
	mendPost       = &statement{sql: `update faults set mended = ? where post = ? and mended is null`}
	inspectPost    = &statement{sql: `update posts set inspected = ?, lean = ? where id = ?`}
	repaintStretch = &statement{sql: `update waymarks set paint = ? where trail = ? and leg >= ? and leg < ?`}
)

// faultKinds that a post can have.
var faultKinds = []string{"arrow missing", "buried", "chewed by a cow", "faded", "points at the sea", "rotten"}

type signposts struct {
	noCheck
	r *rand.Rand
	// posts there are, whose keys are scattered(0) to scattered(posts-1).
	posts int
	// legs of each trail, whose codes are trailCode(0) and on.
	legs  []int
	clock int64
}

// trailCode of the n-th trail. The number stands last, so that the codes sort by their letters.
func trailCode(n int) string {
	return fmt.Sprintf("%c%c-%v", 'A'+n%23, 'A'+n%19, n)
}

func (g *signposts) load() iter.Seq[task] {
	posts := func(yield func([]any) bool) {
		for i := range g.posts {
			var inspected any
			if g.r.IntN(5) > 0 {
				inspected = int64(0)
			}
			if !yield([]any{scattered(i), int64(g.r.IntN(70_000)), int64(g.r.IntN(90_000)), int64(g.r.IntN(12)), inspected, text(g.r, 9)}) {
				return
			}
		}
	}
	trails := func(yield func([]any) bool) {
		for i := range g.legs {
			g.legs[i] = 16 + g.r.IntN(29)
			if !yield([]any{trailCode(i), text(g.r, 26), int64(g.legs[i] * (210 + g.r.IntN(600)))}) {
				return
			}
		}
	}
	waymarks := func(yield func([]any) bool) {
		for i, legs := range g.legs {
			for leg := range legs {
				if !yield([]any{trailCode(i), int64(leg), scattered(g.r.IntN(g.posts)), text(g.r, 7)}) {
					return
				}
			}
		}
	}
	// A post has each kind of fault with a chance of four in nine, and three in seven of the faults are mended.
	faults := func(yield func([]any) bool) {
		for i := range g.posts {
			for _, what := range faultKinds {
				if g.r.IntN(9) > 3 {
					continue
				}
				var mended any
				if g.r.IntN(7) < 3 {
					mended = int64(0)
				}
				if !yield([]any{scattered(i), what, int64(1 + g.r.IntN(4)), int64(0), mended}) {
					return
				}
			}
		}
	}
	return both(insertRows(insertPost, posts), insertRows(insertTrail, trails), insertRows(insertWaymark, waymarks), insertRows(insertFault, faults))
}

func (g *signposts) next(operation string) task {
	g.clock++
	post, trail := scattered(g.r.IntN(g.posts)), g.r.IntN(len(g.legs))
	what := faultKinds[g.r.IntN(len(faultKinds))]
	// A stretch of 5 to 13 legs, which lies whole on the trail.
	legs := 5 + g.r.IntN(9)
	first := int64(g.r.IntN(g.legs[trail] - legs + 1))
	end := first + int64(legs)
	switch operation {
	case "post":
		return readOne(readPost, post)
	case "trails-at-post":
		return readOne(readTrailsAtPost, post)
	case "stretch":
		return readOne(readStretch, trailCode(trail), first, end)
	case "open-faults":
		return readOne(readOpenFaults, trailCode(trail))
	case "report-fault":
		return writeOne(reportFault, post, what, g.clock)
	case "mend-post":
		return writeOne(mendPost, g.clock, post)
	case "inspect":
		return writeOne(inspectPost, g.clock, int64(g.r.IntN(12)), post)
	case "repaint":
		return writeOne(repaintStretch, text(g.r, 7), trailCode(trail), first, end)
	}
	panic("bench: no operation " + operation)
}
