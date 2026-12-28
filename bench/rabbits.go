package bench

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"math/rand/v2"
	"slices"
	"strings"
)

// rabbits is the register of a breeder. A birth is a long transaction: it finds a doe and a buck in two
// hutches, reads two generations of both pedigrees to see that they share nobody, and enters the
// litter and each of its kits, which are of the generation after their parents. So what it reads
// decides how long it is and whether it enters anything. Beside it, rabbits are bought some at a time, a
// range of them moves to one hutch, and the heaviest of a hutch up to a weight is looked up.
var rabbits = &workload{
	name:   "rabbits",
	tables: []string{"litters", "rabbits"},
	schema: []string{
		// The parents reference nothing, because a table can reference only one that there is, and rabbits
		// references litters.
		`create table litters (id int primary key, doe int not null, buck int not null, born int not null) strict, without rowid`,
		`create table rabbits (id int primary key, litter int references litters (id), generation int not null, hutch int not null, female int not null, grams int not null, births int not null, coat text not null) strict, without rowid`,
		`create index rabbits_hutch on rabbits (hutch, female, grams)`,
	},
	statements: []*statement{insertLitter, insertRabbit, buyRabbits, heaviestRabbit, readParents, giveBirth, rehouseRabbits, emptyLitters, wrongBirths, wrongGenerations},
	operations: []operation{{"birth", 11}, {"buy", 5}, {"rehouse", 6}, {"heaviest", 9}},
	sizes:      map[Scale]size{ScaleTiny: {170, 90}, ScaleSmall: {1_700, 1_000}, ScaleMedium: {70_000, 3_000}},
	generate: func(r *rand.Rand, rows int) generator {
		return &hutches{r: r, n: rows, hutches: 4 + rows/280}
	},
}

// bought is the number of rabbits that one statement of the operation buy inserts.
const bought = 7

var (
	insertLitter = &statement{sql: `insert into litters (id, doe, buck, born) values (?, ?, ?, ?)`}
	insertRabbit = &statement{sql: `insert into rabbits (id, litter, generation, hutch, female, grams, births, coat) values (?, ?, ?, ?, ?, ?, ?, ?)`}
	buyRabbits   = &statement{sql: insertRabbit.sql + strings.Repeat(`, (?, ?, ?, ?, ?, ?, ?, ?)`, bought-1)}

	heaviestRabbit = &statement{sql: `select id, generation, grams from rabbits where hutch = ? and female = ? and grams <= ? order by grams desc, id desc limit 1`}
	readParents    = &statement{sql: `select l.doe, l.buck from rabbits as r join litters as l on l.id = r.litter where r.id = ?`}
	giveBirth      = &statement{sql: `update rabbits set births = births + 1, grams = ? where id = ?`}
	rehouseRabbits = &statement{sql: `update rabbits set hutch = ? where id >= ? and id < ?`}

	emptyLitters     = &statement{sql: `select count(*) from litters where id not in (select litter from rabbits where litter is not null)`}
	wrongBirths      = &statement{sql: `select count(*) from rabbits as r left join (select doe, count(*) as n from litters group by doe) as l on l.doe = r.id where r.births <> coalesce(l.n, 0)`}
	wrongGenerations = &statement{sql: `select count(*) from rabbits as k join litters as l on l.id = k.litter join rabbits as d on d.id = l.doe join rabbits as b on b.id = l.buck where k.generation <= d.generation or k.generation <= b.generation or (k.generation > d.generation + 1 and k.generation > b.generation + 1)`}
)

type hutches struct {
	r *rand.Rand
	// n rabbits in the load.
	n int
	// rabbits and litters so far, and hutches, all of whose numbers count from 1. A number that was drawn
	// for a birth that did not come about stays free.
	rabbits, litters, hutches int
	// day of the last operation, one each.
	day int64
}

// hutch is any of them.
func (g *hutches) hutch() int64 { return int64(1 + g.r.IntN(g.hutches)) }

// female is 1 for a doe, and 0 for a buck, of which there are fewer.
func (g *hutches) female() int64 { return min(1, int64(g.r.IntN(5))/2) }

// rabbit with the next number, grown up and without parents.
func (g *hutches) rabbit() []any {
	g.rabbits++
	return []any{int64(g.rabbits), nil, int64(0), g.hutch(), g.female(), int64(1_600 + g.r.IntN(4_100)), int64(0), text(g.r, 16)}
}

// kits of one litter, from one to eight, whose litter and generation are not set.
func (g *hutches) kits() [][]any {
	var kits [][]any
	for range 1 + g.r.IntN(8) {
		kit := g.rabbit()
		kit[5] = int64(30 + g.r.IntN(50))
		kits = append(kits, kit)
	}
	return kits
}

func (g *hutches) load() iter.Seq[task] {
	// The first two in seven are bought, and the others are the kits of any two before them.
	var rows, litters [][]any
	var of [2][][]any
	add := func(row []any) {
		rows = append(rows, row)
		of[row[4].(int64)] = append(of[row[4].(int64)], row)
	}
	for len(rows) < g.n*2/7 || len(of[0]) == 0 || len(of[1]) == 0 {
		add(g.rabbit())
	}
	for len(rows) < g.n {
		buck, doe := of[0][g.r.IntN(len(of[0]))], of[1][g.r.IntN(len(of[1]))]
		g.litters++
		litters = append(litters, []any{int64(g.litters), doe[0], buck[0], int64(0)})
		doe[6] = doe[6].(int64) + 1
		// The last litter is cut to the number of rows.
		kits := g.kits()
		for _, kit := range kits[:min(len(kits), g.n-len(rows))] {
			kit[1], kit[2], kit[5] = int64(g.litters), 1+max(doe[2].(int64), buck[2].(int64)), int64(900+g.r.IntN(3_800))
			add(kit)
		}
	}
	return both(insertRows(insertLitter, slices.Values(litters)), insertRows(insertRabbit, slices.Values(rows)))
}

func (g *hutches) next(operation string) task {
	g.day++
	switch operation {
	case "birth":
		g.litters++
		doeHutch := g.hutch()
		buckHutch := 1 + (doeHutch+int64(g.r.IntN(g.hutches-1)))%int64(g.hutches)
		return birth(int64(g.litters), g.day, doeHutch, buckHutch, int64(1_900+g.r.IntN(3_600)), g.kits())
	case "buy":
		var args []any
		for range bought {
			args = append(args, g.rabbit()...)
		}
		return writeOne(buyRabbits, args...)
	case "rehouse":
		width := 14 + g.r.IntN(40)
		// Only the rabbits of the load have every number up to theirs.
		first := 1 + g.r.IntN(max(1, g.n-width+1))
		return writeOne(rehouseRabbits, g.hutch(), int64(first), int64(first+width))
	case "heaviest":
		return readOne(heaviestRabbit, g.hutch(), g.female(), int64(1_900+g.r.IntN(3_600)))
	}
	panic("bench: no operation " + operation)
}

// birth of the litter with the number id on a day, of the heaviest doe of one hutch and the heaviest buck of
// another that weigh no more than most. If one is missing or their families meet, nothing is
// written.
func birth(id, day, doeHutch, buckHutch, most int64, kits [][]any) task {
	return func(ctx context.Context, s *session) error {
		return s.inTx(ctx, func() error {
			does, err := s.query(ctx, heaviestRabbit, doeHutch, int64(1), most)
			if err != nil || len(does) == 0 {
				return err
			}
			bucks, err := s.query(ctx, heaviestRabbit, buckHutch, int64(0), most)
			if err != nil || len(bucks) == 0 {
				return err
			}
			doe, err := integers(does[0])
			if err != nil {
				return err
			}
			buck, err := integers(bucks[0])
			if err != nil {
				return err
			}
			hers, err := family(ctx, s, doe[0])
			if err != nil {
				return err
			}
			his, err := family(ctx, s, buck[0])
			if err != nil {
				return err
			}
			for _, one := range hers {
				if slices.Contains(his, one) {
					return nil
				}
			}
			if _, err := s.exec(ctx, insertLitter, id, doe[0], buck[0], day); err != nil {
				return err
			}
			for _, kit := range kits {
				// The kits stay in the hutch of the doe. The row is copied, because the task runs again.
				row := slices.Clone(kit)
				row[1], row[2], row[3] = id, 1+max(doe[1], buck[1]), doeHutch
				if _, err := s.exec(ctx, insertRabbit, row...); err != nil {
					return err
				}
			}
			_, err = s.exec(ctx, giveBirth, doe[2]-doe[2]/16, doe[0])
			return err
		})
	}
}

// family of a rabbit: itself, its parents, and their parents, as far as they are known.
func family(ctx context.Context, s *session, rabbit int64) ([]int64, error) {
	all, last := []int64{rabbit}, []int64{rabbit}
	for range 2 {
		var parents []int64
		for _, one := range last {
			rows, err := s.query(ctx, readParents, one)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				two, err := integers(row)
				if err != nil {
					return nil, err
				}
				parents = append(parents, two...)
			}
		}
		all, last = append(all, parents...), parents
	}
	return all, nil
}

// check that every litter has a kit, that every rabbit gave birth to as many litters as name it as
// their doe, and that every kit is of the generation after the later one of its parents.
func (g *hutches) check(ctx context.Context, s *session) error {
	for _, st := range []*statement{emptyLitters, wrongBirths, wrongGenerations} {
		row, err := s.queryOne(ctx, st)
		if err != nil {
			return err
		}
		if wrong, err := integer(row, 0); err != nil || wrong != 0 {
			return errors.Join(err, fmt.Errorf("%v: %q finds %v", s.name, st.sql, row[0]))
		}
	}
	return nil
}
