// Package lease hands out parts of a limit for a short time. A node that holds
// a budget spends it without asking the backend.
//
// The backend counts a budget in full when it grants it. So a node that dies
// wastes quota, and creates none. docs/CONSISTENCY.md §6 has the rules.
package lease

import (
	"sync"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/storage"
)

const (
	// Time is how long a budget lasts, or until its window ends if that is
	// earlier.
	Time = time.Second

	// margin is how much earlier a node stops, for a clock that runs slower
	// than that of the backend.
	margin = Time/500 + time.Millisecond
	pause  = 20 * time.Millisecond // while a limit that is used up fills again

	beat = Time / 10 // between two looks at what is left over
	most = 10_000    // budgets on one node; further keys are asked for one by one
)

// Budgets are those that this node holds.
type Budgets struct {
	mu     sync.Mutex
	held   map[algorithm.Count]*budget
	number uint64 // of the latest grant
	wasted int64
}

// budget is a grant and what is left of it. The zero value has nothing.
type budget struct {
	number  uint64
	left    int64
	sent    time.Time // before the backend was asked, so the end is never too late
	ends    time.Time
	used    time.Time // the latest request
	request algorithm.Request
	answer  algorithm.Answer
	backend storage.Backend
	asking  *question // a grant that is under way, or nil

	// While tokens collect, whoever costs least or more is refused.
	no           algorithm.Answer
	least        int64
	asked, until time.Time
}

type question struct {
	done   chan struct{}
	answer algorithm.Answer // valid if it is a refusal
	cost   int64            // that was refused
	err    error
}

// NewBudgets returns an empty set.
func NewBudgets() *Budgets { return &Budgets{held: map[algorithm.Count]*budget{}} }

// Held is the number of budgets with something left.
func (b *Budgets) Held() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, h := range b.held {
		if h.left > 0 {
			n++
		}
	}
	return n
}

// Wasted is how much was granted and neither spent nor given back.
func (b *Budgets) Wasted() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.wasted
}
