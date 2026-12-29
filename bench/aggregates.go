package bench

import (
	"iter"
	"math/rand/v2"
)

// aggregates adds up the crossings of a ferry line over a range of days, whole and by group. It writes
// nothing.
var aggregates = &workload{
	name:   "aggregates",
	tables: []string{"crossings"},
	schema: []string{
		`create table crossings (day int not null, number int not null, pier int not null, weather text not null, aboard int not null, late real not null, remark text, primary key (day, number)) strict, without rowid`,
	},
	statements: []*statement{insertCrossing, totals, byPier, byPierAndWeather, fullestDays},
	operations: []operation{{"totals", 7}, {"by-pier", 8}, {"by-pier-and-weather", 5}, {"fullest-days", 6}},
	sizes:      map[Scale]size{ScaleTiny: {400, 40}, ScaleSmall: {5_000, 500}, ScaleMedium: {200_000, 1_000}},
	generate: func(r *rand.Rand, rows int) generator {
		return &crossings{r: r, days: max(mostDays, rows/crossingsEach)}
	},
}

var (
	insertCrossing   = &statement{sql: `insert into crossings (day, number, pier, weather, aboard, late, remark) values (?, ?, ?, ?, ?, ?, ?)`}
	totals           = &statement{sql: `select count(*), sum(aboard), min(late), max(late), avg(late order by day, number) from crossings where day >= ? and day < ?`}
	byPier           = &statement{sql: `select pier, count(*), sum(aboard), max(late) from crossings where day >= ? and day < ? group by pier order by pier`}
	byPierAndWeather = &statement{sql: `select weather, pier, count(remark), max(aboard), avg(late order by day, number) from crossings where day >= ? and day < ? group by weather, pier order by weather, pier`}
	fullestDays      = &statement{sql: `select day, sum(aboard) as people from crossings where day >= ? and day < ? group by day having count(remark) > 0 order by sum(aboard) desc, day limit 4`}
)

const (
	// crossingsEach is the number of crossings of a day.
	crossingsEach = 23
	// mostDays is the largest number of days that an operation adds up.
	mostDays = 17
)

type crossings struct {
	noCheck
	r    *rand.Rand
	days int
}

func (g *crossings) load() iter.Seq[task] {
	weathers := []string{"calm", "fog", "gale", "rain"}
	return insertRows(insertCrossing, func(yield func([]any) bool) {
		for day := range g.days {
			for number := range crossingsEach {
				var remark any
				if g.r.IntN(3) == 0 {
					remark = text(g.r, 30)
				}
				row := []any{
					int64(day), int64(number), int64(g.r.IntN(9)), weathers[g.r.IntN(len(weathers))], int64(3 + g.r.IntN(172)),
					float64(g.r.IntN(40_000)) / 700, remark,
				}
				if !yield(row) {
					return
				}
			}
		}
	})
}

func (g *crossings) next(operation string) task {
	days := mostDays - g.r.IntN(9)
	first := int64(g.r.IntN(g.days - days + 1))
	end := first + int64(days)
	switch operation {
	case "totals":
		return readOne(totals, first, end)
	case "by-pier":
		return readOne(byPier, first, end)
	case "by-pier-and-weather":
		return readOne(byPierAndWeather, first, end)
	case "fullest-days":
		return readOne(fullestDays, first, end)
	}
	panic("bench: no operation " + operation)
}
