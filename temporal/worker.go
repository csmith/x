package temporal

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// KeepWorkerRunning keeps a worker from newWorker running until ctx is done,
// then stops it as [RunWorker] does and returns.
//
// Each worker is started, then run with [RunWorker]. If it fails to start,
// such as when the frontend is unreachable, or stops before ctx is done, such
// as when a poll keeps failing with a persistent error, KeepWorkerRunning logs
// why, waits for the retry interval and calls newWorker again for a fresh
// worker, as a stopped worker can't be started again. Anything newWorker
// registers is registered again on each new worker, so it must be safe to
// share between them.
func KeepWorkerRunning(ctx context.Context, newWorker func() Worker, opts ...WorkerOption) {
	o := workerOptions{
		logger: slog.Default().With("component", "temporal"),
		retry:  time.Minute,
	}
	for _, opt := range opts {
		opt(&o)
	}

	for {
		w := newWorker()
		err := w.Start()
		if err == nil {
			if o.onStart != nil {
				o.onStart()
			}
			err = RunWorker(ctx, w)
		}
		if ctx.Err() != nil {
			return
		}
		o.logger.Error("Temporal worker stopped, retrying", "error", err, "retry_in", o.retry)

		timer := time.NewTimer(o.retry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// Worker is a [Runner] that can be started ahead of running, as
// [worker.Worker] can. Run must return the result of an earlier Start rather
// than starting again.
//
// [worker.Worker]: https://pkg.go.dev/go.temporal.io/sdk/worker#Worker
type Worker interface {
	Runner
	Start() error
}

// WorkerOption configures [KeepWorkerRunning].
type WorkerOption func(*workerOptions)

type workerOptions struct {
	logger  *slog.Logger
	retry   time.Duration
	onStart func()
}

// WithWorkerLogger logs through logger as given, adding no attributes.
// Without it, KeepWorkerRunning logs through the default logger as it is when
// KeepWorkerRunning is called, with a component=temporal attribute.
func WithWorkerLogger(logger *slog.Logger) WorkerOption {
	return func(o *workerOptions) { o.logger = logger }
}

// WithRetryInterval waits interval, rather than a minute, before replacing a
// worker that failed to start or stopped.
func WithRetryInterval(interval time.Duration) WorkerOption {
	return func(o *workerOptions) { o.retry = interval }
}

// WithOnStart calls onStart each time a worker has started, before it runs.
func WithOnStart(onStart func()) WorkerOption {
	return func(o *workerOptions) { o.onStart = onStart }
}

// Runner runs a worker until interruptCh receives, as [worker.Worker] does.
//
// [worker.Worker]: https://pkg.go.dev/go.temporal.io/sdk/worker#Worker
type Runner interface {
	Run(interruptCh <-chan any) error
}

// RunWorker runs w until ctx is done or w stops itself, such as when a poll
// keeps failing with a persistent error. When ctx is done, w is stopped,
// draining as its options say, and RunWorker returns nil. If w fails to
// start, or stops itself with an error, RunWorker returns that error.
//
// RunWorker stops w before returning, so callers must not call Stop. A worker
// can't be started again after an error, so a caller that retries needs a
// new worker, as [KeepWorkerRunning] makes.
func RunWorker(ctx context.Context, w Runner) error {
	interrupt := make(chan any)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			select {
			case interrupt <- context.Cause(ctx):
			case <-done:
			}
		case <-done:
		}
	}()

	if err := w.Run(interrupt); err != nil {
		return fmt.Errorf("running temporal worker: %w", err)
	}
	return nil
}
