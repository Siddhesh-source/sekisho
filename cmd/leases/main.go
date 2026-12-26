// Command leases measures what refusal memory and budgets save, B16 and B17,
// and what budgets promise while nodes break, B18. It also compares the modes.
//
//	leases -redis ADDRESS
//
// Nothing else may use that Redis meanwhile: it counts the calls. Add -machine
// and -topology to write accepted results.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Siddhesh-source/seki/internal/evidence"
)

const workers = 256

type options struct {
	redis       string
	step, chaos time.Duration
	client      *redis.Client
	runs        int
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "leases:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	var o options
	flag.StringVar(&o.redis, "redis", "127.0.0.1:6390", "a Redis that nothing else uses")
	flag.DurationVar(&o.step, "for", 10*time.Second, "length of each run of B16, B17 and the comparison")
	flag.DurationVar(&o.chaos, "chaos", time.Minute, "length of each run of B18")
	flag.IntVar(&o.runs, "runs", 3, "runs of each")
	machine := flag.String("machine", "", "CPU, cores, memory, system")
	topology := flag.String("topology", "", "what runs where")
	flag.Parse()
	commit := ""
	if *machine != "" && *topology != "" {
		var err error
		if commit, err = evidence.Commit(); err != nil {
			return err
		}
	}
	o.client = redis.NewClient(&redis.Options{Addr: o.redis})
	defer o.client.Close()

	savings, err := compare(ctx, o)
	if err != nil {
		return err
	}
	if err := evidence.Write(os.Stdout, savings); err != nil {
		return err
	}
	var broken []chaos
	var violations []float64
	for i := range o.runs {
		c, err := survive(ctx, o, i)
		if err != nil {
			return err
		}
		if err := evidence.Write(os.Stdout, c); err != nil {
			return err
		}
		broken, violations = append(broken, c), append(violations, float64(len(c.Violations)))
	}
	fmt.Printf("B16 %.3f\nB17 %.4f\nB18 %.0f\nlongest needless refusal %.2f s\n", savings.Refused, savings.Leased, violations, savings.Needless)
	if commit == "" {
		return nil
	}
	save := func(target string, rate float64, runs []float64, raw any) error {
		return evidence.Save(evidence.Result{Target: target, Commit: commit, Machine: *machine, Topology: *topology,
			Command: "go run ./cmd/leases " + strings.Join(os.Args[1:], " "), Offered: rate, Runs: runs}, raw)
	}
	return errors.Join(save("B16", hot, savings.Refused, savings), save("B17", hot, savings.Leased, savings),
		save("B18", 2*hotKeys*each, violations, broken))
}
