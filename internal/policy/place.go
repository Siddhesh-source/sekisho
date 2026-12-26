package policy

import (
	"crypto/hmac"
	"crypto/rand"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// MaxPlaces is the largest limit on work in progress.
const MaxPlaces = 10_000

// Places limits work in progress: so many holders at once for each set of
// values. A holder that says nothing for Time loses its place.
type Places struct {
	ID        string            `json:"id"`
	Match     map[string]string `json:"match"`
	Partition string            `json:"partition,omitempty"`
	Limit     int64             `json:"limit"`
	Time      Duration          `json:"time"`
}

// Place is one that somebody wants or has.
type Place struct {
	Policy string
	Key    string // where the holders are
	Name   string // of this holder
	ID     string // what the holder shows to renew or free it

	// Limit and Time are 0 if the policy is gone.
	Limit int64
	Time  time.Duration
}

func (s *Set) checkPlaces(ids map[string]bool, report func(string, string, string, ...any)) {
	if len(s.Places) > MaxPolicies {
		report("", "TOO_MANY", "at most %d limits on places", MaxPolicies)
		return
	}
	for i := range s.Places {
		p := &s.Places[i]
		bad := func(code, format string, a ...any) { report(p.ID, code, format, a...) }
		if !identifier.MatchString(p.ID) {
			bad("BAD_NAME", "an id is lowercase letters, digits, dots, dashes and underscores, at most 64")
		}
		if ids[p.ID] {
			bad("DUPLICATE", "the id is used twice")
		}
		ids[p.ID] = true
		if p.Limit < 1 || p.Limit > MaxPlaces || time.Duration(p.Time) < time.Second || time.Duration(p.Time) > 24*time.Hour {
			bad("BAD_LIMIT", "places need a limit from 1 to %d and a time from 1s to 24h", MaxPlaces)
		}
		if len(p.Match) > MaxDescriptors {
			bad("TOO_MANY", "at most %d descriptors", MaxDescriptors)
		}
		for name, value := range p.Match {
			err := checkName(name)
			if err == nil && value != anyValue {
				_, err = s.canonical(name, value)
			}
			if err != nil {
				bad("BAD_MATCH", "%s: %v", name, err)
			}
		}
		if _, ok := p.Match[p.Partition]; p.Partition != "" && !ok {
			bad("BAD_PARTITION", "the partition %q is not in match", p.Partition)
		}
	}
}

func (c *Compiled) places(id string) *Places {
	for i := range c.set.Places {
		if c.set.Places[i].ID == id {
			return &c.set.Places[i]
		}
	}
	return nil
}

// NewPlace names a place that a caller asks for.
func (c *Compiled) NewPlace(policy string, descriptors map[string]string) (Place, error) {
	p := c.places(policy)
	if p == nil {
		return Place{}, fmt.Errorf("%w: no limit on places has this policy_id", ErrInvalid)
	}
	if len(descriptors) > MaxDescriptors {
		return Place{}, fmt.Errorf("%w: at most %d descriptors", ErrInvalid, MaxDescriptors)
	}
	partition, own := []string{"partition", c.set.Namespace}, []string{"places", c.set.Namespace, p.ID}
	for _, name := range slices.Sorted(maps.Keys(p.Match)) {
		value, err := c.set.canonical(name, descriptors[name])
		if err != nil {
			return Place{}, fmt.Errorf("%w: descriptor %q: %w", ErrInvalid, name, err)
		}
		if want := p.Match[name]; want != anyValue {
			if want, _ = c.set.canonical(name, want); want != value { // Compile has checked it
				return Place{}, fmt.Errorf("%w: descriptor %q does not match the policy", ErrInvalid, name)
			}
		}
		if name == p.Partition {
			partition = append(partition, name, value)
		}
		own = append(own, name, value)
	}
	id := strings.Join([]string{p.ID, c.digest(partition) + c.digest(own), rand.Text()}, "~")
	return c.place(id + "~" + c.sign(id))
}

// OldPlace reads the ID that NewPlace gave out. Nobody can make one up, or use
// one in another namespace.
func (c *Compiled) OldPlace(id string) (Place, error) {
	i := strings.LastIndex(id, "~")
	if i < 0 || !hmac.Equal([]byte(c.sign(id[:i])), []byte(id[i+1:])) {
		return Place{}, fmt.Errorf("%w: this is not the ID of a place", ErrInvalid)
	}
	return c.place(id)
}

func (c *Compiled) sign(id string) string { return c.digest([]string{"place", c.set.Namespace, id}) }

func (c *Compiled) place(id string) (Place, error) {
	part := strings.Split(id, "~") // signed, so it has these parts
	out := Place{Policy: part[0], Key: "seki:{" + part[1][:32] + "}:" + part[1][32:], Name: part[2], ID: id}
	if p := c.places(out.Policy); p != nil {
		out.Limit, out.Time = p.Limit, time.Duration(p.Time)
	}
	return out, nil
}
