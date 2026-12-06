package meter

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestInitTeamCreatesZeroedRejectionSeries(t *testing.T) {
	m := New(prometheus.NewRegistry())
	m.InitTeam("marketing")
	if n := testutil.CollectAndCount(m.Rejections); n != len(TeamRejectionReasons) {
		t.Fatalf("want %d series, got %d", len(TeamRejectionReasons), n)
	}
	if v := testutil.ToFloat64(m.Rejections.WithLabelValues("marketing", "budget_exceeded")); v != 0 {
		t.Fatalf("series must start at 0 so increase() sees the first refusal, got %v", v)
	}
}
