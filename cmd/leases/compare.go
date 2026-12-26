package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Siddhesh-source/seki/internal/load"
	"github.com/Siddhesh-source/seki/internal/rig"
	pb "github.com/Siddhesh-source/seki/sdk/go/sekiv1"
)

const (
	hot    = 2000 // requests a second
	middle = 1000 // a limit that allows half of them
)

// compared is the raw output of B16, B17 and the comparison.
type compared struct {
	Refused  []float64 `json:"refused_calls_avoided"` // of one
	Leased   []float64 `json:"leased_calls_a_decision"`
	Needless float64   `json:"longest_needless_refusal_seconds"`
	Modes    []mode    `json:"modes"`
}

type mode struct {
	Name     string      `json:"name"`
	Calls    float64     `json:"backend_calls_a_decision"`
	Accuracy float64     `json:"admitted_of_what_the_limit_allows"`
	Wasted   float64     `json:"wasted_tokens"`
	Report   load.Report `json:"report"`
}

// Every request with a "never" is refused, and with an "always" allowed. Half
// of those with an "exact", "cached" or "leased" fit.
func policies() string {
	const month = `{"type":"fixed_window","limit":%d,"calendar":"month","zone":"UTC"}`
	refills := fmt.Sprintf(`{"type":"token_bucket","limit":%d,"window":"1s","burst":%d}`, middle, middle/10)
	var all []string
	for _, p := range [][3]string{{"never", "standard", fmt.Sprintf(month, 1)}, {"always", "leased", fmt.Sprintf(month, 1_000_000_000)},
		{"other", "standard", fmt.Sprintf(month, 1_000_000)}, {"exact", "standard", refills}, {"cached", "standard", refills}, {"leased", "leased", refills}} {
		all = append(all, fmt.Sprintf(`{"id":%q,"match":{%q:"*"},"algorithm":%s,"profile":%q,"accounting":"compensated","on_failure":{"mode":"closed"}}`,
			p[0], p[0], p[2], p[1]))
	}
	return `{"namespace":"bench","policies":[` + strings.Join(all, ",") + `]}`
}

func compare(ctx context.Context, o options) (c compared, err error) {
	r, err := rig.New(ctx, map[string]string{"bench": policies()})
	if err != nil {
		return c, err
	}
	defer r.Close()
	r.Redis = []string{o.redis}
	round := fmt.Sprint(time.Now().UnixNano())
	// measure sends one run, and counts the scripts that Redis ran for it.
	measure := func(n *rig.Nodes, rate int, name func(i int) (kind, key, id string)) (load.Report, float64, error) {
		before, err := o.scripts(ctx)
		if err != nil {
			return load.Report{}, 0, err
		}
		l, err := load.Run(ctx, load.Plan{Rate: rate, Duration: o.step, Workers: workers, Timeout: time.Second}, nil,
			func(ctx context.Context, i int) (load.Answer, error) {
				kind, key, id := name(i)
				d, err := n.Client(i).Decide(n.Sign(ctx), &pb.DecideRequest{RequestId: id, Descriptors: map[string]string{kind: key}})
				if err == nil && d.Degraded {
					err = errors.New("the backend did not answer")
				}
				if err != nil {
					return load.Answer{}, err
				}
				return load.Answer{Admitted: d.Allowed}, nil
			})
		if err == nil && l.Failed > 0 {
			err = fmt.Errorf("%d of %d requests failed: %v", l.Failed, l.Sent, l.Failures)
		}
		if err != nil {
			return l, 0, err
		}
		after, err := o.scripts(ctx)
		return l, after - before, err
	}
	err = r.With(ctx, 1, 2, func(n *rig.Nodes) error {
		for i := range o.runs {
			key := fmt.Sprint(round, "-", i)
			// One request in ten is for one of many other keys, and costs one call.
			l, calls, err := measure(n, hot, func(i int) (string, string, string) {
				if i%10 == 0 {
					return "other", fmt.Sprint(key, "-", i/10%(hot/10)), ""
				}
				return "never", key, ""
			})
			if err != nil {
				return err
			}
			others := float64((l.Sent + 9) / 10)
			c.Refused = append(c.Refused, 1-(calls-others)/(float64(l.Sent)-others))
			l, calls, err = measure(n, hot, func(int) (string, string, string) { return "always", key, "" })
			if err != nil {
				return err
			}
			if l.Admitted != l.Sent {
				return fmt.Errorf("only %d of %d were allowed", l.Admitted, l.Sent)
			}
			c.Leased = append(c.Leased, calls/float64(l.Sent))
		}
		c.Needless, err = needless(ctx, o, n, round)
		return err
	})
	if err != nil {
		return c, err
	}
	// Three nodes share the key, as behind a load balancer.
	return c, r.With(ctx, 3, 1, func(n *rig.Nodes) error {
		for _, name := range []string{"exact", "cached", "leased"} {
			before, err := wasted(ctx, n)
			if err != nil {
				return err
			}
			l, calls, err := measure(n, hot, func(i int) (kind, key, id string) {
				if name == "exact" { // an ID makes every node ask the backend
					id = fmt.Sprint(round, "-", i)
				}
				return name, round, id
			})
			if err != nil {
				return err
			}
			time.Sleep(1500 * time.Millisecond) // the last budgets end
			after, err := wasted(ctx, n)
			if err != nil {
				return err
			}
			c.Modes = append(c.Modes, mode{Name: name, Calls: calls / float64(l.Sent), Wasted: after - before, Report: l,
				Accuracy: float64(l.Admitted) / (middle/10 + middle*l.Seconds)})
		}
		return nil
	})
}
