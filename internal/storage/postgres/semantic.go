package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/SadisticGG/switchyard/internal/cache"
)

// maxIndexedDims is pgvector's limit for HNSW indexes on the vector type.
const maxIndexedDims = 2000

// SemanticCache implements cache.SemanticStore with pgvector.
type SemanticCache struct {
	db      *DB
	dims    int
	indexed bool
}

// SemanticCache prepares the pgvector table for vectors of the given
// dimension and returns a store on it.
//
// This is not a regular migration on purpose: it needs the pgvector extension,
// and a gateway that doesn't use the semantic cache should run on any PostgreSQL.
//
// The column is an untyped vector so that changing embedding models (and
// dimensions) needs no schema change. Each dimension gets its own partial HNSW
// index over a cast expression, which queries must repeat verbatim to use it.
func (db *DB) SemanticCache(ctx context.Context, dims int) (*SemanticCache, error) {
	if dims <= 0 {
		return nil, errors.New("semantic cache: dimensions must be positive")
	}
	s := &SemanticCache{db: db, dims: dims, indexed: dims <= maxIndexedDims}
	stmts := []string{
		`CREATE EXTENSION IF NOT EXISTS vector`,
		`CREATE TABLE IF NOT EXISTS semantic_cache (
			id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			context_key TEXT        NOT NULL,
			dims        INTEGER     NOT NULL,
			embedding   vector      NOT NULL,
			prompt      TEXT        NOT NULL,
			entry       JSON        NOT NULL, -- JSON, not JSONB: JSONB would reorder the body's keys
			created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
			expires_at  TIMESTAMPTZ NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS semantic_cache_context_idx ON semantic_cache (context_key, expires_at)`,
		`CREATE INDEX IF NOT EXISTS semantic_cache_expires_idx ON semantic_cache (expires_at)`,
	}
	if s.indexed {
		stmts = append(stmts, fmt.Sprintf(
			`CREATE INDEX IF NOT EXISTS semantic_cache_hnsw_%[1]d ON semantic_cache
			 USING hnsw ((embedding::vector(%[1]d)) vector_cosine_ops) WHERE dims = %[1]d`, dims))
	}

	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLock); err != nil {
			return err
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("semantic cache setup (is pgvector installed?): %w", err)
	}
	return s, nil
}

// nearestQuery finds the closest live entry of a context ($1) to a vector ($2).
//
// Two plans are possible. With many small contexts the planner reads the
// context's rows through the btree and sorts them: a handful of distance
// computations. With one large context (many users behind one system prompt)
// it walks the HNSW index in distance order and filters by context and expiry.
// A plain HNSW scan only looks at ef_search candidates, so if the nearest ones
// all belong to other contexts it finds nothing; the iterative scan enabled in
// Nearest keeps walking the graph until the filter is satisfied.
func (s *SemanticCache) nearestQuery() string { return s.query("") }

// exactQuery is the same search with the HNSW index ruled out: "+ 0" makes the
// sort key an expression the index does not cover, so the context's rows are
// read through the btree and every distance is computed.
func (s *SemanticCache) exactQuery() string { return s.query(" + 0") }

func (s *SemanticCache) query(orderSuffix string) string {
	return fmt.Sprintf(`
		SELECT entry, 1 - (embedding::vector(%[1]d) <=> $2::vector(%[1]d))
		FROM semantic_cache
		WHERE context_key = $1 AND dims = %[1]d AND expires_at > now()
		ORDER BY (embedding::vector(%[1]d) <=> $2::vector(%[1]d))%[2]s
		LIMIT 1`, s.dims, orderSuffix)
}

// Nearest implements cache.SemanticStore.
func (s *SemanticCache) Nearest(ctx context.Context, contextKey string, vec []float32) (*cache.Entry, float64, error) {
	var (
		raw []byte
		sim float64
	)
	lit := vectorLiteral(vec)

	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		if !s.indexed {
			return tx.QueryRow(ctx, s.nearestQuery(), contextKey, lit).Scan(&raw, &sim)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL hnsw.iterative_scan = strict_order`); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, s.nearestQuery(), contextKey, lit).Scan(&raw, &sim)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// Identical vectors link mostly to each other in the HNSW graph. Many
		// copies of one prompt in other contexts can form a clique around the
		// query that even an iterative scan never leaves, and the lookup comes
		// back empty although this context has entries. That is rare, and an
		// exact scan of the context settles it.
		return tx.QueryRow(ctx, s.exactQuery(), contextKey, lit).Scan(&raw, &sim)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("semantic cache lookup: %w", err)
	}
	var e cache.Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, 0, fmt.Errorf("semantic cache lookup: %w", err)
	}
	return &e, sim, nil
}

// Put implements cache.SemanticStore.
func (s *SemanticCache) Put(ctx context.Context, contextKey, prompt string, vec []float32, e *cache.Entry, ttl time.Duration) error {
	if len(vec) != s.dims {
		return fmt.Errorf("semantic cache: vector has %d dimensions, want %d", len(vec), s.dims)
	}
	entry, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.db.pool.Exec(ctx, `
		INSERT INTO semantic_cache (context_key, dims, embedding, prompt, entry, expires_at)
		VALUES ($1, $2, $3::vector, $4, $5, now() + $6::interval)`,
		contextKey, s.dims, vectorLiteral(vec), prompt, string(entry), ttl.String())
	if err != nil {
		return fmt.Errorf("semantic cache write: %w", err)
	}
	return nil
}

// Purge deletes expired entries and returns how many were removed.
func (s *SemanticCache) Purge(ctx context.Context) (int64, error) {
	tag, err := s.db.pool.Exec(ctx, `DELETE FROM semantic_cache WHERE expires_at <= now()`)
	if err != nil {
		return 0, fmt.Errorf("semantic cache purge: %w", err)
	}
	return tag.RowsAffected(), nil
}

// vectorLiteral formats v in pgvector's text format, "[1,2,3]".
// It avoids a dependency on pgvector-go for one type.
func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 10)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}
