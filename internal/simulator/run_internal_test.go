//go:build s4ql_browser

package simulator

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/store/simstore"
)

func TestBarcode(t *testing.T) {
	t.Run("should give a distinct barcode of 13 digits with the prefix 57 for each of the first values", func(t *testing.T) {
		seen := map[int64]bool{}
		for n := int64(1); n <= 200_000; n++ {
			k := barcode(n)
			is.True(t, k >= 5_700_000_000_000 && k < 5_800_000_000_000, fmt.Sprint("a barcode with the prefix 57: ", k))
			if seen[k] {
				t.Fatal("a barcode twice:", k, "for", n)
			}
			seen[k] = true
		}
	})

	t.Run("should give the barcode of a value the same every time", func(t *testing.T) {
		is.Equal(t, barcode(1), barcode(1))
		is.Equal(t, barcode(10_000_000_001), barcode(1))
	})
}

func TestClient_Get(t *testing.T) {
	const commitKey = prefix + "/commits/0000000000000000000000000000000000000000000000000000000000000001"

	newTestClient := func(t *testing.T, world *sim.Scheduler, armed ...Action) (*run, *instance, *client) {
		t.Helper()
		r := &run{
			req:   Request{Faults: Faults{Damaged: 1}},
			world: world,
			rec:   newRecorder(world, time.Minute, false),
			armed: armed,
		}
		r.store = simstore.New(storeHost{Scheduler: world, r: r}, simstore.Options{Name: "store"})
		inst := world.NewInstance("a")
		in := &instance{name: "a", inFlight: map[*pending]context.CancelFunc{}}
		p := &process{i: in, name: "a", inst: inst}
		in.p = p
		c := &client{r: r, p: p, inner: r.store.Client("a", inst)}
		return r, in, c
	}

	t.Run("should keep a damaged download in flight so a network disconnect breaks off reading it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			world := sim.New(1, sim.Options{})
			r, in, c := newTestClient(t, world)
			err := world.Run(func(ctx context.Context) {
				_, err := c.inner.Create(ctx, commitKey, bytes.NewReader([]byte("commit-payload")), nil)
				is.NotError(t, err)

				body, _, err := c.Get(ctx, commitKey)
				is.NotError(t, err)

				r.mu.Lock()
				inFlight := len(in.inFlight)
				r.mu.Unlock()
				is.Equal(t, 1, inFlight)

				buf := make([]byte, 1)
				n, err := body.Read(buf)
				is.NotError(t, err)
				is.Equal(t, 1, n)

				r.network(in, Action{Do: "disconnectNetwork", Instance: "a", On: true})
				_, err = body.Read(buf)
				is.Error(t, errDisconnected, err)

				is.NotError(t, body.Close())
				r.mu.Lock()
				inFlight = len(in.inFlight)
				r.mu.Unlock()
				is.Equal(t, 0, inFlight)
			})
			is.NotError(t, err)

			var damaged int
			for _, e := range r.rec.events {
				if e.Kind == "request" && e.What == "damaged" {
					damaged++
				}
			}
			is.Equal(t, 1, damaged)
		})
	})

	t.Run("should not damage a download or leak an in-flight entry when loseAnswer loses it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			world := sim.New(1, sim.Options{})
			r, in, c := newTestClient(t, world, Action{Do: "loseAnswer", Request: "download"})
			err := world.Run(func(ctx context.Context) {
				_, err := c.inner.Create(ctx, commitKey, bytes.NewReader([]byte("commit-payload")), nil)
				is.NotError(t, err)

				_, _, err = c.Get(ctx, commitKey)
				is.Error(t, errFault, err)

				r.mu.Lock()
				inFlight := len(in.inFlight)
				r.mu.Unlock()
				is.Equal(t, 0, inFlight)
			})
			is.NotError(t, err)

			var damaged, lost int
			for _, e := range r.rec.events {
				if e.Kind == "request" && e.What == "damaged" {
					damaged++
				}
				if e.Kind == "request" && e.What == "answer_lost" {
					lost++
				}
			}
			is.Equal(t, 0, damaged)
			is.Equal(t, 1, lost)
		})
	})
}
