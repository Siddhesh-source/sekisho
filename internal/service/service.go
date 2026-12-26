// Package service answers callers. REST and gRPC only translate: what is
// asked, who may ask and what an answer means is decided here once.
//
// docs/API.md is the contract.
package service

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/decision"
	"github.com/Siddhesh-source/seki/internal/policy"
	"github.com/Siddhesh-source/seki/internal/resilience"
)

// MaxBatch is the largest number of decisions in one batch.
const MaxBatch = 100

// together is how many of them are under way at once. A batch takes only so
// many places, so that a node with few of them can still answer it.
const together = 16

// Code says why there is no decision.
type Code string

// Codes of docs/API.md §1.
const (
	Invalid         Code = "INVALID_REQUEST"
	Unauthenticated Code = "UNAUTHENTICATED"
	Forbidden       Code = "FORBIDDEN"
	Conflict        Code = "REQUEST_ID_CONFLICT"
	Deadline        Code = "DEADLINE_EXCEEDED"
	Overloaded      Code = "OVERLOADED"
	Unavailable     Code = "UNAVAILABLE"
	Internal        Code = "INTERNAL"
)

// Error is the answer to a request without a decision.
type Error struct {
	Code  Code
	Text  string // for the caller; holds no descriptor value
	cause error  // for the log
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Text }

// Question is what a caller sends.
type Question struct {
	ID          string
	Namespace   string // may be empty if the client has only one
	Descriptors map[string]string
	Cost        int64
}

// Outcome is a decision or an error.
type Outcome struct {
	Decision decision.Decision
	Err      *Error
}

// Service decides for authenticated clients.
type Service struct {
	tenants atomic.Pointer[map[string]*tenant] // by namespace
	adding  sync.Mutex                         // of tenants
	share   float64
	clients atomic.Pointer[Clients]
	tel     *Telemetry
	timeout time.Duration
	most    int64
	running atomic.Int64
	holders *Holders // nil without Redis
}

// tenant is one namespace, with its own share of the places for decisions.
type tenant struct {
	name    string
	release atomic.Pointer[decision.Release]
	most    int64
	running atomic.Int64
}

// called is the name of the namespace, if there is one.
func (t *tenant) called() string {
	if t == nil {
		return ""
	}
	return t.name
}

// New returns a service. A decision takes at most timeout, and at most this
// many are under way at once, of which one namespace gets a share.
func New(releases map[string]*decision.Release, clients *Clients, tel *Telemetry, timeout time.Duration, most int, share float64) *Service {
	s := &Service{share: share, tel: tel, timeout: timeout, most: int64(most)}
	s.tenants.Store(&map[string]*tenant{})
	for name, r := range releases {
		s.SetRelease(name, r)
	}
	s.clients.Store(clients)
	tel.running(func() float64 { return float64(s.running.Load()) })
	return s
}

// SetRelease changes what a namespace enforces, or adds a namespace. Requests
// that were let in finish with the release they began with.
func (s *Service) SetRelease(namespace string, r *decision.Release) {
	s.adding.Lock()
	defer s.adding.Unlock()
	now := *s.tenants.Load()
	if t := now[namespace]; t != nil {
		t.release.Store(r)
		return
	}
	t := &tenant{name: namespace, most: max(1, int64(float64(s.most)*s.share))}
	t.release.Store(r)
	next := maps.Clone(now) // others are reading now
	next[namespace] = t
	s.tenants.Store(&next)
}

// SetClients replaces the credentials. Requests that were let in go on.
func (s *Service) SetClients(c *Clients) { s.clients.Store(c) }

func (s *Service) authenticate(token string, cert *x509.Certificate) (*Client, *Error) {
	if c := s.clients.Load().find(token, cert, time.Now()); c != nil {
		return c, nil
	}
	return nil, &Error{Code: Unauthenticated, Text: "no valid credential"}
}

// enter takes n of the places for decisions, or none.
func (s *Service) enter(n int) (leave func(), err *Error) {
	return take(&s.running, n, s.most, "too many decisions under way")
}

func (t *tenant) enter() (leave func(), err *Error) {
	return take(&t.running, 1, t.most, "this namespace has too many decisions under way")
}

func take(running *atomic.Int64, n int, most int64, full string) (leave func(), err *Error) {
	if running.Add(int64(n)) > most {
		running.Add(int64(-n))
		return nil, &Error{Code: Overloaded, Text: full}
	}
	return func() { running.Add(int64(-n)) }, nil
}

func (s *Service) decide(ctx context.Context, in call, c *Client, q Question) Outcome {
	leave, full := s.enter(1)
	if full != nil {
		s.tel.record(in, "", nil, Outcome{Err: full})
		return Outcome{Err: full}
	}
	defer leave()
	limited, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	p, t, err := s.plan(c, q)
	if err != nil {
		s.tel.record(in, t.called(), nil, Outcome{Err: err})
		return Outcome{Err: err}
	}
	return s.count(ctx, limited, in, t, p)
}

// count makes one planned decision, if the namespace has room in its share.
// The caller waits on ctx; limited ends no later.
func (s *Service) count(ctx, limited context.Context, in call, t *tenant, p *decision.Plan) Outcome {
	leave, full := t.enter()
	if full != nil {
		s.tel.record(in, t.name, nil, Outcome{Err: full})
		return Outcome{Err: full}
	}
	defer leave()
	limited, seen := watch(limited)
	d, err := p.Decide(limited)
	out := Outcome{d, explain(ctx, err)}
	s.tel.record(in, t.name, seen, out)
	return out
}

// batch answers each question on its own. Those that count on the same key are
// decided in their order, the others at the same time.
func (s *Service) batch(ctx context.Context, in call, c *Client, qs []Question) ([]Outcome, *Error) {
	refuse := func(err *Error) ([]Outcome, *Error) {
		s.tel.record(in, "", nil, Outcome{Err: err})
		return nil, err
	}
	if len(qs) == 0 || len(qs) > MaxBatch {
		return refuse(&Error{Code: Invalid, Text: fmt.Sprintf("a batch has 1 to %d items", MaxBatch)})
	}
	width := min(len(qs), together)
	leave, full := s.enter(width)
	if full != nil {
		return refuse(full)
	}
	defer leave()
	limited, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	out := make([]Outcome, len(qs))
	places := make(chan struct{}, width)
	last := map[string]chan struct{}{} // by key: the latest item that uses it
	var wg sync.WaitGroup
	for i, q := range qs {
		p, t, err := s.plan(c, q)
		if err != nil {
			out[i] = Outcome{Err: err}
			s.tel.record(in, t.called(), nil, out[i])
			continue
		}
		keys := p.Keys()
		if q.ID != "" {
			keys = append(keys, "id:"+t.name+":"+q.ID) // the same ID for something else
		}
		done := make(chan struct{})
		var before []chan struct{}
		for _, k := range keys {
			if b := last[k]; b != nil && b != done {
				before = append(before, b)
			}
			last[k] = done
		}
		wg.Go(func() {
			defer close(done)
			for _, b := range before {
				<-b // ends in time: every decision has the deadline of the batch
			}
			places <- struct{}{} // never held by one that still waits for others
			defer func() { <-places }()
			// Ask the clock: a connection can notice the deadline a moment before
			// the context does.
			if end, _ := limited.Deadline(); limited.Err() != nil || !time.Now().Before(end) {
				out[i] = Outcome{Err: &Error{Code: Deadline, Text: "the batch ran out of time; this item did not count"}}
				s.tel.record(in, t.name, nil, out[i])
				return
			}
			out[i] = s.count(ctx, limited, in, t, p)
		})
	}
	wg.Wait()
	return out, nil
}

// plan checks what a client asks for, and says which namespace that is, if any.
func (s *Service) plan(c *Client, q Question) (*decision.Plan, *tenant, *Error) {
	t, err := s.tenant(c, q.Namespace)
	if err != nil {
		return nil, t, err
	}
	p, bad := t.release.Load().Plan(decision.Request{ID: q.ID, Credential: c.Name, Descriptors: q.Descriptors, Cost: q.Cost})
	return p, t, explain(context.Background(), bad)
}

// tenant finds the namespace that a client means. One that does not exist and
// one that belongs to others look the same.
func (s *Service) tenant(c *Client, namespace string) (*tenant, *Error) {
	if namespace == "" {
		if len(c.Namespaces) != 1 {
			return nil, &Error{Code: Invalid, Text: "this credential is good for several namespaces; name one"}
		}
		namespace = c.Namespaces[0]
	}
	t := (*s.tenants.Load())[namespace]
	if t == nil || !slices.Contains(c.Namespaces, namespace) { // a client can be there before the first policies
		return nil, &Error{Code: Forbidden, Text: "this credential is not good for that namespace"}
	}
	return t, nil
}

// explain turns an error into what the caller of ctx is told.
func explain(ctx context.Context, err error) *Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, policy.ErrInvalid), errors.Is(err, algorithm.ErrInvalid):
		return &Error{Invalid, err.Error(), err}
	case errors.Is(err, algorithm.ErrConflict):
		return &Error{Conflict, "this request ID was used for something else", err}
	case ctx.Err() != nil:
		return &Error{Deadline, "the caller stopped waiting; the request may have counted", err}
	case errors.Is(err, resilience.ErrBusy):
		return &Error{Overloaded, "too many decisions wait for a backend", err}
	}
	return &Error{Unavailable, "a backend did not answer; the request may have counted", err}
}

// deciding returns the limit that an answer is about: after a refusal the one
// with the longest wait, else the one with the least left. A quota that is
// known to be used up comes before a limit that could not be asked. It is nil
// if nothing was counted.
func deciding(d decision.Decision) *decision.Limit {
	var best *decision.Limit
	for i := range d.Limits {
		l := &d.Limits[i]
		switch {
		case l.Allowed != d.Allowed, (l.Degraded || l.New) && d.Reason == decision.QuotaExceeded, l.Degraded && d.Reason == decision.TooManyKeys:
		case best == nil,
			!d.Allowed && l.Retry > best.Retry,
			d.Allowed && float64(l.Remaining)/float64(l.Capacity) < float64(best.Remaining)/float64(best.Capacity):
			best = l
		}
	}
	return best
}

// millis rounds up, so that nobody comes back too early.
func millis(d time.Duration) int64 { return int64((d + time.Millisecond - 1) / time.Millisecond) }
