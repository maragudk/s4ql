// Command browser runs a Go program built with GOOS=js GOARCH=wasm and the tag s4ql_browser, such as
// a test binary, in a Worker of a page in headless Chromium, on the official SQLite WebAssembly build
// in this directory. It is made for the -exec flag of go test:
//
//	go build -o /tmp/s4ql-browser ./internal/sqlite/browser
//	GOOS=js GOARCH=wasm go test -tags s4ql_browser -exec /tmp/s4ql-browser ./internal/core
//
// It takes the path of the program and the program's arguments, serves the page, the program, and
// the JavaScript on a port of 127.0.0.1, starts Chromium on the page, writes what the program writes
// to its standard output and standard error to its own, and exits with the program's exit code, or
// with 3 if the page fails. The program's working directory is the root of the in-memory file system
// of fs.js, which is empty but for /tmp. It gets the environment variables of the runner whose names
// start with S4QL_, and GODEBUG and GOTRACEBACK, and no others.
//
// Chromium is the program in the environment variable S4QL_CHROMIUM, or else the first of chromium,
// chromium-browser, google-chrome, google-chrome-stable, and chrome on the PATH, or else Google Chrome
// or Chromium in /Applications on macOS. S4QL_CHROMIUM_FLAGS adds flags, separated by spaces, such as
// --no-sandbox where Chromium's sandbox cannot start.
//
// A Chromium that has not fetched the program a minute after it was started, or that stops before
// the program started, is started again, with a new profile, up to six times in all; no code of the
// program has run by then. A Chromium started again has 30 seconds. After the fetch, the Worker has
// as long again to compile the program and start it. Each time, the runner writes to its standard
// error which steps of the start it saw, and the end of Chromium's output. On a fresh runner of
// GitHub Actions, a Chromium sometimes never loads the page, at times several in a row over the
// first minutes, while a later one does. The first Chromium of a runner needs up to about 40
// seconds to start the program, a later one a few.
//
// With -test.timeout among the arguments, as go test passes it, the runner stops Chromium 30 seconds
// after that timeout, in case the program cannot stop itself, which it cannot while SQLite holds the
// only thread. That is before go test stops the runner, a minute after the timeout. The runner then
// writes which steps it saw, when the program last wrote, and, if the program ran with -test.v, the
// tests that had started and not ended, with the end of Chromium's output. It does the same, and
// stops Chromium, when it gets SIGINT, SIGTERM, or SIGQUIT. With S4QL_CHROMIUM_STEPS set, it writes
// what it saw to its standard error when the program has exited, too.
package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"maragu.dev/s4ql/internal/chromium"
)

//go:embed index.html worker.js fs.js vfs.js bridge.js sqlite3.js sqlite3.wasm
var assets embed.FS

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
	r := runner{
		stdout: os.Stdout, stderr: os.Stderr,
		startup: time.Minute, restartup: 30 * time.Second, grace: 30 * time.Second, attempts: 6,
	}
	code, err := r.run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "browser:", err)
		os.Exit(3)
	}
	os.Exit(code)
}

// runner of a program in Chromium. A Chromium that has not fetched the program within startup, or
// within restartup, if set, when it was started again, or that has not started it within compile
// after the fetch, or as long as it had for the fetch if compile is not set, or that stops before
// the program started, is started again until it has been started attempts times. Chromium is
// stopped grace after the -test.timeout of the program.
type runner struct {
	stdout, stderr                     io.Writer
	startup, restartup, compile, grace time.Duration
	attempts                           int
}

// compileLimit of an attempt whose limit to fetch the program is limit.
func (r runner) compileLimit(limit time.Duration) time.Duration {
	if r.compile > 0 {
		return r.compile
	}
	return limit
}

// errNotStarted is the error of an attempt in which Chromium did not start the program.
var errNotStarted = errors.New("chromium did not start the program")

func (r runner) run(ctx context.Context, args []string) (int, error) {
	start := time.Now()
	if len(args) == 0 {
		return 0, errors.New("usage: browser PROGRAM.wasm [ARGUMENT...]")
	}
	program, programArgs := args[0], args[1:]

	bin, err := chromium.Find()
	if err != nil {
		return 0, err
	}
	wasmExec, err := wasmExecJS()
	if err != nil {
		return 0, err
	}
	config, err := json.Marshal(struct {
		Args []string          `json:"args"`
		Env  map[string]string `json:"env"`
	}{Args: programArgs, Env: programEnv(os.Environ())})
	if err != nil {
		return 0, err
	}

	// The deadline counts from the start of the runner, as the timeout of go test does.
	var deadline <-chan time.Time
	if timeout, ok := testTimeout(programArgs); ok {
		deadline = time.After(time.Until(start.Add(timeout + r.grace)))
	}
	for attempt := 1; ; attempt++ {
		limit := r.startup
		if attempt > 1 && r.restartup > 0 {
			limit = r.restartup
		}
		code, err := r.attempt(ctx, bin, program, wasmExec, config, limit, deadline)
		if !errors.Is(err, errNotStarted) {
			return code, err
		}
		if attempt >= r.attempts || ctx.Err() != nil {
			return 0, fmt.Errorf("attempt %d of %d: %w", attempt, r.attempts, err)
		}
		_, _ = fmt.Fprintf(r.stderr, "browser: attempt %d of %d: %v\nbrowser: starting Chromium again\n", attempt, r.attempts, err)
	}
}

// attempt to run the program in a new Chromium, on a new port and with a new profile, which must
// fetch the program within limit.
func (r runner) attempt(ctx context.Context, bin, program string, wasmExec, config []byte, limit time.Duration, deadline <-chan time.Time) (int, error) {
	p := &progress{start: time.Now()}
	exited := make(chan int, 1)
	var exitOnce sync.Once
	exit := func(code int) { exitOnce.Do(func() { exited <- code }) }
	// fetched is set, and fetchedNow closed, when the Worker fetches the program, which ends the
	// start of Chromium; began is set when the program starts, after which it is never started again.
	var fetched, began atomic.Bool
	fetchedNow := make(chan struct{})

	var output sync.Mutex
	var closed bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, req *http.Request) {
		p.mark("the Worker fetched its configuration")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(config)
	})
	mux.HandleFunc("GET /program.wasm", func(w http.ResponseWriter, req *http.Request) {
		if !fetched.Swap(true) {
			p.mark("the Worker fetched the program")
			close(fetchedNow)
		}
		w.Header().Set("Content-Type", "application/wasm")
		http.ServeFile(w, req, program)
	})
	mux.HandleFunc("GET /wasm_exec.js", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(wasmExec)
	})
	mux.HandleFunc("POST /started", func(w http.ResponseWriter, req *http.Request) {
		if !began.Swap(true) {
			p.mark("the program started")
		}
	})
	mux.HandleFunc("POST /output", func(w http.ResponseWriter, req *http.Request) {
		fd, out := 1, r.stdout
		if req.URL.Query().Get("fd") == "2" {
			fd, out = 2, r.stderr
		}
		b, _ := io.ReadAll(req.Body)
		p.output(fd, b)
		output.Lock()
		if !closed {
			_, _ = out.Write(b)
		}
		output.Unlock()
	})
	mux.HandleFunc("POST /exit", func(w http.ResponseWriter, req *http.Request) {
		if msg := req.URL.Query().Get("error"); msg != "" {
			output.Lock()
			if !closed {
				_, _ = fmt.Fprintln(r.stderr, "browser: the page failed:", msg)
			}
			output.Unlock()
		}
		code, err := strconv.Atoi(req.URL.Query().Get("code"))
		if err != nil {
			code = 3
		}
		exit(code)
	})
	files := http.FileServerFS(assets)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/":
			p.mark("the page loaded")
		case "/worker.js":
			p.mark("the Worker loaded")
		}
		files.ServeHTTP(w, req)
	})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	server := &http.Server{
		// The headers make the page cross-origin isolated, so that the VFS can wait with Atomics.wait
		// on a SharedArrayBuffer and need not spin.
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
			w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
			w.Header().Set("Cache-Control", "no-store")
			mux.ServeHTTP(w, req)
		}),
		ReadHeaderTimeout: time.Minute,
	}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		_ = server.Close()
		output.Lock()
		closed = true
		output.Unlock()
	}()

	proc, err := chromium.Start(bin, "http://"+listener.Addr().String()+"/", chromium.Options{ProfilePrefix: "s4ql-browser-"})
	if err != nil {
		return 0, err
	}
	defer proc.Stop()
	p.mark("chromium started")
	// stop Chromium, and describe what the runner saw, for an error.
	stop := func() string {
		proc.Stop()
		return p.report(time.Now()) + "\nthe end of Chromium's output:\n" + proc.Output()
	}

	done := func(code int) (int, error) {
		proc.Stop()
		if os.Getenv("S4QL_CHROMIUM_STEPS") != "" {
			report := p.report(time.Now())
			output.Lock()
			_, _ = fmt.Fprintln(r.stderr, "browser:", report)
			output.Unlock()
		}
		return code, nil
	}

	// startup runs until the Worker fetches the program, and then again for the compile, until the
	// program starts.
	startup := time.NewTimer(limit)
	defer startup.Stop()
	var compiling bool
	compile := func() {
		compiling = true
		startup.Reset(r.compileLimit(limit))
	}
	for {
		select {
		case code := <-exited:
			return done(code)
		case <-fetchedNow:
			fetchedNow = nil
			if !compiling {
				compile()
			}
		case <-startup.C:
			switch {
			case began.Load():
				continue
			case compiling:
				return 0, fmt.Errorf("%w: the Worker fetched it, and did not start it within %v after:\n%s", errNotStarted, r.compileLimit(limit), stop())
			case fetched.Load():
				// The fetch came at about the time of the timer.
				compile()
				continue
			}
			return 0, fmt.Errorf("%w: chromium did not fetch it within %v:\n%s", errNotStarted, limit, stop())
		case <-proc.Stopped():
			// The program may have exited just before Chromium stopped.
			select {
			case code := <-exited:
				return done(code)
			default:
			}
			err := fmt.Errorf("chromium stopped before the program exited: %v\n%s", proc.Err(), stop())
			if !began.Load() {
				err = fmt.Errorf("%w: %w", errNotStarted, err)
			}
			return 0, err
		case <-deadline:
			return 0, fmt.Errorf("the program did not exit within %v after its -test.timeout:\n%s", r.grace, stop())
		case <-ctx.Done():
			return 0, fmt.Errorf("stopped by a signal:\n%s", stop())
		}
	}
}

// wasmExecJS of the Go that runs this, which must be the one that built the program.
func wasmExecJS() ([]byte, error) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOROOT: %w", err)
	}
	return os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "lib", "wasm", "wasm_exec.js"))
}

// programEnv of the variables in env, given as NAME=VALUE, that the program gets.
func programEnv(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(name, "S4QL_CHROMIUM") {
			continue
		}
		if strings.HasPrefix(name, "S4QL_") || name == "GODEBUG" || name == "GOTRACEBACK" {
			out[name] = value
		}
	}
	return out
}

// testTimeout given by -test.timeout in the arguments of a test binary, if it is there and positive.
func testTimeout(args []string) (time.Duration, bool) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	timeout := fs.Duration("test.timeout", 0, "")
	for i, a := range args {
		if a == "-test.timeout" || a == "--test.timeout" {
			if i+1 < len(args) {
				_ = fs.Parse(args[i : i+2])
			}
		} else if strings.HasPrefix(a, "-test.timeout=") || strings.HasPrefix(a, "--test.timeout=") {
			_ = fs.Parse([]string{a})
		}
	}
	return *timeout, *timeout > 0
}

// progress of a run, as the runner sees it: the steps of the start, when the program wrote, and the
// tests that had started and not ended, from the lines that go test -v writes. Its zero value is
// ready to use, with the start at the zero time.
type progress struct {
	mu          sync.Mutex
	start       time.Time
	steps       []string
	first, last time.Time
	lines       [3][]byte // the line that has not ended yet, by file descriptor
	tests       []string
}

// mark a step of the start as done now.
func (p *progress) mark(step string) {
	p.markAt(step, time.Now())
}

// markAt marks a step as done at the given time.
func (p *progress) markAt(step string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.steps = append(p.steps, step+" after "+since(p.start, at))
}

// output of the program to the file descriptor fd, 1 or 2, written now.
func (p *progress) output(fd int, b []byte) {
	p.outputAt(fd, b, time.Now())
}

// outputAt takes output of the program to fd, written at the given time.
func (p *progress) outputAt(fd int, b []byte, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(b) == 0 || fd < 1 || fd > 2 {
		return
	}
	if p.first.IsZero() {
		p.first = at
	}
	p.last = at
	line := append(p.lines[fd], b...)
	for {
		i := bytes.IndexByte(line, '\n')
		if i < 0 {
			break
		}
		p.take(string(line[:i]))
		line = line[i+1:]
	}
	// Only the start of a line can say that a test started or ended.
	if len(line) > 1024 {
		line = line[:1024]
	}
	p.lines[fd] = line
}

// take a whole line of output. Under go test -json, the binary starts the lines of go test -v with
// the byte 0x16.
func (p *progress) take(line string) {
	line = strings.TrimPrefix(strings.TrimLeft(line, " "), "\x16")
	if name, ok := strings.CutPrefix(line, "=== RUN   "); ok {
		p.tests = append(p.tests, strings.TrimSpace(name))
		return
	}
	for _, prefix := range []string{"--- PASS: ", "--- FAIL: ", "--- SKIP: "} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			name, _, _ := strings.Cut(rest, " ")
			if i := slices.Index(p.tests, name); i >= 0 {
				p.tests = slices.Delete(p.tests, i, i+1)
			}
			return
		}
	}
}

// running tests: those that had started and not ended, in the order they started.
func (p *progress) running() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.tests)
}

// report of the progress, at the given time.
func (p *progress) report(now time.Time) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var b strings.Builder
	b.WriteString("what the runner saw: ")
	if len(p.steps) == 0 {
		b.WriteString("no step of the start")
	}
	b.WriteString(strings.Join(p.steps, ", "))
	if p.first.IsZero() {
		b.WriteString("; no output from the program")
	} else {
		fmt.Fprintf(&b, "; the first output after %v, the last output after %v, %v ago",
			since(p.start, p.first), since(p.start, p.last), since(p.last, now))
	}
	if len(p.tests) == 0 {
		b.WriteString("\nno test had started and not ended, or the program ran without -test.v")
	} else {
		b.WriteString("\nthe tests that had started and not ended: " + strings.Join(p.tests, ", "))
	}
	return b.String()
}

// since from to at, rounded for a person to read.
func since(from, at time.Time) string {
	d := at.Sub(from)
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(100 * time.Millisecond).String()
}
