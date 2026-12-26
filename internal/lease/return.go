package lease

import (
	"context"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/storage"
)

// rest is what somebody has taken out of a budget to give it back.
type rest struct {
	cost    int64
	ends    time.Time
	request algorithm.Request
	answer  algorithm.Answer
	backend storage.Backend
}

// take empties a budget.
func (h *budget) take() rest {
	r := rest{h.left, h.ends, h.request, h.answer, h.backend}
	h.left = 0
	return r
}

// giveBack returns the rest to the backend, unless it is too late. The backend
// has then forgotten the budget too, so a node that was frozen in between
// cannot return it either.
func (r rest) giveBack(ctx context.Context, b *Budgets) {
	if r.cost == 0 {
		return
	}
	done := false
	if time.Now().Before(r.ends) {
		r.request.Cost = r.cost
		done, _ = r.backend.GiveBack(ctx, r.request, r.answer) // an error wastes quota, no more
	}
	if !done {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.wasted += r.cost
	}
}

// Run gives back what is not needed, until ctx ends. Then it gives back all.
func (b *Budgets) Run(ctx context.Context) {
	tick := time.NewTicker(beat)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			b.returns(context.WithoutCancel(ctx), 0)
			return
		case <-tick.C:
			b.returns(ctx, 3*beat)
		}
	}
}

// returns gives back every budget that nobody used for so long, and those that
// end before the next look.
func (b *Budgets) returns(ctx context.Context, idle time.Duration) {
	var all []rest
	b.mu.Lock()
	now := time.Now()
	for c, h := range b.held {
		quiet := now.Sub(h.used) >= idle
		if h.asking == nil && (quiet || now.After(h.ends.Add(-2*beat))) && h.left > 0 {
			all = append(all, h.take())
		}
		if h.asking == nil && h.left == 0 && now.Sub(h.used) >= Time {
			delete(b.held, c)
		}
	}
	b.mu.Unlock()
	for _, r := range all {
		r.giveBack(ctx, b)
	}
}
