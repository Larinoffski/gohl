package ingest

import (
	"context"
	"encoding/binary"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"metering/internal/event"
)

// Most tests run inside a synctest bubble: time is fake and advances only when every
// goroutine of the bubble is blocked, so timers fire exactly and nothing sleeps for real.
// synctest.Test also fails when a goroutine of the bubble is still blocked at the end,
// so every test checks that the writer and the submitters exit (no goroutine leak).

// call is one invocation of the fake store.
type call struct {
	ctx    context.Context
	events []event.Event
	reply  chan error
}

// fakeStore is a write function that hands every call to the test and blocks until
// the test replies or the call's context ends.
type fakeStore struct{ calls chan call }

func newFakeStore() *fakeStore { return &fakeStore{calls: make(chan call, 64)} }

// A successful reply inserts every event of the batch.
func (f *fakeStore) write(ctx context.Context, events []event.Event) (int, error) {
	c := call{ctx: ctx, events: append([]event.Event(nil), events...), reply: make(chan error, 1)}
	f.calls <- c
	select {
	case err := <-c.reply:
		if err != nil {
			return 0, err
		}
		return len(events), nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// next returns the store call that is pending once the bubble is idle.
func (f *fakeStore) next(t *testing.T) call {
	t.Helper()
	synctest.Wait()
	select {
	case c := <-f.calls:
		return c
	default:
		t.Fatal("no store call")
		return call{}
	}
}

// none asserts that no store call is pending once the bubble is idle.
func (f *fakeStore) none(t *testing.T) {
	t.Helper()
	synctest.Wait()
	select {
	case c := <-f.calls:
		t.Fatalf("unexpected store call with %d events", len(c.events))
	default:
	}
}

func cfg(mod func(*Config)) Config {
	c := Config{
		QueueSize:      8,
		BatchMaxEvents: 10,
		FlushInterval:  5 * time.Millisecond,
		CommitWait:     2 * time.Second,
		WriteTimeout:   5 * time.Second,
	}
	if mod != nil {
		mod(&c)
	}
	return c
}

// evs returns n events of request tag; the id encodes the tag and the index.
func evs(tag, n int) []event.Event {
	out := make([]event.Event, n)
	for i := range out {
		var id [16]byte
		binary.BigEndian.PutUint32(id[0:], uint32(tag)) //nolint:gosec // small non-negative test tags
		binary.BigEndian.PutUint32(id[4:], uint32(i))   //nolint:gosec // small non-negative test indexes
		out[i] = event.Event{TenantID: "acme", ID: id, Meter: "m", Quantity: 1}
	}
	return out
}

func tagOf(e event.Event) uint32 { return binary.BigEndian.Uint32(e.ID[0:]) }

// tags lists the request tags of a batch in order, one entry per run of equal tags.
func tags(events []event.Event) []uint32 {
	var out []uint32
	for _, e := range events {
		if n := len(out); n == 0 || out[n-1] != tagOf(e) {
			out = append(out, tagOf(e))
		}
	}
	return out
}

func submitAsync(ctx context.Context, in *Ingester, events []event.Event) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- in.Submit(ctx, events) }()
	return ch
}

// result returns the result of an async submit, which must be ready once the bubble is idle.
func result(t *testing.T, ch <-chan error) error {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-ch:
		return err
	default:
		t.Fatal("submit has not returned")
		return nil
	}
}

func pending(t *testing.T, ch <-chan error) {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-ch:
		t.Fatalf("submit returned early: %v", err)
	default:
	}
}

func shutdown(t *testing.T, in *Ingester) {
	t.Helper()
	if err := in.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestFlushBySize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.BatchMaxEvents = 3; c.FlushInterval = time.Hour }))
		start := time.Now()

		a := submitAsync(t.Context(), in, evs(1, 2))
		f.none(t)
		b := submitAsync(t.Context(), in, evs(2, 1))
		c := f.next(t)
		if got := tags(c.events); len(c.events) != 3 || !slices.Equal(got, []uint32{1, 2}) {
			t.Fatalf("batch %v with %d events, want requests [1 2] with 3 events", got, len(c.events))
		}
		if d := time.Since(start); d != 0 {
			t.Fatalf("flushed after %v, want at once when the batch is full", d)
		}
		c.reply <- nil
		if err := result(t, a); err != nil {
			t.Fatal(err)
		}
		if err := result(t, b); err != nil {
			t.Fatal(err)
		}
		shutdown(t, in)
	})
}

func TestFlushByTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.BatchMaxEvents = 1000; c.FlushInterval = 5 * time.Millisecond }))
		start := time.Now()

		a := submitAsync(t.Context(), in, evs(1, 1))
		f.none(t)
		time.Sleep(5*time.Millisecond - time.Nanosecond)
		f.none(t)
		time.Sleep(time.Nanosecond)
		c := f.next(t)
		if d := time.Since(start); d != 5*time.Millisecond {
			t.Fatalf("flushed after %v, want the flush interval", d)
		}
		c.reply <- nil
		if err := result(t, a); err != nil {
			t.Fatal(err)
		}
		shutdown(t, in)
	})
}

func TestFlushIntervalCountsFromQueueing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.BatchMaxEvents = 2; c.FlushInterval = 5 * time.Millisecond }))
		start := time.Now()

		a := submitAsync(t.Context(), in, evs(1, 2)) // full batch, flushed at once
		c1 := f.next(t)
		b := submitAsync(t.Context(), in, evs(2, 1)) // queued at start while the writer is busy
		time.Sleep(3 * time.Millisecond)
		c1.reply <- nil
		if err := result(t, a); err != nil {
			t.Fatal(err)
		}
		f.none(t)
		time.Sleep(2 * time.Millisecond)
		c2 := f.next(t)
		if d := time.Since(start); d != 5*time.Millisecond {
			t.Fatalf("second batch flushed after %v, want 5ms after request 2 was queued", d)
		}
		c2.reply <- nil
		if err := result(t, b); err != nil {
			t.Fatal(err)
		}
		shutdown(t, in)
	})
}

// Under backlog the flush interval of the next batch has already passed when the
// writer gets to it; the requests already queued must still go into that batch
// instead of racing the expired timer (one or two requests per batch).
func TestBacklogIsTakenIntoOneBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) {
			c.QueueSize = 32
			c.BatchMaxEvents = 1000
			c.FlushInterval = 5 * time.Millisecond
		}))

		first := submitAsync(t.Context(), in, evs(0, 1))
		time.Sleep(5 * time.Millisecond)
		c1 := f.next(t)
		var queued []<-chan error
		// 20 requests: with the old random select all of them would land in one batch
		// with a chance of about 2^-19, so the test is a reliable regression check.
		for tag := 1; tag <= 20; tag++ {
			queued = append(queued, submitAsync(t.Context(), in, evs(tag, 1)))
		}
		time.Sleep(10 * time.Millisecond) // the backlog is older than the flush interval
		c1.reply <- nil
		if err := result(t, first); err != nil {
			t.Fatal(err)
		}
		c2 := f.next(t)
		if len(c2.events) != 20 {
			t.Fatalf("batch after the backlog has %d events, want all 20 queued requests", len(c2.events))
		}
		c2.reply <- nil
		for _, ch := range queued {
			if err := result(t, ch); err != nil {
				t.Fatal(err)
			}
		}
		shutdown(t, in)
	})
}

func TestRequestIsNeverSplitAcrossBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.BatchMaxEvents = 3 }))

		a := submitAsync(t.Context(), in, evs(1, 2))
		f.none(t)
		b := submitAsync(t.Context(), in, evs(2, 2)) // does not fit: the batch is flushed without it
		c1 := f.next(t)
		if got := tags(c1.events); len(c1.events) != 2 || !slices.Equal(got, []uint32{1}) {
			t.Fatalf("first batch %v with %d events, want request 1 alone", got, len(c1.events))
		}
		c1.reply <- nil
		f.none(t) // request 2 starts the next batch and waits for the timer
		time.Sleep(5 * time.Millisecond)
		c2 := f.next(t)
		if got := tags(c2.events); len(c2.events) != 2 || !slices.Equal(got, []uint32{2}) {
			t.Fatalf("second batch %v with %d events, want request 2 whole", got, len(c2.events))
		}
		c2.reply <- nil

		// A request larger than the batch limit is written whole, alone.
		big := submitAsync(t.Context(), in, evs(3, 5))
		c3 := f.next(t)
		if len(c3.events) != 5 {
			t.Fatalf("oversized request written as %d events, want 5 in one batch", len(c3.events))
		}
		c3.reply <- nil
		for _, ch := range []<-chan error{a, b, big} {
			if err := result(t, ch); err != nil {
				t.Fatal(err)
			}
		}
		shutdown(t, in)
	})
}

func TestEveryRequestOfABatchGetsTheBatchResult(t *testing.T) {
	boom := errors.New("connection reset")
	for _, storeErr := range []error{nil, boom} {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeStore()
			in := New(f.write, cfg(nil))
			chans := []<-chan error{
				submitAsync(t.Context(), in, evs(1, 1)),
				submitAsync(t.Context(), in, evs(2, 3)),
				submitAsync(t.Context(), in, evs(3, 2)),
			}
			time.Sleep(5 * time.Millisecond)
			c := f.next(t)
			if len(c.events) != 6 {
				t.Fatalf("batch has %d events, want all 3 requests (6 events)", len(c.events))
			}
			c.reply <- storeErr
			for i, ch := range chans {
				err := result(t, ch)
				switch {
				case storeErr == nil && err != nil:
					t.Errorf("request %d: %v, want success", i, err)
				case storeErr != nil && (!errors.Is(err, ErrStore) || !errors.Is(err, boom)):
					t.Errorf("request %d: %v, want ErrStore wrapping the store error", i, err)
				}
			}
			shutdown(t, in)
		})
	}
}

func TestStoreFailureDoesNotStopTheWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(nil))

		a := submitAsync(t.Context(), in, evs(1, 1))
		time.Sleep(5 * time.Millisecond)
		f.next(t).reply <- errors.New("database is down")
		if err := result(t, a); !errors.Is(err, ErrStore) {
			t.Fatalf("got %v, want ErrStore", err)
		}

		b := submitAsync(t.Context(), in, evs(2, 1))
		time.Sleep(5 * time.Millisecond)
		f.next(t).reply <- nil
		if err := result(t, b); err != nil {
			t.Fatalf("after a failed batch: %v, want success", err)
		}
		shutdown(t, in)
	})
}

func TestQueueFullReturnsImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.QueueSize = 1; c.BatchMaxEvents = 1 }))
		start := time.Now()

		a := submitAsync(t.Context(), in, evs(1, 1))
		c1 := f.next(t) // the writer is busy with request 1
		b := submitAsync(t.Context(), in, evs(2, 1))
		pending(t, b) // request 2 occupies the only queue slot

		if err := in.Submit(t.Context(), evs(3, 1)); !errors.Is(err, ErrOverloaded) {
			t.Fatalf("got %v, want ErrOverloaded", err)
		}
		if d := time.Since(start); d != 0 {
			t.Fatalf("overloaded answer took %v, want at once", d)
		}

		c1.reply <- nil
		f.next(t).reply <- nil
		for _, ch := range []<-chan error{a, b} {
			if err := result(t, ch); err != nil {
				t.Fatal(err)
			}
		}
		// The queue has room again.
		d := submitAsync(t.Context(), in, evs(4, 1))
		f.next(t).reply <- nil
		if err := result(t, d); err != nil {
			t.Fatal(err)
		}
		shutdown(t, in)
	})
}

func TestCommitWaitTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.CommitWait = 2 * time.Second }))

		a := submitAsync(t.Context(), in, evs(1, 1))
		time.Sleep(5 * time.Millisecond)
		c := f.next(t) // the store hangs
		time.Sleep(2*time.Second - 5*time.Millisecond - time.Nanosecond)
		pending(t, a)
		time.Sleep(time.Nanosecond)
		if err := result(t, a); !errors.Is(err, ErrCommitTimeout) {
			t.Fatalf("got %v, want ErrCommitTimeout", err)
		}

		// The late result is delivered to nobody without blocking the writer.
		c.reply <- nil
		b := submitAsync(t.Context(), in, evs(2, 1))
		time.Sleep(5 * time.Millisecond)
		f.next(t).reply <- nil
		if err := result(t, b); err != nil {
			t.Fatal(err)
		}
		shutdown(t, in)
	})
}

func TestContextCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.WriteTimeout = 5 * time.Second }))
		start := time.Now()

		ctx, cancel := context.WithCancel(t.Context())
		a := submitAsync(ctx, in, evs(1, 1))
		b := submitAsync(t.Context(), in, evs(2, 1))
		time.Sleep(5 * time.Millisecond)
		c := f.next(t)
		cancel()
		if err := result(t, a); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
		// The store call does not follow the cancelled request: other requests share it.
		if c.ctx.Err() != nil {
			t.Fatalf("store context ended with the request: %v", c.ctx.Err())
		}
		if dl, ok := c.ctx.Deadline(); !ok || !dl.Equal(start.Add(5*time.Millisecond+5*time.Second)) {
			t.Fatalf("store deadline %v (%v), want the write timeout after the flush", dl, ok)
		}
		c.reply <- nil
		if err := result(t, b); err != nil {
			t.Fatalf("other request of the batch: %v, want success", err)
		}

		// A context that has already ended is not queued.
		if err := in.Submit(ctx, evs(3, 1)); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
		time.Sleep(time.Hour)
		f.none(t)
		shutdown(t, in)
	})
}

func TestStoreWriteTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.WriteTimeout = time.Second; c.CommitWait = 10 * time.Second }))

		a := submitAsync(t.Context(), in, evs(1, 1))
		time.Sleep(5 * time.Millisecond)
		f.next(t) // never answered: the fake returns when its context ends
		time.Sleep(time.Second)
		err := result(t, a)
		if !errors.Is(err, ErrStore) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want ErrStore wrapping the deadline", err)
		}
		shutdown(t, in)
	})
}

func TestShutdownFlushesQueuedAndRejectsNew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.FlushInterval = time.Hour }))

		a := submitAsync(t.Context(), in, evs(1, 10)) // a full batch, flushed at once
		c1 := f.next(t)
		b := submitAsync(t.Context(), in, evs(2, 1))
		synctest.Wait()
		c := submitAsync(t.Context(), in, evs(3, 2))
		synctest.Wait()

		done := make(chan error, 1)
		go func() { done <- in.Shutdown(context.Background()) }()
		synctest.Wait()
		if err := in.Submit(t.Context(), evs(4, 1)); !errors.Is(err, ErrShuttingDown) {
			t.Fatalf("submit during shutdown: %v, want ErrShuttingDown", err)
		}
		pending(t, done)

		start := time.Now()
		c1.reply <- nil
		c2 := f.next(t)
		if got := tags(c2.events); !slices.Equal(got, []uint32{2, 3}) {
			t.Fatalf("flushed on shutdown %v, want the queued requests [2 3]", got)
		}
		if d := time.Since(start); d != 0 {
			t.Fatalf("shutdown flush waited %v for the timer, want at once", d)
		}
		c2.reply <- nil
		for _, ch := range []<-chan error{a, b, c, done} {
			if err := result(t, ch); err != nil {
				t.Fatal(err)
			}
		}
		if err := in.Submit(t.Context(), evs(5, 1)); !errors.Is(err, ErrShuttingDown) {
			t.Fatalf("submit after shutdown: %v, want ErrShuttingDown", err)
		}
		shutdown(t, in) // idempotent
	})
}

func TestShutdownReturnsWhenTheContextExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.BatchMaxEvents = 1 }))

		a := submitAsync(t.Context(), in, evs(1, 1))
		c := f.next(t) // the store hangs

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := in.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want context.DeadlineExceeded", err)
		}
		c.reply <- nil
		if err := result(t, a); err != nil {
			t.Fatal(err)
		}
		shutdown(t, in) // the writer has exited now
	})
}

func TestShutdownStopsTheWriter(t *testing.T) {
	// Outside a bubble, with real goroutines. Submit starts no goroutine, so the
	// writer is the only one; Shutdown returning nil means it has exited.
	in := New(func(context.Context, []event.Event) (int, error) { return 0, nil }, cfg(nil))
	for i := range 20 {
		if err := in.Submit(context.Background(), evs(i, 3)); err != nil {
			t.Fatal(err)
		}
	}
	shutdown(t, in)
	select {
	case <-in.stopped:
	default:
		t.Fatal("the writer is still running after Shutdown returned")
	}
}

// TestSubmitConcurrentWithShutdown races real submitters against Shutdown: no
// Submit hangs, each gets nil, ErrShuttingDown or ErrOverloaded, and the store
// receives exactly the events of the requests that got nil.
func TestSubmitConcurrentWithShutdown(t *testing.T) {
	const submitters = 32
	var (
		mu      sync.Mutex
		written = map[[16]byte]int{}
	)
	write := func(_ context.Context, events []event.Event) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			written[e.ID]++
		}
		return len(events), nil
	}
	in := New(write, Config{
		QueueSize:      16,
		BatchMaxEvents: 50,
		FlushInterval:  time.Millisecond,
		CommitWait:     30 * time.Second,
		WriteTimeout:   30 * time.Second,
	})

	var (
		succeeded atomic.Int64
		wg        sync.WaitGroup
		mine      = make([][][]event.Event, submitters) // events of the requests that got nil
		errs      = make(chan error, submitters)
	)
	for s := range submitters {
		wg.Go(func() {
			for r := 0; ; r++ {
				events := evs(s*100000+r, 1+(s+r)%10)
				switch err := in.Submit(context.Background(), events); {
				case err == nil:
					mine[s] = append(mine[s], events)
					succeeded.Add(1)
				case errors.Is(err, ErrOverloaded):
				case errors.Is(err, ErrShuttingDown):
					return
				default:
					errs <- err
					return
				}
			}
		})
	}
	for succeeded.Load() < 500 {
		runtime.Gosched()
	}
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- in.Shutdown(context.Background()) }()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("a Submit hangs after Shutdown")
	}
	if err := <-shutdownErr; err != nil {
		t.Fatal(err)
	}
	close(errs)
	for err := range errs {
		t.Errorf("unexpected Submit result: %v", err)
	}

	want := 0
	for _, requests := range mine {
		for _, events := range requests {
			for _, e := range events {
				if written[e.ID] != 1 {
					t.Fatalf("event of a confirmed request written %d times", written[e.ID])
				}
				want++
			}
		}
	}
	if len(written) != want {
		t.Fatalf("the store received %d events, want exactly the %d of confirmed requests", len(written), want)
	}
	t.Logf("%d confirmed requests, %d events", succeeded.Load(), want)
}

// TestManyConcurrentSubmitters runs real goroutines against a store that fails some
// batches, and accounts for every event of every request exactly.
func TestManyConcurrentSubmitters(t *testing.T) {
	const (
		submitters = 32
		requests   = 100
		maxEvents  = 50
	)
	type written struct {
		batch int
		ok    bool
	}
	var (
		mu      sync.Mutex
		batches int
		seen    = map[[16]byte]written{}
		dupes   int
		over    int
	)
	write := func(_ context.Context, events []event.Event) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		batches++
		ok := batches%7 != 0
		if len(events) > maxEvents {
			over++
		}
		for _, e := range events {
			if _, dup := seen[e.ID]; dup {
				dupes++
			}
			seen[e.ID] = written{batch: batches, ok: ok}
		}
		if !ok {
			return 0, errors.New("injected failure")
		}
		return len(events), nil
	}
	in := New(write, Config{
		QueueSize:      16,
		BatchMaxEvents: maxEvents,
		FlushInterval:  time.Millisecond,
		CommitWait:     30 * time.Second,
		WriteTimeout:   30 * time.Second,
	})

	type outcome struct {
		events []event.Event
		err    error
	}
	results := make([][]outcome, submitters)
	var wg sync.WaitGroup
	for s := range submitters {
		wg.Go(func() {
			for r := range requests {
				// Sizes 1..25 in a fixed spread, so batches mix small and large requests.
				events := evs(s*requests+r, 1+(s*7+r*13)%25)
				results[s] = append(results[s], outcome{events, in.Submit(context.Background(), events)})
			}
		})
	}
	wg.Wait()
	shutdown(t, in)

	if dupes != 0 || over != 0 {
		t.Fatalf("%d events written twice, %d batches over the limit", dupes, over)
	}
	var okEvents, failedEvents, overloaded, total int
	for _, rs := range results {
		for _, o := range rs {
			first, found := seen[o.events[0].ID]
			for _, e := range o.events {
				w, ok := seen[e.ID]
				if ok != found || w != first {
					t.Fatalf("request %d is split across batches", tagOf(e))
				}
			}
			switch {
			case o.err == nil:
				if !found || !first.ok {
					t.Fatalf("request %d succeeded without a successful write", tagOf(o.events[0]))
				}
				okEvents += len(o.events)
			case errors.Is(o.err, ErrStore):
				if !found || first.ok {
					t.Fatalf("request %d failed although its batch succeeded", tagOf(o.events[0]))
				}
				failedEvents += len(o.events)
			case errors.Is(o.err, ErrOverloaded):
				if found {
					t.Fatalf("overloaded request %d was written", tagOf(o.events[0]))
				}
				overloaded++
			default:
				t.Fatalf("unexpected result %v", o.err)
			}
			total++
		}
	}
	if total != submitters*requests || okEvents+failedEvents != len(seen) {
		t.Fatalf("accounted %d requests and %d+%d events, want %d requests and %d events",
			total, okEvents, failedEvents, submitters*requests, len(seen))
	}
	if okEvents == 0 || failedEvents == 0 {
		t.Fatalf("ok %d, failed %d events: the run did not exercise both outcomes", okEvents, failedEvents)
	}
	t.Logf("%d batches, %d ok events, %d failed events, %d overloaded requests", batches, okEvents, failedEvents, overloaded)
}

func TestOnBatchReportsTheBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []BatchStats
		write := func(_ context.Context, events []event.Event) (int, error) {
			time.Sleep(3 * time.Millisecond) // fake time: the write takes exactly 3ms
			if events[0].Quantity < 0 {
				return 0, errors.New("boom")
			}
			return len(events) - 1, nil // one duplicate
		}
		in := NewWithHooks(write, cfg(nil), Hooks{OnBatch: func(s BatchStats) { got = append(got, s) }})
		a := submitAsync(t.Context(), in, evs(1, 2))
		b := submitAsync(t.Context(), in, evs(2, 3))
		time.Sleep(20 * time.Millisecond) // the flush timer and the write pass in fake time
		if err := result(t, a); err != nil {
			t.Fatal(err)
		}
		if err := result(t, b); err != nil {
			t.Fatal(err)
		}
		bad := evs(3, 1)
		bad[0].Quantity = -1
		failed := submitAsync(t.Context(), in, bad)
		time.Sleep(20 * time.Millisecond)
		if err := result(t, failed); !errors.Is(err, ErrStore) {
			t.Fatalf("err = %v", err)
		}
		shutdown(t, in)

		want := []BatchStats{
			{Requests: 2, Events: 5, Inserted: 4, Duration: 3 * time.Millisecond},
			{Requests: 1, Events: 1, Inserted: 0, Duration: 3 * time.Millisecond, Failed: true},
		}
		if len(got) != len(want) {
			t.Fatalf("batches %+v, want %+v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("batch %d = %+v, want %+v", i, got[i], want[i])
			}
		}
	})
}

func TestQueueDepthAndCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeStore()
		in := New(f.write, cfg(func(c *Config) { c.QueueSize = 4; c.BatchMaxEvents = 1 }))
		if in.QueueCapacity() != 4 || in.QueueDepth() != 0 {
			t.Fatalf("capacity %d depth %d", in.QueueCapacity(), in.QueueDepth())
		}
		first := submitAsync(t.Context(), in, evs(1, 1))
		held := f.next(t) // the writer holds request 1 in its write
		second := submitAsync(t.Context(), in, evs(2, 1))
		third := submitAsync(t.Context(), in, evs(3, 1))
		synctest.Wait()
		if in.QueueDepth() != 2 {
			t.Errorf("depth = %d, want 2", in.QueueDepth())
		}
		held.reply <- nil
		f.next(t).reply <- nil
		f.next(t).reply <- nil
		for _, ch := range []<-chan error{first, second, third} {
			if err := result(t, ch); err != nil {
				t.Fatal(err)
			}
		}
		shutdown(t, in)
	})
}
