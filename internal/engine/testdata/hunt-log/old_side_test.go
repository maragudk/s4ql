package engine_test

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOldSide(t *testing.T) {
	_ = time.Now
	in, out := os.Getenv("HL_IN"), os.Getenv("HL_OUT")
	files, _ := filepath.Glob(filepath.Join(in, "*.sql"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		i := newInstance(t, enginOptions())
		var ok, pending []string
		inTx := false
		for _, src := range strings.Split(string(b), "\n") {
			switch src {
			case "":
				continue
			case "begin":
				if err := i.c.Begin(t.Context()); err != nil {
					t.Fatal(err)
				}
				inTx, pending = true, []string{"begin"}
				continue
			case "commit", "rollback":
				end := i.c.Commit
				if src == "rollback" {
					end = i.c.Rollback
				}
				if err := end(t.Context()); err != nil {
					t.Fatal(err)
				}
				if src == "commit" {
					ok = append(append(ok, pending...), "commit")
				}
				inTx = false
				continue
			}
			a := i.execValues(src, nil)
			if a.err != "" {
				continue
			}
			if inTx {
				pending = append(pending, src)
			} else {
				ok = append(ok, src)
			}
		}
		name := strings.TrimSuffix(filepath.Base(f), ".sql")
		i.close()
		var dump strings.Builder
		for _, k := range i.store.Keys() {
			content, _, _ := i.store.Object(k)
			fmt.Fprintln(&dump, k, hex.EncodeToString(content))
		}
		_ = os.WriteFile(filepath.Join(out, name+".store"), []byte(dump.String()), 0o644)
		_ = os.WriteFile(filepath.Join(out, name+".ok"), []byte(strings.Join(ok, "\n")), 0o644)
	}
}
