package balancer

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"
	"time"
)

func acquire(t *testing.T, p *Pool) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	a, rel, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return a, rel
}

func TestLeastLoadedAndSlotCap(t *testing.T) {
	p := New("chat", 2)
	p.SetEndpoints([]string{"a:1", "b:1"})
	got := map[string]int{}
	var rels []func()
	for i := 0; i < 4; i++ {
		a, rel := acquire(t, p)
		got[a]++
		rels = append(rels, rel)
	}
	if got["a:1"] != 2 || got["b:1"] != 2 {
		t.Fatalf("want 2 per endpoint, got %v", got)
	}
	// both full: the next request must wait
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := p.Acquire(ctx); err == nil {
		t.Fatal("acquired a slot beyond the cap")
	}
	if _, q, _ := p.Stats(); q != 0 {
		t.Fatalf("timed-out waiter still queued: %d", q)
	}
	for _, r := range rels {
		r()
	}
}

// The scale-out case: requests queued while one replica was busy go to the new
// replica as soon as it appears, oldest first.
func TestQueuedRequestsMoveToNewEndpointInOrder(t *testing.T) {
	p := New("chat", 1)
	p.SetEndpoints([]string{"old:1"})
	_, relOld := acquire(t, p)

	type res struct {
		i    int
		addr string
	}
	out := make(chan res, 3)
	for i := 0; i < 3; i++ {
		go func(i int) {
			a, rel, err := p.Acquire(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			out <- res{i, a}
			if a == "new1:1" || a == "new2:1" {
				time.Sleep(10 * time.Millisecond) // hold the slot briefly
			}
			rel()
		}(i)
		time.Sleep(20 * time.Millisecond) // queue in a known order
	}
	if _, q, _ := p.Stats(); q != 3 {
		t.Fatalf("want 3 queued, got %d", q)
	}
	p.SetEndpoints([]string{"old:1", "new1:1", "new2:1"}) // two replicas become ready
	first, second := <-out, <-out
	if first.i == 2 || second.i == 2 {
		t.Fatalf("queue order broken: %v %v went first", first, second)
	}
	for _, r := range []res{first, second} {
		if r.addr == "old:1" {
			t.Fatalf("queued request went to the busy old replica: %v", r)
		}
	}
	relOld()
	<-out
}

func TestScaleFromZeroWaitsForEndpoints(t *testing.T) {
	p := New("batch", 1)
	done := make(chan string)
	go func() {
		a, rel, err := p.Acquire(context.Background())
		if err != nil {
			t.Error(err)
		}
		rel()
		done <- a
	}()
	time.Sleep(30 * time.Millisecond)
	if _, q, _ := p.Stats(); q != 1 {
		t.Fatalf("request should wait for a replica, queued=%d", q)
	}
	p.SetEndpoints([]string{"10.0.0.9:8080"})
	select {
	case a := <-done:
		if a != "10.0.0.9:8080" {
			t.Fatalf("got %q", a)
		}
	case <-time.After(time.Second):
		t.Fatal("not dispatched when the endpoint appeared")
	}
}

func TestRemovedEndpointIsNotPickedAndDrains(t *testing.T) {
	p := New("chat", 2)
	p.SetEndpoints([]string{"a:1", "b:1"})
	a, rel := acquire(t, p) // a:1 (address order on ties)
	p.SetEndpoints([]string{"b:1"})
	for i := 0; i < 2; i++ {
		if x, r := acquire(t, p); x != "b:1" {
			t.Fatalf("picked removed endpoint %s", x)
		} else {
			defer r()
		}
	}
	if _, _, inf := p.Stats(); inf[a] != 1 {
		t.Fatalf("removed endpoint should be kept until its request ends: %v", inf)
	}
	rel()
	if _, _, inf := p.Stats(); len(inf) != 1 {
		t.Fatalf("drained endpoint not dropped: %v", inf)
	}
}

func TestReleaseIsIdempotentAndConcurrentUseIsSafe(t *testing.T) {
	p := New("chat", 3)
	p.SetEndpoints([]string{"a:1", "b:1", "c:1"})
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, rel, err := p.Acquire(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			rel()
			rel() // second call must be a no-op
		}()
	}
	wg.Wait()
	_, q, inf := p.Stats()
	for a, n := range inf {
		if n != 0 {
			t.Fatalf("%s left with %d in flight", a, n)
		}
	}
	if q != 0 {
		t.Fatalf("%d left queued", q)
	}
}

func TestReadyAddrsFromEndpointSlices(t *testing.T) {
	raw := `{"items":[{"ports":[{"name":"http","port":8080}],"endpoints":[
	  {"addresses":["10.244.0.5"],"conditions":{"ready":true}},
	  {"addresses":["10.244.0.6"],"conditions":{"ready":false}},
	  {"addresses":["10.244.0.7"],"conditions":{}}]}]}`
	var l sliceList
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		t.Fatal(err)
	}
	got := ReadyAddrs(l, "http")
	want := []string{"10.244.0.5:8080", "10.244.0.7:8080"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
