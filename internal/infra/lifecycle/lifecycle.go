// Package lifecycle runs the components of a process until a signal arrives, then stops them in order.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"time"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/mayckol/gofloat/internal/infra/logger"
)

// Server is a component that serves until it is stopped. The HTTP server wrapper implements it.
type Server interface {
	// Serve blocks until the server stops. It returns nil after Shutdown or Close; any other error,
	// such as a listen error, is a failure.
	Serve() error
	// MarkNotReady makes the readiness probe fail, so traffic moves away before the drain starts.
	MarkNotReady()
	// Shutdown refuses new connections and waits for in-flight requests until ctx ends.
	Shutdown(ctx context.Context) error
	// CancelBase cancels the context every request inherits.
	CancelBase()
	// Close drops every connection, including those of in-flight requests.
	Close() error
	// InFlight is the number of requests that have started and not yet returned.
	InFlight() int
}

// Deadlines of the stop sequence.
type Deadlines struct {
	// Drain is how long in-flight requests get to finish on their own.
	Drain time.Duration
	// Grace is how long they get after their context is cancelled.
	Grace time.Duration
	// Closers is the deadline of the context all closers share.
	Closers time.Duration
	// DrainDelay is the shortest time a server refuses new connections before the closers run and
	// the process exits, so a proxy sees a refused connect instead of a vanished address. It counts
	// from the moment the server stops accepting and overlaps the drain and grace.
	DrainDelay time.Duration
}

// DefaultDeadlines is what the api and the worker run with; the api sets DrainDelay from its config.
// Drain 15 s + grace 2 s + closers 2 s is 19 s, under the 20 s stop_grace_period of the compose file.
var DefaultDeadlines = Deadlines{Drain: 15 * time.Second, Grace: 2 * time.Second, Closers: 2 * time.Second}

type closer struct {
	name string
	fn   func(ctx context.Context) error
}

type task struct {
	name string
	fn   func(ctx context.Context) error
}

// Lifecycle runs servers and tasks and, once they have stopped, the registered closers.
type Lifecycle struct {
	deadlines Deadlines
	servers   []Server
	tasks     []task
	closers   []closer
}

func New(deadlines Deadlines) *Lifecycle {
	return &Lifecycle{deadlines: deadlines}
}

// AddServer registers a server to run. A process with no server, such as the worker, is valid.
func (l *Lifecycle) AddServer(s Server) {
	l.servers = append(l.servers, s)
}

// AddTask registers a function that runs beside the servers, such as a periodic reload. Its context is
// cancelled at stop; it must then return nil. The closers run only after every task has returned.
// A task error stops the run and is returned.
func (l *Lifecycle) AddTask(name string, fn func(ctx context.Context) error) {
	l.tasks = append(l.tasks, task{name: name, fn: fn})
}

// AddCloser registers a function that releases a resource. Closers run in reverse registration order.
func (l *Lifecycle) AddCloser(name string, fn func(ctx context.Context) error) {
	l.closers = append(l.closers, closer{name: name, fn: fn})
}

// Run serves until SIGINT, SIGTERM or the end of parent, then stops the servers and runs the closers.
// A stop caused by a signal returns nil, even when requests were abandoned. A server, task or
// closer error stops the rest and is returned.
func (l *Lifecycle) Run(parent context.Context) error {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	return l.run(ctx)
}

// run is Run without the signal handling, which cannot run inside a synctest bubble.
func (l *Lifecycle) run(ctx context.Context) error {
	g, gctx := errgroup.WithContext(ctx)
	for _, s := range l.servers {
		g.Go(func() error { return serve(s) })
	}
	for _, t := range l.tasks {
		g.Go(func() error { return runTask(gctx, t) })
	}
	g.Go(func() error {
		<-gctx.Done()
		l.stopServers(ctx)
		return nil
	})
	runErr := g.Wait()

	return errors.Join(runErr, l.runClosers(ctx))
}

func serve(s Server) error {
	if err := s.Serve(); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

func runTask(ctx context.Context, t task) error {
	if err := t.fn(ctx); err != nil {
		return fmt.Errorf("task %s: %w", t.name, err)
	}
	return nil
}

func (l *Lifecycle) stopServers(ctx context.Context) {
	var wg sync.WaitGroup
	for _, s := range l.servers {
		wg.Go(func() { l.stopServer(ctx, s) })
	}
	wg.Wait()
}

// stopServer drains s, then waits until DrainDelay has passed since s stopped accepting.
func (l *Lifecycle) stopServer(ctx context.Context, s Server) {
	s.MarkNotReady()
	// Shutdown closes the listener before it waits for the requests in flight.
	refusingSince := time.Now()
	l.drain(ctx, s)
	time.Sleep(time.Until(refusingSince.Add(l.deadlines.DrainDelay)))
}

func (l *Lifecycle) drain(ctx context.Context, s Server) {
	if shutdown(ctx, s, l.deadlines.Drain) == nil {
		return
	}
	s.CancelBase()
	if shutdown(ctx, s, l.deadlines.Grace) == nil {
		return
	}
	log := logger.FromContext(ctx)
	if err := s.Close(); err != nil {
		log.Warn("close server", zap.Error(err))
	}
	log.Warn("abandoned requests", zap.Int("count", s.InFlight()))
}

func shutdown(ctx context.Context, s Server, deadline time.Duration) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deadline)
	defer cancel()
	return s.Shutdown(ctx)
}

func (l *Lifecycle) runClosers(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.deadlines.Closers)
	defer cancel()

	var errs []error
	for _, c := range slices.Backward(l.closers) {
		if err := c.fn(ctx); err != nil {
			errs = append(errs, fmt.Errorf("close %s: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}
