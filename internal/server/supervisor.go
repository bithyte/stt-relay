package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/transcript"
)

// maxStarts is how many times in a row a dead engine is started again.
const maxStarts = 3

var errClosed = errors.New("the engine was told to stop")

// Supervisor is a Runner with an engine of its own. If the engine has died, the
// next request starts another.
type Supervisor struct {
	c      config.Config
	log    io.Writer
	ctx    context.Context // the engines' lifetime, not a request's
	cancel context.CancelFunc
	failed chan struct{}

	slot   chan struct{} // capacity 1; held by whoever uses or starts the engine
	engine atomic.Pointer[engine.Process]
}

// NewSupervisor starts c's engine and returns once it's ready. A failure is
// returned without trying again. What the engines print goes to log, under
// engine.Start's rules. They live until Close is called or ctx is cancelled;
// call Close in either case, or a temp dir may stay behind.
func NewSupervisor(ctx context.Context, c config.Config, log io.Writer) (*Supervisor, error) {
	ctx, cancel := context.WithCancel(ctx)
	p, err := engine.Start(ctx, c, log)
	if err != nil {
		cancel()
		return nil, err
	}
	s := &Supervisor{
		c: c, log: log, ctx: ctx, cancel: cancel,
		failed: make(chan struct{}),
		slot:   make(chan struct{}, 1),
	}
	s.engine.Store(p)
	return s, nil
}

// GPU is the device the engine runs on, or "" for the CPU. While there's no
// engine, it's the last one's.
func (s *Supervisor) GPU() string { return s.engine.Load().GPU() }

// Failed is closed once a dead engine couldn't be started again. All further
// requests fail.
func (s *Supervisor) Failed() <-chan struct{} { return s.failed }

// Close stops the engine and waits until it's gone, and with it a request that
// is running. It may be called more than once.
func (s *Supervisor) Close() {
	s.cancel()
	s.slot <- struct{}{}
	defer s.release()
	s.engine.Load().Stop()
}

func (s *Supervisor) release() { <-s.slot }

// Transcribe is engine.Process.Transcribe, but may be called by several at a
// time: they take turns. If the engine dies during a request, that one fails.
//
// A cancelled request returns at once. The engine stops working on it a little
// later: whisper-server looks whether the connection is closed after each step
// of the model, but not while ffmpeg converts the file. The next request waits
// for that, because a restart would load the model again.
func (s *Supervisor) Transcribe(ctx context.Context, in engine.Input) (transcript.Transcript, error) {
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return transcript.Transcript{}, ctx.Err()
	case <-s.ctx.Done():
		return transcript.Transcript{}, errClosed
	}
	select {
	case <-s.engine.Load().Done():
		if err := s.restart(ctx); err != nil {
			return transcript.Transcript{}, err // the slot is given up already
		}
	default:
	}
	defer s.release()
	return s.engine.Load().Transcribe(ctx, in)
}

// restart replaces the dead engine. If that fails or ctx ends, it returns an
// error and the caller's slot is gone. The start goes on without the caller,
// for the next request, and keeps the slot until it's over.
func (s *Supervisor) restart(ctx context.Context) error {
	started := make(chan error)
	go func() {
		err := s.start()
		select {
		case started <- err: // the caller is still there and has the slot
		case <-ctx.Done():
			s.release()
		}
	}()
	select {
	case err := <-started:
		if err != nil {
			s.release()
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// start tries to start an engine in place of the dead one. The slot must be
// held.
func (s *Supervisor) start() error {
	select {
	case <-s.failed:
		return errors.New("the engine is gone, and starting it again has failed")
	default:
	}
	s.engine.Load().Stop() // it's dead, but its temp dir may still be there
	var err error
	for try := 1; try <= maxStarts; try++ {
		if s.ctx.Err() != nil {
			return errClosed
		}
		// No engine is running, so nothing else writes to the log.
		fmt.Fprintf(s.log, "stt-relay: starting the engine again, try %d of %d\n", try, maxStarts)
		var p *engine.Process
		if p, err = engine.Start(s.ctx, s.c, s.log); err == nil {
			s.engine.Store(p)
			return nil
		}
		if s.ctx.Err() != nil {
			return errClosed
		}
		fmt.Fprintf(s.log, "stt-relay: the engine didn't start: %v\n", err)
	}
	close(s.failed)
	return fmt.Errorf("the engine didn't start in %d tries: %w", maxStarts, err)
}
