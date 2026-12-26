package rig

import (
	"context"
	"io"
	"net"
	"sync"
)

// Wire leads one node to Redis, and can be cut. While it is, connections end
// and new ones are closed at once.
type Wire struct {
	Addr string // for the node
	to   string
	mu   sync.Mutex
	cut  bool
	open map[net.Conn]bool
}

// NewWire leads to an address until ctx ends.
func NewWire(ctx context.Context, to string) (*Wire, error) {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	w := &Wire{Addr: l.Addr().String(), to: to, open: map[net.Conn]bool{}}
	context.AfterFunc(ctx, func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return // the program is over
			}
			go w.lead(ctx, c)
		}
	}()
	return w, nil
}

func (w *Wire) lead(ctx context.Context, from net.Conn) {
	defer from.Close()
	to, err := (&net.Dialer{}).DialContext(ctx, "tcp", w.to)
	if err != nil {
		return
	}
	defer to.Close()
	w.mu.Lock()
	if w.cut {
		w.mu.Unlock()
		return
	}
	w.open[from] = true
	w.mu.Unlock()
	go func() {
		_, _ = io.Copy(to, from)
		to.Close()
	}()
	_, _ = io.Copy(from, to)
	w.mu.Lock()
	delete(w.open, from)
	w.mu.Unlock()
}

// Cut cuts the wire, or mends it.
func (w *Wire) Cut(cut bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cut = cut
	if cut {
		for c := range w.open {
			c.Close()
		}
	}
}
