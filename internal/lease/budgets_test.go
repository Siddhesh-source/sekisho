package lease

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/resilience"
	"github.com/Siddhesh-source/seki/internal/storage"
	"github.com/Siddhesh-source/seki/internal/testenv"
)

// counted is a Redis that counts how often it is asked.
type counted struct {
	storage.Backend
	mu    sync.Mutex
	asked int
}

func (c *counted) Decide(ctx context.Context, r algorithm.Request) (algorithm.Answer, error) {
	c.mu.Lock()
	c.asked++
	c.mu.Unlock()
	return c.Backend.Decide(ctx, r)
}

func server(t *testing.T) *counted {
	r, err := storage.OpenRedis(t.Context(), storage.RedisOptions{Addrs: []string{testenv.Redis(t).Addr}, Pool: 20, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return &counted{Backend: r}
}

func hot(key string, l algorithm.Limit, cost, demand int64) algorithm.Request {
	return algorithm.Request{Counts: []algorithm.Count{{Key: "seki:{p}:" + key, Limit: l}}, Cost: cost, Demand: demand}
}

func ask(t *testing.T, b storage.Backend, r algorithm.Request) algorithm.Answer {
	t.Helper()
	a, err := b.Decide(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var hour = algorithm.Limit{Kind: algorithm.FixedWindow, Count: 1000, Period: 3600 * 1e6}

// Three nodes give out a window to the last request, and not one more.
func TestNodesShareAWindow(t *testing.T) {
	r := server(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for range 3 {
		b, known := NewBudgets(), resilience.Remember(r)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go b.Run(ctx)
		for range 8 {
			wg.Go(func() {
				for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
					if ask(t, b.For(known), hot("shared", hour, 1, 300)).Allowed {
						mu.Lock()
						allowed++
						mu.Unlock()
					}
				}
			})
		}
	}
	wg.Wait()
	if allowed != 1000 {
		t.Errorf("%d were let through, want 1,000", allowed)
	}
	if r.asked > 1000/5 {
		t.Errorf("the backend was asked %d times", r.asked)
	}
}

// Whoever wakes up after its budget has ended has nothing left of it.
func TestLateNode(t *testing.T) {
	r, b := server(t), NewBudgets()
	first := ask(t, b.For(r), hot("late", hour, 1, 400))
	held := b.held[hot("late", hour, 1, 400).Counts[0]].take()
	if first.Budget == 0 || held.cost != 399 {
		t.Fatalf("got %+v and %d more", first, held.cost)
	}
	b.held[held.request.Counts[0]].left = held.cost
	time.Sleep(Time + 50*time.Millisecond)

	before := r.asked
	if a := ask(t, b.For(r), hot("late", hour, 1, 400)); a.Budget == first.Budget || r.asked == before {
		t.Error("it spent a budget that was over")
	}
	held.request.Cost = held.cost
	if done, err := r.GiveBack(t.Context(), held.request, held.answer); done || err != nil {
		t.Errorf("the backend took back a budget that was over: %v", err)
	}
	if done, _ := b.For(r).GiveBack(t.Context(), hot("late", hour, 1, 400), first); done {
		t.Error("it gave a request back into a later budget")
	}
	if b.Wasted() != 399 {
		t.Errorf("%d are wasted, want 399", b.Wasted())
	}
}

// A budget from the end of a window is not spent in the next one.
func TestWindowEnds(t *testing.T) {
	r := server(t)
	short := algorithm.Limit{Kind: algorithm.FixedWindow, Count: 1_000_000, Period: 500_000}
	for start := time.Now(); time.Since(start) < 5*time.Second; time.Sleep(10 * time.Millisecond) {
		b := NewBudgets()
		first := ask(t, b.For(r), hot("short", short, 1, 100))
		left := time.Duration(first.Limits[0].Reset) * time.Microsecond
		if left > 200*time.Millisecond {
			continue
		}
		time.Sleep(left)
		if ask(t, b.For(r), hot("short", short, 1, 100)).Budget == first.Budget {
			t.Error("the budget of the window before was spent")
		}
		return
	}
	t.Fatal("no window came to its end")
}

// What a quiet node does not need goes to a busy one, long before the window
// is over.
func TestQuietNode(t *testing.T) {
	r, quiet, busy := server(t), NewBudgets(), NewBudgets()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go quiet.Run(ctx)
	ask(t, quiet.For(r), hot("follow", hour, 1, 500))
	start := time.Now()
	for quiet.Held() > 0 {
		time.Sleep(time.Millisecond)
	}
	if d := time.Since(start); d > Time*7/10 {
		t.Errorf("a quiet node kept its budget for %v", d)
	}
	for n := 0; n < 999; time.Sleep(time.Millisecond) {
		if ask(t, busy.For(r), hot("follow", hour, 1, 500)).Allowed {
			n++
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("the busy node got %d of 999", n)
		}
	}
	if quiet.Wasted() != 0 || quiet.Held() != 0 {
		t.Errorf("the quiet node wasted %d and holds %d", quiet.Wasted(), quiet.Held())
	}
}

// Another limit refused, so the request goes back to the budget that paid it.
// A caller with an ID and a cold key do not touch budgets.
func TestGiveBack(t *testing.T) {
	r, b := server(t), NewBudgets()
	q := hot("back", hour, 5, 100)
	a := ask(t, b.For(r), q)
	h := b.held[q.Counts[0]]
	before := h.left
	if done, _ := b.For(r).GiveBack(t.Context(), q, a); !done || h.left != before+5 {
		t.Errorf("%d are left, want %d", h.left, before+5)
	}
	q.Record, q.Asks = "seki:{p}:id", "x"
	cold := hot("cold", hour, 1, resilience.Hot-1)
	if ask(t, b.For(r), q).Budget != 0 || ask(t, b.For(r), cold).Budget != 0 {
		t.Error("a budget paid for a request that the backend has to see")
	}
}

// A key that gets more than its limit costs few calls, and still gets all that
// its limit allows.
func TestTokensCollect(t *testing.T) {
	r, b := server(t), NewBudgets()
	refills := algorithm.Limit{Kind: algorithm.TokenBucket, Count: 1000, Period: 1e6, Burst: 100}
	var allowed, all atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for range 8 {
		wg.Go(func() {
			for ; time.Since(start) < time.Second; time.Sleep(time.Millisecond) {
				a := ask(t, b.For(r), hot("collect", refills, 1, 3000))
				all.Add(1)
				if a.Allowed {
					allowed.Add(1)
				} else if d := a.Limits[0]; d.Retry < 1 || d.Retry > d.Reset {
					t.Errorf("a refusal says %+v", d)
				}
			}
		})
	}
	wg.Wait()
	if may := 100 + 1000*time.Since(start).Seconds(); float64(allowed.Load()) < .85*may || float64(allowed.Load()) > may {
		t.Errorf("%d of %.0f were let through", allowed.Load(), may)
	}
	if int64(r.asked)*5 > all.Load() {
		t.Errorf("%d calls for %d decisions", r.asked, all.Load())
	}
}
