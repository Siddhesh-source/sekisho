package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	mathrand "math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/decision"
	"github.com/Siddhesh-source/seki/internal/lease"
	"github.com/Siddhesh-source/seki/internal/resilience"
	"github.com/Siddhesh-source/seki/internal/storage"
)

// TraceOptions say which decisions leave a trace: all errors, all that took
// at least Slow, all whose caller keeps its own trace, and a share of the
// others.
type TraceOptions struct {
	Exporter sdk.SpanExporter // nil for no traces
	Share    float64
	Slow     time.Duration
}

// Telemetry is what operators see. Nothing in it holds a descriptor value, a
// key, a request ID or a credential.
type Telemetry struct {
	registry  *prometheus.Registry
	decisions *prometheus.CounterVec
	shed      prometheus.Counter // the one of decisions for a node that is full
	seconds   *prometheus.HistogramVec
	backend   *prometheus.HistogramVec
	failures  *prometheus.CounterVec
	newKeys   *prometheus.CounterVec
	shadows   *prometheus.CounterVec
	hot       *prometheus.CounterVec
	leases    *prometheus.CounterVec

	log    *slog.Logger
	lines  lines
	traces TraceOptions
	spans  *sdk.TracerProvider
	tracer trace.Tracer
}

var buckets = []float64{.00025, .0005, .001, .002, .003, .004, .005, .0075, .01, .025, .05, .1, .25, .5, 1, 2.5}

// NewTelemetry returns metrics, traces and a log. Close it to send the last
// traces.
func NewTelemetry(log *slog.Logger, traces TraceOptions) *Telemetry {
	t := &Telemetry{
		registry: prometheus.NewRegistry(),
		decisions: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "seki_decisions_total",
			Help: "Decisions, by the policy that decided. An outcome of error means that there was no decision."},
			[]string{"namespace", "policy", "outcome", "reason", "degraded"}),
		seconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "seki_decision_seconds",
			Help: "Time from the arrival of a request to its decision.", Buckets: buckets}, []string{"interface", "outcome"}),
		backend: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "seki_backend_seconds",
			Help: "Time of one call to a backend.", Buckets: buckets}, []string{"backend", "operation"}),
		failures: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "seki_backend_errors_total",
			Help: "Calls to a backend that failed."}, []string{"backend", "operation"}),
		newKeys: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "seki_new_keys_total",
			Help: "Limits that started. The budget new_keys bounds them for each node."}, []string{"namespace"}),
		shadows: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "seki_shadow_decisions_total",
			Help: "What a shadow would have decided, beside what was decided."}, []string{"namespace", "enforced", "shadow"}),
		hot: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "seki_hot_requests_total",
			Help: "Requests for a limit that one node is asked for at least 20 times in a second."}, []string{"namespace", "policy"}),
		leases: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "seki_lease_requests_total",
			Help: "What was done with places for work in progress. An outcome other than done is an error."}, []string{"namespace", "operation", "outcome"}),
		log: log, traces: traces,
	}
	t.shed = t.decisions.WithLabelValues("", "", "error", string(Overloaded), "false")
	t.registry.MustRegister(t.decisions, t.seconds, t.backend, t.failures, t.newKeys, t.shadows, t.hot, t.leases,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	if traces.Exporter != nil {
		// Its queue has a fixed size. When it is full, traces are dropped, not
		// decisions delayed.
		t.spans = sdk.NewTracerProvider(sdk.WithBatcher(traces.Exporter), sdk.WithSampler(sdk.AlwaysSample()))
		t.tracer = t.spans.Tracer("github.com/Siddhesh-source/seki")
	}
	return t
}

// Shadow counts what the shadow of a namespace would have done.
func (t *Telemetry) Shadow(namespace string) func(enforced, hypothetical decision.Decision, err error) {
	word := func(d decision.Decision) string {
		if d.Allowed {
			return "allowed"
		}
		return "refused"
	}
	return func(enforced, hypothetical decision.Decision, err error) {
		would := word(hypothetical)
		if err != nil {
			would = "error"
		}
		t.shadows.WithLabelValues(namespace, word(enforced), would).Inc()
	}
}

// PolicyAge shows how long the control plane has been silent.
func (t *Telemetry) PolicyAge(now func() time.Duration) {
	t.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "seki_policy_age_seconds",
		Help: "Time since the control plane confirmed the policies, for the namespace that waits longest."}, func() float64 { return now().Seconds() }))
}

// running shows how many decisions are under way.
func (t *Telemetry) running(now func() float64) {
	t.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "seki_running_decisions",
		Help: "Decisions under way. At max_in_flight, more are refused as OVERLOADED."}, now))
}

// Budgets shows what this node holds of the limits of others.
func (t *Telemetry) Budgets(b *lease.Budgets) {
	kind := prometheus.Labels{"kind": "budget"}
	t.registry.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "seki_leases", Help: "Leases that this node holds.", ConstLabels: kind},
			func() float64 { return float64(b.Held()) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "seki_lease_wasted_tokens_total",
			Help: "Quota that was granted, and neither spent nor given back.", ConstLabels: kind}, func() float64 { return float64(b.Wasted()) }))
}

// Gate shows how a backend is kept from hurting callers.
func (t *Telemetry) Gate(name string, g *resilience.Gate) {
	show := func(metric, help string, now func() float64) {
		t.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: metric, Help: help,
			ConstLabels: prometheus.Labels{"backend": name}}, now))
	}
	show("seki_backend_away", "1 while the backend is not asked and failure modes decide.", func() float64 {
		if g.Away() {
			return 1
		}
		return 0
	})
	show("seki_backend_waiting", "Decisions that wait for a place at the backend.", func() float64 { return float64(g.Waiting()) })
}

// Metrics serves them to Prometheus.
func (t *Telemetry) Metrics() http.Handler {
	return promhttp.HandlerFor(t.registry, promhttp.HandlerOpts{MaxRequestsInFlight: 4, Timeout: 10 * time.Second})
}

// Close sends what is left.
func (t *Telemetry) Close(ctx context.Context) error {
	if t.spans == nil {
		return nil
	}
	return t.spans.Shutdown(ctx)
}

// call is one request as it came in.
type call struct {
	from   string // rest or grpc
	id     string // correlation: in the answer, the log and the trace
	parent trace.SpanContext
	start  time.Time
}

// arrive names a request. The caller cannot choose the name, because it ends
// up in the log; only a well-formed trace ID is taken over.
func arrive(from string, parent trace.SpanContext) call {
	c := call{from: from, parent: parent, start: time.Now()}
	if parent.IsValid() {
		c.id = parent.TraceID().String()
	} else {
		b := make([]byte, 16)
		rand.Read(b) // never fails
		c.id = hex.EncodeToString(b)
	}
	return c
}

// record notes one outcome. The namespace is one that the client may use, or
// empty: a name that a caller made up must not become a label.
func (t *Telemetry) record(in call, namespace string, seen *trail, out Outcome) {
	end := time.Now()
	outcome, reason, policy := "refused", string(out.Decision.Reason), ""
	switch {
	case out.Err != nil:
		outcome, reason = "error", string(out.Err.Code)
	case out.Decision.Allowed:
		outcome = "allowed"
	}
	if l := deciding(out.Decision); out.Err == nil && l != nil {
		policy = l.Policy
	}
	t.decisions.WithLabelValues(namespace, policy, outcome, reason, strconv.FormatBool(out.Decision.Degraded)).Inc()
	t.seconds.WithLabelValues(in.from, outcome).Observe(end.Sub(in.start).Seconds())

	for _, l := range out.Decision.Limits {
		if l.Hot {
			t.hot.WithLabelValues(namespace, l.Policy).Inc()
		}
	}
	if n := out.Decision.Created; n > 0 {
		t.newKeys.WithLabelValues(namespace).Add(float64(n))
	}

	broken := out.Err != nil && (out.Err.Code == Unavailable || out.Err.Code == Internal)
	if broken {
		if n, ok := t.lines.next(end); ok {
			t.log.Error("no decision", "code", reason, "namespace", namespace, "interface", in.from,
				"correlation_id", in.id, "error", out.Err.cause, "left_out", n)
		}
	} else if out.Decision.Degraded {
		if n, ok := t.lines.next(end); ok {
			t.log.Warn("degraded decision", "reason", reason, "outcome", outcome, "namespace", namespace, "policy", policy,
				"interface", in.from, "correlation_id", in.id, "error", out.Decision.Cause, "left_out", n)
		}
	}
	if t.tracer != nil && (out.Err != nil || in.parent.IsSampled() || end.Sub(in.start) >= t.traces.Slow || mathrand.Float64() < t.traces.Share) {
		t.trace(in, end, seen, out.Err, attribute.String("seki.namespace", namespace), attribute.String("seki.policy", policy),
			attribute.String("seki.outcome", outcome), attribute.String("seki.reason", reason), attribute.Bool("seki.degraded", out.Decision.Degraded), attribute.String("seki.interface", in.from))
	}
}

// trace writes the spans once it is known that they are wanted, so a decision
// that nobody will look at costs nothing.
func (t *Telemetry) trace(in call, end time.Time, seen *trail, failed *Error, about ...attribute.KeyValue) {
	ctx := trace.ContextWithRemoteSpanContext(context.Background(), in.parent)
	ctx, root := t.tracer.Start(ctx, "decide", trace.WithSpanKind(trace.SpanKindServer), trace.WithTimestamp(in.start),
		trace.WithAttributes(append(about, attribute.String("seki.correlation_id", in.id))...))
	for _, s := range seen.all() {
		_, span := t.tracer.Start(ctx, s.backend+" "+s.operation, trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(s.start))
		if s.failed {
			span.SetStatus(codes.Error, "the backend did not answer")
		}
		span.End(trace.WithTimestamp(s.end))
	}
	if failed != nil {
		root.SetStatus(codes.Error, string(failed.Code))
	}
	root.End(trace.WithTimestamp(end))
}

// lines keeps the log readable while everything fails: at most ten lines a
// second, each with the number of those left out before it.
type lines struct {
	mu      sync.Mutex
	second  int64
	written int
	left    int
}

func (l *lines) next(now time.Time) (left int, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s := now.Unix(); s != l.second {
		l.second, l.written = s, 0
	}
	if l.written == 10 {
		l.left++
		return 0, false
	}
	l.written++
	left, l.left = l.left, 0
	return left, true
}

// trail collects the calls to backends for one decision.
type trail struct {
	mu    sync.Mutex
	steps []step
}

type step struct {
	backend, operation string
	start, end         time.Time
	failed             bool
}

type trailKey struct{}

func watch(ctx context.Context) (context.Context, *trail) {
	t := &trail{}
	return context.WithValue(ctx, trailKey{}, t), t
}

func (t *trail) all() []step {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.steps
}

// Observe measures every call to a backend.
func (t *Telemetry) Observe(name string, b storage.Backend) storage.Backend {
	return observed{b, name, t}
}

type observed struct {
	storage.Backend
	name string
	tel  *Telemetry
}

func (o observed) Decide(ctx context.Context, r algorithm.Request) (algorithm.Answer, error) {
	start := time.Now()
	a, err := o.Backend.Decide(ctx, r)
	o.done(ctx, "decide", start, err)
	return a, err
}

func (o observed) GiveBack(ctx context.Context, r algorithm.Request, a algorithm.Answer) (bool, error) {
	start := time.Now()
	ok, err := o.Backend.GiveBack(ctx, r, a)
	o.done(ctx, "give_back", start, err)
	return ok, err
}

func (o observed) done(ctx context.Context, operation string, start time.Time, err error) {
	// An invalid request is the fault of the caller, not of the backend.
	if errors.Is(err, algorithm.ErrNewKeys) {
		err = nil // it has answered
	}
	why := explain(context.Background(), err)
	s := step{o.name, operation, start, time.Now(), why != nil && why.Code == Unavailable}
	o.tel.backend.WithLabelValues(o.name, operation).Observe(s.end.Sub(start).Seconds())
	if s.failed {
		o.tel.failures.WithLabelValues(o.name, operation).Inc()
	}
	if t, ok := ctx.Value(trailKey{}).(*trail); ok {
		t.mu.Lock()
		t.steps = append(t.steps, s)
		t.mu.Unlock()
	}
}
