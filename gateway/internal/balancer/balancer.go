// Package balancer dispatches requests to the replicas of a model pool.
//
// Why not just the Kubernetes Service? kube-proxy picks a backend at random, and
// llama.cpp accepts every request, queueing what its slots can't take. During a
// scale-out, requests already queued on the old replica stay there while the new
// replicas idle (measured: ADR-0003). So the gateway keeps the queue itself: each
// replica gets at most `slots` requests from this gateway, always the least-loaded
// replica first, and everything else waits here in FIFO order for the first slot
// that frees up, on any replica, including one that just became ready.
//
// One Pool per model pool. Endpoints come from a Source (EndpointSlices in the
// cluster, a static list in tests). With N gateway replicas a model replica sees up to
// N x slots requests: bounded, and balanced, but not exact.
package balancer

import (
	"context"
	"sort"
	"sync"
)

type endpoint struct {
	addr     string
	inflight int
	gone     bool // removed from the pool; kept until its in-flight requests finish
}

type waiter struct{ ch chan *endpoint }

// Pool is safe for concurrent use.
type Pool struct {
	Name  string
	slots int

	mu      sync.Mutex
	eps     map[string]*endpoint
	waiters []*waiter
	ready   int  // endpoints not gone
	synced  bool // SetEndpoints called at least once

	// OnChange, if set, is called (outside the lock) after endpoints or the queue change.
	OnChange func(ready, queued int)
}

// New returns a pool allowing `slots` concurrent requests per endpoint (llama.cpp
// LLAMA_ARG_PARALLEL).
func New(name string, slots int) *Pool {
	if slots < 1 {
		slots = 1
	}
	return &Pool{Name: name, slots: slots, eps: map[string]*endpoint{}}
}

// SetEndpoints replaces the set of ready endpoints ("ip:port").
func (p *Pool) SetEndpoints(addrs []string) {
	p.mu.Lock()
	want := make(map[string]bool, len(addrs))
	for _, a := range addrs {
		want[a] = true
		if ep, ok := p.eps[a]; ok {
			ep.gone = false
		} else {
			p.eps[a] = &endpoint{addr: a}
		}
	}
	for a, ep := range p.eps {
		if !want[a] {
			ep.gone = true
			if ep.inflight == 0 {
				delete(p.eps, a)
			}
		}
	}
	p.ready = len(want)
	p.synced = true
	p.dispatch()
	ready, queued := p.ready, len(p.waiters)
	p.mu.Unlock()
	p.changed(ready, queued)
}

// Synced reports whether endpoints were ever set. Until then callers should not use
// the pool (e.g. discovery failed at startup) and fall back to the Service.
func (p *Pool) Synced() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.synced
}

// Acquire returns an endpoint with a free slot, waiting (FIFO) until one is free, the
// pool gets endpoints (scale from zero) or ctx ends. release must be called exactly
// once when the request to that endpoint is finished.
func (p *Pool) Acquire(ctx context.Context) (addr string, release func(), err error) {
	p.mu.Lock()
	if len(p.waiters) == 0 { // nobody is ahead of us
		if ep := p.pickFree(); ep != nil {
			ep.inflight++
			p.mu.Unlock()
			return ep.addr, p.releaser(ep), nil
		}
	}
	w := &waiter{ch: make(chan *endpoint, 1)}
	p.waiters = append(p.waiters, w)
	ready, queued := p.ready, len(p.waiters)
	p.mu.Unlock()
	p.changed(ready, queued)

	select {
	case ep := <-w.ch:
		return ep.addr, p.releaser(ep), nil
	case <-ctx.Done():
		p.mu.Lock()
		removed := false
		for i, x := range p.waiters {
			if x == w {
				p.waiters = append(p.waiters[:i], p.waiters[i+1:]...)
				removed = true
				break
			}
		}
		ready, queued := p.ready, len(p.waiters)
		p.mu.Unlock()
		if !removed { // a slot was handed to us just as we gave up: give it back
			p.releaser(<-w.ch)()
		}
		p.changed(ready, queued)
		return "", nil, ctx.Err()
	}
}

// Stats returns ready endpoints, queued requests and in-flight requests per endpoint.
func (p *Pool) Stats() (ready, queued int, inflight map[string]int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	inflight = make(map[string]int, len(p.eps))
	for a, ep := range p.eps {
		inflight[a] = ep.inflight
	}
	return p.ready, len(p.waiters), inflight
}

func (p *Pool) releaser(ep *endpoint) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			ep.inflight--
			if ep.gone && ep.inflight == 0 {
				delete(p.eps, ep.addr)
			}
			p.dispatch()
			ready, queued := p.ready, len(p.waiters)
			p.mu.Unlock()
			p.changed(ready, queued)
		})
	}
}

// pickFree returns the least-loaded endpoint with a free slot (ties: address order, so
// behaviour is deterministic), or nil. Caller holds mu.
func (p *Pool) pickFree() *endpoint {
	var best *endpoint
	for _, ep := range p.eps {
		if ep.gone || ep.inflight >= p.slots {
			continue
		}
		if best == nil || ep.inflight < best.inflight || (ep.inflight == best.inflight && ep.addr < best.addr) {
			best = ep
		}
	}
	return best
}

// dispatch hands free slots to waiters, oldest first. Caller holds mu.
func (p *Pool) dispatch() {
	for len(p.waiters) > 0 {
		ep := p.pickFree()
		if ep == nil {
			return
		}
		ep.inflight++
		w := p.waiters[0]
		p.waiters = p.waiters[1:]
		w.ch <- ep // buffered: never blocks
	}
}

func (p *Pool) changed(ready, queued int) {
	if p.OnChange != nil {
		p.OnChange(ready, queued)
	}
}

// Addrs returns the current ready endpoints, sorted (for logs and tests).
func (p *Pool) Addrs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for a, ep := range p.eps {
		if !ep.gone {
			out = append(out, a)
		}
	}
	sort.Strings(out)
	return out
}
