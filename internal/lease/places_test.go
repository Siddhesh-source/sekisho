package lease

import (
	"cmp"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Siddhesh-source/seki/internal/testenv"
)

func places(t *testing.T) (*Places, *redis.Client) {
	c := redis.NewClient(&redis.Options{Addr: testenv.Redis(t).Addr, MaxRetries: -1})
	t.Cleanup(func() { c.Close() })
	return NewPlaces(c), c
}

func take(t *testing.T, p *Places, name string, last time.Duration, most int64) Place {
	t.Helper()
	got, err := p.Take(t.Context(), "seki:{p}:k", name, last, most)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Many workers fight for three places, and some crash. There are never four at
// work, and every number is larger than the one before.
func TestNeverTooMany(t *testing.T) {
	const most, last = 3, 150 * time.Millisecond
	p, _ := places(t)
	var done, crashed atomic.Int64
	var mu sync.Mutex
	var latest int64
	type change struct {
		at time.Time
		by int // 1 when somebody starts to work, -1 when they stop
	}
	var changes []change
	var wg sync.WaitGroup
	for w := range 20 {
		wg.Go(func() {
			for i := range 15 {
				name := fmt.Sprint(w, "-", i)
				var got Place
				for !got.Held {
					// A worker is sure of its place only until this moment.
					sure := time.Now().Add(last)
					mu.Lock() // so that numbers are compared in the order of the grants
					got = take(t, p, name, last, most)
					if got.Held && got.Number <= latest {
						t.Errorf("number %d after %d", got.Number, latest)
					}
					latest = max(latest, got.Number)
					mu.Unlock()
					if !got.Held {
						time.Sleep(min(got.Wait, 2*time.Millisecond))
						continue
					}
					// The times are written down and compared later. A goroutine
					// that wakes up late does not work longer than it may.
					from, to := time.Now(), sure
					crashes := i%5 == 4 // and is at work until the end of its time
					if crashes {
						crashed.Add(1)
					} else {
						time.Sleep(time.Millisecond)
						if now := time.Now(); now.Before(sure) {
							to = now
						}
					}
					if from.Before(to) {
						mu.Lock()
						changes = append(changes, change{from, 1}, change{to, -1})
						mu.Unlock()
					}
					if crashes {
						time.Sleep(time.Until(sure))
						continue
					}
					if err := p.Free(t.Context(), "seki:{p}:k", name); err != nil {
						t.Error(err)
					}
				}
				done.Add(1)
			}
		})
	}
	wg.Wait()
	slices.SortFunc(changes, func(a, b change) int { return cmp.Or(a.at.Compare(b.at), a.by-b.by) })
	working, together := 0, 0
	for _, c := range changes {
		working += c.by
		together = max(together, working)
	}
	if together != most {
		t.Errorf("%d were at work together, want %d", together, most)
	}
	if done.Load() != 300 || crashed.Load() != 60 {
		t.Errorf("%d came through, %d crashed", done.Load(), crashed.Load())
	}
}

func TestPlaceOver(t *testing.T) {
	p, c := places(t)
	const key, last = "seki:{p}:k", 200 * time.Millisecond
	first := take(t, p, "a", last, 1)
	if again := take(t, p, "a", last, 1); !again.Held {
		t.Error("a repetition of the client got nothing")
	}
	if b := take(t, p, "b", last, 1); b.Held || b.Wait <= 0 || b.Wait > last {
		t.Errorf("a second holder: %+v", b)
	}
	time.Sleep(last / 2)
	if ok, err := p.Renew(t.Context(), key, "a", last); !ok || err != nil {
		t.Errorf("not renewed: %v", err)
	}
	time.Sleep(last * 3 / 4)
	if b := take(t, p, "b", last, 1); b.Held {
		t.Error("a renewed place was given to another")
	}
	time.Sleep(last / 2)
	if ok, _ := p.Renew(t.Context(), key, "a", last); ok {
		t.Error("a place was renewed after its end")
	}
	if err := c.Del(t.Context(), key+":n").Err(); err != nil { // Redis has lost it
		t.Fatal(err)
	}
	b := take(t, p, "b", last, 1)
	if !b.Held || b.Number <= first.Number {
		t.Errorf("the next holder: %+v after %d", b, first.Number)
	}
	for range 2 { // of one that is long over
		if err := p.Free(t.Context(), key, "a"); err != nil {
			t.Error(err)
		}
	}
	if c := take(t, p, "c", last, 1); c.Held {
		t.Error("the end of an old place freed the new one")
	}
}
