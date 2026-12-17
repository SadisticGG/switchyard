// Package redisbatch sends Redis commands from many goroutines in shared
// pipelines. A caller queues a command and waits for its own result; a worker
// takes whatever has queued up meanwhile and sends it in one round trip.
//
// The batching is natural, not timed: a lone command goes out at once, as a
// pipeline of one, so nothing waits for a batch to fill. Under load, commands
// arrive while a pipeline is in flight and the next one carries all of them,
// which turns per-command write and read system calls into per-batch ones.
package redisbatch

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrClosed is returned by Do after Close.
var ErrClosed = errors.New("redisbatch: closed")

// Doer runs one command, possibly in a pipeline shared with other callers.
// build queues the command on p and returns it; the command's own error
// (redis.Nil included) is returned once it has run.
type Doer interface {
	Do(ctx context.Context, build func(p redis.Pipeliner) redis.Cmder) error
}

// Options tune a Batcher. Zero values pick the defaults.
type Options struct {
	// Workers is how many pipelines may be in flight at once. Default 4.
	Workers int
	// MaxBatch caps the commands in one pipeline. Default 128.
	MaxBatch int
	// Timeout bounds one pipeline's round trip. Default 5s.
	Timeout time.Duration
}

type op struct {
	ctx   context.Context
	build func(redis.Pipeliner) redis.Cmder
	cmd   redis.Cmder
	done  chan error
}

// Batcher implements Doer on a go-redis client.
type Batcher struct {
	client  redis.UniversalClient
	opts    Options
	queue   chan *op
	mu      sync.RWMutex // guards closed against sends on a closed queue
	closed  bool
	wg      sync.WaitGroup
	batches atomic.Int64
	cmds    atomic.Int64
}

// New starts the workers. Close stops them.
func New(client redis.UniversalClient, opts Options) *Batcher {
	if opts.Workers <= 0 {
		opts.Workers = 4
	}
	if opts.MaxBatch <= 0 {
		opts.MaxBatch = 128
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Second
	}
	b := &Batcher{client: client, opts: opts, queue: make(chan *op, opts.MaxBatch*opts.Workers)}
	b.wg.Add(opts.Workers)
	for range opts.Workers {
		go b.work()
	}
	return b
}

// Do implements Doer.
func (b *Batcher) Do(ctx context.Context, build func(redis.Pipeliner) redis.Cmder) error {
	o := &op{ctx: ctx, build: build, done: make(chan error, 1)}
	b.mu.RLock()
	if b.closed {
		b.mu.RUnlock()
		return ErrClosed
	}
	select {
	case b.queue <- o:
		b.mu.RUnlock()
	case <-ctx.Done():
		b.mu.RUnlock()
		return ctx.Err()
	}
	select {
	case err := <-o.done:
		return err
	case <-ctx.Done():
		return ctx.Err() // the worker still runs it; done is buffered
	}
}

// Close lets queued commands finish and stops the workers.
func (b *Batcher) Close() {
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		close(b.queue)
	}
	b.mu.Unlock()
	b.wg.Wait()
}

// Stats reports pipelines sent and commands in them, for the average batch size.
func (b *Batcher) Stats() (batches, commands int64) { return b.batches.Load(), b.cmds.Load() }

func (b *Batcher) work() {
	defer b.wg.Done()
	batch := make([]*op, 0, b.opts.MaxBatch)
	for first := range b.queue {
		batch = append(batch[:0], first)
	fill:
		for len(batch) < b.opts.MaxBatch {
			select {
			case o, ok := <-b.queue:
				if !ok {
					break fill
				}
				batch = append(batch, o)
			default:
				break fill
			}
		}
		b.run(batch)
	}
}

func (b *Batcher) run(batch []*op) {
	pipe := b.client.Pipeline()
	queued := 0
	for _, o := range batch {
		if err := o.ctx.Err(); err != nil {
			o.done <- err // the caller gave up before it was sent
			continue
		}
		o.cmd = o.build(pipe)
		queued++
	}
	if queued == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.opts.Timeout)
	_, err := pipe.Exec(ctx)
	cancel()
	b.batches.Add(1)
	b.cmds.Add(int64(queued))
	for _, o := range batch {
		if o.cmd == nil {
			continue
		}
		if cerr := o.cmd.Err(); cerr != nil || err == nil {
			o.done <- cerr
		} else {
			o.done <- err // the pipeline failed before this command ran
		}
	}
}

// Direct is a Doer that sends each command on its own, without batching.
type Direct struct{ Client redis.UniversalClient }

// Do implements Doer.
func (d Direct) Do(ctx context.Context, build func(redis.Pipeliner) redis.Cmder) error {
	pipe := d.Client.Pipeline()
	cmd := build(pipe)
	if _, err := pipe.Exec(ctx); err != nil && cmd.Err() == nil {
		return err
	}
	return cmd.Err()
}
