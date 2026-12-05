// Package teams keeps an in-memory copy of team limits, refreshed from Postgres,
// so budget/limit changes apply without a restart and without a DB hit per request.
package teams

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/store"
)

type Source interface {
	Teams(ctx context.Context) ([]store.Team, error)
}

type Registry struct {
	src       Source
	onRefresh func([]store.Team)
	mu        sync.RWMutex
	teams     map[string]store.Team
}

func NewRegistry(src Source, onRefresh func([]store.Team)) *Registry {
	return &Registry{src: src, onRefresh: onRefresh, teams: map[string]store.Team{}}
}

func (r *Registry) Get(id string) (store.Team, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.teams[id]
	return t, ok
}

func (r *Registry) Refresh(ctx context.Context) error {
	ts, err := r.src.Teams(ctx)
	if err != nil {
		return err
	}
	m := make(map[string]store.Team, len(ts))
	for _, t := range ts {
		m[t.ID] = t
	}
	r.mu.Lock()
	r.teams = m
	r.mu.Unlock()
	if r.onRefresh != nil {
		r.onRefresh(ts)
	}
	return nil
}

// Run refreshes periodically. On failure it keeps serving the last good copy.
func (r *Registry) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := r.Refresh(ctx); err != nil {
				slog.Warn("team refresh failed; keeping last known limits", "err", err)
			}
		}
	}
}
