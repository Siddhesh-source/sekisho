// Package resilience keeps a broken or slow backend from becoming the problem
// of the callers: it limits the time and the number of calls, stops calling a
// backend that is away, and counts in memory where a policy asks for that.
package resilience

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/storage"
)

var (
	// ErrAway means that the backend gave no answer. The request may have
	// counted. The failure mode of each policy applies.
	ErrAway = errors.New("the backend is away")

	// ErrBusy means that others were first and the time to wait is over, while
	// the backend answered them all.
	// Nothing was sent, so nothing has counted. It is not ErrAway: a flood must
	// not switch a policy to its failure mode.
	ErrBusy = errors.New("too many requests wait for the backend")
)

// Options of a gate.
type Options struct {
	Timeout  time.Duration   // for one call; waiting for a place takes at most half of it on top
	Places   int             // calls at the same time
	Failures int             // so many in a row, and no answer for Silence: the backend is away
	Silence  time.Duration   // counts from the start of the first call that failed
	Pause    time.Duration   // longest time until the first test call; doubles up to MaxPause
	MaxPause time.Duration   //
	Changed  func(away bool) // called when that changes, never at the same time; may be nil
}

// Gate stands before one backend. All namespaces share its places, and take
// turns when there are not enough.
type Gate struct {
	o Options

	mu      sync.Mutex
	running int
	waiting map[string]*list.List // by namespace, never an empty one
	turns   []string              // the namespaces in waiting; the first is next

	last    time.Time // the latest answer
	row     int       // failures since then
	failed  time.Time // the latest failure
	silent  time.Time // when the first of them was sent
	away    bool      //
	held    bool      // until Release: not even a test
	testing bool      // one call finds out whether the backend is back
	pause   time.Duration
	until   time.Time // no test before
}

type waiter struct{ ready chan error }

// NewGate returns a gate that takes the backend to be there.
func NewGate(o Options) *Gate {
	return &Gate{o: o, waiting: map[string]*list.List{}, pause: o.Pause}
}

// Away reports whether calls are refused at the moment.
func (g *Gate) Away() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.away
}

// Hold takes the backend to be away until Release. It is for one that nobody
// has checked yet. Call it before the first request.
func (g *Gate) Hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.away, g.held = true, true
}

// Release lets the next request test the backend.
func (g *Gate) Release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = false
}

// Waiting is the number of calls that have no place yet.
func (g *Gate) Waiting() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, l := range g.waiting {
		n += l.Len()
	}
	return n
}

// For returns the backend as one namespace may use it.
func (g *Gate) For(namespace string, b storage.Backend) storage.Backend {
	return guarded{b, g, namespace}
}

type guarded struct {
	storage.Backend
	gate      *Gate
	namespace string
}

func (b guarded) Decide(ctx context.Context, r algorithm.Request) (a algorithm.Answer, err error) {
	err = b.gate.Call(ctx, b.namespace, func(ctx context.Context) error {
		a, err = b.Backend.Decide(ctx, r)
		return err
	})
	return a, err
}

func (b guarded) GiveBack(ctx context.Context, r algorithm.Request, a algorithm.Answer) (done bool, err error) {
	err = b.gate.Call(ctx, b.namespace, func(ctx context.Context) error {
		done, err = b.Backend.GiveBack(ctx, r, a)
		return err
	})
	return done, err
}

// result of one call.
type result int

const (
	unknown  result = iota // the caller left; that says nothing about the backend
	answered               // also with a refusal or a complaint
	failed
)

// Call makes one call for a namespace: when it is its turn, for a limited time,
// and not at all while the backend is away.
func (g *Gate) Call(ctx context.Context, namespace string, f func(context.Context) error) error {
	test, err := g.enter(ctx, namespace)
	if err != nil {
		return err
	}
	how, sent := unknown, time.Now() // unknown if f panics
	defer func() { g.leave(how, test, sent) }()
	limited, cancel := context.WithTimeout(ctx, g.o.Timeout)
	defer cancel()
	err = f(limited)
	switch {
	case err == nil, errors.Is(err, algorithm.ErrInvalid), errors.Is(err, algorithm.ErrConflict), errors.Is(err, algorithm.ErrNewKeys):
		how = answered
		return err
	case ctx.Err() != nil:
		return err
	}
	how = failed
	return fmt.Errorf("%w: %w", ErrAway, err)
}

// enter takes a place. test is true for the one call that finds out whether a
// backend is back.
func (g *Gate) enter(ctx context.Context, namespace string) (test bool, err error) {
	g.mu.Lock()
	if g.away {
		defer g.mu.Unlock()
		if g.held || g.testing || time.Now().Before(g.until) {
			return false, ErrAway
		}
		g.testing = true
		g.running++ // even without a free place: those are held by calls that hang
		return true, nil
	}
	if g.running < g.o.Places {
		g.running++
		g.mu.Unlock()
		return false, nil
	}
	w := &waiter{make(chan error, 1)}
	line := g.waiting[namespace]
	if line == nil {
		line = list.New()
		g.waiting[namespace] = line
		g.turns = append(g.turns, namespace)
	}
	place := line.PushBack(w)
	since := time.Now()
	g.mu.Unlock()

	patience := time.NewTimer(g.o.Timeout / 2)
	defer patience.Stop()
	select {
	case err := <-w.ready:
		return false, err
	case <-ctx.Done():
		err = ctx.Err()
	case <-patience.C:
		err = ErrBusy
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case got := <-w.ready: // just now
		return false, got
	default:
	}
	line.Remove(place)
	if line.Len() == 0 {
		g.drop(namespace)
	}
	// The backend is at fault, not a flood, if it gave no answer in that time, or
	// if calls failed: those sent right after hold their places for up to one
	// timeout, and this caller waited half of one behind them.
	if errors.Is(err, ErrBusy) && (g.last.Before(since) || time.Since(g.failed) < g.o.Timeout*3/2) {
		err = ErrAway
	}
	return false, err
}

func (g *Gate) drop(namespace string) {
	delete(g.waiting, namespace)
	for i, n := range g.turns {
		if n == namespace {
			g.turns = append(g.turns[:i], g.turns[i+1:]...)
			return
		}
	}
}

func (g *Gate) leave(how result, test bool, sent time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running--
	switch how {
	case answered:
		g.last = time.Now()
	case failed:
		g.failed = time.Now()
	}
	switch {
	case test:
		g.testing = false
		switch how {
		case answered:
			g.away, g.row, g.pause = false, 0, g.o.Pause
			g.changed()
		case failed:
			g.pause = min(2*g.pause, g.o.MaxPause)
			g.rest()
		}
	case g.away: // sent before; the test decides
	case how == answered:
		g.row = 0
	case how == failed:
		if g.row++; g.row == 1 {
			g.silent = sent
		}
		// All calls under way fail together when the backend stalls for a moment.
		// That alone is no outage.
		if g.row >= g.o.Failures && time.Since(g.silent) >= g.o.Silence {
			g.away = true
			g.rest()
			for _, line := range g.waiting {
				for e := line.Front(); e != nil; e = e.Next() {
					e.Value.(*waiter).ready <- ErrAway
				}
			}
			clear(g.waiting)
			g.turns = nil
			g.changed()
		}
	}
	for !g.away && g.running < g.o.Places && len(g.turns) > 0 {
		namespace := g.turns[0]
		line := g.waiting[namespace]
		line.Remove(line.Front()).(*waiter).ready <- nil
		g.running++
		g.turns = g.turns[1:]
		if line.Len() > 0 {
			g.turns = append(g.turns, namespace)
		} else {
			delete(g.waiting, namespace)
		}
	}
}

// rest sets the time of the next test. It is random, so that not all nodes
// come back at the same moment.
func (g *Gate) rest() {
	g.until = time.Now().Add(g.pause/2 + rand.N(g.pause/2+1))
}

func (g *Gate) changed() {
	if g.o.Changed != nil {
		g.o.Changed(g.away)
	}
}
