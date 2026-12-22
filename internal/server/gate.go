package server

import (
	"context"
	"errors"
	"sync"
	"time"
)

// errQueueFull means one request is running and maxQueue others already hold
// a place in the gate.
var errQueueFull = errors.New("queue full")

// gate admits one transcription at a time and bounds how many requests may
// exist at once: the running one plus maxQueue others.
//
// A request takes a place with Enter before it reads its upload, so the
// number of uploads on disk is at most maxQueue+1. After the upload it calls
// Wait to take the single run slot, and Release when it is done. Release
// gives back everything the ticket holds, whichever stage it reached.
type gate struct {
	places chan struct{} // capacity 1+maxQueue; one token per ticket
	run    chan struct{} // capacity 1; held while a transcription runs
}

func newGate(maxQueue int) *gate {
	return &gate{
		places: make(chan struct{}, 1+max(0, maxQueue)),
		run:    make(chan struct{}, 1),
	}
}

// Enter takes a place without blocking. It returns errQueueFull when none is
// free.
func (g *gate) Enter() (*ticket, error) {
	select {
	case g.places <- struct{}{}:
		return &ticket{g: g}, nil
	default:
		return nil, errQueueFull
	}
}

// Close takes every place for good, waiting up to wait for the requests that
// hold them. It reports whether it got them all, that is whether no request is
// left.
func (g *gate) Close(wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for range cap(g.places) {
		select {
		case g.places <- struct{}{}:
		case <-timer.C:
			return false
		}
	}
	return true
}

// ticket is one request's claim on the gate.
type ticket struct {
	g       *gate
	mu      sync.Mutex
	running bool
	done    bool
}

// Wait blocks until the run slot is free or ctx ends. On error the ticket
// still holds its place; the caller must Release it.
func (t *ticket) Wait(ctx context.Context) error {
	select {
	case t.g.run <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	// With both cases ready select picks at random; a cancelled request must
	// not start work.
	if err := ctx.Err(); err != nil {
		<-t.g.run
		return err
	}
	t.mu.Lock()
	t.running = true
	t.mu.Unlock()
	return nil
}

// Release frees the run slot (if held) and the place. It is safe to call more
// than once.
func (t *ticket) Release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	t.done = true
	if t.running {
		<-t.g.run
	}
	<-t.g.places
}
