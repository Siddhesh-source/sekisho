package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Siddhesh-source/seki/internal/lease"
	"github.com/Siddhesh-source/seki/internal/policy"
	"github.com/Siddhesh-source/seki/internal/resilience"
	pb "github.com/Siddhesh-source/seki/sdk/go/sekiv1"
)

// Over means that a place has ended.
const Over Code = "LEASE_OVER"

// Holders are the places for work in progress, behind the gate of their Redis.
type Holders struct {
	Places *lease.Places
	Gate   *resilience.Gate
}

// SetHolders brings the places. Without them, no policy can ask for any.
func (s *Service) SetHolders(h *Holders) { s.holders = h }

// hold does one thing with a place. Without an answer of Redis it fails: a
// guess could let too many work. do returns what the caller is told, and the
// error of Redis if there was one.
func (s *Service) hold(ctx context.Context, c *Client, namespace, what string,
	name func(*tenant) (policy.Place, error), do func(context.Context, policy.Place) (*Error, error)) *Error {
	outcome, called := "done", ""
	defer func() { s.tel.leases.WithLabelValues(called, what, outcome).Inc() }()
	err := func() *Error {
		leave, full := s.enter(1)
		if full != nil {
			return full
		}
		defer leave()
		t, err := s.tenant(c, namespace)
		if err != nil {
			return err
		}
		called = t.name
		out, full := t.enter()
		if full != nil {
			return full
		}
		defer out()
		p, bad := name(t)
		if bad != nil {
			return explain(ctx, bad)
		}
		limited, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		var told *Error
		bad = s.holders.Gate.Call(limited, t.name, func(ctx context.Context) (err error) {
			told, err = do(ctx, p)
			return err
		})
		switch {
		case told != nil:
			return told
		case bad != nil && ctx.Err() == nil && !errors.Is(bad, resilience.ErrBusy):
			return &Error{Unavailable, "Redis did not answer; a place may have been taken, and ends by itself", bad}
		}
		return explain(ctx, bad)
	}()
	if err != nil {
		outcome = string(err.Code)
	}
	return err
}

func (s *Service) acquire(ctx context.Context, c *Client, r *pb.AcquireLeaseRequest) (*pb.AcquireLeaseResponse, *Error) {
	out := &pb.AcquireLeaseResponse{}
	err := s.hold(ctx, c, r.GetNamespace(), "acquire", func(t *tenant) (policy.Place, error) {
		return t.release.Load().Engine.NewPlace(r.GetPolicyId(), r.GetDescriptors())
	}, func(ctx context.Context, p policy.Place) (*Error, error) {
		got, err := s.holders.Places.Take(ctx, p.Key, p.Name, p.Time, p.Limit)
		if err != nil {
			return nil, err
		}
		out.Acquired, out.Limit = got.Held, p.Limit
		if got.Held {
			out.LeaseId, out.FencingNumber, out.EndsAfterMs, out.Remaining = p.ID, got.Number, p.Time.Milliseconds(), got.Left
		} else {
			out.RetryAfterMs = millis(got.Wait)
		}
		return nil, nil
	})
	return out, err
}

func old(id string) func(*tenant) (policy.Place, error) {
	return func(t *tenant) (policy.Place, error) { return t.release.Load().Engine.OldPlace(id) }
}

func (s *Service) renew(ctx context.Context, c *Client, r *pb.RenewLeaseRequest) (last time.Duration, _ *Error) {
	over := &Error{Code: Over, Text: "this place is over; stop the work"}
	return last, s.hold(ctx, c, r.GetNamespace(), "renew", old(r.GetLeaseId()), func(ctx context.Context, p policy.Place) (*Error, error) {
		if last = p.Time; last == 0 { // the policy is gone
			return over, nil
		}
		ok, err := s.holders.Places.Renew(ctx, p.Key, p.Name, p.Time)
		if err == nil && !ok {
			return over, nil
		}
		return nil, err
	})
}

func (s *Service) free(ctx context.Context, c *Client, r *pb.ReleaseLeaseRequest) *Error {
	return s.hold(ctx, c, r.GetNamespace(), "release", old(r.GetLeaseId()), func(ctx context.Context, p policy.Place) (*Error, error) {
		return nil, s.holders.Places.Free(ctx, p.Key, p.Name)
	})
}

// leases adds the calls for places to REST.
func (s *Service) leases(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/leases", s.rest(func(w http.ResponseWriter, r *http.Request, _ call, c *Client) *Error {
		var q struct {
			Namespace   string            `json:"namespace"`
			Policy      string            `json:"policy_id"`
			Descriptors map[string]string `json:"descriptors"`
		}
		if err := read(w, r, maxBody, &q); err != nil {
			return err
		}
		got, err := s.acquire(r.Context(), c, &pb.AcquireLeaseRequest{Namespace: q.Namespace, PolicyId: q.Policy, Descriptors: q.Descriptors})
		if err == nil {
			answer(w, http.StatusOK, "application/json", map[string]any{"acquired": got.Acquired, "lease_id": got.LeaseId,
				"fencing_number": got.FencingNumber, "ends_after_ms": got.EndsAfterMs, "limit": got.Limit,
				"remaining": got.Remaining, "retry_after_ms": got.RetryAfterMs})
		}
		return err
	}))
	mux.HandleFunc("POST /v1/leases/{call}", s.rest(func(w http.ResponseWriter, r *http.Request, _ call, c *Client) *Error {
		id, ok := strings.CutSuffix(r.PathValue("call"), ":renew")
		if !ok {
			return &Error{Code: Invalid, Text: "only :renew can be called on a place"}
		}
		last, err := s.renew(r.Context(), c, &pb.RenewLeaseRequest{Namespace: r.URL.Query().Get("namespace"), LeaseId: id})
		if err == nil {
			answer(w, http.StatusOK, "application/json", map[string]any{"ends_after_ms": last.Milliseconds()})
		}
		return err
	}))
	mux.HandleFunc("DELETE /v1/leases/{id}", s.rest(func(w http.ResponseWriter, r *http.Request, _ call, c *Client) *Error {
		err := s.free(r.Context(), c, &pb.ReleaseLeaseRequest{Namespace: r.URL.Query().Get("namespace"), LeaseId: r.PathValue("id")})
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
		}
		return err
	}))
}
