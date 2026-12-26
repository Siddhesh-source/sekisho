package node_test

import (
	"strings"
	"testing"

	"github.com/Siddhesh-source/seki/internal/testenv"
)

// A hot key costs few calls, its window gives out exactly its limit, and a node
// that stops leaves nothing behind.
func TestLeasedPolicy(t *testing.T) {
	s := prepare(t, testenv.Redis(t).Addr)
	s.write("shop.json", []byte(`{"namespace":"shop","policies":[{"id":"all","match":{"tenant":"*"},
		"algorithm":{"type":"fixed_window","limit":3000,"calendar":"month","zone":"UTC"},
		"profile":"leased","accounting":"compensated","on_failure":{"mode":"closed"}}]}`))
	token := s.one()
	q := question{Descriptors: map[string]string{"tenant": "hot"}}
	allowed := 0
	first := s.start()
	over := overGRPC(t, first, nil)
	ask := func(n int) {
		t.Helper()
		for range n {
			d, err := over.decide(t.Context(), token, q)
			if err != nil || d.Error != "" || d.Degraded {
				t.Fatalf("got %+v %v", d, err)
			}
			if d.Allowed {
				allowed++
			}
		}
	}
	ask(1500)
	m := metrics(t, first)
	if !strings.Contains(m, `seki_hot_requests_total{namespace="shop",policy="all"}`) || !strings.Contains(m, `seki_leases{kind="budget"}`) {
		t.Error("the metrics do not show a hot key and its budget")
	}
	if err := first.Stop(); err != nil {
		t.Fatal(err)
	}
	second := s.running()
	over = overGRPC(t, second, nil)
	ask(1600)
	if allowed != 3000 {
		t.Errorf("%d were let through, want 3,000", allowed)
	}
	m = metrics(t, second)
	if !strings.Contains(m, `seki_lease_wasted_tokens_total{kind="budget"} 0`) {
		t.Error("quota was wasted")
	}
	for line := range strings.Lines(m) {
		if n, ok := strings.CutPrefix(line, `seki_backend_seconds_count{backend="redis",operation="decide"} `); ok && len(strings.TrimSpace(n)) > 2 {
			t.Errorf("the backend was asked %s times", strings.TrimSpace(n))
		}
	}
}
