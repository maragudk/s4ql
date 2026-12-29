package bench

import (
	"iter"
	"math/rand/v2"
)

// ranges reads the recordings of the microphones in a forest. The key is a night and a number in it,
// so most reads are of a part of a night, of a whole one, or across several, and the rest go through
// an index. Some shapes are there because an engine can answer them from a few rows and need not: an
// `or` of two ranges of the key, and the largest value under an equality. It writes nothing.
var ranges = &workload{
	name:   "ranges",
	tables: []string{"recordings"},
	schema: []string{
		`create table recordings (night int not null, number int not null, microphone int not null, volume real not null, song text not null, heard text not null, primary key (night, number)) strict, without rowid`,
		`create index recordings_microphone on recordings (microphone, night)`,
		`create index recordings_song on recordings (song)`,
	},
	statements: []*statement{insertRecording, restOfNight, loudestOfNight, loudestOfNights, faint, duskAndDawn, latestOfMicrophone, lastNight, recordingBySong},
	operations: []operation{
		{"rest-of-night", 27}, {"loudest-of-night", 22}, {"loudest-of-nights", 7}, {"faint", 19}, {"dusk-and-dawn", 1}, {"latest-of-microphone", 25}, {"last-night", 9}, {"by-song", 21},
	},
	sizes: map[Scale]size{ScaleTiny: {900, 400}, ScaleSmall: {5_000, 2_000}, ScaleMedium: {200_000, 5_000}},
	generate: func(r *rand.Rand, rows int) generator {
		g := &recordings{r: r, n: rows}
		for range (rows + 1) / 2 {
			g.songs = append(g.songs, text(r, 13))
		}
		// A night has 70 to 230 recordings, and the last one what is left.
		for left := rows; left > 0; left -= g.nights[len(g.nights)-1] {
			g.nights = append(g.nights, min(left, 70+r.IntN(161)))
		}
		return g
	},
}

var (
	insertRecording = &statement{sql: `insert into recordings (night, number, microphone, volume, song, heard) values (?, ?, ?, ?, ?, ?)`}
	restOfNight     = &statement{sql: `select number, microphone, volume from recordings where night = ? and number > ? order by night, number limit 45`}
	loudestOfNight  = &statement{sql: `select number, volume, heard from recordings where night = ? order by volume desc, night, number limit 12`}
	loudestOfNights = &statement{sql: `select night, number, volume from recordings where night >= ? and night < ? order by volume desc, night, number limit 12`}
	// Without an order by, s4ql gives the rows in an order that it draws.
	faint              = &statement{sql: `select number, song from recordings where night = ? and volume < ? order by number`}
	duskAndDawn        = &statement{sql: `select night, number, volume from recordings where (night = ? and number >= ?) or (night = ? and number < ?) order by night, number`}
	latestOfMicrophone = &statement{sql: `select night, number, volume from recordings where microphone = ? order by night desc, number desc limit 8`}
	lastNight          = &statement{sql: `select max(night) from recordings where microphone = ?`}
	recordingBySong    = &statement{sql: `select * from recordings where song = ? order by night, number`}
)

type recordings struct {
	noCheck
	r *rand.Rand
	n int
	// nights with the number of recordings of each, which are numbered from 0.
	nights []int
	// songs, each of two recordings that follow one another.
	songs []string
}

func (g *recordings) load() iter.Seq[task] {
	return insertRows(insertRecording, func(yield func([]any) bool) {
		n := 0
		for night, count := range g.nights {
			for number := range count {
				row := []any{int64(night), int64(number), g.microphone(), float64(g.r.IntN(10_000)) / 7, g.songs[n/2], text(g.r, 40)}
				if !yield(row) {
					return
				}
				n++
			}
		}
	})
}

// microphone of any of them, which have about 90 recordings each.
func (g *recordings) microphone() int64 { return int64(g.r.IntN(1 + g.n/90)) }

func (g *recordings) next(operation string) task {
	night := g.r.IntN(len(g.nights))
	switch operation {
	case "rest-of-night":
		return readOne(restOfNight, int64(night), int64(g.r.IntN(g.nights[night])-1))
	case "loudest-of-night":
		return readOne(loudestOfNight, int64(night))
	case "loudest-of-nights":
		nights := min(len(g.nights), 4+g.r.IntN(6))
		first := g.r.IntN(len(g.nights) - nights + 1)
		return readOne(loudestOfNights, int64(first), int64(first+nights))
	case "faint":
		return readOne(faint, int64(night), float64(80+g.r.IntN(400)))
	case "dusk-and-dawn":
		// The last recordings of a night, and the first of the next, up to 40 each.
		night = g.r.IntN(max(1, len(g.nights)-1))
		last := max(0, g.nights[night]-1-g.r.IntN(40))
		return readOne(duskAndDawn, int64(night), int64(last), int64(night+1), int64(1+g.r.IntN(40)))
	case "latest-of-microphone":
		return readOne(latestOfMicrophone, g.microphone())
	case "last-night":
		return readOne(lastNight, g.microphone())
	case "by-song":
		return readOne(recordingBySong, g.songs[g.r.IntN(len(g.songs))])
	}
	panic("bench: no operation " + operation)
}
