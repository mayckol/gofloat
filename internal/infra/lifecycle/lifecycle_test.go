package lifecycle

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/logger"
)

type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) add(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *recorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

// fakeServer records every call. The first blockedShutdowns calls to Shutdown wait for their
// deadline; a later one succeeds. Serve returns once the server is shut down or closed.
type fakeServer struct {
	rec              *recorder
	blockedShutdowns int
	inFlight         int
	serveErr         error
	closeErr         error

	stopped  chan struct{}
	stopOnce sync.Once
}

func newFakeServer(rec *recorder) *fakeServer {
	return &fakeServer{rec: rec, stopped: make(chan struct{})}
}

func (f *fakeServer) stop() { f.stopOnce.Do(func() { close(f.stopped) }) }

func (f *fakeServer) Serve() error {
	if f.serveErr != nil {
		return f.serveErr
	}
	<-f.stopped
	return nil
}

func (f *fakeServer) MarkNotReady() { f.rec.add("not_ready") }

func (f *fakeServer) Shutdown(ctx context.Context) error {
	f.rec.add("shutdown")
	if f.blockedShutdowns > 0 {
		f.blockedShutdowns--
		<-ctx.Done()
		return ctx.Err()
	}
	f.stop()
	return nil
}

func (f *fakeServer) CancelBase() { f.rec.add("cancel_base") }

func (f *fakeServer) Close() error {
	f.rec.add("close")
	f.stop()
	return f.closeErr
}

func (f *fakeServer) InFlight() int { return f.inFlight }

func closerRecording(rec *recorder, name string, err error) func(context.Context) error {
	return func(context.Context) error {
		rec.add("close " + name)
		return err
	}
}

func cancelledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestRunStopsServersThenRunsClosersInReverseOrder(t *testing.T) {
	errA := errors.New("a failed")
	tests := []struct {
		name             string
		blockedShutdowns int
		closerBErr       error
		wantEvents       []string
		wantElapsed      time.Duration
		wantAbandoned    bool
	}{
		{
			name:       "clean drain",
			wantEvents: []string{"not_ready", "shutdown", "close B", "close A"},
		},
		{
			name:             "forced stop",
			blockedShutdowns: 2,
			wantEvents:       []string{"not_ready", "shutdown", "cancel_base", "shutdown", "close", "close B", "close A"},
			wantElapsed:      17 * time.Second,
			wantAbandoned:    true,
		},
		{
			name:             "base context cancel is enough",
			blockedShutdowns: 1,
			wantEvents:       []string{"not_ready", "shutdown", "cancel_base", "shutdown", "close B", "close A"},
			wantElapsed:      15 * time.Second,
		},
		{
			name:       "an earlier closer failing does not skip the next one",
			closerBErr: errors.New("b failed"),
			wantEvents: []string{"not_ready", "shutdown", "close B", "close A"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				core, logs := observer.New(zapcore.WarnLevel)
				ctx := logger.WithContext(cancelledContext(), zap.New(core))
				rec := &recorder{}
				srv := newFakeServer(rec)
				srv.blockedShutdowns = tt.blockedShutdowns
				srv.inFlight = 3
				lc := New(DefaultDeadlines)
				lc.AddServer(srv)
				lc.AddCloser("A", closerRecording(rec, "A", errA))
				lc.AddCloser("B", closerRecording(rec, "B", tt.closerBErr))

				start := time.Now()
				err := lc.run(ctx)

				assert.Equal(t, tt.wantEvents, rec.all())
				assert.Equal(t, tt.wantElapsed, time.Since(start))
				require.ErrorIs(t, err, errA)
				if tt.closerBErr != nil {
					assert.ErrorIs(t, err, tt.closerBErr)
				}
				if !tt.wantAbandoned {
					assert.Zero(t, logs.Len())
					return
				}
				require.Equal(t, 1, logs.Len())
				entry := logs.All()[0]
				assert.Equal(t, "abandoned requests", entry.Message)
				assert.Equal(t, int64(3), entry.ContextMap()["count"])
			})
		})
	}
}

func TestRunLogsACloseErrorAtWarnAndStillRunsTheClosers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core, logs := observer.New(zapcore.WarnLevel)
		ctx := logger.WithContext(cancelledContext(), zap.New(core))
		closeErr := errors.New("close failed")
		rec := &recorder{}
		srv := newFakeServer(rec)
		srv.blockedShutdowns = 2
		srv.closeErr = closeErr
		lc := New(DefaultDeadlines)
		lc.AddServer(srv)
		lc.AddCloser("A", closerRecording(rec, "A", nil))

		err := lc.run(ctx)

		assert.NoError(t, err, "a server that cannot close is logged, not returned")
		assert.Equal(t, []string{"not_ready", "shutdown", "cancel_base", "shutdown", "close", "close A"}, rec.all())
		warnings := logs.FilterMessage("close server").All()
		require.Len(t, warnings, 1)
		assert.Equal(t, zapcore.WarnLevel, warnings[0].Level)
		assert.Equal(t, closeErr.Error(), warnings[0].ContextMap()["error"])
	})
}

func TestDefaultDeadlinesFitTheComposeStopGracePeriod(t *testing.T) {
	total := DefaultDeadlines.Drain + DefaultDeadlines.Grace + DefaultDeadlines.Closers

	assert.Less(t, total, 20*time.Second)
}

// Both closers wait for their deadline: with one shared context the run ends at 2 s,
// while a fresh 2 s timeout per closer would take 4 s.
func TestRunGivesClosersOneContextWithADeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &recorder{}
		waitForDeadline := func(name string) func(context.Context) error {
			return func(ctx context.Context) error {
				<-ctx.Done()
				rec.add(name + " timed out")
				return ctx.Err()
			}
		}
		lc := New(DefaultDeadlines)
		lc.AddCloser("A", waitForDeadline("A"))
		lc.AddCloser("B", waitForDeadline("B"))

		start := time.Now()
		err := lc.run(cancelledContext())

		assert.Equal(t, 2*time.Second, time.Since(start))
		assert.Equal(t, []string{"B timed out", "A timed out"}, rec.all())
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestRunStopsTheOtherServersAndReturnsAServeError(t *testing.T) {
	listenErr := errors.New("address already in use")
	failingRec, healthyRec, closerRec := &recorder{}, &recorder{}, &recorder{}
	failing := newFakeServer(failingRec)
	failing.serveErr = listenErr
	healthy := newFakeServer(healthyRec)
	lc := New(Deadlines{Drain: time.Second, Grace: time.Second, Closers: time.Second})
	lc.AddServer(failing)
	lc.AddServer(healthy)
	lc.AddCloser("A", closerRecording(closerRec, "A", nil))

	// The parent context is never cancelled: only the serve error can stop the run.
	err := lc.Run(context.Background())

	require.ErrorIs(t, err, listenErr)
	assert.Equal(t, []string{"not_ready", "shutdown"}, healthyRec.all())
	assert.Equal(t, []string{"close A"}, closerRec.all())
}
