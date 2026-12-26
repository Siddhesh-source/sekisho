package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Siddhesh-source/seki/internal/rig"
	pb "github.com/Siddhesh-source/seki/sdk/go/sekiv1"
)

// needless measures how long a node refuses after there is room again.
func needless(ctx context.Context, o options, n *rig.Nodes, round string) (longest float64, err error) {
	for i := range 20 {
		ask := func() (bool, error) {
			d, err := n.Client(i).Decide(n.Sign(ctx), &pb.DecideRequest{Descriptors: map[string]string{"never": fmt.Sprint(round, "-room-", i)}})
			return d.GetAllowed(), err
		}
		before, err := o.client.Keys(ctx, "*").Result()
		if err != nil {
			return 0, err
		}
		known := map[string]bool{}
		for _, k := range before {
			known[k] = true
		}
		for _, want := range []bool{true, false} {
			if got, err := ask(); err != nil || got != want {
				return 0, fmt.Errorf("allowed is %t: %w", got, err)
			}
		}
		// What these two requests wrote goes away, as if it was given back.
		after, err := o.client.Keys(ctx, "*").Result()
		if err != nil {
			return 0, err
		}
		for _, k := range after {
			if !known[k] {
				if err := o.client.Del(ctx, k).Err(); err != nil {
					return 0, err
				}
			}
		}
		room := time.Now()
		for ok := false; !ok; time.Sleep(time.Millisecond) {
			if ok, err = ask(); err != nil {
				return 0, err
			}
		}
		longest = max(longest, time.Since(room).Seconds())
	}
	return longest, nil
}

// scripts returns how many scripts Redis has run.
func (o options) scripts(ctx context.Context) (float64, error) {
	info, err := o.client.Info(ctx, "commandstats").Result()
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(info) {
		if rest, ok := strings.CutPrefix(line, "cmdstat_evalsha:calls="); ok {
			calls, _, _ := strings.Cut(rest, ",")
			return strconv.ParseFloat(calls, 64)
		}
	}
	return 0, nil // none yet
}

// wasted adds up what budgets of all nodes did not use.
func wasted(ctx context.Context, n *rig.Nodes) (sum float64, err error) {
	for _, admin := range n.Admin {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+admin+"/metrics", nil)
		if err != nil {
			return 0, err
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			return 0, err
		}
		for lines := bufio.NewScanner(resp.Body); lines.Scan(); {
			if name, value, _ := strings.Cut(lines.Text(), " "); strings.HasPrefix(name, "seki_lease_wasted_tokens_total") {
				v, err := strconv.ParseFloat(value, 64)
				if err != nil {
					return 0, errors.Join(err, resp.Body.Close())
				}
				sum += v
			}
		}
		if err := resp.Body.Close(); err != nil {
			return 0, err
		}
	}
	return sum, nil
}
