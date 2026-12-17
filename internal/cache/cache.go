package cache

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/embed"
)

// Kinds of cache, used in headers, metrics and usage records.
const (
	KindExact    = "exact"
	KindSemantic = "semantic"
)

// Lookup results for metrics.
const (
	ResultHit   = "hit"
	ResultMiss  = "miss"
	ResultError = "error"
)

// Write results for metrics.
const (
	WriteOK      = "ok"
	WriteError   = "error"
	WriteDropped = "dropped"
)

// Observer receives cache events; *telemetry.Metrics implements it.
type Observer interface {
	ObserveCacheLookup(kind, result string)
	ObserveCacheWrite(kind, result string)
	ObserveSemanticSimilarity(similarity float64)
	ObserveEmbedding(d time.Duration, err error)
}

// Mode is what a request lets the cache do, from its Cache-Control header.
type Mode int

const (
	// ModeReadWrite serves hits and stores misses (the default).
	ModeReadWrite Mode = iota
	// ModeWriteOnly ("no-cache") always goes upstream but refreshes the cache.
	ModeWriteOnly
	// ModeOff ("no-store") neither reads nor writes.
	ModeOff
)

// ParseMode reads a request's Cache-Control header.
func ParseMode(cacheControl string) Mode {
	mode := ModeReadWrite
	for d := range strings.SplitSeq(strings.ToLower(cacheControl), ",") {
		switch strings.TrimSpace(d) {
		case "no-store":
			return ModeOff
		case "no-cache":
			mode = ModeWriteOnly
		}
	}
	return mode
}

// Options configures a Cache. Either store may be nil to disable that kind.
type Options struct {
	Exact    ExactStore
	ExactTTL time.Duration

	Semantic    SemanticStore
	Embedder    embed.Embedder
	Threshold   float64
	SemanticTTL time.Duration

	Observer Observer
	Logger   *slog.Logger
	// MaxPendingWrites bounds background writes; extra ones are dropped. Default 256.
	MaxPendingWrites int
}

// Cache looks up and stores completions. A nil *Cache never hits and stores
// nothing, so callers need no nil checks.
type Cache struct {
	o       Options
	pending chan struct{}
	wg      sync.WaitGroup
}

var tracer = otel.Tracer("github.com/SadisticGG/switchyard/internal/cache")

// New returns a Cache, or nil if neither store is configured.
func New(o Options) *Cache {
	if o.Exact == nil && (o.Semantic == nil || o.Embedder == nil) {
		return nil
	}
	if o.Semantic == nil || o.Embedder == nil {
		o.Semantic, o.Embedder = nil, nil
	}
	if o.MaxPendingWrites <= 0 {
		o.MaxPendingWrites = 256
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Cache{o: o, pending: make(chan struct{}, o.MaxPendingWrites)}
}

// Lookup is the state of one request's cache lookup. Hit is set on a hit;
// on a miss the Lookup is passed back to Store with the fresh answer.
type Lookup struct {
	key    Key
	vec    []float32
	mode   Mode
	stream bool

	Hit        *Entry
	Kind       string  // KindExact or KindSemantic on a hit
	Similarity float64 // semantic hits only
}

// Lookup searches the cache for req within scope. It returns nil when the
// request bypasses the cache. Cache failures are logged and count as misses:
// the cache must never make a request fail.
func (c *Cache) Lookup(ctx context.Context, scope string, req *api.ChatRequest, mode Mode) *Lookup {
	if c == nil || mode == ModeOff {
		return nil
	}
	key, err := KeyFor(scope, req)
	if err != nil {
		c.o.Logger.WarnContext(ctx, "cache key", "error", err)
		return nil
	}
	l := &Lookup{key: key, mode: mode, stream: req.Stream}
	if mode == ModeWriteOnly {
		return l
	}

	ctx, span := tracer.Start(ctx, "cache lookup")
	defer span.End()

	if c.o.Exact != nil {
		e, err := c.o.Exact.Get(ctx, key.Exact)
		switch {
		case err != nil:
			c.fail(ctx, span, KindExact, err)
		case e != nil && c.usable(e, l):
			c.observeLookup(KindExact, ResultHit)
			l.Hit, l.Kind = e, KindExact
			span.SetAttributes(attribute.String("switchyard.cache.result", "exact_hit"))
			return l
		default:
			c.observeLookup(KindExact, ResultMiss)
		}
	}

	if c.o.Semantic != nil && key.Context != "" {
		vec, err := c.embed(ctx, key.Prompt)
		if err != nil {
			c.fail(ctx, span, KindSemantic, err)
			return l
		}
		l.vec = vec
		e, sim, err := c.o.Semantic.Nearest(ctx, key.Context, vec)
		if err != nil {
			c.fail(ctx, span, KindSemantic, err)
			return l
		}
		if e != nil {
			span.SetAttributes(attribute.Float64("switchyard.cache.similarity", sim))
			if c.o.Observer != nil {
				c.o.Observer.ObserveSemanticSimilarity(sim)
			}
		}
		if e != nil && sim >= c.o.Threshold && c.usable(e, l) {
			c.observeLookup(KindSemantic, ResultHit)
			l.Hit, l.Kind, l.Similarity = e, KindSemantic, sim
			span.SetAttributes(attribute.String("switchyard.cache.result", "semantic_hit"))
			return l
		}
		c.observeLookup(KindSemantic, ResultMiss)
	}
	span.SetAttributes(attribute.String("switchyard.cache.result", "miss"))
	return l
}

// usable rejects entries a streaming request cannot be served from.
func (c *Cache) usable(e *Entry, l *Lookup) bool {
	return !l.stream || e.Replayable()
}

// Store saves a fresh answer for a missed lookup in the background.
// It never blocks the response: when too many writes are pending, it drops this one.
func (c *Cache) Store(ctx context.Context, l *Lookup, e *Entry) {
	if c == nil || l == nil || l.Hit != nil || l.mode == ModeOff {
		return
	}
	select {
	case c.pending <- struct{}{}:
	default:
		c.observeWrite(KindExact, WriteDropped)
		return
	}
	c.wg.Add(1)
	go func() {
		defer func() { <-c.pending; c.wg.Done() }()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		c.write(ctx, l, e)
	}()
}

func (c *Cache) write(ctx context.Context, l *Lookup, e *Entry) {
	if c.o.Exact != nil {
		if err := c.o.Exact.Set(ctx, l.key.Exact, e, c.o.ExactTTL); err != nil {
			c.o.Logger.WarnContext(ctx, "cache write", "kind", KindExact, "error", err)
			c.observeWrite(KindExact, WriteError)
		} else {
			c.observeWrite(KindExact, WriteOK)
		}
	}
	if c.o.Semantic == nil || l.key.Context == "" {
		return
	}
	vec := l.vec
	if vec == nil { // write-only lookups skip embedding on the way in
		var err error
		if vec, err = c.embed(ctx, l.key.Prompt); err != nil {
			c.o.Logger.WarnContext(ctx, "cache write", "kind", KindSemantic, "error", err)
			c.observeWrite(KindSemantic, WriteError)
			return
		}
	}
	if err := c.o.Semantic.Put(ctx, l.key.Context, l.key.Prompt, vec, e, c.o.SemanticTTL); err != nil {
		c.o.Logger.WarnContext(ctx, "cache write", "kind", KindSemantic, "error", err)
		c.observeWrite(KindSemantic, WriteError)
		return
	}
	c.observeWrite(KindSemantic, WriteOK)
}

// Close waits for background writes to finish or ctx to end.
func (c *Cache) Close(ctx context.Context) error {
	if c == nil {
		return nil
	}
	done := make(chan struct{})
	go func() { c.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Cache) embed(ctx context.Context, text string) ([]float32, error) {
	ctx, span := tracer.Start(ctx, "embed")
	defer span.End()
	start := time.Now()
	vec, err := c.o.Embedder.Embed(ctx, text)
	if c.o.Observer != nil {
		c.o.Observer.ObserveEmbedding(time.Since(start), err)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return vec, err
}

func (c *Cache) fail(ctx context.Context, span trace.Span, kind string, err error) {
	c.o.Logger.WarnContext(ctx, "cache lookup failed, treating as miss", "kind", kind, "error", err)
	span.RecordError(err)
	c.observeLookup(kind, ResultError)
}

func (c *Cache) observeLookup(kind, result string) {
	if c.o.Observer != nil {
		c.o.Observer.ObserveCacheLookup(kind, result)
	}
}

func (c *Cache) observeWrite(kind, result string) {
	if c.o.Observer != nil {
		c.o.Observer.ObserveCacheWrite(kind, result)
	}
}
