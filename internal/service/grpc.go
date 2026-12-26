package service

import (
	"context"
	"crypto/x509"
	"errors"

	envoy "github.com/envoyproxy/go-control-plane/envoy/service/ratelimit/v3"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/Siddhesh-source/seki/internal/decision"
	pb "github.com/Siddhesh-source/seki/sdk/go/sekiv1"
)

var codeOf = map[Code]codes.Code{
	Invalid: codes.InvalidArgument, Unauthenticated: codes.Unauthenticated, Forbidden: codes.PermissionDenied,
	Conflict: codes.AlreadyExists, Deadline: codes.DeadlineExceeded, Overloaded: codes.ResourceExhausted,
	Unavailable: codes.Unavailable, Internal: codes.Internal, Over: codes.NotFound,
}

var reasonOf = map[decision.Reason]pb.Reason{
	decision.WithinQuota: pb.Reason_REASON_WITHIN_QUOTA, decision.QuotaExceeded: pb.Reason_REASON_QUOTA_EXCEEDED,
	decision.Exempt: pb.Reason_REASON_EXEMPT, decision.NoPolicy: pb.Reason_REASON_NO_POLICY,
	decision.Unavailable: pb.Reason_REASON_BACKEND_UNAVAILABLE, decision.TooManyKeys: pb.Reason_REASON_CARDINALITY_LIMIT,
	decision.PolicyStale: pb.Reason_REASON_POLICY_STALE,
}

type grpcServer struct {
	pb.UnimplementedDecisionServiceServer
	s *Service
}

// RegisterGRPC serves api/proto/seki/v1, and the protocol of Envoy.
func (s *Service) RegisterGRPC(r grpc.ServiceRegistrar) {
	g := grpcServer{s: s}
	pb.RegisterDecisionServiceServer(r, g)
	pb.RegisterLeaseServiceServer(r, leaseServer{g: g})
	envoy.RegisterRateLimitServiceServer(r, envoyServer{g: g})
}

func (g grpcServer) Decide(ctx context.Context, r *pb.DecideRequest) (out *pb.DecideResponse, err error) {
	in, c, failed := g.enter(ctx)
	defer g.leave(ctx, in, &err)
	if failed != nil {
		return nil, failed
	}
	o := g.s.decide(ctx, in, c, fromGRPC(r))
	if o.Err != nil {
		return nil, o.Err
	}
	return toGRPC(o), nil
}

func (g grpcServer) DecideBatch(ctx context.Context, r *pb.DecideBatchRequest) (out *pb.DecideBatchResponse, err error) {
	in, c, failed := g.enter(ctx)
	defer g.leave(ctx, in, &err)
	if failed != nil {
		return nil, failed
	}
	if len(r.Items) > MaxBatch {
		r.Items = r.Items[:MaxBatch+1] // enough to be refused
	}
	qs := make([]Question, len(r.Items))
	for i, q := range r.Items {
		qs[i] = fromGRPC(q)
	}
	all, failed := g.s.batch(ctx, in, c, qs)
	if failed != nil {
		return nil, failed
	}
	out = &pb.DecideBatchResponse{Results: make([]*pb.BatchResult, len(all))}
	for i, o := range all {
		if o.Err != nil {
			out.Results[i] = &pb.BatchResult{Result: &pb.BatchResult_Error{Error: &pb.Error{Code: string(o.Err.Code), Message: o.Err.Text}}}
		} else {
			out.Results[i] = &pb.BatchResult{Result: &pb.BatchResult_Decision{Decision: toGRPC(o)}}
		}
	}
	return out, nil
}

// carrier reads the headers that belong to a trace.
type carrier metadata.MD

func (c carrier) Get(k string) string {
	if v := metadata.MD(c).Get(k); len(v) > 0 {
		return v[0]
	}
	return ""
}
func (c carrier) Set(string, string) {}
func (c carrier) Keys() []string     { return nil }

// enter names a call and finds its client.
func (g grpcServer) enter(ctx context.Context) (call, *Client, *Error) {
	md, _ := metadata.FromIncomingContext(ctx)
	in := arrive("grpc", trace.SpanContextFromContext(propagation.TraceContext{}.Extract(ctx, carrier(md))))
	var cert *x509.Certificate
	if p, ok := peer.FromContext(ctx); ok {
		if t, ok := p.AuthInfo.(credentials.TLSInfo); ok && len(t.State.VerifiedChains) > 0 {
			cert = t.State.PeerCertificates[0]
		}
	}
	var c *Client
	err := &Error{Code: Unauthenticated, Text: "no valid credential"}
	if token, ok := bearer(md.Get("authorization")); ok {
		c, err = g.s.authenticate(token, cert)
	}
	if err != nil {
		g.s.tel.record(in, "", nil, Outcome{Err: err})
	}
	return in, c, err
}

// leave turns our errors, and bugs, into a status.
func (g grpcServer) leave(ctx context.Context, in call, err *error) {
	if v := recover(); v != nil {
		*err = g.s.bug(in, v)
	}
	_ = grpc.SetHeader(ctx, metadata.Pairs("x-correlation-id", in.id)) // fails only without a connection
	var e *Error
	if errors.As(*err, &e) {
		s := status.New(codeOf[e.Code], e.Text)
		if with, bad := s.WithDetails(&errdetails.ErrorInfo{Reason: string(e.Code), Domain: "seki",
			Metadata: map[string]string{"correlation_id": in.id}}); bad == nil {
			s = with
		}
		*err = s.Err()
	}
}

func fromGRPC(r *pb.DecideRequest) Question {
	cost := int64(1)
	if r != nil && r.Cost != nil {
		cost = r.GetCost()
	}
	return Question{r.GetRequestId(), r.GetNamespace(), r.GetDescriptors(), cost}
}

func toGRPC(o Outcome) *pb.DecideResponse {
	d := o.Decision
	r := &pb.DecideResponse{PolicyVersion: d.Version, Allowed: d.Allowed, Reason: reasonOf[d.Reason], Degraded: d.Degraded, Limits: make([]*pb.LimitResult, len(d.Limits))}
	if l := deciding(d); l != nil {
		r.Limit, r.Remaining, r.RetryAfterMs, r.PolicyId = l.Capacity, l.Remaining, millis(l.Retry), l.Policy
	}
	for i, l := range d.Limits {
		r.Limits[i] = &pb.LimitResult{PolicyId: l.Policy, Rule: l.Rule, Allowed: l.Allowed, Limit: l.Capacity,
			Remaining: l.Remaining, RetryAfterMs: millis(l.Retry), ResetAfterMs: millis(l.Reset), Degraded: l.Degraded}
	}
	return r
}
