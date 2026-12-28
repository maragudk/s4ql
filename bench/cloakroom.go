package bench

import (
	"context"
	"iter"
	"math/rand/v2"
)

// cloakroom keeps the coats of a theatre, one row each, by the ticket that its owner holds: the colour
// of a roll and a number on it. A coat is hung, looked up, moved to another hook, and handed back, each
// with one statement that names the whole key.
var cloakroom = &workload{
	name:   "cloakroom",
	tables: []string{"coats"},
	schema: []string{
		`create table coats (roll text not null, number int not null, hook int not null, moves int not null, damp real not null, looks text not null, primary key (roll, number)) strict, without rowid`,
	},
	statements: []*statement{hangCoat, findCoat, moveCoat, handBackCoat},
	operations: []operation{{"find", 17}, {"move", 7}, {"hang", 5}, {"hand-back", 5}},
	sizes:      map[Scale]size{ScaleTiny: {100, 150}, ScaleSmall: {2_000, 4_000}, ScaleMedium: {200_000, 20_000}},
	generate: func(r *rand.Rand, rows int) generator {
		g := &coats{r: r, torn: map[string]int{}}
		for range rows {
			g.tear()
		}
		return g
	},
}

var (
	hangCoat     = &statement{sql: `insert into coats (roll, number, hook, moves, damp, looks) values (?, ?, ?, 0, ?, ?)`}
	findCoat     = &statement{sql: `select hook, damp, looks from coats where roll = ? and number = ?`}
	moveCoat     = &statement{sql: `update coats set hook = ?, moves = moves + 1 where roll = ? and number = ?`}
	handBackCoat = &statement{sql: `delete from coats where roll = ? and number = ? returning hook, looks`}
)

// ticket of a coat.
type ticket struct {
	roll   string
	number int64
}

type coats struct {
	noCheck
	r *rand.Rand
	// hanging tickets, in no order, and how many were torn off each roll.
	hanging []ticket
	torn    map[string]int
}

// tear the next ticket off a roll, for a coat to hang.
func (g *coats) tear() ticket {
	rolls := []string{"amber", "blue", "green", "pink", "white"}
	roll := rolls[g.r.IntN(len(rolls))]
	g.torn[roll]++
	t := ticket{roll: roll, number: int64(g.torn[roll])}
	g.hanging = append(g.hanging, t)
	return t
}

func (g *coats) hook() int64 { return int64(1 + g.r.IntN(700)) }

func (g *coats) coat(t ticket) []any {
	return []any{t.roll, t.number, g.hook(), float64(g.r.IntN(900)) / 11, text(g.r, 45+g.r.IntN(70))}
}

func (g *coats) load() iter.Seq[task] {
	hanging := g.hanging
	return insertRows(hangCoat, func(yield func([]any) bool) {
		for _, t := range hanging {
			if !yield(g.coat(t)) {
				return
			}
		}
	})
}

func (g *coats) next(operation string) task {
	if operation == "hang" {
		return writeOne(hangCoat, g.coat(g.tear())...)
	}
	if len(g.hanging) == 0 {
		return nil
	}
	i := g.r.IntN(len(g.hanging))
	t := g.hanging[i]
	switch operation {
	case "find":
		// One in twelve comes with a ticket of another house.
		if g.r.IntN(12) == 0 {
			t.roll = "grey"
		}
		return readOne(findCoat, t.roll, t.number)
	case "move":
		return writeOne(moveCoat, g.hook(), t.roll, t.number)
	case "hand-back":
		last := len(g.hanging) - 1
		g.hanging[i] = g.hanging[last]
		g.hanging = g.hanging[:last]
		return func(ctx context.Context, s *session) error {
			_, err := s.queryOne(ctx, handBackCoat, t.roll, t.number)
			return err
		}
	}
	panic("bench: no operation " + operation)
}
