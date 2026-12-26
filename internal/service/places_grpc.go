package service

import (
	"context"
	"time"

	pb "github.com/Siddhesh-source/seki/sdk/go/sekiv1"
)

type leaseServer struct {
	pb.UnimplementedLeaseServiceServer
	g grpcServer
}

func (l leaseServer) AcquireLease(ctx context.Context, r *pb.AcquireLeaseRequest) (out *pb.AcquireLeaseResponse, err error) {
	in, c, failed := l.g.enter(ctx)
	defer l.g.leave(ctx, in, &err)
	if failed == nil {
		out, failed = l.g.s.acquire(ctx, c, r)
	}
	if failed != nil {
		return nil, failed
	}
	return out, nil
}

func (l leaseServer) RenewLease(ctx context.Context, r *pb.RenewLeaseRequest) (_ *pb.RenewLeaseResponse, err error) {
	in, c, failed := l.g.enter(ctx)
	defer l.g.leave(ctx, in, &err)
	var last time.Duration
	if failed == nil {
		last, failed = l.g.s.renew(ctx, c, r)
	}
	if failed != nil {
		return nil, failed
	}
	return &pb.RenewLeaseResponse{EndsAfterMs: last.Milliseconds()}, nil
}

func (l leaseServer) ReleaseLease(ctx context.Context, r *pb.ReleaseLeaseRequest) (_ *pb.ReleaseLeaseResponse, err error) {
	in, c, failed := l.g.enter(ctx)
	defer l.g.leave(ctx, in, &err)
	if failed == nil {
		failed = l.g.s.free(ctx, c, r)
	}
	if failed != nil {
		return nil, failed
	}
	return &pb.ReleaseLeaseResponse{}, nil
}
