package core

import (
	"errors"
	"io"
	"syscall"

	"maragu.dev/s4ql/internal/format"
)

// walked is a commit object that the walk of a catch-up has read.
type walked struct {
	name format.Name
	// at and size are where the [walkSpool] holds its bytes. A commit object is never empty, so a
	// size of 0 means that the spool does not hold it.
	at, size int64
}

// walkSpool holds the bytes of the commit objects that the walk of a catch-up reads, so that they
// are not downloaded again to be applied. It is one [spool] file for one catch-up, which nothing
// can find after it: not the next catch-up, and not the process that starts after a crash.
//
// It holds [Options.CatchUpSpoolLimit] bytes at the most. A commit object that does not fit is not
// held, and neither is any when the disk is full, for the file or for the cache beside it, which
// gives back the space: see [walkSpool.giveBack]. Both are downloaded again when they are applied, so
// neither fails a catch-up. Any other failure of the file is a [walkSpoolError].
//
// What it gives back is checked against the name as a download is: see [DB.applyWalked].
type walkSpool struct {
	d     *DB
	limit int64
	// file is nil until the first bytes come, and after the disk was full.
	file *spool
	// end of the commit objects that are held, which is where the next one starts, and most the
	// highest it was.
	end, most int64
	// full is whether the disk was full, and the file was closed for it or could not be created.
	full bool
	// writing is how many bytes of the commit object that is being read are written, and left is
	// whether it is left out, since it did not fit or the file failed with err.
	writing int64
	left    bool
	err     error
	// cut is whether the planted bug spoolCut has cut the commit object that is being read.
	cut bool
}

// walkSpoolError is a failure of the file of a [walkSpool].
type walkSpoolError struct{ err error }

func (e walkSpoolError) Error() string { return e.err.Error() }

func (e walkSpoolError) Unwrap() error { return e.err }

func (d *DB) newWalkSpool() *walkSpool {
	return &walkSpool{d: d, limit: d.options.CatchUpSpoolLimit}
}

// hold the bytes that use reads from body, if use succeeds and they fit, and return where they are.
// The error is that of use, or a [walkSpoolError].
func (s *walkSpool) hold(name format.Name, body io.Reader, use func(body io.Reader) error) (walked, error) {
	if !s.d.bugs.brokenKept || s.end+s.writing > s.limit {
		// The planted bug leaves what an attempt that broke off wrote before what this one writes.
		s.writing = 0
	}
	s.left, s.cut = s.full, false
	err := use(io.TeeReader(body, (*walkWriter)(s)))
	if err == nil && !s.left {
		s.check(s.flush())
	}
	w := walked{name: name}
	if err == nil && !s.left {
		w.at, w.size = s.end, s.writing
		s.end += s.writing
		s.writing = 0
		s.most = max(s.most, s.end)
	} else if s.file != nil && s.err == nil && !s.d.bugs.brokenKept {
		// The next commit object is written over what there is of this one.
		s.file.w.Reset(s.file.f)
		_, seekErr := s.file.f.Seek(s.end, io.SeekStart)
		s.check(seekErr)
	}
	if s.err != nil {
		return walked{}, walkSpoolError{s.err}
	}
	return w, err
}

// flush what is buffered to the file.
func (s *walkSpool) flush() error {
	if s.file == nil {
		return nil
	}
	return s.file.w.Flush()
}

// check the error of an operation of the file.
func (s *walkSpool) check(err error) {
	switch {
	case err == nil:
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		s.left, s.full = true, true
		s.close()
	case s.d.bugs.spoolFailureHidden:
		// The planted bug.
		s.left = true
	default:
		s.err, s.left = err, true
	}
}

// giveBack the space of the file to a disk that is full, and report whether there was any. The spool
// holds nothing from then on.
func (s *walkSpool) giveBack() bool {
	if s.file == nil {
		return false
	}
	s.full = true
	s.close()
	return true
}

// walkWriter writes the commit object that is being read to the spool. A write fails only for a
// failure of the file that ends the walk, and not for a commit object that is left out, so that its
// download goes on.
type walkWriter walkSpool

func (w *walkWriter) Write(p []byte) (int, error) {
	s := (*walkSpool)(w)
	if s.left {
		return len(p), nil
	}
	if s.cut {
		return len(p), nil
	}
	read := len(p)
	if s.end+s.writing+int64(len(p)) > s.limit && !s.d.bugs.boundIgnored {
		if !s.d.bugs.spoolCut {
			s.left = true
			return read, nil
		}
		// The planted bug.
		s.cut = true
		p = p[:max(0, s.limit-s.end-s.writing)]
	}
	if s.file == nil {
		file, err := s.d.newSpool("walk")
		if err != nil {
			s.check(err)
			return read, s.err
		}
		s.file = file
	}
	n, err := s.file.Write(p)
	s.writing += int64(n)
	s.check(err)
	return read, s.err
}

// read the bytes of w, or report false if the spool does not hold them. A read of the file that
// fails gives a [walkSpoolError].
func (s *walkSpool) read(w walked) (io.Reader, bool, error) {
	if w.size == 0 || s.file == nil {
		return nil, false, nil
	}
	if _, err := s.file.f.Seek(w.at, io.SeekStart); err != nil {
		return nil, false, walkSpoolError{err}
	}
	return io.LimitReader(walkReader{r: s.file.f, ends: s.d.bugs.spoolReadEnds}, w.size), true, nil
}

// walkReader reads the file of a [walkSpool].
type walkReader struct {
	r io.Reader
	// ends is the planted bug spoolReadEnds.
	ends bool
}

func (r walkReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		if r.ends {
			// The planted bug.
			return n, io.EOF
		}
		err = walkSpoolError{err}
	}
	return n, err
}

// close the file.
func (s *walkSpool) close() {
	s.file.close()
	s.file = nil
}

// isWalkSpoolError reports whether err is a failure of the file of a [walkSpool]. An error of the
// cache that came after one, such as that of a rollback, does not wrap it.
func isWalkSpoolError(err error) bool {
	_, ok := errors.AsType[walkSpoolError](err)
	return ok
}
