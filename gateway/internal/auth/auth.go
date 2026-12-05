// Package auth maps API keys to teams.
package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/store"
)

var (
	ErrMissingKey = errors.New("missing API key: send 'Authorization: Bearer <key>'")
	ErrInvalidKey = errors.New("invalid or revoked API key")
)

type Lookup interface {
	KeyTeam(ctx context.Context, keyHash []byte) (string, error)
}

// Authenticator caches key->team lookups so the hot path doesn't hit Postgres.
// Trade-off: a revoked key keeps working for up to ttl. Unknown keys are cached
// briefly too (negTTL) so a client hammering with a bad key can't hammer the DB.
type Authenticator struct {
	lookup     Lookup
	ttl        time.Duration
	negTTL     time.Duration
	maxEntries int
	now        func() time.Time

	mu    sync.RWMutex
	cache map[[32]byte]entry
}

type entry struct {
	team string
	exp  time.Time
}

func New(l Lookup, ttl time.Duration) *Authenticator {
	return &Authenticator{lookup: l, ttl: ttl, negTTL: 10 * time.Second, maxEntries: 10_000,
		now: time.Now, cache: map[[32]byte]entry{}}
}

func HashKey(key string) [32]byte { return sha256.Sum256([]byte(key)) }

// BearerKey extracts the key from "Authorization: Bearer <key>".
func BearerKey(r *http.Request) (string, error) {
	h := r.Header.Get("Authorization")
	k, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || strings.TrimSpace(k) == "" {
		return "", ErrMissingKey
	}
	return strings.TrimSpace(k), nil
}

// Team returns the team owning key. Store errors (DB down) are returned as-is
// and never cached, so the caller can answer 503 rather than 401.
func (a *Authenticator) Team(ctx context.Context, key string) (string, error) {
	h := HashKey(key)
	now := a.now()
	a.mu.RLock()
	e, ok := a.cache[h]
	a.mu.RUnlock()
	if ok && now.Before(e.exp) {
		if e.team == "" {
			return "", ErrInvalidKey
		}
		return e.team, nil
	}
	team, err := a.lookup.KeyTeam(ctx, h[:])
	switch {
	case errors.Is(err, store.ErrNotFound):
		a.put(h, entry{exp: now.Add(a.negTTL)})
		return "", ErrInvalidKey
	case err != nil:
		return "", err
	}
	a.put(h, entry{team: team, exp: now.Add(a.ttl)})
	return team, nil
}

func (a *Authenticator) put(h [32]byte, e entry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.cache) >= a.maxEntries { // crude bound; cache refills from DB
		a.cache = map[[32]byte]entry{}
	}
	a.cache[h] = e
}
