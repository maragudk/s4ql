package engine_test

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

func TestHLNewerWrite(t *testing.T) {
	base := []string{"create table t (k int primary key, u int, s text) strict, without rowid", "insert into t values (1, 1, 'a'), (2, 2, 'b')"}
	for name, srcs := range map[string][]string{
		"control":          {"create index i on t (u)", "update t set u = 5 where k = 1"},
		"addcolumn":        {"alter table t add column n int default 3"},
		"addcolumn-plain":  {"alter table t add column n int"},
		"uniqueindex":      {"create unique index i on t (u)"},
		"unique":           {"create table x (k int primary key, u int unique) strict, without rowid", "insert into x values (1, 1)"},
		"unique-before":    {"create table x (k int, u int unique, primary key (k)) strict, without rowid", "insert into x values (1, 1)"},
		"multikey":         {"create table x (a int, b int, primary key (a, b)) strict, without rowid", "insert into x values (1, 1), (1, 2)"},
		"multikey-reverse": {"create table x (a int, b int, primary key (b, a)) strict, without rowid", "insert into x values (1, 1), (1, 2)"},
		"default-fn":       {"create table x (k int primary key, s text default (substr('abc', 2))) strict, without rowid", "insert into x (k) values (1)"},
	} {
		d := newDuo(t, 0, append(append([]string{}, base...), srcs...)...)
		d.i.close()
		var dump strings.Builder
		for _, k := range d.i.store.Keys() {
			content, _, _ := d.i.store.Object(k)
			fmt.Fprintln(&dump, k, hex.EncodeToString(content))
		}
		is.NotError(t, os.WriteFile(filepath.Join(os.Getenv("HL_OUT"), name+".store"), []byte(dump.String()), 0o600))
		d.i.open(false, engine.Options{})
	}
}
