package repository

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

type lifecycleState int

const (
	stateAccepting lifecycleState = iota
	stateShuttingDown
	stateClosed
)

type lifecycle struct {
	mu               sync.Mutex
	cond             *sync.Cond
	state            lifecycleState
	activeOperations int
	shutdownSignal   chan struct{}
	closedSignal     chan struct{}
	closeErr         error
}

type metrics struct {
	mu       sync.Mutex
	counters InFlightCounters
}

func (r *Repository) beginOperation(ctx context.Context) (func(), error) {
	if ctx == nil {
		return nil, errors.New("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.lifecycle.mu.Lock()
	defer r.lifecycle.mu.Unlock()
	switch r.lifecycle.state {
	case stateAccepting:
		r.lifecycle.activeOperations++
		return r.endOperation, nil
	case stateShuttingDown:
		return nil, ErrShuttingDown
	case stateClosed:
		return nil, ErrClosed
	default:
		return nil, ErrClosed
	}
}

func (r *Repository) endOperation() {
	r.lifecycle.mu.Lock()
	r.lifecycle.activeOperations--
	if r.lifecycle.activeOperations == 0 {
		r.lifecycle.cond.Broadcast()
	}
	r.lifecycle.mu.Unlock()
}

func (r *Repository) shutdownAdmissionError() error {
	r.lifecycle.mu.Lock()
	defer r.lifecycle.mu.Unlock()
	if r.lifecycle.state == stateClosed {
		return ErrClosed
	}
	return ErrShuttingDown
}

func (r *Repository) startShutdownLocked() {
	if r.lifecycle.state != stateAccepting {
		return
	}
	r.lifecycle.state = stateShuttingDown
	close(r.lifecycle.shutdownSignal)
	go r.finishShutdown()
}

func (r *Repository) finishShutdown() {
	r.lifecycle.mu.Lock()
	for r.lifecycle.activeOperations > 0 {
		r.lifecycle.cond.Wait()
	}
	r.lifecycle.mu.Unlock()

	closeErr := r.storage.Close()

	r.lifecycle.mu.Lock()
	r.lifecycle.closeErr = closeErr
	r.lifecycle.state = stateClosed
	close(r.lifecycle.closedSignal)
	r.lifecycle.mu.Unlock()
}

func (r *Repository) beginIngestion() {
	r.metrics.mu.Lock()
	r.metrics.counters.Ingestions++
	r.metrics.mu.Unlock()
}

func (r *Repository) endIngestion(readBytes int64) {
	r.metrics.mu.Lock()
	r.metrics.counters.Ingestions--
	r.metrics.counters.IngestionBytes -= readBytes
	r.metrics.mu.Unlock()
}

func (r *Repository) addIngestionBytes(n int) {
	r.metrics.mu.Lock()
	r.metrics.counters.IngestionBytes += int64(n)
	r.metrics.mu.Unlock()
}

func (r *Repository) beginMaintenance() {
	r.metrics.mu.Lock()
	r.metrics.counters.Maintenance++
	r.metrics.mu.Unlock()
}

func (r *Repository) endMaintenance() {
	r.metrics.mu.Lock()
	r.metrics.counters.Maintenance--
	r.metrics.mu.Unlock()
}

// InFlight reports current operation and byte gauges for observability.
func (r *Repository) InFlight() InFlightCounters {
	r.metrics.mu.Lock()
	defer r.metrics.mu.Unlock()
	return r.metrics.counters
}

func (r *Repository) Close() error {
	return r.Shutdown(context.Background())
}

func (r *Repository) Shutdown(ctx context.Context) error {
	r.lifecycle.mu.Lock()
	r.startShutdownLocked()
	closed := r.lifecycle.closedSignal
	r.lifecycle.mu.Unlock()

	select {
	case <-closed:
		return r.lifecycle.closeErr
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrShutdownTimeout, ctx.Err())
	}
}
