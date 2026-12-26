package lease

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/policy"
	"github.com/Siddhesh-source/seki/internal/resilience"
	"github.com/Siddhesh-source/seki/internal/storage"
)

// For offers the leased profile on top of a backend.
func (b *Budgets) For(backend storage.Backend) storage.Backend { return leased{backend, b} }

type leased struct {
	storage.Backend
	budgets *Budgets
}

func (leased) Profile() policy.Profile { return policy.Leased }

// Decide implements storage.Backend. Only a hot key gets a budget. A caller
// that may repeat its request is counted at the backend, which remembers it for
// all nodes.
func (l leased) Decide(ctx context.Context, r algorithm.Request) (algorithm.Answer, error) {
	if len(r.Counts) != 1 || r.Demand < resilience.Hot || r.Record != "" && !r.Own {
		return l.Backend.Decide(ctx, r)
	}
	b, c := l.budgets, r.Counts[0]
	for {
		b.mu.Lock()
		h := b.held[c]
		if h == nil {
			if len(b.held) >= most {
				b.mu.Unlock()
				return l.Backend.Decide(ctx, r)
			}
			h = &budget{}
			b.held[c] = h
		}
		now := time.Now()
		h.used = now
		if h.left >= r.Cost && now.Before(h.ends) {
			h.left -= r.Cost
			a := h.spent(now)
			b.mu.Unlock()
			return a, nil
		}
		if r.Cost >= h.least && now.Before(h.until) {
			a := h.refused(now)
			b.mu.Unlock()
			return a, nil
		}
		q := h.asking
		if q == nil {
			q = &question{done: make(chan struct{})}
			h.asking = q
			old := h.take()
			b.mu.Unlock()
			// Others wait for this one too, so it does not end with its caller.
			go b.ask(context.WithoutCancel(ctx), l.Backend, r, h, q, old)
		} else {
			b.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return algorithm.Answer{}, ctx.Err()
		case <-q.done:
		}
		if q.err != nil || q.cost > 0 && r.Cost >= q.cost {
			return q.answer, q.err
		}
	}
}

// spent is the answer to a request that the budget has paid.
func (h *budget) spent(now time.Time) algorithm.Answer {
	d := h.answer.Limits[0]
	passed := now.Sub(h.sent).Microseconds()
	d.Remaining += h.left
	d.Reset = max(1, d.Reset-passed)
	d.At += passed
	return algorithm.Answer{Allowed: true, Limits: []algorithm.Decision{d}, Budget: h.number}
}

// refused is the answer while tokens collect.
func (h *budget) refused(now time.Time) algorithm.Answer {
	d := h.no.Limits[0]
	d.Allowed = false
	passed := now.Sub(h.asked).Microseconds()
	d.Retry = max(h.until.Sub(now).Microseconds(), d.Retry-passed, 1)
	d.Reset = max(d.Retry, d.Reset-passed)
	d.At += passed
	return algorithm.Answer{Limits: []algorithm.Decision{d}}
}

// ask gets a new budget, as large as what this node needs until it ends. If
// that does not fit, it asks for half of what is there, so that other nodes
// find something too, and last for this one request.
func (b *Budgets) ask(ctx context.Context, backend storage.Backend, r algorithm.Request, h *budget, q *question, old rest) {
	old.giveBack(ctx, b)
	c := r.Counts[0]
	want := r.Cost
	if need := r.Demand; need <= algorithm.MaxCount/r.Cost {
		want = max(r.Cost, min(need*r.Cost, c.Limit.Capacity()/2))
	}
	full := want
	partition := c.Key[:strings.Index(c.Key, "}")+1]
	grant := algorithm.Request{Counts: r.Counts, Asks: "budget", Own: true, Keep: Time, Known: r.Known}
	var a algorithm.Answer
	var err error
	var sent time.Time
	for try := range 3 {
		grant.Cost, grant.Record = want, partition+":b:"+rand.Text()
		sent = time.Now()
		a, err = backend.Decide(ctx, grant)
		if err != nil || a.Allowed || want == r.Cost {
			break
		}
		if half := a.Limits[0].Remaining / 2; try == 0 && half < want {
			want = max(r.Cost, half)
		} else {
			want = r.Cost
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h.asking = nil
	defer close(q.done)
	if q.err = err; err != nil {
		return
	}
	if q.answer = a; !a.Allowed {
		q.cost = want
		h.collect(a, want, sent)
		return
	}
	b.number++
	h.number, h.left, h.sent, h.request, h.answer, h.backend = b.number, want, sent, grant, a, backend
	last := Time
	if c.Limit.Kind == algorithm.FixedWindow { // what is left ends with its window
		last = min(last, time.Duration(a.Limits[0].Reset)*time.Microsecond)
	}
	h.ends = sent.Add(last - margin)
	if c.Limit.Kind != algorithm.FixedWindow && want < full && want < r.Demand*r.Cost/int64(time.Second/pause) {
		h.collect(a, 1, sent) // nearly used up, and this will not last long
	}
}

// collect lets tokens collect before the next question, but never so many that
// the limit is full. Asking for each token as it comes would cost more calls
// than having no budget.
func (h *budget) collect(a algorithm.Answer, least int64, sent time.Time) {
	h.no, h.least, h.asked = a, least, sent
	h.until = sent.Add(min(pause, time.Duration(a.Limits[0].Reset)*time.Microsecond/4))
}

// GiveBack implements storage.Backend.
func (l leased) GiveBack(ctx context.Context, r algorithm.Request, a algorithm.Answer) (bool, error) {
	if a.Budget == 0 {
		return l.Backend.GiveBack(ctx, r, a)
	}
	b := l.budgets
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.held[r.Counts[0]]
	if h == nil || h.number != a.Budget || !time.Now().Before(h.ends) {
		return false, nil // that budget is over
	}
	h.left += r.Cost
	return true, nil
}
