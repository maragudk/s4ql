// Command snapshotcheck checks the newest snapshot of a database in a bucket against the log of the
// database. Run it with make snapshot-check, by hand and before a release.
//
// It replays the log from its first commit to the commit of the snapshot into one scratch cache, loads the
// snapshot into another, and compares the snapshots of the two, whose names are the checksums of all that they
// hold. So it also holds for a snapshot that another version of s4ql has encoded in another way, which it says and
// does not fail for. On a difference it names the first table, and the first key, that differs.
//
// It only reads the bucket: it opens no instance and takes no lease, so it can run beside the instances of the
// database. The credentials come from the default chain of the AWS SDK, such as the environment variables
// AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY. The scratch caches and the log up to the snapshot are in a
// directory of their own, under that of -dir, which it removes at its end.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"iter"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/s3store"
)

func main() {
	var options s3store.Options
	flag.StringVar(&options.Bucket, "bucket", "", "bucket of the database")
	flag.StringVar(&options.Endpoint, "endpoint", "", "URL of the object store, if it is not Amazon S3")
	flag.StringVar(&options.Region, "region", "", "region of the bucket")
	flag.BoolVar(&options.PathStyle, "path-style", false, "put the bucket into the path of each request")
	prefix := flag.String("prefix", "", "prefix of the keys of the database")
	dir := flag.String("dir", os.TempDir(), "directory for the scratch files, which take the size of the log and of two caches")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Stdout, options, *prefix, *dir); err != nil {
		fmt.Fprintln(os.Stderr, "snapshotcheck:", err)
		stop()
		os.Exit(1)
	}
}

// run the check of the database under the prefix in the bucket of the options, and write what it finds to w.
func run(ctx context.Context, w io.Writer, options s3store.Options, prefix, dir string) (err error) {
	client, err := s3store.New(ctx, options)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	scratch, err := os.MkdirTemp(dir, "snapshotcheck-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	return check(ctx, w, host.New(), client, prefix, scratch)
}

// getter is the part of a [store.Store] that reads.
type getter interface {
	Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error)
}

// errDiffers is the error of a snapshot that does not hold what the log gives.
var errDiffers = errors.New("the snapshot differs from the log")

// check the snapshot that the manifest of the database under the prefix names, with scratch files in the empty
// directory dir, and write what it finds to w. A snapshot that differs from the log is an error that wraps
// [errDiffers].
func check(ctx context.Context, w io.Writer, h host.Host, s getter, prefix, dir string) (err error) {
	out := log.New(w, "", 0)
	c := &checker{h: h, s: s, prefix: prefix}
	var man format.Manifest
	if err := c.fetch(ctx, core.ManifestKey(prefix), func(body io.Reader) error {
		b, err := io.ReadAll(body)
		if err == nil {
			man, err = format.ParseManifest(b)
		}
		return err
	}); err != nil {
		return fmt.Errorf("the manifest: %w", err)
	}
	if man.Snapshot == (format.Name{}) {
		return errors.New("the manifest names no snapshot")
	}
	var commit format.Name
	if err := c.fetch(ctx, core.SnapshotKey(prefix, man.Snapshot), func(body io.Reader) error {
		head, err := format.ReadSnapshot(body, man.Snapshot)
		if err == nil {
			commit, err = format.NameFromBytes(head.GetHeader().GetCommit())
		}
		return err
	}); err != nil {
		return fmt.Errorf("the snapshot %v: %w", man.Snapshot, err)
	}
	out.Printf("snapshot %v of the commit %v", man.Snapshot, commit)

	replayed, err := core.OpenScratch(h, filepath.Join(dir, "replayed.db"), core.Options{})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, replayed.Close()) }()
	commits, err := c.replay(ctx, replayed, filepath.Join(dir, "log"), man.Head, commit)
	if err != nil {
		return err
	}
	out.Printf("replayed %v commits", commits)

	loaded, err := core.OpenScratch(h, filepath.Join(dir, "loaded.db"), core.Options{})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, loaded.Close()) }()
	if err := loaded.Load(ctx, man.Snapshot, c.object); err != nil {
		return err
	}

	want, wantHead, err := replayed.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("the snapshot of the replayed log: %w", err)
	}
	got, gotHead, err := loaded.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("the snapshot of the loaded cache: %w", err)
	}
	if got != want {
		where, err := difference(ctx, replayed, loaded, wantHead, gotHead)
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: %v", errDiffers, where)
	}
	var rows uint64
	for _, t := range wantHead.GetTables() {
		rows += t.GetRows()
	}
	out.Printf("the snapshot holds what the log gives: %v tables and %v rows", len(wantHead.GetTables()), rows)
	if got != man.Snapshot {
		out.Printf("this version encodes it in another way, as the snapshot %v", got)
	}
	return nil
}

// checker reads a database.
type checker struct {
	h      host.Host
	s      getter
	prefix string
}

// retry f, with a longer wait after each failure, five times in all. An object that is not there, or that was read
// whole and refused, is an answer.
func (c *checker) retry(ctx context.Context, f func() error) error {
	wait := 200 * time.Millisecond
	for tries := 1; ; tries++ {
		err := f()
		if err == nil || tries == 5 || errors.Is(err, store.ErrNotFound) || errors.Is(err, format.ErrMalformed) ||
			errors.Is(err, format.ErrNewerVersion) {
			return err
		}
		if sleepErr := c.h.Sleep(ctx, wait); sleepErr != nil {
			return sleepErr
		}
		wait *= 2
	}
}

// fetch the object at key and hand its content to use, again after a failure.
func (c *checker) fetch(ctx context.Context, key string, use func(body io.Reader) error) error {
	return c.retry(ctx, func() error {
		body, _, err := c.s.Get(ctx, key)
		if err != nil {
			return err
		}
		return errors.Join(use(body), body.Close())
	})
}

// object of a snapshot with the given name, whole in memory, so that a load never meets a download that breaks off.
func (c *checker) object(ctx context.Context, name format.Name) (io.ReadCloser, error) {
	var data []byte
	err := c.fetch(ctx, core.SnapshotKey(c.prefix, name), func(body io.Reader) error {
		var err error
		if data, err = io.ReadAll(body); err == nil && sha256.Sum256(data) != name {
			err = format.ErrNameMismatch
		}
		return err
	})
	return io.NopCloser(bytes.NewReader(data)), err
}

// kept is a commit object in the file of the log.
type kept struct {
	name         format.Name
	offset, size int64
}

// replay the log that ends at head into the cache, up to the commit last, and give the number of commit objects
// that it replayed. The log is known from its head back, so the commit objects from last on are kept in the file at
// path until the first one is found.
func (c *checker) replay(ctx context.Context, cache *core.Scratch, path string, head, last format.Name) (_ int, err error) {
	f, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()

	var objects []kept
	var end int64
	for name := head; name != format.EmptyLog; {
		if len(objects) == 0 && name == last {
			objects = append(objects, kept{name: name})
		} else if len(objects) > 0 {
			objects = append(objects, kept{name: name, offset: end})
		}
		var parent format.Name
		if err := c.fetch(ctx, core.CommitKey(c.prefix, name), func(body io.Reader) error {
			copied := &countingWriter{w: io.Discard}
			if len(objects) > 0 {
				copied.w = io.NewOffsetWriter(f, end)
			}
			var err error
			parent, err = parentOf(name, io.TeeReader(body, copied))
			if len(objects) > 0 {
				objects[len(objects)-1].size = copied.n
			}
			return err
		}); err != nil {
			return 0, fmt.Errorf("the commit object %v: %w", name, err)
		}
		if len(objects) > 0 {
			end += objects[len(objects)-1].size
		}
		name = parent
	}
	if len(objects) == 0 {
		return 0, fmt.Errorf("%w: it is of the commit %v, which the log that ends at %v does not hold", errDiffers, last, head)
	}
	for i := len(objects) - 1; i >= 0; i-- {
		if err := cache.Replay(ctx, objects[i].name, io.NewSectionReader(f, objects[i].offset, objects[i].size)); err != nil {
			return 0, fmt.Errorf("replay the commit object %v: %w", objects[i].name, err)
		}
	}
	return len(objects), nil
}

// countingWriter counts the bytes that it writes.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// parentOf the commit object with the given name, which body gives. It reads to the end, where the bytes are known
// to match the name.
func parentOf(name format.Name, body io.Reader) (format.Name, error) {
	r := format.NewCommitReader(body, name)
	header, err := r.Header()
	for err == nil {
		_, _, err = r.Next()
	}
	if !errors.Is(err, io.EOF) {
		return format.Name{}, err
	}
	return format.NameFromBytes(header.GetParent())
}

// difference says where the cache that a snapshot was loaded into first differs from that of the replayed log.
// wantHead and gotHead are the heads of the snapshots of the two.
func difference(ctx context.Context, replayed, loaded *core.Scratch, wantHead, gotHead *s4qlpb.Snapshot) (_ string, err error) {
	want, got := wantHead.GetTables(), gotHead.GetTables()
	for i := range max(len(want), len(got)) {
		switch {
		case i >= len(got):
			return fmt.Sprintf("it lacks the table %q", want[i].GetTable().GetTable()), nil
		case i >= len(want):
			return fmt.Sprintf("it has the table %q, which the log does not give", got[i].GetTable().GetTable()), nil
		}
		w, g := want[i].GetTable(), got[i].GetTable()
		if w.GetTable() != g.GetTable() {
			return fmt.Sprintf("table %v in the order of their creation is %q, and %q by the log", i+1, g.GetTable(), w.GetTable()), nil
		}
		if !proto.Equal(w, g) {
			return fmt.Sprintf("the table %q is defined as {%v}, and as {%v} by the log", w.GetTable(), g, w), nil
		}
		if where, err := rowDifference(ctx, replayed, loaded, w); where != "" || err != nil {
			return where, err
		}
		wi, gi := want[i].GetIndexes(), got[i].GetIndexes()
		for j := range max(len(wi), len(gi)) {
			if j >= len(wi) || j >= len(gi) || !proto.Equal(wi[j], gi[j]) {
				return fmt.Sprintf("the table %q has the indexes %v, and %v by the log", w.GetTable(), gi, wi), nil
			}
		}
	}
	return fmt.Sprintf("its header is {%v}, and {%v} by the log", gotHead.GetHeader(), wantHead.GetHeader()), nil
}

// rowDifference is [difference] of the rows of the table ct, which both caches have, or empty if they are the same.
func rowDifference(ctx context.Context, replayed, loaded *core.Scratch, ct *s4qlpb.CreateTable) (_ string, err error) {
	want, err := replayed.Read(ctx)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, want.Close(ctx)) }()
	got, err := loaded.Read(ctx)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, got.Close(ctx)) }()

	nextGot, stop := iter.Pull2(got.Scan(ctx, ct.GetTable()))
	defer stop()
	for w, err := range want.Scan(ctx, ct.GetTable()) {
		if err != nil {
			return "", err
		}
		g, err, ok := nextGot()
		switch {
		case err != nil:
			return "", err
		case !ok:
			return fmt.Sprintf("the table %q lacks the row with the key %v and every one after it", ct.GetTable(), keyText(ct, w)), nil
		case keyText(ct, g) != keyText(ct, w):
			return fmt.Sprintf("the table %q has a row with the key %v where the log gives the key %v", ct.GetTable(), keyText(ct, g), keyText(ct, w)), nil
		}
		for i := range w {
			if !proto.Equal(w[i], g[i]) {
				return fmt.Sprintf("the table %q has at the key %v the value %v in the column %q, and %v by the log", ct.GetTable(), keyText(ct, w), text(g[i]), ct.GetColumns()[i].GetName(), text(w[i])), nil
			}
		}
	}
	if g, err, ok := nextGot(); err != nil {
		return "", err
	} else if ok {
		return fmt.Sprintf("the table %q has a row with the key %v, which the log does not give", ct.GetTable(), keyText(ct, g)), nil
	}
	return "", nil
}

// keyText is the primary key of the row of the table ct.
func keyText(ct *s4qlpb.CreateTable, row []*s4qlpb.Value) string {
	var key []string
	for _, position := range ct.GetPrimaryKey() {
		key = append(key, text(row[position]))
	}
	return "(" + strings.Join(key, ", ") + ")"
}

// text of a value, as a literal of SQL but for the quotes in a text.
func text(v *s4qlpb.Value) string {
	switch {
	case v.HasInteger():
		return fmt.Sprint(v.GetInteger())
	case v.HasReal():
		return fmt.Sprint(v.GetReal())
	case v.HasText():
		return fmt.Sprintf("%q", v.GetText())
	case v.HasBlob():
		return fmt.Sprintf("x'%x'", v.GetBlob())
	}
	return "null"
}
