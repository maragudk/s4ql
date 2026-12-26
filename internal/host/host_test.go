package host_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/host"
)

func TestNew(t *testing.T) {
	t.Run("should start a goroutine and wait until it has returned", func(t *testing.T) {
		h := host.New()
		var ran bool
		task := h.Go(t.Context(), "worker", func(context.Context) { ran = true })
		is.NotError(t, task.Wait(t.Context()))
		is.True(t, ran)
	})

	t.Run("should stop waiting for a goroutine when the context is done", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			release := make(chan struct{})
			task := h.Go(t.Context(), "worker", func(context.Context) { <-release })
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			is.Error(t, context.Canceled, task.Wait(ctx))
			close(release)
			is.NotError(t, task.Wait(t.Context()))
		})
	})

	t.Run("should fail a wait when the context is done, also when the goroutine has already returned", func(t *testing.T) {
		h := host.New()
		task := h.Go(t.Context(), "worker", func(context.Context) {})
		is.NotError(t, task.Wait(t.Context()))

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for range 100 {
			is.Error(t, context.Canceled, task.Wait(ctx))
		}

		expired, cancelExpired := h.WithTimeout(t.Context(), 0)
		defer cancelExpired()
		for range 100 {
			is.Error(t, context.DeadlineExceeded, task.Wait(expired))
		}
	})

	t.Run("should sleep on the clock and stop sleeping when the context is done", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			start := h.Monotonic()
			is.NotError(t, h.Sleep(t.Context(), time.Hour))
			is.Equal(t, time.Hour, h.Monotonic()-start)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			is.Error(t, context.Canceled, h.Sleep(ctx, time.Hour))
		})
	})

	t.Run("should fail a sleep when the context is done, also with a non-positive duration", func(t *testing.T) {
		h := host.New()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for _, d := range []time.Duration{0, -time.Second} {
			for range 100 {
				is.Error(t, context.Canceled, h.Sleep(ctx, d))
			}
		}

		expired, cancelExpired := h.WithTimeout(t.Context(), 0)
		defer cancelExpired()
		for _, d := range []time.Duration{0, -time.Second} {
			for range 100 {
				is.Error(t, context.DeadlineExceeded, h.Sleep(expired, d))
			}
		}
	})

	t.Run("should return without waiting for a non-positive sleep duration when the context is live", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			start := h.Monotonic()
			for _, d := range []time.Duration{0, -time.Second} {
				is.NotError(t, h.Sleep(t.Context(), d))
			}
			is.Equal(t, time.Duration(0), h.Monotonic()-start)
		})
	})

	t.Run("should end a context after the timeout with the error for an exceeded deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			ctx, cancel := h.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := h.Sleep(ctx, time.Hour)
			is.True(t, errors.Is(err, context.DeadlineExceeded))
			is.Equal(t, time.Second, h.Monotonic())
		})
	})

	t.Run("should end a context once its idle timer has run for the timeout without a stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			ctx, timer, cancel := h.WithIdleTimeout(t.Context(), 3*time.Second)
			defer cancel()
			// The timer runs from the call on, a stop and a start begin the timeout again, and so does a
			// start alone.
			is.NotError(t, h.Sleep(ctx, 2*time.Second))
			timer.Stop()
			is.NotError(t, h.Sleep(ctx, time.Hour))
			timer.Start()
			is.NotError(t, h.Sleep(ctx, 2*time.Second))
			timer.Start()
			is.NotError(t, h.Sleep(ctx, 2*time.Second))
			start := h.Monotonic()
			is.True(t, h.Sleep(ctx, time.Hour) != nil)
			is.Equal(t, time.Second, h.Monotonic()-start)
			is.Error(t, context.DeadlineExceeded, context.Cause(ctx))

			timer.Start()
			is.True(t, ctx.Err() != nil, "a start brought the context back")
		})
	})

	t.Run("should cancel a context with an idle timer when its function is called or its parent is done, also with the timer stopped", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			ctx, timer, cancel := h.WithIdleTimeout(t.Context(), time.Second)
			timer.Stop()
			cancel()
			is.Error(t, context.Canceled, ctx.Err())
			is.Error(t, context.Canceled, context.Cause(ctx))

			parent, cancelParent := context.WithCancel(t.Context())
			ctx, timer, cancel = h.WithIdleTimeout(parent, time.Second)
			defer cancel()
			timer.Stop()
			cancelParent()
			is.Error(t, context.Canceled, ctx.Err())
		})
	})

	t.Run("should let in only as many as there are permits, and the next when a permit is released", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			s := h.NewSemaphore("s", 2)
			is.NotError(t, s.Acquire(t.Context()))
			is.NotError(t, s.Acquire(t.Context()))

			var third atomic.Bool
			task := h.Go(t.Context(), "third", func(ctx context.Context) {
				is.NotError(t, s.Acquire(ctx))
				third.Store(true)
			})
			synctest.Wait()
			is.True(t, !third.Load(), "a third acquire got a permit")

			s.Release(t.Context())
			is.NotError(t, task.Wait(t.Context()))
			is.True(t, third.Load())
		})
	})

	t.Run("should fail an acquire when the context is done, also with a permit free", func(t *testing.T) {
		h := host.New()
		s := h.NewSemaphore("s", 1)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		is.Error(t, context.Canceled, s.Acquire(ctx))
	})

	t.Run("should give the error of the context, and not its cause, from each wait whose context ended with a cause", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			release := make(chan struct{})
			defer close(release)
			task := h.Go(t.Context(), "worker", func(context.Context) { <-release })
			s := h.NewSemaphore("s", 1)
			cause := errors.New("another goroutine failed")
			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(cause)
			for name, err := range map[string]error{"wait": task.Wait(ctx), "sleep": h.Sleep(ctx, time.Hour), "acquire": s.Acquire(ctx)} {
				is.True(t, errors.Is(err, context.Canceled) && !errors.Is(err, cause), name, fmt.Sprint(err))
			}
		})
	})

	t.Run("should panic on the release of a semaphore that is not held", func(t *testing.T) {
		h := host.New()
		s := h.NewSemaphore("s", 1)
		defer func() {
			is.Equal(t, "host: release of a semaphore that is not held", recover())
		}()
		s.Release(t.Context())
	})

	t.Run("should read the wall clock without a monotonic reading", func(t *testing.T) {
		h := host.New()
		now := h.Wall()
		is.Equal(t, now, now.Round(0))
		is.True(t, time.Since(now) < time.Minute)
	})

	t.Run("should read a monotonic clock that does not go backward", func(t *testing.T) {
		h := host.New()
		first := h.Monotonic()
		is.True(t, first >= 0)
		is.True(t, h.Monotonic() >= first)
	})

	t.Run("should draw different random numbers", func(t *testing.T) {
		h := host.New()
		seen := map[uint64]bool{}
		for range 100 {
			seen[h.Uint64()] = true
		}
		is.Equal(t, 100, len(seen))
	})

	t.Run("should fill every byte with random bytes, different at each call", func(t *testing.T) {
		h := host.New()
		seen := map[string]bool{}
		for n := range 100 {
			b := make([]byte, 17+n)
			h.Random(b)
			seen[string(b[:17])] = true
			// The chance that 8 random bytes in a row are all zero is 2^-64.
			is.True(t, !bytes.Contains(b, make([]byte, 8)))
		}
		is.Equal(t, 100, len(seen))
	})

	t.Run("should return from a yield without waiting", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := host.New()
			start := h.Monotonic()
			h.Yield(t.Context(), "site")
			is.Equal(t, time.Duration(0), h.Monotonic()-start)
		})
	})

	t.Run("should never buggify", func(t *testing.T) {
		h := host.New()
		for range 1000 {
			is.True(t, !h.Buggify(t.Context(), "site"))
		}
	})
}
