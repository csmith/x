package temporal

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/worker"
)

var _ Worker = worker.Worker(nil)

func TestKeepWorkerRunning_replacesWorkersThatFailOrStop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	workers := []*fakeRunner{
		{startErr: errors.New("frontend unreachable")},
		{stopped: make(chan error, 1)},
		{stopped: make(chan error)},
	}
	workers[1].stopped <- errors.New("namespace not found")
	b := &fakeBuilder{workers: workers}
	waitDone(
		t,
		keepRunningAsync(
			ctx,
			b.build,
			WithRetryInterval(time.Millisecond),
			WithOnStart(func() {
				w := b.hook()
				assert.True(t, w.started)
				if w == workers[2] {
					cancel()
				}
			}),
		),
	)
	assert.Equal(t, 3, b.built)
	assert.Equal(t, []*fakeRunner{workers[1], workers[2]}, b.hooked)
	assert.True(t, workers[2].interrupted)
}

func TestKeepWorkerRunning_returnsWithoutRetryWhenContextIsDone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	w := &fakeRunner{stopped: make(chan error)}
	b := &fakeBuilder{
		workers: []*fakeRunner{w},
	}
	waitDone(t, keepRunningAsync(ctx, b.build, WithOnStart(cancel)))
	assert.Equal(t, 1, b.built)
	assert.True(t, w.interrupted)
}

func TestKeepWorkerRunning_returnsPromptlyWhenCancelledWhileWaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	b := &fakeBuilder{
		workers: []*fakeRunner{
			{startErr: errors.New("frontend unreachable")},
		},
	}
	logged := &signallingWriter{written: make(chan struct{}, 1)}
	done := keepRunningAsync(
		ctx,
		b.build,
		WithRetryInterval(time.Hour),
		WithWorkerLogger(slog.New(slog.NewTextHandler(logged, nil))),
	)

	select {
	case <-logged.written:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "KeepWorkerRunning didn't log the failure")
	}
	cancel()
	waitDone(t, done)
	assert.Equal(t, 1, b.built)
	assert.Contains(t, logged.String(), "frontend unreachable")
}

// fakeBuilder hands out workers in turn, recording how many it built and
// which were current when the start hook ran.
type fakeBuilder struct {
	mu      sync.Mutex
	workers []*fakeRunner
	built   int
	hooked  []*fakeRunner
}

func (b *fakeBuilder) build() Worker {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.workers[b.built]
	b.built++
	return w
}

// hook records and returns the worker built last.
func (b *fakeBuilder) hook() *fakeRunner {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.workers[b.built-1]
	b.hooked = append(b.hooked, w)
	return w
}

type signallingWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	written chan struct{}
}

func (s *signallingWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.buf.Write(p)
	select {
	case s.written <- struct{}{}:
	default:
	}
	return n, err
}

func (s *signallingWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func keepRunningAsync(ctx context.Context, newWorker func() Worker, opts ...WorkerOption) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		KeepWorkerRunning(ctx, newWorker, opts...)
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "KeepWorkerRunning didn't return")
	}
}

func TestRunWorker_returnsNilWhenContextIsDone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	w := &fakeRunner{stopped: make(chan error)}
	result := runWorkerAsync(ctx, w)

	cancel()
	require.NoError(t, waitFor(t, result))
	assert.True(t, w.interrupted)
}

func TestRunWorker_returnsFatalStopError(t *testing.T) {
	fatal := errors.New("namespace not found")
	w := &fakeRunner{stopped: make(chan error, 1)}
	w.stopped <- fatal

	err := RunWorker(t.Context(), w)
	require.ErrorIs(t, err, fatal)
	assert.False(t, w.interrupted)
}

func TestRunWorker_returnsStartError(t *testing.T) {
	startErr := errors.New("bad options")
	w := &fakeRunner{startErr: startErr}

	assert.ErrorIs(t, RunWorker(t.Context(), w), startErr)
}

type fakeRunner struct {
	startErr    error
	stopped     chan error
	started     bool
	interrupted bool
}

func (f *fakeRunner) Start() error {
	f.started = true
	return f.startErr
}

func (f *fakeRunner) Run(interruptCh <-chan any) error {
	if f.startErr != nil {
		return f.startErr
	}
	select {
	case <-interruptCh:
		f.interrupted = true
		return nil
	case err := <-f.stopped:
		return err
	}
}

func runWorkerAsync(ctx context.Context, w Runner) <-chan error {
	result := make(chan error, 1)
	go func() { result <- RunWorker(ctx, w) }()
	return result
}

func waitFor(t *testing.T, result <-chan error) error {
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		require.FailNow(t, "RunWorker didn't return")
		return nil
	}
}
