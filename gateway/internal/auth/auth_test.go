package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/store"
)

type fakeLookup struct {
	keys  map[[32]byte]string
	calls int
	err   error
}

func (f *fakeLookup) KeyTeam(_ context.Context, h []byte) (string, error) {
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	var k [32]byte
	copy(k[:], h)
	if t, ok := f.keys[k]; ok {
		return t, nil
	}
	return "", store.ErrNotFound
}

func TestTeamCachesHitsAndMisses(t *testing.T) {
	f := &fakeLookup{keys: map[[32]byte]string{HashKey("good"): "search"}}
	a := New(f, time.Minute)
	now := time.Unix(1000, 0)
	a.now = func() time.Time { return now }

	for range 3 {
		if team, err := a.Team(context.Background(), "good"); err != nil || team != "search" {
			t.Fatalf("got %q %v", team, err)
		}
	}
	for range 3 {
		if _, err := a.Team(context.Background(), "bad"); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("want ErrInvalidKey, got %v", err)
		}
	}
	if f.calls != 2 {
		t.Fatalf("want 2 DB lookups (one per key), got %d", f.calls)
	}
	now = now.Add(2 * time.Minute) // both entries expire
	_, _ = a.Team(context.Background(), "good")
	if f.calls != 3 {
		t.Fatalf("expired entry should re-query, calls=%d", f.calls)
	}
}

func TestStoreErrorIsNotCachedAndNotInvalidKey(t *testing.T) {
	f := &fakeLookup{err: errors.New("db down")}
	a := New(f, time.Minute)
	_, err := a.Team(context.Background(), "good")
	if err == nil || errors.Is(err, ErrInvalidKey) {
		t.Fatalf("want infrastructure error, got %v", err)
	}
	f.err = nil
	f.keys = map[[32]byte]string{HashKey("good"): "search"}
	if team, err := a.Team(context.Background(), "good"); err != nil || team != "search" {
		t.Fatalf("after recovery got %q %v", team, err)
	}
}

func TestBearerKey(t *testing.T) {
	for hdr, want := range map[string]string{"Bearer abc": "abc", "Bearer  abc ": "abc", "": "", "Basic abc": "", "Bearer ": ""} {
		r := httptest.NewRequest("POST", "/", nil)
		if hdr != "" {
			r.Header.Set("Authorization", hdr)
		}
		got, err := BearerKey(r)
		if got != want || (want == "" && err == nil) {
			t.Errorf("%q: got %q, %v", hdr, got, err)
		}
	}
}
