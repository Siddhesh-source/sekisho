package resilience

import (
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := NewDemand()
		for range 2 {
			for i := range 100_000 {
				if i%50 == 0 {
					d.Seen("hot")
				}
				if n := d.Seen("new" + strconv.Itoa(i)); n >= Hot {
					t.Fatalf("a new key counts as asked %d times", n)
				}
			}
			if n := d.Seen("hot"); n < 1500 || n > 4002 {
				t.Errorf("a key with 2,000 requests in a flood counts as %d", n)
			}
			if len(d.now) > watched {
				t.Errorf("%d keys are held", len(d.now))
			}
		}
		time.Sleep(time.Second)
		if n := d.Seen("hot"); n < 1500 {
			t.Errorf("%d right after a busy second", n)
		}
		time.Sleep(2 * time.Second)
		if n := d.Seen("hot"); n != 1 {
			t.Errorf("%d after a pause, want 1", n)
		}
	})
}
