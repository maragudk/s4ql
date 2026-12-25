package engine_test

import (
	"os"
	"strings"
	"testing"
)

// one statement per line of the file HL_FILE.
func TestHLX(t *testing.T) {
	b, _ := os.ReadFile(os.Getenv("HL_FILE"))
	d := newDuo(t, 0)
	h := &hl{duo: d, refused: map[string]int{}, tally: map[string]int{}, at: standing}
	for _, src := range strings.Split(string(b), "\n") {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		var got answer
		switch src {
		case "begin":
			d.begin()
			continue
		case "commit", "rollback":
			d.end(src == "commit")
			continue
		}
		if hlQuery(src) {
			got = d.i.queryValues(src, nil)
		} else {
			got = d.i.execValues(src, nil)
		}
		want := d.o.run(t, src)
		if !hlQuery(src) {
			want.columns, want.rows = "", nil
		}
		m := "same"
		if got.String() != want.String() {
			m = "DIFFERS"
		}
		t.Logf("%v\n  %v: s4ql %v %v\n  sqlite %v", src, m, got, got.message, want)
	}
	_ = h
}
