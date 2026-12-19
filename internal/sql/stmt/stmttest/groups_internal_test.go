package stmttest

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestGroupSequence(t *testing.T) {
	t.Run("should mark only statement pass refusals unsupported", func(t *testing.T) {
		var grouped, refused int
		for k := range uint64(64) {
			for _, c := range groupSequence(newStream(Aggregates.Seed(k), areaAggregates, "groups")) {
				if c.Each {
					parts, err := stmt.Split(c.Src)
					is.NotError(t, err)
					is.Equal(t, c.Statements, len(parts))
					continue
				}
				_, err := stmt.Check(c.Src)
				if c.Supported {
					is.NotError(t, err, c.Src)
				} else {
					is.True(t, err != nil, c.Src)
					refused++
				}
				if strings.Contains(c.Src, " group by ") {
					grouped++
				}
			}
		}
		is.True(t, grouped > 0 && refused > 0)
	})
}
