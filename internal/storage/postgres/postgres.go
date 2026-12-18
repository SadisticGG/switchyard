// Package postgres implements keys.Store and usage.Store on PostgreSQL.
package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/SadisticGG/switchyard/internal/keys"
	"github.com/SadisticGG/switchyard/internal/usage"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// migrationLock serialises schema changes across instances starting together.
const migrationLock = 0x5377_6974_6368 // "Switch"

// DB is a PostgreSQL-backed store.
type DB struct {
	pool *pgxpool.Pool
}

// Open connects, verifies the connection and applies pending migrations.
func Open(ctx context.Context, dsn string) (*DB, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}
	db := &DB{pool: pool}
	if err := db.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return db, nil
}

// Close closes the connection pool.
func (db *DB) Close() { db.pool.Close() }

// Ping checks connectivity.
func (db *DB) Ping(ctx context.Context) error { return db.pool.Ping(ctx) }

// migrate applies embedded migrations in order. Migration files are named
// NNN_description.sql. An advisory lock makes concurrent startups safe.
func (db *DB) migrate(ctx context.Context) error {
	files, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLock); err != nil {
		return fmt.Errorf("migrate: lock: %w", err)
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	for _, f := range files {
		name := strings.TrimPrefix(f, "migrations/")
		num, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(num)
		if err != nil {
			return fmt.Errorf("migrate: bad file name %q", name)
		}

		var applied bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, version).Scan(&applied); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
		if applied {
			continue
		}
		sql, err := migrationFS.ReadFile(f)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			return fmt.Errorf("migrate %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	return tx.Commit(ctx)
}

const keyColumns = `id, name, key_prefix, key_hash, allowed_models, monthly_budget_micros, rpm_limit, created_at, revoked_at`

func scanKey(row pgx.Row) (*keys.Key, error) {
	var (
		k        keys.Key
		budget   *int64
		rpmLimit *int32
	)
	err := row.Scan(&k.ID, &k.Name, &k.Prefix, &k.Hash, &k.AllowedModels, &budget, &rpmLimit, &k.CreatedAt, &k.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, keys.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	k.MonthlyBudgetMicros = budget
	if rpmLimit != nil {
		v := int(*rpmLimit)
		k.RPMLimit = &v
	}
	return &k, nil
}

// CreateKey implements keys.Store.
func (db *DB) CreateKey(ctx context.Context, k *keys.Key) error {
	allowed := k.AllowedModels
	if allowed == nil {
		allowed = []string{}
	}
	_, err := db.pool.Exec(ctx, `
		INSERT INTO api_keys (id, name, key_prefix, key_hash, allowed_models, monthly_budget_micros, rpm_limit, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		k.ID, k.Name, k.Prefix, k.Hash, allowed, k.MonthlyBudgetMicros, k.RPMLimit, k.CreatedAt)
	if err != nil {
		return fmt.Errorf("create key: %w", err)
	}
	return nil
}

// ListKeys implements keys.Store.
func (db *DB) ListKeys(ctx context.Context) ([]keys.Key, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+keyColumns+` FROM api_keys ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list keys: %w", err)
	}
	defer rows.Close()

	var out []keys.Key
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, fmt.Errorf("list keys: %w", err)
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

// GetKey implements keys.Store.
func (db *DB) GetKey(ctx context.Context, id string) (*keys.Key, error) {
	return scanKey(db.pool.QueryRow(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE id = $1`, id))
}

// KeyByHash implements keys.Store.
func (db *DB) KeyByHash(ctx context.Context, hash []byte) (*keys.Key, error) {
	return scanKey(db.pool.QueryRow(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE key_hash = $1`, hash))
}

// RevokeKey implements keys.Store. Revoking twice keeps the first time.
func (db *DB) RevokeKey(ctx context.Context, id string, at time.Time) error {
	tag, err := db.pool.Exec(ctx, `UPDATE api_keys SET revoked_at = COALESCE(revoked_at, $2) WHERE id = $1`, id, at)
	if err != nil {
		return fmt.Errorf("revoke key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return keys.ErrNotFound
	}
	return nil
}

// text makes s storable. PostgreSQL refuses NUL and invalid UTF-8, and COPY is
// all or nothing: one bad string would lose every event in the batch.
func text(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}

// WriteEvents implements usage.Store using COPY, the fastest bulk insert path.
func (db *DB) WriteEvents(ctx context.Context, events []usage.Event) error {
	if len(events) == 0 {
		return nil
	}
	_, err := db.pool.CopyFrom(ctx,
		pgx.Identifier{"usage_events"},
		[]string{"key_id", "request_id", "model", "provider", "upstream_model", "status",
			"prompt_tokens", "completion_tokens", "cost_micros", "latency_ms", "streamed", "created_at",
			"cache", "saved_micros"},
		pgx.CopyFromSlice(len(events), func(i int) ([]any, error) {
			e := events[i]
			var keyID *string
			if e.KeyID != "" {
				keyID = &e.KeyID
			}
			return []any{keyID, text(e.RequestID), text(e.Model), text(e.Provider), text(e.UpstreamModel), int32(e.Status),
				int32(e.PromptTokens), int32(e.CompletionTokens), e.CostMicros, int32(e.Latency.Milliseconds()),
				e.Streamed, e.CreatedAt, e.Cache, e.SavedMicros}, nil
		}),
	)
	if err != nil {
		return fmt.Errorf("write usage events: %w", err)
	}
	return nil
}

// Summary implements usage.Store.
func (db *DB) Summary(ctx context.Context, keyID string, since time.Time) (usage.Summary, error) {
	var s usage.Summary
	err := db.pool.QueryRow(ctx, `
		SELECT count(*),
		       COALESCE(sum(prompt_tokens), 0),
		       COALESCE(sum(completion_tokens), 0),
		       COALESCE(sum(cost_micros), 0),
		       count(*) FILTER (WHERE cache <> ''),
		       COALESCE(sum(saved_micros), 0)
		FROM usage_events
		WHERE key_id = $1 AND created_at >= $2`, keyID, since,
	).Scan(&s.Requests, &s.PromptTokens, &s.CompletionTokens, &s.CostMicros, &s.CacheHits, &s.SavedMicros)
	if err != nil {
		return usage.Summary{}, fmt.Errorf("usage summary: %w", err)
	}
	return s, nil
}
