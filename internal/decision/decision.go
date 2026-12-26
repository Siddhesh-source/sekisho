// Package decision answers requests: it finds the limits that apply, and
// counts on all of them or on none.
package decision

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/policy"
	"github.com/Siddhesh-source/seki/internal/resilience"
	"github.com/Siddhesh-source/seki/internal/storage"
)

// Reason says why a decision is what it is. docs/API.md §1 lists them.
type Reason string

// Reasons of an answer that a backend or a policy gave.
const (
	WithinQuota   Reason = "WITHIN_QUOTA"
	QuotaExceeded Reason = "QUOTA_EXCEEDED"
	Exempt        Reason = "EXEMPT"
	NoPolicy      Reason = "NO_POLICY"

	// TooManyKeys means that a limit would have to start, and this namespace has
	// started too many. Callers that are known go on.
	TooManyKeys Reason = "CARDINALITY_LIMIT"

	// Unavailable means that a backend was away and nobody's quota is known to
	// be used up. The failure mode decided.
	Unavailable Reason = "BACKEND_UNAVAILABLE"

	// PolicyStale means that the policies are older than their max_age. The
	// failure mode decided.
	PolicyStale Reason = "POLICY_STALE"
)

// MaxID is the longest request ID, in bytes.
const MaxID = 64

// Request is one question of a caller.
type Request struct {
	ID          string // optional; makes it safe to ask again
	Credential  string // who asks, from the connection
	Descriptors map[string]string
	Cost        int64
}

// Limit is what one policy says.
type Limit struct {
	Policy    string
	Rule      string
	Allowed   bool
	Capacity  int64
	Remaining int64
	Retry     time.Duration
	Reset     time.Duration
	At        time.Time // when the backend judged it, on its own clock
	Degraded  bool      // the failure mode of the policy speaks, not its limit
	New       bool      // it would have to start, and may not
	Hot       bool      // this node is asked for it again and again
}

// Decision is the answer to a request.
type Decision struct {
	Version  int64 // of the policies
	Allowed  bool
	Reason   Reason
	Repeated bool    // this ID was decided before
	Degraded bool    // at least one limit could not be asked
	Cause    error   // why, for the log
	Created  int64   // limits that started with this request
	Limits   []Limit // without those that nobody asked, after a refusal
}

// Engine decides with one set of policies.
type Engine struct {
	policies *policy.Compiled
	backends map[policy.Profile]storage.Backend
	local    *resilience.Local
	fresh    *resilience.Budget // of new keys
	demand   *resilience.Demand
	shadows  chan struct{} // places for shadow decisions
}

// maxLocal is how many keys one namespace can have in the memory of a node
// while a backend is away: about 40 MB at the most.
const maxLocal = 20_000

// Offers sums up what the backends can promise, to compile policies against.
func Offers(backends ...storage.Backend) policy.Backend {
	var o policy.Backend
	for _, b := range backends {
		o.Profiles = append(o.Profiles, b.Profile())
		if b.Profile() == policy.Standard {
			o.OnePartition, o.Places = b.OnePartition(), true
		}
	}
	return o
}

// New returns an engine. The policies were compiled against Offers of the same
// backends.
func New(p *policy.Compiled, backends ...storage.Backend) *Engine {
	e := &Engine{policies: p, backends: map[policy.Profile]storage.Backend{}, local: resilience.NewLocal(maxLocal),
		fresh: resilience.NewBudget(p.NewKeys()), demand: resilience.NewDemand(), shadows: make(chan struct{}, maxShadows)}
	for _, b := range backends {
		e.backends[b.Profile()] = b
	}
	return e
}

// NewPlace names a place for work in progress that a caller asks for.
func (e *Engine) NewPlace(id string, descriptors map[string]string) (policy.Place, error) {
	return e.policies.NewPlace(id, descriptors)
}

// OldPlace reads the ID of a place.
func (e *Engine) OldPlace(id string) (policy.Place, error) { return e.policies.OldPlace(id) }

// part is what one backend can decide in one step.
type part struct {
	backend storage.Backend
	request algorithm.Request
	members []int // positions in the limits of the decision
	answer  algorithm.Answer
	err     error
}

// away reports whether the failure modes decide for this part.
func (p *part) away() bool { return errors.Is(p.err, resilience.ErrAway) }

// tooNew reports whether a limit of this part would have to start.
func (p *part) tooNew() bool { return errors.Is(p.err, algorithm.ErrNewKeys) }

// Plan is a request that was checked and has not counted yet.
type Plan struct {
	engine  *Engine
	counted []policy.Applied
	parts   []*part
	known   Decision // the answer, if nothing has to count

	version int64
	old     bool   // nobody knows whether these are still the policies
	trial   *Trial // a shadow that decides as well
	asked   Request
}

// Decide answers a request. After an error that is not policy.ErrInvalid,
// algorithm.ErrInvalid or algorithm.ErrConflict, the request may have counted.
func (e *Engine) Decide(ctx context.Context, r Request) (Decision, error) {
	p, err := e.Plan(r)
	if err != nil {
		return Decision{}, err
	}
	return p.Decide(ctx)
}

// Plan checks a request and finds its limits.
func (e *Engine) Plan(r Request) (*Plan, error) {
	if len(r.ID) > MaxID || !utf8.ValidString(r.ID) {
		return nil, fmt.Errorf("%w: a request ID is text of at most %d bytes", policy.ErrInvalid, MaxID)
	}
	if r.Cost < 1 {
		return nil, fmt.Errorf("%w: cost must be at least 1", policy.ErrInvalid)
	}
	applied, err := e.policies.Match(r.Descriptors, r.Credential)
	if err != nil {
		return nil, err
	}
	if len(applied) == 0 {
		return &Plan{known: Decision{Allowed: e.policies.NoPolicyAllows(), Reason: NoPolicy}}, nil
	}
	counted := applied[:0]
	for _, a := range applied {
		if !a.Exempt {
			counted = append(counted, a)
		}
	}
	if len(counted) == 0 {
		return &Plan{known: Decision{Allowed: true, Reason: Exempt}}, nil
	}
	parts, err := e.split(counted, r)
	if err != nil {
		return nil, err
	}
	return &Plan{engine: e, counted: counted, parts: parts}, nil
}

// Keys are the places that the request changes. Two plans without a common key
// do not affect each other.
func (p *Plan) Keys() []string {
	var keys []string
	for _, part := range p.parts {
		for _, c := range part.request.Counts {
			keys = append(keys, c.Key)
		}
		if part.request.Record != "" {
			keys = append(keys, part.request.Record)
		}
	}
	return keys
}

func (p *Plan) decide(ctx context.Context) (Decision, error) {
	if len(p.parts) == 0 {
		return p.known, nil
	}
	e, counted, parts := p.engine, p.counted, p.parts
	wait := e.fresh.Wait()
	demand := make([]int64, len(counted))
	for _, p := range parts {
		p.request.Known = wait > 0
		for i, m := range p.members {
			demand[m] = e.demand.Seen(p.request.Counts[i].Key)
			p.request.Demand = demand[m] // matters only for a budget, which is a part of its own
		}
	}
	ask := func(part *part) {
		if part.err = errOld; !p.old {
			part.answer, part.err = part.backend.Decide(ctx, part.request)
		}
	}
	var wg sync.WaitGroup
	for _, part := range parts[1:] {
		wg.Go(func() { ask(part) })
	}
	ask(parts[0])
	wg.Wait()

	d := Decision{Reason: WithinQuota, Limits: make([]Limit, len(counted))}
	var failed error
	usedUp, tooNew := false, false
	for _, p := range parts {
		if p.away() {
			d.Degraded, d.Cause = true, errors.Join(d.Cause, p.err)
			continue
		}
		if p.tooNew() {
			tooNew = true
			for _, m := range p.members {
				c := counted[m]
				d.Limits[m] = Limit{Policy: c.Policy.ID, Rule: c.Rule, Capacity: c.Limit.Capacity(), Retry: wait, At: time.Now(), New: true}
			}
			continue
		}
		failed = errors.Join(failed, p.err)
		usedUp = usedUp || p.err == nil && !p.answer.Allowed
		d.Repeated = d.Repeated || p.answer.Repeated
		d.Created += p.answer.Created
	}
	if d.Created > 0 {
		e.fresh.Spend(d.Created)
	}
	d.Allowed = failed == nil && !usedUp && !tooNew
	switch {
	case usedUp:
		d.Reason = QuotaExceeded
	case tooNew:
		d.Reason = TooManyKeys
	case d.Degraded:
		d.Reason = Unavailable
		if p.old {
			d.Reason = PolicyStale
		}
	}
	if d.Degraded && failed == nil {
		e.fallBack(&d, counted, parts)
	}
	if !d.Allowed {
		e.giveBack(ctx, parts)
	}
	if failed != nil {
		return Decision{}, failed
	}
	for _, p := range parts {
		if p.err != nil { // filled in already
			continue
		}
		for i, m := range p.members {
			a, c := p.answer.Limits[i], counted[m]
			if a.Unasked {
				continue
			}
			d.Limits[m] = Limit{Policy: c.Policy.ID, Rule: c.Rule, Allowed: a.Allowed, Capacity: c.Limit.Capacity(),
				Remaining: a.Remaining, Retry: time.Duration(a.Retry) * time.Microsecond, Reset: time.Duration(a.Reset) * time.Microsecond, At: time.UnixMicro(a.At)}
		}
	}
	for i := range d.Limits {
		d.Limits[i].Hot = demand[i] >= resilience.Hot
	}
	d.Limits = slices.DeleteFunc(d.Limits, func(l Limit) bool { return l.Policy == "" })
	return d, nil
}

// pauseClosed is what a caller is told to wait while a backend is away. Nobody
// knows how long that will be.
const pauseClosed = time.Second

// fallBack fills in the limits that could not be asked, each by the failure
// mode of its policy. The memory of the node counts only if all others allow.
func (e *Engine) fallBack(d *Decision, counted []policy.Applied, parts []*part) {
	var local []algorithm.Count
	var where []int
	var cost int64
	for _, p := range parts {
		if !p.away() {
			continue
		}
		cost = p.request.Cost
		for _, m := range p.members {
			c := counted[m]
			l := &d.Limits[m]
			*l = Limit{Policy: c.Policy.ID, Rule: c.Rule, Capacity: c.Limit.Capacity(), At: time.Now(), Degraded: true}
			switch {
			case c.Policy.Profile == policy.Strict: // whatever else it says
				l.Retry = pauseClosed
			case c.Policy.OnFailure.Mode == "open":
				l.Allowed = true
			case c.Policy.OnFailure.Mode == "local":
				l.Allowed, l.Capacity = true, c.Local.Capacity()
				local, where = append(local, algorithm.Count{Key: c.Key, Limit: c.Local}), append(where, m)
			default:
				l.Retry = pauseClosed
			}
			d.Allowed = d.Allowed && l.Allowed
		}
	}
	if len(local) == 0 {
		return
	}
	all, allowed := e.local.Decide(local, cost, d.Allowed)
	for i, a := range all {
		l := &d.Limits[where[i]]
		l.Allowed, l.Remaining, l.Retry, l.Reset = a.Allowed, a.Remaining, time.Duration(a.Retry)*time.Microsecond, time.Duration(a.Reset)*time.Microsecond
		if !a.Allowed && l.Retry == 0 {
			l.Retry = pauseClosed // too large for this node, or its memory is full
		}
	}
	d.Allowed = d.Allowed && allowed
}

// split groups limits by backend, and by partition where one step cannot
// cross partitions. A policy with atomic accounting never ends up in more than
// one part: policy.Compile refuses such a set.
func (e *Engine) split(counted []policy.Applied, r Request) ([]*part, error) {
	var parts []*part
	byPlace := map[string]*part{}
	for i, a := range counted {
		b, ok := e.backends[a.Policy.Profile]
		if !ok {
			return nil, fmt.Errorf("no backend for the profile %s", a.Policy.Profile)
		}
		place := string(b.Profile())
		if b.OnePartition() {
			place += a.Key[:strings.Index(a.Key, "}")]
		}
		if b.Profile() == policy.Leased {
			place += a.Key // each has its own budget
		}
		p := byPlace[place]
		if p == nil {
			p = &part{backend: b, request: algorithm.Request{Cost: r.Cost}}
			byPlace[place] = p
			parts = append(parts, p)
		}
		p.request.Counts = append(p.request.Counts, algorithm.Count{Key: a.Key, Limit: a.Limit})
		p.members = append(p.members, i)
	}
	id := r.ID
	if id != "" {
		id = "caller:" + id
	} else if len(parts) > 1 {
		id = "seki:" + rand.Text() // so that nothing is given back twice
	}
	for _, p := range parts {
		if err := p.request.Validate(); err != nil { // before any part counts
			return nil, err
		}
		if id != "" {
			p.request.Record = e.policies.Record(p.request.Counts[0].Key, id)
			p.request.Asks = e.policies.Asks(counted, r.Cost)
			p.request.Own = r.ID == ""
		}
	}
	return parts, nil
}

// giveBack takes back the parts that counted, after another one refused or
// failed. If that fails, quota is lost for a while: others may be refused, but
// nobody gets too much.
func (e *Engine) giveBack(ctx context.Context, parts []*part) {
	if len(parts) == 1 {
		return // all or nothing already
	}
	// The caller may be gone, but the others should not pay for that.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, p := range parts {
		if p.err == nil && p.answer.Allowed {
			wg.Go(func() {
				// Nothing to do about an error: the quota comes back with time.
				_, _ = p.backend.GiveBack(ctx, p.request, p.answer)
			})
		}
	}
	wg.Wait()
}
