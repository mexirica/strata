package repository

import (
	"context"
	"errors"
	"fmt"
)

type lifecycleState int

const (
	stateAccepting lifecycleState = iota
	stateShuttingDown
	stateClosed
)

func (r *Repository) beginOperation(ctx context.Context) (func(), error) {
	if ctx == nil {
		return nil, errors.New("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	switch r.state {
	case stateAccepting:
		r.activeOperations++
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
	r.lifecycleMu.Lock()
	r.activeOperations--
	if r.activeOperations == 0 {
		r.lifecycleCond.Broadcast()
	}
	r.lifecycleMu.Unlock()
}

func (r *Repository) shutdownAdmissionError() error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if r.state == stateClosed {
		return ErrClosed
	}
	return ErrShuttingDown
}

func (r *Repository) startShutdownLocked() {
	if r.state != stateAccepting {
		return
	}
	r.state = stateShuttingDown
	close(r.shutdownSignal)
	go r.finishShutdown()
}

func (r *Repository) finishShutdown() {
	r.lifecycleMu.Lock()
	for r.activeOperations > 0 {
		r.lifecycleCond.Wait()
	}
	r.lifecycleMu.Unlock()

	closeErr := r.storage.Close()

	r.lifecycleMu.Lock()
	r.closeErr = closeErr
	r.state = stateClosed
	close(r.closedSignal)
	r.lifecycleMu.Unlock()
}

func (r *Repository) beginIngestion() {
	r.statsMu.Lock()
	r.stats.Ingestions++
	r.statsMu.Unlock()
}

func (r *Repository) endIngestion(readBytes int64) {
	r.statsMu.Lock()
	r.stats.Ingestions--
	r.stats.IngestionBytes -= readBytes
	r.statsMu.Unlock()
}

func (r *Repository) addIngestionBytes(n int) {
	r.statsMu.Lock()
	r.stats.IngestionBytes += int64(n)
	r.statsMu.Unlock()
}

func (r *Repository) beginMaintenance() {
	r.statsMu.Lock()
	r.stats.Maintenance++
	r.statsMu.Unlock()
}

func (r *Repository) endMaintenance() {
	r.statsMu.Lock()
	r.stats.Maintenance--
	r.statsMu.Unlock()
}

// InFlight reports current operation and byte gauges for observability.
func (r *Repository) InFlight() InFlightCounters {
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	return r.stats
}

func (r *Repository) Close() error {
	return r.Shutdown(context.Background())
}

func (r *Repository) Shutdown(ctx context.Context) error {
	r.lifecycleMu.Lock()
	r.startShutdownLocked()
	closed := r.closedSignal
	r.lifecycleMu.Unlock()

	select {
	case <-closed:
		return r.closeErr
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrShutdownTimeout, ctx.Err())
	}
}
