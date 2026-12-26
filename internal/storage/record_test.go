package storage_test

import (
	"testing"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/storage"
	"github.com/Siddhesh-source/seki/internal/testenv"
)

// A part of a decision can be given back, but only while its record lives.
func TestShortRecord(t *testing.T) {
	t.Parallel()
	r, err := storage.OpenRedis(t.Context(), storage.RedisOptions{Addrs: []string{testenv.Redis(t).Addr}, Pool: 4, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	p, _ := strict(t)
	for name, b := range map[string]storage.Backend{"redis": r, "postgres": p} {
		take := func(cost int64, record string, keep time.Duration) (algorithm.Request, algorithm.Answer) {
			q := algorithm.Request{Counts: []algorithm.Count{{Key: "k", Limit: full(algorithm.FixedWindow, 100)}}, Cost: cost, Keep: keep}
			if record != "" {
				q.Record, q.Asks = record, "budget"
			}
			a, err := b.Decide(t.Context(), q)
			if err != nil {
				t.Fatal(name, err)
			}
			return q, a
		}
		back := func(q algorithm.Request, a algorithm.Answer, cost int64) bool {
			q.Cost = cost
			done, err := b.GiveBack(t.Context(), q, a)
			if err != nil {
				t.Fatal(name, err)
			}
			return done
		}
		q, a := take(50, "one", time.Minute)
		if !back(q, a, 20) || back(q, a, 20) {
			t.Errorf("%s: a part is given back once", name)
		}
		if _, a := take(1, "", 0); a.Limits[0].Remaining != 69 {
			t.Errorf("%s: %d are left, want 69", name, a.Limits[0].Remaining)
		}
		q, a = take(10, "two", 50*time.Millisecond)
		time.Sleep(100 * time.Millisecond) // the clock of the backend has to pass the end
		if back(q, a, 10) {
			t.Errorf("%s: given back after its record", name)
		}
		if _, a := take(1, "", 0); a.Limits[0].Remaining != 58 {
			t.Errorf("%s: %d are left, want 58", name, a.Limits[0].Remaining)
		}
	}
}
