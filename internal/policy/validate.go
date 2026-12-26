package policy

import (
	"cmp"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/Siddhesh-source/seki/internal/algorithm"
)

// Bounds of docs/API.md §8, and of one set.
const (
	MaxDescriptors = 16
	MaxName        = 64
	MaxValue       = 256
	MaxMatching    = 16
	MaxPolicies    = 1000
	MaxRules       = 100
)

const anyValue = "*"

// Backend states what a deployment offers. A policy that needs more is
// refused when it is saved.
type Backend struct {
	Profiles []Profile
	// OnePartition is true if atomic decisions need all keys in one partition,
	// as in a Redis Cluster.
	OnePartition bool
	Places       bool // for work in progress
}

// Problem is one reason why a set cannot be saved.
type Problem struct {
	Policy string `json:"policy,omitempty"`
	Code   string `json:"code"`
	Text   string `json:"text"`
}

// Compiled is a set that was checked and is ready for requests. It never
// changes.
type Compiled struct {
	set      Set
	policies []compiled
	hash     []byte
	shadow   int64 // a version whose keys are apart, or 0
}

type compiled struct {
	*Policy
	rules []rule // the most specific first; the policy itself is the last
}

type rule struct {
	name       string
	match      map[string]string // canonical values
	names      []string          // of match, sorted
	credential string
	limit      algorithm.Limit
	local      algorithm.Limit // for one node without its backend, in mode local
	exempt     bool
}

var identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Compile checks a set against what the backend offers, and lists every
// problem. The secret keeps descriptor values out of the backend: keys hold
// only a keyed hash of them.
func Compile(s *Set, b Backend, secret []byte) (*Compiled, []Problem) {
	var problems []Problem
	report := func(policy, code, format string, a ...any) {
		problems = append(problems, Problem{policy, code, fmt.Sprintf(format, a...)})
	}
	if len(secret) < 32 {
		report("", "WEAK_SECRET", "the secret for keys needs at least 32 bytes")
	}
	if !identifier.MatchString(s.Namespace) {
		report("", "BAD_NAME", "a namespace is lowercase letters, digits, dots, dashes and underscores, at most 64")
	}
	if !slices.Contains([]string{"", "allow", "refuse"}, s.NoPolicy) {
		report("", "BAD_VALUE", "no_policy is allow or refuse")
	}
	if n := s.NewKeys; n != nil && (n.Limit < 1 || n.Limit > 1e9 || time.Duration(n.Window) < time.Second || time.Duration(n.Window) > 31*24*time.Hour) {
		report("", "BAD_VALUE", "new_keys needs a limit from 1 to 1,000,000,000 and a window from 1s to 744h")
	}
	if s.MaxAge != 0 && time.Duration(s.MaxAge) < 10*time.Second { // nodes ask every 2 seconds
		report("", "BAD_VALUE", "max_age is at least 10s")
	}
	if len(s.Policies) > MaxPolicies {
		report("", "TOO_MANY", "at most %d policies", MaxPolicies)
		return nil, problems
	}
	for name, d := range s.Descriptors {
		if err := d.validate(); err != nil {
			report("", "BAD_DESCRIPTOR", "%s: %v", name, err)
		}
	}

	c := &Compiled{set: *s, hash: slices.Clone(secret)}
	seen := map[string]bool{}
	for i := range s.Policies {
		p := &s.Policies[i]
		bad := func(code, format string, a ...any) { report(p.ID, code, format, a...) }
		if !identifier.MatchString(p.ID) {
			bad("BAD_NAME", "an id is lowercase letters, digits, dots, dashes and underscores, at most 64")
		}
		if seen[p.ID] {
			bad("DUPLICATE", "the id is used twice")
		}
		seen[p.ID] = true
		c.policies = append(c.policies, compiled{p, s.rules(p, bad)})
		p.guarantees(b, bad)
	}
	c.together(b, report)
	if len(s.Places) > 0 && !b.Places {
		report("", "PLACES_UNAVAILABLE", "places for work in progress need Redis")
	}
	s.checkPlaces(seen, report)
	if len(problems) > 0 {
		return nil, problems
	}
	return c, nil
}

func (d Descriptor) validate() error {
	switch d.Type {
	case "text":
		if d.V4Prefix != 0 || d.V6Prefix != 0 {
			return fmt.Errorf("only an address has a prefix")
		}
	case "address":
		if d.V4Prefix < 0 || d.V4Prefix > 32 || d.V6Prefix < 0 || d.V6Prefix > 128 {
			return fmt.Errorf("a prefix is from 1 to 32 for IPv4 and to 128 for IPv6")
		}
	default:
		return fmt.Errorf("the type is text or address")
	}
	return nil
}

// guarantees checks what CONSISTENCY.md does not allow together.
func (p *Policy) guarantees(b Backend, bad func(string, string, ...any)) {
	if !slices.Contains([]Profile{Standard, Strict, Leased}, p.Profile) {
		bad("BAD_VALUE", "profile is standard, strict or leased")
	} else if !slices.Contains(b.Profiles, p.Profile) {
		bad("PROFILE_UNAVAILABLE", "no backend here offers the profile %s", p.Profile)
	}
	if p.Accounting != Atomic && p.Accounting != Compensated {
		bad("BAD_VALUE", "accounting is atomic or compensated")
	}
	if p.Profile == Leased && p.Accounting == Atomic {
		bad("LEASED_NEEDS_COMPENSATED", "a budget of one limit cannot be spent in one step with another limit; use compensated accounting")
	}
	switch f := p.OnFailure; f.Mode {
	case "open", "closed", "local":
		if f.Mode == "local" && !(f.Share > 0 && f.Share <= 1) {
			bad("BAD_VALUE", "a local share is above 0 and at most 1")
		}
		if f.Mode != "local" && f.Share != 0 {
			bad("BAD_VALUE", "only the failure mode local has a share")
		}
		if p.Profile == Strict && f.Mode != "closed" {
			bad("STRICT_NEEDS_CLOSED", "a strict policy never decides without its backend, so its failure mode is closed")
		}
	default:
		bad("BAD_VALUE", "on_failure.mode is open, closed or local")
	}
}

// rules brings the policy and its rules into the order in which they win.
func (s *Set) rules(p *Policy, bad func(string, string, ...any)) []rule {
	if len(p.Rules) > MaxRules {
		bad("TOO_MANY", "at most %d rules", MaxRules)
		return nil
	}
	if p.Algorithm == nil {
		bad("BAD_LIMIT", "a policy needs an algorithm")
		return nil
	}
	if p.Partition != "" {
		if _, ok := p.Match[p.Partition]; !ok {
			bad("BAD_PARTITION", "the partition %q is not in match", p.Partition)
		}
	}
	all := append(slices.Clone(p.Rules), Rule{Algorithm: p.Algorithm})
	var out []rule
	names := map[string]bool{"": true}
	for i, r := range all {
		if i < len(p.Rules) {
			if !identifier.MatchString(r.Name) || names[r.Name] {
				bad("BAD_NAME", "rule %d needs a name of its own", i+1)
			}
			names[r.Name] = true
			if r.Exempt == (r.Algorithm != nil) {
				bad("BAD_LIMIT", "rule %q is either exempt or has an algorithm", r.Name)
				continue
			}
			if r.Exempt && r.Credential == "" {
				bad("EXEMPTION_NEEDS_CREDENTIAL", "rule %q exempts whoever sends its descriptors; bind it to a credential", r.Name)
			}
		}
		c := rule{name: r.Name, credential: r.Credential, exempt: r.Exempt, match: map[string]string{}}
		for _, m := range []map[string]string{p.Match, r.Match} {
			for name, value := range m {
				if before, ok := c.match[name]; ok && before != anyValue {
					bad("BAD_MATCH", "rule %q changes %s, which the policy has fixed", r.Name, name)
				}
				if value != anyValue {
					var err error
					if value, err = s.canonical(name, value); err != nil {
						bad("BAD_MATCH", "%s: %v", name, err)
					}
				}
				if err := checkName(name); err != nil {
					bad("BAD_MATCH", "%v", err)
				}
				c.match[name] = value
			}
		}
		if len(c.match) > MaxDescriptors {
			bad("TOO_MANY", "at most %d descriptors", MaxDescriptors)
		}
		c.names = slices.Sorted(maps.Keys(c.match))
		if r.Algorithm != nil {
			var err error
			if c.limit, err = r.Algorithm.limit(); err != nil {
				bad("BAD_LIMIT", "%v", err)
			} else if p.Profile == Strict && c.limit.Kind == algorithm.SlidingLog && c.limit.Count > algorithm.MaxLogSQL {
				bad("BAD_LIMIT", "a strict log holds at most %d requests; use %s or %s", algorithm.MaxLogSQL, algorithm.GCRA, algorithm.SlidingCounter)
			} else if p.Profile == Leased && (c.limit.Kind == algorithm.SlidingLog || c.limit.Kind == algorithm.SlidingCounter) {
				bad("LEASED_NEEDS_ANOTHER_ALGORITHM", "a budget is counted earlier than it is spent, which a sliding window cannot allow; use %s, %s or %s",
					algorithm.GCRA, algorithm.TokenBucket, algorithm.FixedWindow)
			} else if share := p.OnFailure.Share; p.OnFailure.Mode == "local" && p.Profile != Strict && share > 0 && share <= 1 {
				if c.local, err = c.limit.Share(share); err != nil {
					bad("BAD_LIMIT", "the local share: %v", err)
				}
			}
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b rule) int { return slices.Compare(b.weight(), a.weight()) })
	for i, a := range out {
		for _, b := range out[i+1:] {
			if slices.Equal(a.weight(), b.weight()) && overlap(a, b) {
				bad("TIE", "rules %q and %q are equally specific and can match the same request", a.name, b.name)
			}
		}
	}
	return out
}

// weight orders rules: a credential, then exact values, then the number of
// descriptors.
func (r rule) weight() []int {
	w := []int{0, 0, len(r.match)}
	if r.credential != "" {
		w[0] = 1
	}
	for _, v := range r.match {
		if v != anyValue {
			w[1]++
		}
	}
	return w
}

// overlap reports whether one request can match both.
func overlap(a, b rule) bool {
	if a.credential != "" && b.credential != "" && a.credential != b.credential {
		return false
	}
	for name, v := range a.match {
		if w, ok := b.match[name]; ok && v != w && v != anyValue && w != anyValue {
			return false
		}
	}
	return true
}

// together checks policies that can apply to one request.
func (c *Compiled) together(b Backend, report func(string, string, string, ...any)) {
	for i, p := range c.policies {
		for _, q := range c.policies[i+1:] {
			if p.Accounting != Atomic && q.Accounting != Atomic || len(p.rules) == 0 || len(q.rules) == 0 {
				continue
			}
			// The policy itself matches whatever one of its rules does.
			if !overlap(p.rules[len(p.rules)-1].base(), q.rules[len(q.rules)-1].base()) {
				continue
			}
			atomic := cmp.Or(map[bool]string{true: p.ID}[p.Accounting == Atomic], q.ID)
			if p.Profile != q.Profile {
				report(atomic, "ATOMIC_ACROSS_BACKENDS",
					"%s and %s can apply together but count in different backends; use compensated accounting for both", p.ID, q.ID)
			} else if b.OnePartition && p.Profile == Standard && p.Partition != q.Partition {
				report(atomic, "ATOMIC_ACROSS_PARTITIONS",
					"%s and %s can apply together but have different partitions, which a Redis Cluster cannot count in one step; use one partition, or compensated accounting for both", p.ID, q.ID)
			}
		}
	}
}

func (r rule) base() rule { return rule{match: r.match} }

func checkName(name string) error {
	if name == "" || len(name) > MaxName || !utf8.ValidString(name) {
		return fmt.Errorf("the name of a descriptor is text of 1 to %d bytes", MaxName)
	}
	return nil
}

// canonical writes a value in the one way that counts.
func (s *Set) canonical(name, value string) (string, error) {
	if value == "" || len(value) > MaxValue || !utf8.ValidString(value) {
		return "", fmt.Errorf("the value of a descriptor is text of 1 to %d bytes", MaxValue)
	}
	d := s.Descriptors[name]
	if d.Type != "address" {
		return value, nil
	}
	a, err := netip.ParseAddr(value)
	if err != nil || a.Zone() != "" {
		return "", fmt.Errorf("not an IP address") // never quote a value
	}
	a = a.Unmap() // ::ffff:192.0.2.1 is 192.0.2.1
	bits := cmp.Or(d.V6Prefix, 64)
	if a.Is4() {
		bits = cmp.Or(d.V4Prefix, 32)
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return "", err
	}
	return p.String(), nil
}
