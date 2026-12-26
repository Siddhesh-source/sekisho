package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Siddhesh-source/seki/internal/bound"
	"github.com/Siddhesh-source/seki/internal/load"
	"github.com/Siddhesh-source/seki/internal/rig"
	pb "github.com/Siddhesh-source/seki/sdk/go/sekiv1"
)

// The limits of B18. A window that lasts the whole run needs no clock: its
// admissions are only added up. A limit that refills is checked over time.
const (
	hotKeys  = 5   // of each limit
	each     = 600 // requests a second for each key
	refill   = 200 // for each key, in a second
	burst    = 100
	patience = 100 * time.Millisecond // of a caller; so a frozen node cannot answer later
)

const chaosPolicies = `{"namespace":"bench","policies":[
	{"id":"window","match":{"window":"*"},"algorithm":{"type":"fixed_window","limit":%d,"calendar":"month","zone":"UTC"},
	 "profile":"leased","accounting":"compensated","on_failure":{"mode":"closed"}},
	{"id":"refill","match":{"refill":"*"},"algorithm":{"type":"token_bucket","limit":%d,"window":"1s","burst":%d},
	 "profile":"leased","accounting":"compensated","on_failure":{"mode":"closed"}}]}`

// chaos is one run of B18.
type chaos struct {
	Report     load.Report `json:"report"`
	Events     []string    `json:"events"`
	Windows    []int64     `json:"admitted_in_each_window"` // of windowed
	WindowSize int64       `json:"window_limit"`
	Violations []string    `json:"violations"`
}

// survive checks the bound while nodes are killed, frozen and cut off.
func survive(ctx context.Context, o options, run int) (c chaos, err error) {
	c.WindowSize = int64(each * o.chaos.Seconds() / 3) // used up long before the end
	r, err := rig.New(ctx, map[string]string{"bench": fmt.Sprintf(chaosPolicies, c.WindowSize, refill, burst)})
	if err != nil {
		return c, err
	}
	defer r.Close()
	const nodes = 3
	var wires [nodes]*rig.Wire
	for i := range wires {
		if wires[i], err = rig.NewWire(ctx, o.redis); err != nil {
			return c, err
		}
	}
	r.Through = func(node int) string { return wires[node].Addr }
	round := fmt.Sprint(time.Now().UnixNano(), run)

	err = r.With(ctx, nodes, 1, func(n *rig.Nodes) error {
		ctx, stop := context.WithCancel(ctx)
		over := make(chan error, 1)
		go func() { over <- n.Hurt(ctx, wires[:], &c.Events) }()
		start := time.Now()
		var mu sync.Mutex
		admitted := map[string][]bound.Admission{}
		var err error
		c.Report, err = load.Run(ctx, load.Plan{Rate: 2 * hotKeys * each, Duration: o.chaos, Workers: workers, Timeout: patience,
			Each: func(_, _ time.Time, a load.Answer, err error) {
				if err == nil && a.Admitted {
					mu.Lock()
					defer mu.Unlock()
					admitted[a.Key] = append(admitted[a.Key], bound.Admission{At: a.At, Cost: 1})
				}
			}}, nil,
			func(ctx context.Context, i int) (load.Answer, error) {
				kind, key := "refill", fmt.Sprint(round, "-", i/2%hotKeys)
				if i%2 == 0 {
					kind = "window"
				}
				sent := time.Since(start).Microseconds()
				d, err := n.Client(i).Decide(n.Sign(ctx), &pb.DecideRequest{Descriptors: map[string]string{kind: key}})
				if err != nil {
					return load.Answer{}, err
				}
				return load.Answer{Key: kind + key, Admitted: d.Allowed, Degraded: d.Degraded, At: sent, Cost: 1}, nil
			})
		stop()
		if err := errors.Join(err, <-over); err != nil {
			return err
		}
		// What CONSISTENCY.md promises: a window gives no more than its limit, and
		// a limit that refills up to one second more.
		c.Violations = []string{}
		for key, a := range admitted {
			if strings.HasPrefix(key, "window") {
				c.Windows = append(c.Windows, int64(len(a)))
				if int64(len(a)) > c.WindowSize {
					c.Violations = append(c.Violations, fmt.Sprintf("%s: %d", key, len(a)))
				}
				continue
			}
			v, found, err := bound.Check(a, bound.Rate{Burst: burst + refill, Interval: 1e6 / refill, Slack: patience.Microseconds()})
			if err != nil {
				return err
			}
			if found {
				c.Violations = append(c.Violations, key+": "+v.String())
			}
		}
		return nil
	})
	return c, err
}
