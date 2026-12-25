package engine_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/store/simstore"
)

func TestNewerSide(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(os.Getenv("HL_IN"), "*.store"))
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, _ := os.ReadFile(f)
			i := newInstance(t, enginOptions())
			i.close()
			st := simstore.New(i.host, simstore.Options{})
			c := st.Client("loader", nil)
			for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				k, v, _ := strings.Cut(l, " ")
				content, _ := hex.DecodeString(v)
				if _, err := c.Create(t.Context(), k, bytes.NewReader(content), nil); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 20*time.Second)
			defer cancel()
			d, err := core.Open(ctx, i.host, st.Client("x", nil), filepath.Join(t.TempDir(), "x.db"), "db", core.Options{})
			if err == nil {
				err = d.Wait(ctx)
				_ = d.Close(ctx)
			}
			fmt.Printf("%v: %.260v\n", filepath.Base(f), err)
			i.open(true, enginOptions())
		})
	}
}
