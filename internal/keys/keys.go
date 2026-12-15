// Package keys manages virtual API keys issued by the gateway.
//
// Clients never see provider keys. They get a gateway key ("sy-..."), and only
// its SHA-256 hash is stored, so a database leak does not leak usable keys.
package keys

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"time"
)

// SecretPrefix starts every key, which makes leaked keys easy to grep for.
const SecretPrefix = "sy-"

// ErrNotFound is returned when a key does not exist.
var ErrNotFound = errors.New("key not found")

// Key is a virtual API key. The secret itself is never stored.
type Key struct {
	ID     string
	Name   string
	Prefix string // first characters of the secret, safe to display
	Hash   []byte // SHA-256 of the secret

	// AllowedModels lists model names the key may use; empty means all.
	AllowedModels []string
	// MonthlyBudgetMicros caps spend per calendar month (UTC) in micro-USD; nil means unlimited.
	MonthlyBudgetMicros *int64
	// RPMLimit caps requests per minute; nil means unlimited.
	RPMLimit *int

	CreatedAt time.Time
	RevokedAt *time.Time
}

// Active reports whether the key may be used.
func (k *Key) Active() bool { return k.RevokedAt == nil }

// Allows reports whether the key may use the given model name.
func (k *Key) Allows(model string) bool {
	return len(k.AllowedModels) == 0 || slices.Contains(k.AllowedModels, model)
}

// Store persists keys.
type Store interface {
	CreateKey(ctx context.Context, k *Key) error
	ListKeys(ctx context.Context) ([]Key, error)
	GetKey(ctx context.Context, id string) (*Key, error)
	KeyByHash(ctx context.Context, hash []byte) (*Key, error)
	RevokeKey(ctx context.Context, id string, at time.Time) error
}

// Generate returns a new random secret and its hash.
func Generate() (secret string, hash []byte, err error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	secret = SecretPrefix + base64.RawURLEncoding.EncodeToString(b)
	return secret, Hash(secret), nil
}

// Hash returns the SHA-256 of a secret. A fast hash is fine here: secrets are
// 192 random bits, so there is nothing to brute-force, unlike passwords.
func Hash(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// DisplayPrefix returns the part of a secret that is safe to show in UIs.
func DisplayPrefix(secret string) string {
	const n = 10
	if len(secret) < n {
		return secret
	}
	return secret[:n]
}

// NewID returns a random key ID.
func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "key_" + hex.EncodeToString(b)
}
