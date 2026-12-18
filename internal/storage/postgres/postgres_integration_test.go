//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/SadisticGG/switchyard/internal/keys"
	"github.com/SadisticGG/switchyard/internal/usage"
)

// Run with: go test -tags=integration ./...  (requires Docker)
func openTestDB(t *testing.T) *DB {
	t.Helper()
	ctx := context.Background()
	// The pgvector image is PostgreSQL 17 plus the vector extension.
	ctr, err := tcpostgres.Run(ctx, "pgvector/pgvector:pg17",
		tcpostgres.WithDatabase("switchyard"),
		tcpostgres.WithUsername("test"),
		tcpostgres.WithPassword("test"),
		tcpostgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	// Migrations must be idempotent: a second instance starting up is a no-op.
	again, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	again.Close()
	return db
}

func TestKeyStore(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	budget, rpm := int64(5_000_000), 60
	created := time.Now().UTC().Truncate(time.Microsecond)
	k := &keys.Key{
		ID: "key_1", Name: "ci", Prefix: "sy-abcdefg", Hash: keys.Hash("secret"),
		AllowedModels: []string{"fast"}, MonthlyBudgetMicros: &budget, RPMLimit: &rpm, CreatedAt: created,
	}
	if err := db.CreateKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateKey(ctx, &keys.Key{ID: "key_2", Name: "open", Prefix: "sy-x", Hash: keys.Hash("other"), CreatedAt: created.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}

	got, err := db.KeyByHash(ctx, keys.Hash("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "key_1" || *got.MonthlyBudgetMicros != budget || *got.RPMLimit != rpm ||
		len(got.AllowedModels) != 1 || !got.CreatedAt.Equal(created) || !got.Active() {
		t.Errorf("KeyByHash = %+v", got)
	}

	open, _ := db.GetKey(ctx, "key_2")
	if open.MonthlyBudgetMicros != nil || open.RPMLimit != nil || len(open.AllowedModels) != 0 {
		t.Errorf("optional fields should be empty: %+v", open)
	}
	if _, err := db.GetKey(ctx, "missing"); !errors.Is(err, keys.ErrNotFound) {
		t.Errorf("GetKey(missing) = %v", err)
	}

	if err := db.RevokeKey(ctx, "key_1", created); err != nil {
		t.Fatal(err)
	}
	if err := db.RevokeKey(ctx, "missing", created); !errors.Is(err, keys.ErrNotFound) {
		t.Errorf("RevokeKey(missing) = %v", err)
	}
	list, err := db.ListKeys(ctx)
	if err != nil || len(list) != 2 || list[0].ID != "key_1" || list[0].Active() {
		t.Errorf("ListKeys = %+v, %v", list, err)
	}
}

func TestUsageStore(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	_ = db.CreateKey(ctx, &keys.Key{ID: "key_1", Name: "a", Prefix: "p", Hash: keys.Hash("a"), CreatedAt: time.Now()})

	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ev := func(key string, at time.Time, cost int64) usage.Event {
		return usage.Event{KeyID: key, RequestID: "r", Model: "m", Provider: "p", UpstreamModel: "u",
			Status: 200, PromptTokens: 2, CompletionTokens: 3, CostMicros: cost, Latency: 10 * time.Millisecond, CreatedAt: at}
	}
	err := db.WriteEvents(ctx, []usage.Event{
		ev("key_1", since, 100),
		ev("key_1", since.Add(time.Hour), 200),
		ev("key_1", since.Add(-time.Second), 999), // previous month
		ev("", since, 999),                        // auth disabled: NULL key
		{KeyID: "key_1", RequestID: "r", Model: "m", Provider: "p", UpstreamModel: "u", Status: 200,
			PromptTokens: 2, CompletionTokens: 3, Cache: "semantic", SavedMicros: 150, CreatedAt: since},
	})
	if err != nil {
		t.Fatal(err)
	}

	sum, err := db.Summary(ctx, "key_1", since)
	if err != nil {
		t.Fatal(err)
	}
	if sum != (usage.Summary{Requests: 3, PromptTokens: 6, CompletionTokens: 9, CostMicros: 300, CacheHits: 1, SavedMicros: 150}) {
		t.Errorf("summary = %+v", sum)
	}
	if empty, _ := db.Summary(ctx, "nobody", since); empty != (usage.Summary{}) {
		t.Errorf("empty summary = %+v", empty)
	}
}

// One unstorable string must not lose the rest of the batch.
func TestWriteEventsWithInvalidText(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	events := []usage.Event{
		{RequestID: "ok", Model: "m", Status: 200, CostMicros: 5, CreatedAt: now},
		{RequestID: "\xff", Model: "a\x00b", Status: 404, CreatedAt: now},
	}
	if err := db.WriteEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
}
