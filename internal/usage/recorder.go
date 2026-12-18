package usage

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Recorder writes events to a Store asynchronously, in batches.
//
// The request path only does a non-blocking channel send: a slow database
// must never add latency to LLM calls. If the buffer is full, events are
// dropped and counted rather than blocking.
type Recorder struct {
	store     Store
	logger    *slog.Logger
	batchSize int
	interval  time.Duration

	mu      sync.RWMutex // guards closed and sends on ch
	closed  bool
	ch      chan Event
	done    chan struct{}
	dropped atomic.Int64
}

// RecorderOptions tunes a Recorder. Zero values pick defaults.
type RecorderOptions struct {
	Buffer        int           // channel capacity, default 4096
	BatchSize     int           // max events per write, default 200
	FlushInterval time.Duration // max time an event waits, default 1s
}

// NewRecorder starts a Recorder. Call Close to flush and stop it.
func NewRecorder(store Store, logger *slog.Logger, opts RecorderOptions) *Recorder {
	if opts.Buffer <= 0 {
		opts.Buffer = 4096
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = 200
	}
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = time.Second
	}
	r := &Recorder{
		store:     store,
		logger:    logger,
		batchSize: opts.BatchSize,
		interval:  opts.FlushInterval,
		ch:        make(chan Event, opts.Buffer),
		done:      make(chan struct{}),
	}
	go r.run()
	return r
}

// Record queues an event without blocking.
func (r *Recorder) Record(e Event) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		r.dropped.Add(1)
		return
	}
	select {
	case r.ch <- e:
	default:
		if r.dropped.Add(1)%100 == 1 { // don't flood logs while overloaded
			r.logger.Warn("usage buffer full, dropping events", "dropped_total", r.dropped.Load())
		}
	}
}

// Dropped returns how many events were dropped.
func (r *Recorder) Dropped() int64 { return r.dropped.Load() }

// Close flushes queued events and stops the worker, or gives up when ctx ends.
func (r *Recorder) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.ch)
	}
	r.mu.Unlock()

	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Recorder) run() {
	defer close(r.done)
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	batch := make([]Event, 0, r.batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.store.WriteEvents(ctx, batch); err != nil {
			r.logger.Error("write usage events", "events", len(batch), "error", err)
		}
		batch = batch[:0]
	}

	for {
		select {
		case e, ok := <-r.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, e)
			if len(batch) >= r.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}
