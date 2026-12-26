package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	sdk "go.opentelemetry.io/otel/sdk/trace"
	"golang.org/x/net/netutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"

	"github.com/Siddhesh-source/seki/internal/control"
	"github.com/Siddhesh-source/seki/internal/decision"
	"github.com/Siddhesh-source/seki/internal/lease"
	"github.com/Siddhesh-source/seki/internal/policy"
	"github.com/Siddhesh-source/seki/internal/resilience"
	"github.com/Siddhesh-source/seki/internal/service"
	"github.com/Siddhesh-source/seki/internal/storage"
)

const (
	maxConnections = 10_000 // on each address
	lastWait       = 10 * time.Second
)

// Node is one running server.
type Node struct {
	REST, GRPC, Admin, Control string // where it listens

	log      *slog.Logger
	drain    time.Duration
	ready    atomic.Bool
	rest     *http.Server
	grpc     *grpc.Server
	health   *health.Server
	admin    *http.Server
	api      *control.API // for operators, or nil
	control  *http.Server
	tel      *service.Telemetry
	backends []storage.Backend
	gates    []*resilience.Gate // one for each backend
	budgets  *lease.Budgets
	holders  *service.Holders
	returned chan struct{}  // closed when they were given back
	key      []byte         // hashes what callers send
	store    *control.Store // of policies, or nil
	failed   chan error
	stop     context.CancelFunc // of the work in the background
}

// Start opens everything and begins to answer. The exporter of traces is only
// for tests; nil means the one in the configuration.
func Start(ctx context.Context, c *Config, log *slog.Logger, traces sdk.SpanExporter) (_ *Node, err error) {
	n := &Node{log: log, drain: time.Duration(c.Drain), failed: make(chan error, 4), budgets: lease.NewBudgets(), returned: make(chan struct{})}
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	n.stop = stop
	go func() {
		defer close(n.returned)
		n.budgets.Run(work)
	}()
	defer func() {
		if err != nil {
			stop()
			<-n.returned
			for _, b := range n.backends {
				b.Close()
			}
			if n.store != nil {
				n.store.Close()
			}
		}
	}()

	to := service.TraceOptions{Exporter: traces}
	if c.Traces != nil {
		to.Share, to.Slow = c.Traces.Share, time.Duration(c.Traces.Slow)
		if traces == nil {
			o := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(c.Traces.Endpoint)}
			if c.Traces.Plaintext {
				o = append(o, otlptracegrpc.WithInsecure())
			}
			if to.Exporter, err = otlptracegrpc.New(work, o...); err != nil {
				return nil, fmt.Errorf("traces: %w", err)
			}
		}
	}
	n.tel = service.NewTelemetry(log, to)
	n.tel.Budgets(n.budgets)

	releases, err := n.open(ctx, work, c)
	if err != nil {
		return nil, err
	}
	known := func(namespace string) bool { return c.Control != nil || releases[namespace] != nil }
	var svc *service.Service
	clients := &watched{what: "clients", paths: []string{c.Clients}, use: func(b [][]byte) error {
		all, err := service.ParseClients(b[0], known)
		if err != nil {
			return err
		}
		if svc == nil {
			svc = service.New(releases, all, n.tel, time.Duration(c.Timeout), c.MaxInFlight, c.Share)
			svc.SetHolders(n.holders)
		} else {
			svc.SetClients(all)
		}
		return nil
	}}
	groups := []*watched{clients}
	if c.Control != nil && c.Control.Listen != "" {
		n.api = &control.API{Log: log, Compile: func(s *policy.Set) (*policy.Compiled, []policy.Problem) {
			return policy.Compile(s, n.offers(), n.key)
		}}
		groups = append(groups, &watched{what: "operators", paths: []string{c.Control.Operators}, use: func(b [][]byte) error {
			all, err := control.ParseOperators(b[0])
			if err == nil {
				n.api.SetOperators(all)
			}
			return err
		}})
	}
	id := &identity{}
	if c.TLS != nil {
		paths := []string{c.TLS.Certificate, c.TLS.Key}
		if c.TLS.ClientCA != "" {
			paths = append(paths, c.TLS.ClientCA)
		}
		id.require = c.TLS.RequireClientCert
		groups = append(groups, &watched{what: "certificates", paths: paths, use: id.set})
	}
	for _, g := range groups {
		if _, err := g.load(); err != nil {
			return nil, err
		}
	}
	if c.Control != nil {
		if err := n.follow(ctx, work, c, svc); err != nil {
			return nil, err
		}
	}
	if err := n.listen(ctx, c, svc, id); err != nil {
		return nil, err
	}
	go keepLoading(work, log, groups...)
	n.ready.Store(true)
	log.Info("ready", "rest", n.REST, "grpc", n.GRPC, "admin", n.Admin)
	return n, nil
}

// open connects to the backends and builds a release for each namespace.
func (n *Node) open(ctx, work context.Context, c *Config) (map[string]*decision.Release, error) {
	timeout := time.Duration(c.Timeout)
	if c.Redis != nil {
		o := storage.RedisOptions{Addrs: c.Redis.Addresses, Master: c.Redis.Master, Cluster: c.Redis.Cluster,
			Username: c.Redis.Username, Pool: c.Redis.Pool, Timeout: timeout}
		var err error
		if c.Redis.PasswordFile != "" {
			if o.Password, err = secret(c.Redis.PasswordFile); err != nil {
				return nil, err
			}
		}
		if c.Redis.CA != "" {
			if o.TLS, err = trust(c.Redis.CA); err != nil {
				return nil, err
			}
		}
		r, err := storage.NewRedis(o)
		if err != nil {
			return nil, err
		}
		if err := n.add(work, "redis", r, c.Redis.Pool, time.Duration(c.Redis.Timeout)); err != nil {
			return nil, err
		}
		n.holders = &service.Holders{Places: lease.NewPlaces(r.Client()), Gate: n.gates[0]}
	}
	if c.Postgres != nil {
		dsn, err := secret(c.Postgres.DSNFile)
		if err != nil {
			return nil, err
		}
		p, err := storage.NewPostgres(work, storage.PostgresOptions{DSN: dsn, Pool: c.Postgres.Pool, Timeout: timeout})
		if err != nil {
			return nil, err
		}
		if err := n.add(work, "postgres", p, c.Postgres.Pool, time.Duration(c.Postgres.Timeout)); err != nil {
			return nil, err
		}
		go n.clean(work, p)
	}
	key, err := secret(c.KeySecretFile)
	if err != nil {
		return nil, err
	}
	n.key = []byte(key)
	return n.files(c.Policies)
}

// offers is what policies may ask for. Budgets come from Redis if there is one.
func (n *Node) offers() policy.Backend {
	return decision.Offers(append(slices.Clone(n.backends), n.budgets.For(n.backends[0]))...)
}

// add puts a gate before a backend. It has as many places as the pool has
// connections, so nobody waits in the pool, where turns are not taken.
//
// A backend that is away does not keep the node from starting: failure modes
// decide until it is there and has passed its check. One that is set up wrongly
// does.
func (n *Node) add(work context.Context, name string, b storage.Backend, pool int, timeout time.Duration) error {
	g := resilience.NewGate(resilience.Options{Timeout: timeout, Places: pool, Failures: 20, Silence: 100 * time.Millisecond,
		Pause: time.Second, MaxPause: 4 * time.Second, Changed: func(away bool) {
			if away {
				n.log.Error("backend is away, failure modes decide", "backend", name)
			} else {
				n.log.Info("backend is back", "backend", name)
			}
		}})
	n.tel.Gate(name, g)
	n.backends, n.gates = append(n.backends, n.tel.Observe(name, b)), append(n.gates, g)

	check := func() error {
		ctx, cancel := context.WithTimeout(work, 5*time.Second)
		defer cancel()
		return b.Check(ctx)
	}
	err := check()
	if err == nil || storage.Misconfigured(err) {
		return err
	}
	g.Hold()
	n.log.Error("starting without a backend, failure modes decide", "backend", name, "error", err)
	go func() {
		for err != nil {
			select {
			case <-work.Done():
				return
			case <-time.After(time.Second/2 + rand.N(time.Second)): // not all nodes at once
			}
			if err = check(); err != nil && work.Err() == nil {
				n.log.Error("backend is not usable yet", "backend", name, "error", err)
			}
		}
		g.Release()
	}()
	return nil
}

// clean removes old rows from PostgreSQL, a few at a time.
func (n *Node) clean(ctx context.Context, p *storage.Postgres) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		limited, cancel := context.WithTimeout(ctx, 5*time.Second)
		if _, err := p.Clean(limited); err != nil && ctx.Err() == nil {
			n.log.Error("could not clean up", "error", err)
		}
		cancel()
	}
}

func (n *Node) listen(ctx context.Context, c *Config, svc *service.Service, id *identity) error {
	var open []net.Listener
	at := func(addr string, into *string) (net.Listener, error) {
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
		if err != nil {
			for _, o := range open {
				o.Close()
			}
			return nil, err
		}
		*into = l.Addr().String()
		l = netutil.LimitListener(l, maxConnections)
		open = append(open, l)
		return l, nil
	}
	rest, err := at(c.Listen.REST, &n.REST)
	if err != nil {
		return err
	}
	rpc, err := at(c.Listen.GRPC, &n.GRPC)
	if err != nil {
		return err
	}
	admin, err := at(c.Listen.Admin, &n.Admin)
	if err != nil {
		return err
	}

	if n.api != nil {
		l, err := at(c.Control.Listen, &n.Control)
		if err != nil {
			return err
		}
		n.api.Store = n.store
		n.control = server(n.api.Handler(), 5*time.Second)
		serve := func() error { return n.control.Serve(l) }
		if c.TLS != nil {
			n.control.TLSConfig = id.config()
			serve = func() error { return n.control.ServeTLS(l, "", "") }
		}
		go func() { n.failed <- serve() }()
	}

	n.rest = server(svc.REST(), time.Duration(c.Timeout))
	o := []grpc.ServerOption{
		grpc.InTapHandle(svc.Tap), grpc.MaxRecvMsgSize(1 << 20), grpc.MaxConcurrentStreams(256), grpc.MaxHeaderListSize(16 << 10),
		grpc.ConnectionTimeout(5 * time.Second),
		// Now and then a client connects anew, so that new nodes get their share.
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: 5 * time.Minute, MaxConnectionAge: 10 * time.Minute,
			MaxConnectionAgeGrace: time.Minute, Time: time.Minute, Timeout: 20 * time.Second}),
	}
	serveREST := func() error { return n.rest.Serve(rest) }
	if c.TLS != nil {
		n.rest.TLSConfig = id.config()
		serveREST = func() error { return n.rest.ServeTLS(rest, "", "") }
		o = append(o, grpc.Creds(credentials.NewTLS(id.config())))
	}
	n.grpc = grpc.NewServer(o...)
	svc.RegisterGRPC(n.grpc)
	n.health = health.NewServer()
	healthpb.RegisterHealthServer(n.grpc, n.health)
	n.admin = server(n.adminRoutes(), 10*time.Second)

	go func() { n.failed <- serveREST() }()
	go func() { n.failed <- n.grpc.Serve(rpc) }()
	go func() { n.failed <- n.admin.Serve(admin) }()
	return nil
}

func server(h http.Handler, work time.Duration) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10*time.Second + work,
		IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)}
}

// adminRoutes tell the platform how the node is. A node without its backend is
// still ready: otherwise all nodes would leave the load balancer together.
func (n *Node) adminRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !n.ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("GET /metrics", n.tel.Metrics())
	return mux
}

// Wait returns when ctx ends, or with the error of a server that broke.
func (n *Node) Wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case err := <-n.failed:
		return err
	}
}

// Stop answers everything that was accepted, then closes. First it only says
// that it is not ready, so that load balancers send new requests elsewhere.
func (n *Node) Stop() error {
	n.ready.Store(false)
	n.health.Shutdown()
	n.log.Info("draining", "for", n.drain.String())
	time.Sleep(n.drain)

	ctx, cancel := context.WithTimeout(context.Background(), lastWait)
	defer cancel()
	over := make(chan struct{})
	go func() {
		defer close(over)
		n.grpc.GracefulStop()
	}()
	err := n.rest.Shutdown(ctx)
	if n.control != nil {
		err = errors.Join(err, n.control.Shutdown(ctx))
	}
	select {
	case <-over:
	case <-ctx.Done():
		n.grpc.Stop()
		err = errors.Join(err, errors.New("grpc: requests were cut off"))
	}
	n.stop()
	<-n.returned // each call has the timeout of its backend
	err = errors.Join(err, n.tel.Close(ctx))
	for _, b := range n.backends {
		err = errors.Join(err, b.Close())
	}
	if n.store != nil {
		n.store.Close()
	}
	return errors.Join(err, n.admin.Shutdown(ctx))
}
