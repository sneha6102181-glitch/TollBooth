// Package ledger writes usage records to Postgres asynchronously in batches.
// Enforcement never waits on this path: Valkey counters are authoritative in
// real time; the ledger is the durable record for billing and rebuilds.
package ledger

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/sneha6102181-glitch/tollbooth/gateway/internal/store"
)

type Sink interface {
	InsertUsage(ctx context.Context, recs []store.UsageRecord) error
}

type Writer struct {
	sink    Sink
	ch      chan store.UsageRecord
	dropped prometheus.Counter
	batch   int
	every   time.Duration
	done    chan struct{}
}

func NewWriter(sink Sink, dropped prometheus.Counter) *Writer {
	return &Writer{sink: sink, ch: make(chan store.UsageRecord, 10_000), dropped: dropped,
		batch: 500, every: time.Second, done: make(chan struct{})}
}

// Record never blocks the request path. If the buffer is full the record is
// dropped and counted: an explicit, alertable trade-off instead of latency.
func (w *Writer) Record(r store.UsageRecord) {
	select {
	case w.ch <- r:
	default:
		w.dropped.Inc()
	}
}

// Run flushes every second or every 500 records. When ctx ends it drains the
// buffer and flushes once more (graceful shutdown), then closes Done().
func (w *Writer) Run(ctx context.Context) {
	defer close(w.done)
	t := time.NewTicker(w.every)
	defer t.Stop()
	buf := make([]store.UsageRecord, 0, w.batch)
	flush := func() {
		if len(buf) == 0 {
			return
		}
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := w.sink.InsertUsage(fctx, buf); err != nil {
			slog.Error("ledger flush failed", "records", len(buf), "err", err)
			w.dropped.Add(float64(len(buf)))
		}
		buf = buf[:0]
	}
	for {
		select {
		case r := <-w.ch:
			buf = append(buf, r)
			if len(buf) >= w.batch {
				flush()
			}
		case <-t.C:
			flush()
		case <-ctx.Done():
			for {
				select {
				case r := <-w.ch:
					buf = append(buf, r)
				default:
					flush()
					return
				}
			}
		}
	}
}

func (w *Writer) Done() <-chan struct{} { return w.done }
