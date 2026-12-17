package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/SadisticGG/switchyard/internal/usage"
)

// totalsColumns aggregates usage_events into usage.Totals, in scan order.
// Latency percentiles skip cache hits; see usage.Totals.
const totalsColumns = `
	count(*),
	count(*) FILTER (WHERE status >= 400),
	count(*) FILTER (WHERE cache <> ''),
	COALESCE(sum(prompt_tokens), 0),
	COALESCE(sum(completion_tokens), 0),
	COALESCE(sum(cost_micros), 0),
	COALESCE(sum(saved_micros), 0),
	COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE cache = ''), 0),
	COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE cache = ''), 0)`

func totalsDest(t *usage.Totals) []any {
	return []any{&t.Requests, &t.Errors, &t.CacheHits, &t.PromptTokens, &t.CompletionTokens,
		&t.CostMicros, &t.SavedMicros, &t.LatencyP50Ms, &t.LatencyP95Ms}
}

// filter builds the WHERE clause for q. Values always travel as parameters.
type filter struct {
	conds []string
	args  []any
}

func (f *filter) add(cond string, arg any) {
	f.args = append(f.args, arg)
	f.conds = append(f.conds, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(f.args))))
}

func newFilter(q usage.Query) *filter {
	f := &filter{}
	f.add("created_at >= ?", q.Since)
	f.add("created_at < ?", q.Until)
	if q.KeyID != "" {
		f.add("key_id = ?", q.KeyID)
	}
	if q.Model != "" {
		f.add("model = ?", q.Model)
	}
	if q.Provider != "" {
		f.add("provider = ?", q.Provider)
	}
	if q.OnlyErrors {
		f.conds = append(f.conds, "status >= 400")
	}
	switch q.Cache {
	case usage.CacheHit:
		f.conds = append(f.conds, "cache <> ''")
	case usage.CacheMiss:
		f.conds = append(f.conds, "cache = ''")
	}
	return f
}

func (f *filter) where() string { return "WHERE " + strings.Join(f.conds, " AND ") }

// Total implements usage.Reporter.
func (db *DB) Total(ctx context.Context, q usage.Query) (usage.Totals, error) {
	if err := q.Validate(); err != nil {
		return usage.Totals{}, err
	}
	f := newFilter(q)
	var t usage.Totals
	if err := db.pool.QueryRow(ctx, "SELECT "+totalsColumns+" FROM usage_events "+f.where(), f.args...).Scan(totalsDest(&t)...); err != nil {
		return usage.Totals{}, fmt.Errorf("usage total: %w", err)
	}
	return t, nil
}

// Series implements usage.Reporter. Buckets with no events are filled in
// here rather than with generate_series, which keeps the query simple.
func (db *DB) Series(ctx context.Context, q usage.Query, step time.Duration) ([]usage.Bucket, error) {
	if err := errors.Join(q.Validate(), q.ValidateStep(step)); err != nil {
		return nil, err
	}
	f := newFilter(q)
	f.args = append(f.args, step, q.Since)
	n := len(f.args)
	rows, err := db.pool.Query(ctx, fmt.Sprintf(`
		SELECT date_bin($%d::interval, created_at, $%d::timestamptz) AS bucket, %s
		FROM usage_events %s
		GROUP BY bucket`, n-1, n, totalsColumns, f.where()), f.args...)
	if err != nil {
		return nil, fmt.Errorf("usage series: %w", err)
	}
	found := map[int64]usage.Totals{}
	for rows.Next() {
		var start time.Time
		var t usage.Totals
		if err := rows.Scan(append([]any{&start}, totalsDest(&t)...)...); err != nil {
			rows.Close()
			return nil, fmt.Errorf("usage series: %w", err)
		}
		found[start.UnixMicro()] = t
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("usage series: %w", err)
	}

	count := int((q.Until.Sub(q.Since) + step - 1) / step)
	out := make([]usage.Bucket, count)
	for i := range out {
		start := q.Since.Add(time.Duration(i) * step).UTC()
		out[i] = usage.Bucket{Start: start, Totals: found[start.UnixMicro()]}
	}
	return out, nil
}

var dimensionColumn = map[usage.Dimension]string{
	usage.ByKey:      "COALESCE(key_id, '')",
	usage.ByModel:    "model",
	usage.ByProvider: "provider",
}

// Breakdown implements usage.Reporter.
func (db *DB) Breakdown(ctx context.Context, q usage.Query, by usage.Dimension) ([]usage.Group, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	col, ok := dimensionColumn[by]
	if !ok {
		return nil, errors.Join(usage.ErrBadQuery, errors.New("by must be key, model or provider"))
	}
	f := newFilter(q)
	rows, err := db.pool.Query(ctx, fmt.Sprintf(`
		SELECT %[1]s AS k, %[2]s
		FROM usage_events %[3]s
		GROUP BY k
		ORDER BY sum(cost_micros) DESC, count(*) DESC, k`, col, totalsColumns, f.where()), f.args...)
	if err != nil {
		return nil, fmt.Errorf("usage breakdown: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (usage.Group, error) {
		var g usage.Group
		err := row.Scan(append([]any{&g.Key}, totalsDest(&g.Totals)...)...)
		return g, err
	})
}

// Events implements usage.Reporter. Paging by ID keeps every page an index
// range scan on the primary key, however deep the client pages.
func (db *DB) Events(ctx context.Context, q usage.Query, before int64, limit int) ([]usage.Record, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	f := newFilter(q)
	if before > 0 {
		f.add("id < ?", before)
	}
	f.args = append(f.args, min(max(limit, 1), usage.MaxEvents))
	rows, err := db.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, COALESCE(key_id, ''), request_id, model, provider, upstream_model, status,
		       prompt_tokens, completion_tokens, cost_micros, latency_ms, streamed, created_at,
		       cache, saved_micros
		FROM usage_events %s
		ORDER BY id DESC
		LIMIT $%d`, f.where(), len(f.args)), f.args...)
	if err != nil {
		return nil, fmt.Errorf("usage events: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (usage.Record, error) {
		var r usage.Record
		var latencyMS int32
		err := row.Scan(&r.ID, &r.KeyID, &r.RequestID, &r.Model, &r.Provider, &r.UpstreamModel, &r.Status,
			&r.PromptTokens, &r.CompletionTokens, &r.CostMicros, &latencyMS, &r.Streamed, &r.CreatedAt,
			&r.Cache, &r.SavedMicros)
		r.Latency = time.Duration(latencyMS) * time.Millisecond
		r.CreatedAt = r.CreatedAt.UTC()
		return r, err
	})
}
