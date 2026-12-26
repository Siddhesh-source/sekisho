package resilience

import (
	"sync"
	"time"
)

const (
	watched = 512 // keys that Demand counts at once

	// Hot is how many requests in a second make a key hot on one node.
	Hot = 20
)

// Demand finds the keys that are asked for most. Its memory is fixed: when a
// key has no place, every key loses one. So a flood of new keys pushes out no
// key with more than 1/512 of the requests; it is only counted too low.
type Demand struct {
	mu        sync.Mutex
	now, last map[string]int64
	ends      time.Time // of the second in now
}

// NewDemand returns a counter that has seen nothing.
func NewDemand() *Demand {
	return &Demand{now: map[string]int64{}, last: map[string]int64{}, ends: time.Now().Add(time.Second)}
}

// Seen counts a request and returns how many the key gets in a second.
func (d *Demand) Seen(key string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if now := time.Now(); !now.Before(d.ends) {
		d.now, d.last = d.last, d.now
		clear(d.now)
		if now.Sub(d.ends) >= time.Second {
			clear(d.last)
		}
		d.ends = now.Add(time.Second)
	}
	_, known := d.now[key]
	if known || len(d.now) < watched {
		d.now[key]++
	} else {
		for k := range d.now { // each pays for one earlier request
			if d.now[k]--; d.now[k] == 0 {
				delete(d.now, k)
			}
		}
	}
	return max(d.now[key], d.last[key])
}
