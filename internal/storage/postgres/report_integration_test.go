//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/keys"
	"github.com/SadisticGG/switchyard/internal/usage/usagetest"
)

// The same contract the in-memory store passes: the admin UI must not see
// different numbers depending on the storage backend.
func TestReporter(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	for _, id := range []string{"key_a", "key_b"} {
		if err := db.CreateKey(ctx, &keys.Key{ID: id, Name: id, Prefix: "p", Hash: keys.Hash(id), CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.WriteEvents(ctx, usagetest.Fixture("key_a", "key_b")); err != nil {
		t.Fatal(err)
	}
	usagetest.Run(t, db, "key_a", "key_b")
}
