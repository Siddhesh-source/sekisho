package resilience

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/storage"
)

// says is a backend that answers what a test wants, and counts the questions.
type says struct {
	storage.Backend
	answer algorithm.Answer
	asked  int
}

func (s *says) Decide(context.Context, algorithm.Request) (algorithm.Answer, error) {
	s.asked++
	return s.answer, nil
}

func TestRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		one, two := algorithm.Count{Key: "one"}, algorithm.Count{Key: "two"}
		s := &says{answer: algorithm.Answer{Limits: []algorithm.Decision{{Allowed: true}, {Retry: 400_000, Reset: 900_000, At: 5}}}}
		b := Remember(s)
		// ask reports whether the backend was asked.
		ask := func(cost int64, record string, own bool, counts ...algorithm.Count) (algorithm.Answer, bool) {
			before := s.asked
			a, err := b.Decide(t.Context(), algorithm.Request{Cost: cost, Record: record, Own: own, Counts: counts})
			if err != nil {
				t.Fatal(err)
			}
			return a, s.asked > before
		}
		ask(3, "", false, one, two)
		time.Sleep(100 * time.Millisecond)

		a, asked := ask(3, "", false, one, two)
		if want := (algorithm.Decision{Retry: 300_000, Reset: 800_000, At: 100_005}); asked || a.Allowed || !a.Limits[0].Unasked || a.Limits[1] != want {
			t.Errorf("the same again: asked %v, got %+v", asked, a)
		}
		s.answer = algorithm.Answer{Allowed: true, Limits: []algorithm.Decision{{Allowed: true}}}
		for name, c := range map[string]struct {
			cost   int64
			record string
			own    bool
			count  algorithm.Count
			asks   bool
		}{
			"more":                {4, "", false, two, false},
			"less":                {2, "", false, two, true},
			"the other limit":     {3, "", false, one, true},
			"other numbers":       {3, "", false, algorithm.Count{Key: "two", Limit: algorithm.Limit{Count: 9}}, true},
			"the ID of a caller":  {3, "id", false, two, true},
			"a record of our own": {3, "id", true, two, false},
		} {
			if a, asked := ask(c.cost, c.record, c.own, c.count); asked != c.asks || a.Allowed != c.asks {
				t.Errorf("%s: asked %v, got %+v", name, asked, a)
			}
		}
		time.Sleep(300 * time.Millisecond)
		if _, asked := ask(3, "", false, two); !asked {
			t.Error("a refusal outlived its wait")
		}

		// A long wait is looked at again, because a refund may have ended it.
		s.answer = algorithm.Answer{Limits: []algorithm.Decision{{Retry: 3600_000_000}}}
		ask(1, "", false, one)
		time.Sleep(longest - 1)
		if _, asked := ask(1, "", false, one); asked {
			t.Error("asked again too early")
		}
		time.Sleep(time.Nanosecond)
		if _, asked := ask(1, "", false, one); !asked {
			t.Error("a refusal was remembered for too long")
		}
		for i := range refusals + 100 {
			ask(1, "", false, algorithm.Count{Key: "other", Limit: algorithm.Limit{Count: int64(i)}})
		}
		if len(b.known) > refusals {
			t.Errorf("%d refusals are remembered", len(b.known))
		}
	})
}
