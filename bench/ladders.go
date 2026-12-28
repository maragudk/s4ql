package bench

import (
	"context"
	"fmt"
	"iter"
	"math/rand/v2"
)

// ladders ranks the players of squash clubs. Each ladder has a player on every rung. A player
// challenges one that stands up to three rungs higher, and takes the rung if the challenge is won, so
// that the two change places. What a challenge reads decides whom it is against, whether it takes
// place, and what it writes.
var ladders = &workload{
	name:   "ladders",
	tables: []string{"players", "matches"},
	schema: []string{
		// A player has no rung while two change places, for a rung holds one at a time. The last match that
		// moved it is in moved.
		`create table players (id int primary key, ladder int not null, rung int, won int not null, moved int, name text not null) strict, without rowid`,
		`create unique index players_rung on players (ladder, rung)`,
		`create table matches (id int primary key, winner int not null references players (id), loser int not null references players (id), points text not null) strict, without rowid`,
	},
	statements: []*statement{insertPlayer, readPlayer, playerOnRung, leaveRung, climb, winMatch, insertMatch, aroundRung, countWins, brokenLadders},
	operations: []operation{{"challenge", 13}, {"player", 4}, {"around", 5}},
	sizes:      map[Scale]size{ScaleTiny: {60, 80}, ScaleSmall: {2_000, 2_000}, ScaleMedium: {200_000, 5_000}},
	generate: func(r *rand.Rand, rows int) generator {
		return &players{r: r, n: rows}
	},
}

var (
	insertPlayer = &statement{sql: `insert into players (id, ladder, rung, won, moved, name) values (?, ?, ?, 0, null, ?)`}
	readPlayer   = &statement{sql: `select ladder, rung, won, moved from players where id = ?`}
	playerOnRung = &statement{sql: `select id, won from players where ladder = ? and rung = ?`}
	leaveRung    = &statement{sql: `update players set rung = null where id = ?`}
	climb        = &statement{sql: `update players set rung = ?, moved = ? where id = ?`}
	winMatch     = &statement{sql: `update players set won = ? where id = ?`}
	insertMatch  = &statement{sql: `insert into matches (id, winner, loser, points) values (?, ?, ?, ?)`}
	aroundRung   = &statement{sql: `select rung, name, won from players where ladder = ? and rung >= ? and rung < ? order by rung`}

	countWins     = &statement{sql: `select sum(won), (select count(*) from matches) from players`}
	brokenLadders = &statement{sql: `select ladder, min(rung), max(rung), count(rung), count(*) from players group by ladder having min(rung) <> 1 or max(rung) <> count(*) or count(rung) <> count(*) order by ladder`}
)

// rungs of a ladder. The last one can be shorter.
const rungs = 31

type players struct {
	r *rand.Rand
	// n players, whose keys are scattered(0) to scattered(n-1), and the number of challenges so far.
	n, challenges int
}

func (g *players) load() iter.Seq[task] {
	return insertRows(insertPlayer, func(yield func([]any) bool) {
		for i := range g.n {
			if !yield([]any{scattered(i), int64(i / rungs), int64(1 + i%rungs), text(g.r, 18)}) {
				return
			}
		}
	})
}

func (g *players) next(operation string) task {
	i := g.r.IntN(g.n)
	switch operation {
	case "challenge":
		g.challenges++
		up, wins := int64(1+g.r.IntN(3)), g.r.IntN(7) < 4
		points := fmt.Sprintf("11-%v 9-11 11-%v", g.r.IntN(10), g.r.IntN(10))
		return challenge(int64(g.challenges), scattered(i), up, wins, points)
	case "player":
		return readOne(readPlayer, scattered(i))
	case "around":
		rung := int64(1 + i%rungs)
		return readOne(aroundRung, int64(i/rungs), rung-2, rung+4)
	}
	panic("bench: no operation " + operation)
}

// challenge with the number id, of the player to the one that stands up rungs higher, if there is one.
// If the challenger wins, the two change places.
func challenge(id, player, up int64, wins bool, points string) task {
	return func(ctx context.Context, s *session) error {
		return s.inTx(ctx, func() error {
			row, err := s.queryOne(ctx, readPlayer, player)
			if err != nil {
				return err
			}
			rung, err := integer(row, 1)
			if err != nil || rung <= up {
				return err
			}
			won, err := integer(row, 2)
			if err != nil {
				return err
			}
			held, err := s.queryOne(ctx, playerOnRung, row[0], rung-up)
			if err != nil {
				return err
			}
			holder := held[0]
			if !wins {
				if won, err = integer(held, 1); err != nil {
					return err
				}
				if _, err := s.exec(ctx, insertMatch, id, holder, player, points); err != nil {
					return err
				}
				_, err := s.exec(ctx, winMatch, won+1, holder)
				return err
			}
			if _, err := s.exec(ctx, insertMatch, id, player, holder, points); err != nil {
				return err
			}
			if _, err := s.exec(ctx, winMatch, won+1, player); err != nil {
				return err
			}
			if _, err := s.exec(ctx, leaveRung, player); err != nil {
				return err
			}
			if _, err := s.exec(ctx, climb, rung, id, holder); err != nil {
				return err
			}
			_, err = s.exec(ctx, climb, rung-up, id, player)
			return err
		})
	}
}

// check that every ladder has a player on each rung from the first to the last, and that as many
// matches were won as were played.
func (g *players) check(ctx context.Context, s *session) error {
	broken, err := s.query(ctx, brokenLadders)
	if err != nil {
		return err
	}
	if len(broken) > 0 {
		return fmt.Errorf("%v: %v ladders miss a rung, first %v", s.name, len(broken), encodeRow(broken[0]))
	}
	row, err := s.queryOne(ctx, countWins)
	if err != nil {
		return err
	}
	if counts := encodeRow(row); counts[0] != counts[1] {
		return fmt.Errorf("%v: the players won %v matches of %v", s.name, counts[0], counts[1])
	}
	return nil
}
