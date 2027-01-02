package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/store"
)

// upload of an object that is named by its content: a commit object, or an object of a snapshot.
type upload struct {
	// kind of the object, for errors.
	kind string
	key  string
	name format.Name
	// size of the content in bytes.
	size int64
	// content of the object, from its start, in a spool file or in memory.
	content io.ReadSeeker
	// allowed gives the error for which nothing more is sent, which is looked at before each request.
	allowed func() error
	// failures is how many requests in a row may fail before the upload does, with an error that wraps
	// [errUploadFailed], or 0 for no limit. A request whose answer says what is at the key does not count.
	failures int
}

// errUploadFailed is wrapped by the error of an upload of which as many requests in a row have failed as it allows.
var errUploadFailed = errors.New("every request failed")

// spoolReader reads the spool of an object, and keeps the first error of its file, so that a
// failure of the file is told from a failure of what the bytes go to, such as an upload. Each read that gives a
// byte calls read, if it is not nil.
type spoolReader struct {
	s    io.ReadSeeker
	read func()
	err  error
}

func (r *spoolReader) Read(p []byte) (int, error) {
	n, err := r.s.Read(p)
	if r.read != nil && n > 0 {
		r.read()
	}
	if err != nil && !errors.Is(err, io.EOF) && r.err == nil {
		r.err = err
	}
	return n, err
}

func (r *spoolReader) Seek(offset int64, whence int) (int64, error) {
	n, err := r.s.Seek(offset, whence)
	if err != nil && r.err == nil {
		r.err = err
	}
	return n, err
}

// upload the object under its name, with its checksum, if no object is there. An object
// that is there already is this one, left by an upload that reported a failure, or by another
// instance that wrote the same object, if its
// content as it is read has the checksum that is the name, and the upload then counts as success.
// Content without it was damaged on its way, which another read can tell, or is another object,
// which only a tool outside s4ql can put there and which nothing must ever name: after ten reads
// in a row that do not have the checksum, the upload fails. An upload or
// a read that ends without an answer is sent again until ctx is done, which is harmless, because
// the object is named by its content and created only if absent. Only [upload.failures] ends that earlier.
// A request ends [Options.ObjectTimeout] after the store has last read a byte of the content, so one that a slow link
// takes long for goes on. From when the instance does not serve, also because its lease has run out by the clocks, a
// request has that long in total: another instance may run on the same cache then, and a snapshot holds its write-ahead
// log back. An upload that the store refuses
// as too large fails at once with [store.ErrTooLarge]. A failure of the content stops the instance, as
// [DB.spoolError] says.
func (d *DB) upload(ctx context.Context, u upload, attempts *int) error {
	sum := store.Checksum(u.name)
	wait := retrySoon
	var mismatches, others, failures int
	// exists is whether the store has said that an object is at the key, which stays there: s4ql
	// deletes no object.
	var exists bool
	for {
		if err := u.allowed(); err != nil {
			return err
		}
		var err error
		// answered is whether the store has said what is at the key, and it is another object.
		var answered bool
		if exists {
			var same bool
			if same, err = d.uploaded(ctx, u); err == nil {
				if same {
					return nil
				}
				err = fmt.Errorf("the object at the key %v is not the %v: its content does not have the checksum that is the name", u.key, u.kind)
				if others++; others == 10 {
					return err
				}
				answered = true
			}
		} else {
			content := &spoolReader{s: u.content}
			if _, err := content.Seek(0, io.SeekStart); err != nil {
				return d.spoolError(ctx, err)
			}
			*attempts++
			rctx, timer, cancel := d.host.WithIdleTimeout(ctx, d.options.ObjectTimeout)
			content.read = func() {
				d.mu.Lock()
				serving := d.servingLocked() == nil
				d.mu.Unlock()
				if serving {
					timer.Start()
				}
			}
			_, err = d.store.Create(rctx, u.key, content, &sum)
			cancel()
			switch {
			case content.err != nil:
				return d.spoolError(ctx, content.err)
			case err == nil:
				return nil
			case errors.Is(err, store.ErrExists):
				exists, failures = true, 0
				continue
			case errors.Is(err, store.ErrTooLarge):
				// Every attempt sends the same bytes, so none can succeed.
				return fmt.Errorf("upload of the %v %v: %w", u.kind, u.name, err)
			case errors.Is(err, store.ErrChecksum):
				// The bytes may have been damaged on their way once. Twice, it is the file.
				if mismatches++; mismatches == 2 {
					return d.spoolError(ctx, fmt.Errorf("the %v read back from it does not have its checksum: %w", u.kind, err))
				}
			}
		}
		if answered {
			failures = 0
		} else if failures++; failures == u.failures && ctx.Err() == nil {
			return fmt.Errorf("upload of the %v %v: %w, %v times in a row: %v", u.kind, u.name, errUploadFailed, failures, err)
		}
		if sleepErr := d.host.Sleep(ctx, wait); sleepErr != nil {
			return fmt.Errorf("upload of the %v %v: %w", u.kind, u.name, after(sleepErr, err))
		}
		wait = min(2*wait, retryAfter)
	}
}

// uploaded reports whether the object at the key of the upload is the one to upload:
// whether its content has the size and the checksum that is the name. It reads
// at most one byte more than the size.
func (d *DB) uploaded(ctx context.Context, u upload) (bool, error) {
	var same bool
	err := d.fetchOnce(ctx, u.key, func(body io.Reader) error {
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(body, u.size+1))
		same = n == u.size && store.Checksum(h.Sum(nil)) == store.Checksum(u.name)
		return err
	})
	return same && err == nil, err
}
