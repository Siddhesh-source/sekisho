package algorithm

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed lua
var lua embed.FS

// Client is a Redis client of any kind.
type Client interface {
	Process(ctx context.Context, cmd redis.Cmder) error
}

// once is a command that the client may not repeat. A cluster client repeats
// commands after a timeout or a lost connection, whatever MaxRetries says, and
// that would count twice. It still follows a redirect to another node: then
// nothing has run yet.
type once struct{ *redis.Cmd }

func (once) NoRetry() bool { return true }

func runOnce(ctx context.Context, c Client, s script, keys []string, args []any) *redis.Cmd {
	call := func(name, body string) *redis.Cmd {
		all := make([]any, 0, 3+len(keys)+len(args))
		all = append(all, name, body, len(keys))
		for _, k := range keys {
			all = append(all, k)
		}
		cmd := redis.NewCmd(ctx, append(all, args...)...)
		cmd.SetFirstKeyPos(3)
		if err := c.Process(ctx, once{cmd}); err != nil && cmd.Err() == nil {
			cmd.SetErr(err)
		}
		return cmd
	}
	cmd := call("evalsha", s.Hash())
	if redis.HasErrorPrefix(cmd.Err(), "NOSCRIPT") { // nothing ran
		cmd = call("eval", s.body)
	}
	return cmd
}

// Scripts are the two things that Redis does for Seki.
type Scripts struct {
	decide, giveBack script
}

type script struct {
	*redis.Script
	body string
}

// NewScripts puts the scripts together. A replay adds Lua code that replaces
// the clock; servers add nothing.
func NewScripts(extra string) *Scripts {
	common := read("prelude")
	for _, name := range []string{"fixed_window", "token_bucket", "sliding_counter", "sliding_log", "leaky_bucket", "gcra"} {
		common += read(name)
	}
	whole := func(last string) script {
		body := common + extra + read(last)
		return script{redis.NewScript(body), body}
	}
	return &Scripts{decide: whole("decide"), giveBack: whole("return")}
}

func read(name string) string {
	b, err := lua.ReadFile("lua/" + name + ".lua")
	if err != nil {
		panic(err) // the program was built without its scripts
	}
	return string(b)
}

// Count is one limit and the key under which it counts.
type Count struct {
	Key   string
	Limit Limit
}

// Request asks for several limits at once: all of them count, or none.
type Request struct {
	Counts []Count
	Cost   int64

	// Record is the key where this decision is remembered for a minute, so
	// that a repetition gets the same answer. Asks identifies what is asked
	// for; it has no spaces. Both are empty for a request without an ID.
	Record, Asks string

	// Demand is how many such requests come in a second, if somebody counts.
	Demand int64

	// Keep is how long the record lives, a minute if not set. After that,
	// nothing can be given back.
	Keep time.Duration

	// Own says that the record is only there to give the request back. No
	// caller will repeat it.
	Own bool

	// Known says that nothing new may be stored: the request is refused with
	// ErrNewKeys if a limit has no state yet. A repetition is still answered.
	Known bool
}

// Decision is the answer of one limit.
type Decision struct {
	Allowed   bool
	Remaining int64 // what is left for a request right now
	Retry     int64 // after a refusal: microseconds until the same request fits, if nobody else asks
	Reset     int64 // microseconds until nothing counts any more
	At        int64 // when it was judged; never goes back for one key, except with GCRA
	Unasked   bool  // another limit is known to refuse, so nobody asked this one
}

// Answer is the decision for a whole request.
type Answer struct {
	Allowed  bool // every limit allowed it, and it was counted on every one
	Repeated bool // it was decided before, and nothing was counted now
	Returned bool // it was counted before and given back
	Limits   []Decision
	Created  int64  // limits that had no state before
	Budget   uint64 // the budget of this node that has paid, or 0
}

// ErrConflict means that a request ID was used for a different request.
var ErrConflict = errors.New("the request ID was used for something else")

// ErrNewKeys means that a request with Known needs new state. It has not
// counted.
var ErrNewKeys = errors.New("a limit has no state yet, and may not get one")

// Validate says why a request can never be decided.
func (r Request) Validate() error {
	if len(r.Counts) == 0 {
		return invalid("a request without limits")
	}
	if (r.Record == "") != (r.Asks == "") {
		return invalid("a record needs to say what was asked for")
	}
	if r.keep() < time.Millisecond || r.keep() > time.Minute {
		return invalid("a record lives from 1ms to a minute")
	}
	for _, c := range r.Counts {
		if err := errors.Join(c.Limit.Validate(), c.Limit.validateCost(r.Cost)); err != nil {
			return err
		}
	}
	return nil
}

func (r Request) keep() time.Duration { return cmp.Or(r.Keep, time.Minute) }

func (r Request) keys() []string {
	keys := make([]string, 0, len(r.Counts)+1)
	for _, c := range r.Counts {
		keys = append(keys, c.Key+":"+c.Limit.Tag())
	}
	if r.Record != "" {
		keys = append(keys, r.Record)
	}
	return keys
}

// Decide checks and counts in a single atomic step.
//
// After a lost answer nobody knows whether the request was counted. So it is
// never sent again here; the caller may do so if the request has a record.
func (s *Scripts) Decide(ctx context.Context, rdb Client, r Request) (Answer, error) {
	return r.decide(func(around []int64) ([]int64, error) {
		return runOnce(ctx, rdb, s.decide, r.keys(), r.decideArgs(around)).Int64Slice()
	})
}

// decide calls a backend until it has the calendar edges that it needs.
func (r Request) decide(call func(around []int64) ([]int64, error)) (Answer, error) {
	if err := r.Validate(); err != nil {
		return Answer{}, err
	}
	// This clock only guesses which edges the backend will need. The backend
	// decides, and asks for others if the guess was wrong.
	around := make([]int64, len(r.Counts))
	for i := range around {
		around[i] = time.Now().UnixMicro()
	}
	for range 3 * len(around) {
		reply, err := call(around)
		if err != nil {
			return Answer{}, fmt.Errorf("decide: %w", err)
		}
		if len(reply) == 3 && reply[0] == -1 && reply[1] >= 1 && reply[1] <= int64(len(around)) {
			around[reply[1]-1] = reply[2]
			continue
		}
		return r.Parse(reply)
	}
	return Answer{}, errors.New("the clock of the backend moves too fast")
}

// GiveBack takes back an answer that was counted. It does so at most once, and
// not at all if the record is gone. It reports whether it gave anything back.
func (s *Scripts) GiveBack(ctx context.Context, rdb Client, r Request, a Answer) (bool, error) {
	if err := r.validateReturn(a); err != nil {
		return false, err
	}
	n, err := runOnce(ctx, rdb, s.giveBack, r.keys(), r.returnArgs(a)).Int64()
	if err != nil {
		return false, fmt.Errorf("give back: %w", err)
	}
	return n == 1, nil
}

func (r Request) validateReturn(a Answer) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if r.Record == "" || !a.Allowed || len(a.Limits) != len(r.Counts) {
		return invalid("only a counted request with a record can be given back")
	}
	return nil
}

// Load sends the scripts to Redis, for use with Send and SendBack.
func (s *Scripts) Load(ctx context.Context, rdb redis.Scripter) error {
	return errors.Join(s.decide.Load(ctx, rdb).Err(), s.giveBack.Load(ctx, rdb).Err())
}

// Send adds a decision to a pipeline. The edges of calendar windows are those
// around the given times.
func (s *Scripts) Send(ctx context.Context, p redis.Scripter, r Request, around []int64, extra ...any) *redis.Cmd {
	return s.decide.EvalSha(ctx, p, r.keys(), append(r.decideArgs(around), extra...)...)
}

// SendBack adds the return of a decision to a pipeline.
func (s *Scripts) SendBack(ctx context.Context, p redis.Scripter, r Request, a Answer, extra ...any) *redis.Cmd {
	return s.giveBack.EvalSha(ctx, p, r.keys(), append(r.returnArgs(a), extra...)...)
}

func (r Request) returnArgs(a Answer) []any {
	args := []any{r.Asks, r.Cost}
	for i, c := range r.Counts {
		own := c.Limit.numbers(a.Limits[i].At)
		args = append(args, string(c.Limit.Kind), a.Limits[i].At, len(own))
		for _, n := range own {
			args = append(args, n)
		}
	}
	return args
}

func (r Request) decideArgs(around []int64) []any {
	may := 1
	if r.Known {
		may = 0
	}
	args := []any{r.Asks, r.Cost, may, r.keep().Milliseconds()}
	for i, c := range r.Counts {
		own := c.Limit.numbers(around[i])
		args = append(args, string(c.Limit.Kind), len(own))
		for _, n := range own {
			args = append(args, n)
		}
	}
	return args
}

// numbers are what a backend needs to know about a limit.
func (l Limit) numbers(around int64) []int64 {
	switch l.Kind {
	case TokenBucket, LeakyBucket:
		gain, unit := l.parts()
		return []int64{gain, unit, l.Burst}
	case GCRA:
		return []int64{l.interval(), l.interval() * l.Burst}
	case FixedWindow:
		n := []int64{l.Count, l.Period, l.Offset}
		if l.Calendar != "" {
			e := l.edges(around)
			n = append(n, e[:]...)
		}
		return n
	case SlidingCounter:
		return []int64{l.Count, l.Period, l.slot()}
	default:
		return []int64{l.Count, l.Period}
	}
}

// Parse reads the reply of a backend.
func (r Request) Parse(reply []int64) (Answer, error) {
	if len(reply) == 1 && reply[0] == -2 {
		return Answer{}, ErrConflict
	}
	if len(reply) == 1 && reply[0] == -3 {
		return Answer{}, ErrNewKeys
	}
	if len(reply) != 3+5*len(r.Counts) || reply[0] < 0 || reply[0] > 2 {
		return Answer{}, fmt.Errorf("unexpected reply of %d numbers", len(reply))
	}
	a := Answer{Allowed: reply[1] == 1 && reply[0] != 2, Repeated: reply[0] > 0, Returned: reply[0] == 2}
	last := len(reply) - 1
	if !a.Repeated {
		a.Created = reply[last]
	}
	for n := reply[2:last]; len(n) > 0; n = n[5:] {
		a.Limits = append(a.Limits, Decision{Allowed: n[0] == 1, Remaining: n[1], Retry: n[2], Reset: n[3], At: n[4]})
	}
	return a, nil
}
