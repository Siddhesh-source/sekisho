package service

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Largest bodies, in bytes.
const (
	maxBody      = 64 << 10
	maxBatchBody = 1 << 20
)

var statusOf = map[Code]int{
	Invalid: http.StatusBadRequest, Unauthenticated: http.StatusUnauthorized, Forbidden: http.StatusForbidden,
	Conflict: http.StatusConflict, Deadline: http.StatusGatewayTimeout, Overloaded: http.StatusServiceUnavailable,
	Unavailable: http.StatusServiceUnavailable, Internal: http.StatusInternalServerError, Over: http.StatusNotFound,
}

type restQuestion struct {
	ID          string            `json:"request_id"`
	Namespace   string            `json:"namespace"`
	Descriptors map[string]string `json:"descriptors"`
	Cost        *int64            `json:"cost"`
}

func (q restQuestion) question() Question {
	cost := int64(1)
	if q.Cost != nil {
		cost = *q.Cost
	}
	return Question{q.ID, q.Namespace, q.Descriptors, cost}
}

type restDecision struct {
	Allowed   bool        `json:"allowed"`
	Reason    string      `json:"reason"`
	Limit     int64       `json:"limit"`
	Remaining int64       `json:"remaining"`
	Retry     int64       `json:"retry_after_ms"`
	Policy    string      `json:"policy_id"`
	Version   int64       `json:"policy_version"`
	Degraded  bool        `json:"degraded"`
	Limits    []restLimit `json:"limits"`
}

type restLimit struct {
	Policy    string `json:"policy_id"`
	Rule      string `json:"rule,omitempty"`
	Allowed   bool   `json:"allowed"`
	Limit     int64  `json:"limit"`
	Remaining int64  `json:"remaining"`
	Retry     int64  `json:"retry_after_ms"`
	Reset     int64  `json:"reset_after_ms"`
	Degraded  bool   `json:"degraded,omitempty"`
}

type restProblem struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	Status      int    `json:"status"`
	Code        Code   `json:"code"`
	Detail      string `json:"detail"`
	Correlation string `json:"correlation_id"`
}

type restResult struct {
	Decision *restDecision `json:"decision,omitempty"`
	Error    *restError    `json:"error,omitempty"`
}

type restError struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
}

func toREST(o Outcome) *restDecision {
	d := o.Decision
	r := &restDecision{Version: d.Version, Allowed: d.Allowed, Reason: string(d.Reason), Degraded: d.Degraded, Limits: make([]restLimit, len(d.Limits))}
	if l := deciding(d); l != nil {
		r.Limit, r.Remaining, r.Retry, r.Policy = l.Capacity, l.Remaining, millis(l.Retry), l.Policy
	}
	for i, l := range d.Limits {
		r.Limits[i] = restLimit{l.Policy, l.Rule, l.Allowed, l.Capacity, l.Remaining, millis(l.Retry), millis(l.Reset), l.Degraded}
	}
	return r
}

// REST serves api/openapi.yaml.
func (s *Service) REST() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/decisions", s.rest(func(w http.ResponseWriter, r *http.Request, in call, c *Client) *Error {
		var q restQuestion
		if err := read(w, r, maxBody, &q); err != nil {
			s.tel.record(in, "", nil, Outcome{Err: err})
			return err
		}
		o := s.decide(r.Context(), in, c, q.question())
		if o.Err == nil {
			answer(w, http.StatusOK, "application/json", toREST(o))
		}
		return o.Err
	}))
	mux.HandleFunc("POST /v1/decisions:batch", s.rest(func(w http.ResponseWriter, r *http.Request, in call, c *Client) *Error {
		var body struct {
			Items []restQuestion `json:"items"`
		}
		if err := read(w, r, maxBatchBody, &body); err != nil {
			s.tel.record(in, "", nil, Outcome{Err: err})
			return err
		}
		qs := make([]Question, len(body.Items))
		for i, q := range body.Items {
			qs[i] = q.question()
		}
		all, err := s.batch(r.Context(), in, c, qs)
		if err != nil {
			return err
		}
		results := make([]restResult, len(all))
		for i, o := range all {
			if o.Err != nil {
				results[i].Error = &restError{o.Err.Code, o.Err.Text}
			} else {
				results[i].Decision = toREST(o)
			}
		}
		answer(w, http.StatusOK, "application/json", map[string]any{"results": results})
		return nil
	}))
	s.leases(mux)
	return s.shed(mux)
}

// rest does what every call needs: a name, a client, and an answer even if
// there is a bug.
func (s *Service) rest(next func(http.ResponseWriter, *http.Request, call, *Client) *Error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in := arrive("rest", trace.SpanContextFromContext(
			propagation.TraceContext{}.Extract(r.Context(), propagation.HeaderCarrier(r.Header))))
		w.Header().Set("X-Correlation-Id", in.id)
		w.Header().Set("Cache-Control", "no-store")
		defer func() {
			if v := recover(); v != nil {
				problem(w, in, s.bug(in, v))
			}
		}()
		var cert *x509.Certificate
		if r.TLS != nil && len(r.TLS.VerifiedChains) > 0 {
			cert = r.TLS.PeerCertificates[0]
		}
		token, ok := bearer(r.Header.Values("Authorization"))
		var c *Client
		err := &Error{Code: Unauthenticated, Text: "no valid credential"}
		if ok {
			c, err = s.authenticate(token, cert)
		}
		if err != nil {
			s.tel.record(in, "", nil, Outcome{Err: err})
		} else {
			err = next(w, r, in, c)
		}
		if err != nil {
			problem(w, in, err)
		}
	}
}

// bug hides a panic from the caller and shows it to the operator, without its
// text: that could hold what the caller sent.
func (s *Service) bug(in call, v any) *Error {
	err := &Error{Internal, "a bug in Seki; quote the correlation ID", fmt.Errorf("panic: %T", v)}
	s.tel.record(in, "", nil, Outcome{Err: err})
	return err
}

// bearer returns the token of an Authorization header. No header is fine, for
// a client with a certificate. Anything else that is not one token is not.
func bearer(header []string) (string, bool) {
	if len(header) == 0 {
		return "", true
	}
	scheme, token, _ := strings.Cut(header[0], " ")
	return token, len(header) == 1 && token != "" && strings.EqualFold(scheme, "Bearer")
}

func read(w http.ResponseWriter, r *http.Request, most int64, into any) *Error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, most))
	d.DisallowUnknownFields() // a misspelt cost must not be ignored
	err := d.Decode(into)
	if err == nil {
		if _, end := d.Token(); !errors.Is(end, io.EOF) {
			err = errors.New("more after the end")
		}
	}
	var large *http.MaxBytesError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &large):
		return &Error{Invalid, fmt.Sprintf("the body is larger than %d bytes", most), err}
	}
	return &Error{Invalid, "the body is not the JSON that docs/API.md describes", err}
}

func problem(w http.ResponseWriter, in call, err *Error) {
	if err.Code == Unauthenticated {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	status := statusOf[err.Code]
	answer(w, status, "application/problem+json", restProblem{"about:blank", http.StatusText(status), status, err.Code, err.Text, in.id})
}

func answer(w http.ResponseWriter, status int, kind string, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		panic(err) // only plain values
	}
	w.Header().Set("Content-Type", kind)
	w.WriteHeader(status)
	_, _ = w.Write(b) // the caller is gone
}
