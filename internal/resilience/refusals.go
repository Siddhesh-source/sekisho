package resilience

import (
	"context"
	"sync"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/storage"
)

const (
	longest  = time.Second // a refusal is remembered; a refund may come before it ends
	refusals = 10_000      // remembered at most
)

// Refusals remembers who was just refused, so that a caller who goes on asking
// does not reach the backend each time. It never allows anything.
type Refusals struct {
	storage.Backend
	mu    sync.Mutex
	known map[algorithm.Count]refusal
}

type refusal struct {
	cost int64 // this much did not fit, so more does not either
	at   time.Time
	ends time.Time
	said algorithm.Decision
}

// Remember puts a memory before a backend.
func Remember(b storage.Backend) *Refusals {
	return &Refusals{Backend: b, known: map[algorithm.Count]refusal{}}
}

// Decide implements storage.Backend.
func (b *Refusals) Decide(ctx context.Context, r algorithm.Request) (algorithm.Answer, error) {
	// The ID of a caller may already have an answer, and that one counts.
	if r.Record == "" || r.Own {
		if a, ok := b.recall(r); ok {
			return a, nil
		}
	}
	// The wait counts from before the question: it may end too early here, never
	// too late.
	sent := time.Now()
	a, err := b.Backend.Decide(ctx, r)
	if err == nil && !a.Allowed && !a.Repeated {
		b.keep(r, a, sent)
	}
	return a, err
}

func (b *Refusals) recall(r algorithm.Request) (algorithm.Answer, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	a := algorithm.Answer{Limits: make([]algorithm.Decision, len(r.Counts))}
	found := false
	for i, c := range r.Counts {
		k, ok := b.known[c]
		if !ok || r.Cost < k.cost || !now.Before(k.ends) {
			a.Limits[i].Unasked = true
			continue
		}
		found = true
		passed := now.Sub(k.at).Microseconds()
		a.Limits[i] = algorithm.Decision{Remaining: k.said.Remaining, Retry: max(1, k.said.Retry-passed),
			Reset: max(1, k.said.Reset-passed), At: k.said.At + passed}
	}
	return a, found
}

func (b *Refusals) keep(r algorithm.Request, a algorithm.Answer, sent time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, l := range a.Limits {
		if l.Allowed {
			continue
		}
		if len(b.known) >= refusals {
			b.forget()
		}
		b.known[r.Counts[i]] = refusal{r.Cost, sent, sent.Add(min(longest, time.Duration(l.Retry)*time.Microsecond)), l}
	}
}

// forget makes room. Whoever is forgotten only costs one more question.
func (b *Refusals) forget() {
	now, looked := time.Now(), 0
	for c, k := range b.known { // starts at a random place
		if looked++; looked == 1 || !now.Before(k.ends) {
			delete(b.known, c)
		}
		if looked == 20 {
			return
		}
	}
}
