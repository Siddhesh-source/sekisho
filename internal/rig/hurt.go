package rig

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"
)

// Hurt kills, freezes or cuts off one node after another, and lets it recover,
// until ctx ends. It writes down what it did.
func (n *Nodes) Hurt(ctx context.Context, wires []*Wire, events *[]string) error {
	start := time.Now()
	for i := 0; ; i++ {
		node := rand.IntN(len(wires))
		last := 500*time.Millisecond + rand.N(1500*time.Millisecond) // shorter and longer than a budget
		var bad, good func() error
		what := []string{"killed", "frozen", "cut off"}[i%3]
		switch what {
		case "killed":
			bad, good = func() error { return n.Kill(node) }, func() error { return n.Start(node) }
		case "frozen":
			bad, good = func() error { return n.Freeze(node) }, func() error { return n.Thaw(node) }
		default:
			bad, good = func() error { wires[node].Cut(true); return nil }, func() error { wires[node].Cut(false); return nil }
		}
		if !pause(ctx, 300*time.Millisecond) {
			return nil
		}
		*events = append(*events, fmt.Sprintf("%.1fs node %d %s for %.1fs", time.Since(start).Seconds(), node, what, last.Seconds()))
		if err := bad(); err != nil {
			return err
		}
		pause(ctx, last) // also at the end, a node is not left frozen
		if err := good(); err != nil && ctx.Err() == nil {
			return err
		}
	}
}

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
