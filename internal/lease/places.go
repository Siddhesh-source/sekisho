package lease

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed places.lua
var placesLua string

// Places are limits on work in progress, in one Redis. A holder that crashes
// loses its place after its time.
type Places struct {
	client redis.Scripter
	script *redis.Script
}

// NewPlaces returns the places that are kept in this Redis.
func NewPlaces(c redis.Scripter) *Places { return &Places{c, redis.NewScript(placesLua)} }

// Place is what a holder got, or how long it may take until one is free.
type Place struct {
	Held   bool
	Number int64 // larger than that of every earlier holder of the key
	Left   int64
	Wait   time.Duration // until the first place ends, if it is not renewed
}

func (p *Places) run(ctx context.Context, key string, want int, args ...any) ([]int64, error) {
	// A cluster client may send this again after a timeout. That does no harm:
	// the name of the holder is the same.
	got, err := p.script.Run(ctx, p.client, []string{key + ":p", key + ":n"}, args...).Int64Slice()
	if err == nil && len(got) != want {
		err = fmt.Errorf("unexpected reply of %d numbers", len(got))
	}
	if err != nil {
		return nil, fmt.Errorf("places: %w", err)
	}
	return got, nil
}

// Take asks for one of most places. The name has to be new.
func (p *Places) Take(ctx context.Context, key, name string, last time.Duration, most int64) (Place, error) {
	n, err := p.run(ctx, key, 3, "take", name, last.Microseconds(), most)
	switch {
	case err != nil:
		return Place{}, err
	case n[0] == 0:
		return Place{Wait: time.Duration(n[1]) * time.Microsecond}, nil
	}
	return Place{Held: true, Number: n[1], Left: max(0, n[2])}, nil
}

// Renew moves the end of a place. It reports false if the place is over.
func (p *Places) Renew(ctx context.Context, key, name string, last time.Duration) (bool, error) {
	n, err := p.run(ctx, key, 1, "renew", name, last.Microseconds(), 0)
	return err == nil && n[0] == 1, err
}

// Free ends a place. Doing it again changes nothing.
func (p *Places) Free(ctx context.Context, key, name string) error {
	_, err := p.run(ctx, key, 1, "free", name)
	return err
}
