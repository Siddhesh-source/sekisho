// Package policy says which limits apply to a request, and under which key
// each of them counts. It never talks to a backend.
//
// docs/DESIGN.md §3 has the rules.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
)

// Set is everything that one namespace enforces.
type Set struct {
	Namespace   string                `json:"namespace"`
	Descriptors map[string]Descriptor `json:"descriptors,omitempty"` // only those that are not plain text
	NoPolicy    string                `json:"no_policy,omitempty"`   // "allow" (default) or "refuse"
	NewKeys     *NewKeys              `json:"new_keys,omitempty"`    // default: 500,000 in an hour
	Policies    []Policy              `json:"policies"`
	Places      []Places              `json:"places,omitempty"` // for work in progress

	// MaxAge is how long a node may go on without hearing from the control
	// plane. Then the failure modes decide. No limit if not set.
	MaxAge Duration `json:"max_age,omitempty"`
}

// NewKeys bounds the memory that a namespace can fill: each node lets it start
// so many limits in a window. Callers whose limits have state are not affected.
type NewKeys struct {
	Limit  int64    `json:"limit"`
	Window Duration `json:"window"`
}

// Descriptor says how the values of one descriptor are written.
type Descriptor struct {
	Type     string `json:"type"`                // "text" or "address"
	V4Prefix int    `json:"v4_prefix,omitempty"` // addresses that count as one, 32 if not set
	V6Prefix int    `json:"v6_prefix,omitempty"` // 64 if not set
}

// Policy is one limit, with rules for special cases.
type Policy struct {
	ID        string            `json:"id"`
	Match     map[string]string `json:"match"`              // name to value, or to "*" for any
	Required  bool              `json:"required,omitempty"` // a request without these descriptors is invalid
	Partition string            `json:"partition,omitempty"`
	Algorithm *Algorithm        `json:"algorithm"`
	Rules     []Rule            `json:"rules,omitempty"`

	Profile    Profile    `json:"profile"`
	Accounting Accounting `json:"accounting"`
	OnFailure  OnFailure  `json:"on_failure"`
}

// Rule replaces the numbers of its policy for some requests, or exempts them.
type Rule struct {
	Name       string            `json:"name"`
	Match      map[string]string `json:"match,omitempty"`      // on top of the match of the policy
	Credential string            `json:"credential,omitempty"` // only for this caller
	Algorithm  *Algorithm        `json:"algorithm,omitempty"`
	Exempt     bool              `json:"exempt,omitempty"`
}

// Algorithm is a limit as people write it.
type Algorithm struct {
	Type     algorithm.Kind     `json:"type"`
	Limit    int64              `json:"limit"`
	Window   Duration           `json:"window,omitempty"`
	Burst    int64              `json:"burst,omitempty"`
	Offset   Duration           `json:"offset,omitempty"`
	Calendar algorithm.Calendar `json:"calendar,omitempty"`
	Zone     string             `json:"zone,omitempty"`
}

// Profile names a guarantee of docs/CONSISTENCY.md §1.
type Profile string

// Profiles that a backend can offer.
const (
	Standard Profile = "standard"
	Strict   Profile = "strict"
	Leased   Profile = "leased"
)

// Accounting says how several limits are counted together.
type Accounting string

// Ways to count several limits.
const (
	Atomic      Accounting = "atomic"
	Compensated Accounting = "compensated"
)

// OnFailure says what happens when no backend answers.
type OnFailure struct {
	Mode  string  `json:"mode"`            // "open", "closed" or "local"
	Share float64 `json:"share,omitempty"` // of the limit, for one node in mode local
}

// Duration is written like "1m30s".
type Duration time.Duration

// UnmarshalJSON reads "1m30s".
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New(`a duration is text such as "1m30s"`)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	if v%time.Microsecond != 0 {
		return errors.New("a duration has at most microseconds")
	}
	*d = Duration(v)
	return nil
}

// MarshalJSON writes "1m30s".
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// MaxDocument is the largest set that Parse reads, in bytes.
const MaxDocument = 4 << 20

// Parse reads a set. Unknown fields are errors: a misspelt limit must not be
// ignored.
func Parse(r io.Reader) (*Set, error) {
	text, err := io.ReadAll(io.LimitReader(r, MaxDocument+1))
	if err != nil {
		return nil, err
	}
	if len(text) > MaxDocument {
		return nil, fmt.Errorf("policies are larger than %d bytes", MaxDocument)
	}
	d := json.NewDecoder(bytes.NewReader(text))
	d.DisallowUnknownFields()
	var s Set
	if err := d.Decode(&s); err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("text after the end of the policies")
	}
	return &s, nil
}

func (a *Algorithm) limit() (algorithm.Limit, error) {
	l := algorithm.Limit{Kind: a.Type, Count: a.Limit, Period: time.Duration(a.Window).Microseconds(),
		Burst: a.Burst, Offset: time.Duration(a.Offset).Microseconds(), Calendar: a.Calendar}
	if a.Calendar != "" {
		if a.Zone == "" || a.Zone == "Local" { // Local differs between machines
			return l, errors.New(`a calendar window needs a zone such as "Europe/Berlin" or "UTC"`)
		}
		zone, err := time.LoadLocation(a.Zone)
		if err != nil {
			return l, err
		}
		l.Zone = zone
	} else if a.Zone != "" {
		return l, errors.New("only a calendar window has a zone")
	}
	return l, l.Validate()
}
