// Package cache is an exact-match response cache in Valkey, scoped per team.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

type Entry struct {
	Body             []byte `json:"body"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
}

type Cache struct {
	rdb redis.Cmdable
	ttl time.Duration
}

func New(rdb redis.Cmdable, ttl time.Duration) *Cache { return &Cache{rdb: rdb, ttl: ttl} }

func key(k string) string { return "tb:cache:" + k }

// Get returns (nil, nil) on a miss.
func (c *Cache) Get(ctx context.Context, k string) (*Entry, error) {
	b, err := c.rdb.Get(ctx, key(k)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var e Entry
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, nil // corrupt entry = miss
	}
	return &e, nil
}

func (c *Cache) Set(ctx context.Context, k string, e Entry) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return c.rdb.Set(ctx, key(k), b, c.ttl).Err()
}
