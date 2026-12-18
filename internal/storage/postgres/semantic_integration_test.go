//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/SadisticGG/switchyard/internal/cache"
)

func unit(v ...float32) []float32 {
	var s float64
	for _, x := range v {
		s += float64(x * x)
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(s))
	}
	return v
}

func TestSemanticCache(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	sc, err := db.SemanticCache(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SemanticCache(ctx, 3); err != nil { // idempotent, like migrations
		t.Fatalf("second setup: %v", err)
	}
	if _, err := db.SemanticCache(ctx, 4); err != nil { // another model can share the table
		t.Fatalf("setup for 4 dimensions: %v", err)
	}
	var indexed bool
	if err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'semantic_cache_hnsw_3')`).Scan(&indexed); err != nil || !indexed {
		t.Fatalf("hnsw index missing: %v", err)
	}

	if e, _, err := sc.Nearest(ctx, "ctx", unit(1, 0, 0)); err != nil || e != nil {
		t.Fatalf("empty table: %v %v", e, err)
	}

	// The body's field order must survive storage (JSONB would sort the keys).
	body := json.RawMessage(`{"id":"x","choices":[],"object":"chat.completion"}`)
	if err := sc.Put(ctx, "ctx", "near", unit(1, 0.1, 0), &cache.Entry{Body: body, Provider: "near", CostMicros: 7}, time.Hour); err != nil {
		t.Fatal(err)
	}
	_ = sc.Put(ctx, "ctx", "far", unit(0, 1, 0), &cache.Entry{Provider: "far", Body: json.RawMessage(`{}`)}, time.Hour)
	_ = sc.Put(ctx, "other", "other", unit(1, 0, 0), &cache.Entry{Provider: "other", Body: json.RawMessage(`{}`)}, time.Hour)

	e, sim, err := sc.Nearest(ctx, "ctx", unit(1, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if e.Provider != "near" || e.CostMicros != 7 || string(e.Body) != string(body) {
		t.Errorf("nearest = %+v body %s", e, e.Body)
	}
	if want := 1 / math.Sqrt(1.01); math.Abs(sim-want) > 1e-4 {
		t.Errorf("similarity = %v, want %v", sim, want)
	}

	if err := sc.Put(ctx, "ctx", "x", unit(1, 0), &cache.Entry{}, time.Hour); err == nil {
		t.Error("wrong dimension must be rejected")
	}

	// Expired entries are invisible, then purged.
	_ = sc.Put(ctx, "short", "x", unit(1, 0, 0), &cache.Entry{Provider: "short", Body: json.RawMessage(`{}`)}, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if e, _, _ := sc.Nearest(ctx, "short", unit(1, 0, 0)); e != nil {
		t.Error("expired entry returned")
	}
	if n, err := sc.Purge(ctx); err != nil || n != 1 {
		t.Errorf("purge = %d, %v", n, err)
	}
}

// fillShared builds a large context and, nearer to the query [1,0,0], 500
// rows of another context: identical vectors or slightly jittered ones.
func fillShared(t *testing.T, db *DB, identical bool) {
	t.Helper()
	other := `('[1,' || random()*0.05 || ',' || random()*0.05 || ']')::vector`
	if identical {
		other = `'[1,0,0]'::vector`
	}
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO semantic_cache (context_key, dims, embedding, prompt, entry, expires_at)
		SELECT 'shared', 3, ('[' || (0.2 + random()) || ',' || (1 + random()) || ',' || random() || ']')::vector,
		       'p', '{"provider":"shared","body":{}}', now() + interval '1 hour'
		FROM generate_series(1, 5000);
		INSERT INTO semantic_cache (context_key, dims, embedding, prompt, entry, expires_at)
		SELECT 'other', 3, `+other+`, 'p', '{"provider":"other","body":{}}', now() + interval '1 hour'
		FROM generate_series(1, 500);
		ANALYZE semantic_cache;`)
	if err != nil {
		t.Fatal(err)
	}
}

// indexedLookup runs only the HNSW query, the way Nearest does before any fallback.
func indexedLookup(t *testing.T, db *DB, sc *SemanticCache) (plan string, found bool) {
	t.Helper()
	ctx := context.Background()
	q := vectorLiteral(unit(1, 0, 0))
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL hnsw.iterative_scan = strict_order`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN "+sc.nearestQuery(), "shared", q)
		if err != nil {
			return err
		}
		var b strings.Builder
		for rows.Next() {
			var line string
			_ = rows.Scan(&line)
			b.WriteString(line + "\n")
		}
		plan = b.String()
		var raw []byte
		var sim float64
		err = tx.QueryRow(ctx, sc.nearestQuery(), "shared", q).Scan(&raw, &sim)
		found = err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return plan, found
}

// A large context whose nearest neighbours overall belong to another context.
// The planner walks the HNSW index, which on its own may give up before it
// reaches this context's rows: after ef_search candidates without the
// iterative scan, and even with it when near-identical foreign vectors form a
// clique in the graph (HNSW construction is randomised, so that varies from
// run to run). Whatever the index does, Nearest must find the entry.
func TestSemanticCacheFilteredSearch(t *testing.T) {
	for _, identical := range []bool{false, true} {
		name := map[bool]string{false: "near duplicates", true: "exact duplicates"}[identical]
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db := openTestDB(t)
			sc, err := db.SemanticCache(ctx, 3)
			if err != nil {
				t.Fatal(err)
			}
			fillShared(t, db, identical)

			plan, found := indexedLookup(t, db, sc)
			if !strings.Contains(plan, "semantic_cache_hnsw_3") {
				t.Fatalf("expected an HNSW index scan, got:\n%s", plan)
			}
			t.Logf("HNSW scan alone found the entry: %v", found)

			e, _, err := sc.Nearest(ctx, "shared", unit(1, 0, 0))
			if err != nil || e == nil || e.Provider != "shared" {
				t.Fatalf("Nearest = %+v, %v", e, err)
			}
		})
	}
}
