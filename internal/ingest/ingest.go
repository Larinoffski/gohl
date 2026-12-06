// Package ingest is the group commit of POST /v1/events (ADR 0029): a bounded
// queue of requests and a single writer that commits whole requests in batches
// and releases every request of a batch with the batch result.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"metering/internal/event"
)

// Errors of Submit. A store failure is ErrStore wrapping the error of the write.
var (
	// ErrOverloaded: the queue is full; the request was not queued.
	ErrOverloaded = errors.New("ingest queue is full")
	// ErrCommitTimeout: the batch was not committed within Config.CommitWait.
	// The events may still be committed later.
	ErrCommitTimeout = errors.New("commit wait timed out")
	// ErrStore: the batch write failed; nothing of the batch was committed.
	ErrStore = errors.New("batch write failed")
	// ErrShuttingDown: Shutdown has started; the request was not queued.
	ErrShuttingDown = errors.New("ingester is shutting down")
)

// WriteFunc commits a batch of events in one transaction (store.Store.WriteBatch)
// and returns how many of them were actually inserted; the rest were duplicates.
type WriteFunc func(ctx context.Context, events []event.Event) (inserted int, err error)

// BatchStats describes one flushed batch.
type BatchStats struct {
	// Requests and Events are the size of the batch.
	Requests, Events int
	// Inserted is the number of events actually inserted; Events - Inserted were
	// duplicates. Zero when the write failed.
	Inserted int
	// Duration is the time of the write call.
	Duration time.Duration
	// Failed: the write returned an error; nothing of the batch was committed.
	Failed bool
}

// Hooks lets the caller observe the ingester without it knowing how (metrics).
// Every field is optional. Hooks run on the writer goroutine and must not block.
type Hooks struct {
	// OnBatch is called after every flushed batch, before its requests are released.
	OnBatch func(BatchStats)
}

// Config holds the settings of the ingester.
type Config struct {
	// QueueSize is the capacity of the queue, in requests.
	QueueSize int
	// BatchMaxEvents closes a batch when the next request would exceed it.
	// A batch always takes at least one request, whatever its size.
	BatchMaxEvents int
	// FlushInterval closes a batch this long after its first request was queued,
	// unless more requests are already waiting in the queue.
	FlushInterval time.Duration
	// CommitWait bounds how long Submit waits, from queueing to the batch result.
	CommitWait time.Duration
	// WriteTimeout bounds one call of WriteFunc.
	WriteTimeout time.Duration
}

// request is one queued Submit: its events go into one batch as a whole.
type request struct {
	events []event.Event
	queued time.Time
	// done receives the batch result; buffered, so the writer never blocks on a
	// submitter that has stopped waiting.
	done chan error
}

// Ingester queues requests and commits them in batches with one writer goroutine.
type Ingester struct {
	write   WriteFunc
	cfg     Config
	hooks   Hooks
	mu      sync.RWMutex // guards closed and the close of queue against sends
	closed  bool
	queue   chan *request
	stopped chan struct{}
}

// New starts the writer. Shutdown stops it.
func New(write WriteFunc, cfg Config) *Ingester { return NewWithHooks(write, cfg, Hooks{}) }

// NewWithHooks is New with observers.
func NewWithHooks(write WriteFunc, cfg Config, hooks Hooks) *Ingester {
	in := &Ingester{
		write:   write,
		cfg:     cfg,
		hooks:   hooks,
		queue:   make(chan *request, cfg.QueueSize),
		stopped: make(chan struct{}),
	}
	go in.run()
	return in
}

// Submit queues the events as one request and waits for the result of its batch.
// It never blocks on a full queue: it returns ErrOverloaded at once. Otherwise it
// returns nil once the events are committed, or ErrStore, ErrCommitTimeout,
// ErrShuttingDown, or the error of ctx when ctx ends first. After ErrCommitTimeout
// or a context error the events may still be committed (at-least-once, ADR 0029).
func (in *Ingester) Submit(ctx context.Context, events []event.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r := &request{events: events, queued: time.Now(), done: make(chan error, 1)}
	if err := in.enqueue(r); err != nil {
		return err
	}
	wait := time.NewTimer(in.cfg.CommitWait)
	defer wait.Stop()
	select {
	case err := <-r.done:
		return err
	case <-wait.C:
		return ErrCommitTimeout
	case <-ctx.Done():
		return ctx.Err()
	}
}

// QueueDepth is the number of requests waiting in the queue.
func (in *Ingester) QueueDepth() int { return len(in.queue) }

// QueueCapacity is the capacity of the queue, in requests.
func (in *Ingester) QueueCapacity() int { return cap(in.queue) }

func (in *Ingester) enqueue(r *request) error {
	in.mu.RLock()
	defer in.mu.RUnlock()
	if in.closed {
		return ErrShuttingDown
	}
	select {
	case in.queue <- r:
		return nil
	default:
		return ErrOverloaded
	}
}

// Shutdown stops accepting requests (Submit returns ErrShuttingDown), lets the
// writer commit everything already queued, and returns when the writer has
// exited or ctx ends. It may be called more than once.
func (in *Ingester) Shutdown(ctx context.Context) error {
	in.mu.Lock()
	if !in.closed {
		in.closed = true
		close(in.queue)
	}
	in.mu.Unlock()
	select {
	case <-in.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run is the writer: it collects whole requests into a batch until the next one
// would exceed BatchMaxEvents, or the queue is empty and FlushInterval has passed
// since the first one was queued (ADR 0049), writes the batch, and repeats until
// the queue is closed and drained.
func (in *Ingester) run() {
	defer close(in.stopped)
	var next *request // a request that did not fit into the previous batch
	for {
		first := next
		next = nil
		if first == nil {
			r, ok := <-in.queue
			if !ok {
				return
			}
			first = r
		}
		batch, n := []*request{first}, len(first.events)
		timer := time.NewTimer(in.cfg.FlushInterval - time.Since(first.queued))
	collect:
		for n < in.cfg.BatchMaxEvents {
			var r *request
			var ok bool
			// A request already queued is taken without looking at the timer: under
			// backlog the timer is expired at creation, and a select over both ready
			// cases would pick at random and close batches of one or two requests.
			select {
			case r, ok = <-in.queue:
			default:
				select {
				case r, ok = <-in.queue:
				case <-timer.C:
					break collect
				}
			}
			if !ok {
				break collect // shutting down: flush now, then exit
			}
			if n+len(r.events) > in.cfg.BatchMaxEvents {
				next = r
				break collect
			}
			batch, n = append(batch, r), n+len(r.events)
		}
		timer.Stop()
		in.flush(batch, n)
	}
}

// flush writes one batch with its own timeout, independent of the requests'
// contexts, and hands the result to every request of the batch.
func (in *Ingester) flush(batch []*request, n int) {
	events := make([]event.Event, 0, n)
	for _, r := range batch {
		events = append(events, r.events...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), in.cfg.WriteTimeout)
	start := time.Now()
	inserted, err := in.write(ctx, events)
	cancel()
	if in.hooks.OnBatch != nil {
		in.hooks.OnBatch(BatchStats{
			Requests: len(batch), Events: n, Inserted: inserted,
			Duration: time.Since(start), Failed: err != nil,
		})
	}
	if err != nil {
		slog.Error("batch write failed", "requests", len(batch), "events", n, "err", err)
		err = fmt.Errorf("%w: %w", ErrStore, err)
	}
	for _, r := range batch {
		r.done <- err
	}
}
