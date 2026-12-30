package storage

import (
	"fmt"
	"strings"
	"sync"
)

// Format strings of Badger v4.9.6 messages that report failures it does not
// (or does not usefully) return to callers. Classification uses the format
// string rather than the rendered text; a test checks each against the pinned
// Badger sources.
const (
	formatIgnoringTable      = "Ignoring table %s"
	formatValueLogSync       = "Error while curlf sync: %v\n"
	formatWriteRequests      = "writeRequests: %v"
	formatMemtableFlush      = "error flushing memtable to disk: %v, retrying"
	formatForcedL0Compaction = "While forcing compaction on level 0: %v"
	formatFlattenCompaction  = "While running doCompact with %+v. Error: %v\n"
	// The iterator then yields an empty value or skips the key without error.
	formatUnreadableValue = "Unable to read: Key: %v, Version : %v, meta: %v, userMeta: %v Error: %v"
	formatSkippedKey      = "While reading key: %x, got error: %v"

	// Flatten workers that find nothing left to pick report this error.
	nothingToCompactMessage = "Unable to fill tables"

	// Badger passes this error text as the format string itself.
	checksumMismatchPrefix = "CHECKSUM_MISMATCH"
)

// badgerHealth is a badger.Logger that records failures and writes nothing.
// One instance is shared by every Badger handle that a storage instance opens.
type badgerHealth struct {
	mu                 sync.Mutex
	writeErr           error
	corruptErr         error
	compactionErr      error
	compactionFailures int
	flushFailures      int
	readErr            error
	readFailures       int
	// flushFailed wakes a pending close after a memtable flush failure.
	flushFailed chan struct{}
	// onWarning receives the format string of each warning or error. It never
	// receives arguments, which may contain keys or paths.
	onWarning func(event string)
}

func newBadgerHealth(onWarning func(string)) *badgerHealth {
	return &badgerHealth{flushFailed: make(chan struct{}, 1), onWarning: onWarning}
}

func (*badgerHealth) Debugf(string, ...any) {}
func (*badgerHealth) Infof(string, ...any)  {}

func (h *badgerHealth) Errorf(format string, args ...any)   { h.record(format, args) }
func (h *badgerHealth) Warningf(format string, args ...any) { h.record(format, args) }

func (h *badgerHealth) record(format string, args []any) {
	event := format
	h.mu.Lock()
	switch format {
	case formatIgnoringTable:
		h.corruptErr = fmt.Errorf("%w: unreadable table: %s", ErrCorrupted, detail(format, args))
	case formatValueLogSync, formatWriteRequests:
		h.latchLocked(detail(format, args))
	case formatMemtableFlush:
		h.latchLocked(detail(format, args))
		h.flushFailures++
		select {
		case h.flushFailed <- struct{}{}:
		default:
		}
	case formatUnreadableValue, formatSkippedKey:
		h.readFailures++
		h.readErr = fmt.Errorf("%w: %s", ErrCorrupted, detail(format, args))
	case formatForcedL0Compaction:
		h.compactionFailedLocked(detail(format, args))
	case formatFlattenCompaction:
		if len(args) > 0 && fmt.Sprint(args[len(args)-1]) == nothingToCompactMessage {
			h.mu.Unlock()
			return
		}
		h.compactionFailedLocked(detail(format, args))
	default:
		if strings.HasPrefix(format, checksumMismatchPrefix) {
			event = checksumMismatchPrefix
		}
	}
	h.mu.Unlock()
	if h.onWarning != nil {
		h.onWarning(strings.TrimSpace(event))
	}
}

func detail(format string, args []any) string {
	return strings.TrimSpace(fmt.Sprintf(format, args...))
}

// latchLocked keeps the first write failure. A failed fsync cannot be retried
// safely because the kernel may already have dropped the dirty pages.
func (h *badgerHealth) latchLocked(message string) {
	if h.writeErr == nil {
		h.writeErr = fmt.Errorf("%w: %s", ErrWriteFailed, message)
	}
}

func (h *badgerHealth) compactionFailedLocked(message string) {
	h.compactionFailures++
	h.compactionErr = fmt.Errorf("%w: %s", ErrReclaimIncomplete, message)
}

func (h *badgerHealth) writeFailure() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writeErr
}

func (h *badgerHealth) corruption() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.corruptErr
}

func (h *badgerHealth) flushFailureCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.flushFailures
}

func (h *badgerHealth) readFailureCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readFailures
}

// readFailuresSince returns the latest read failure recorded after count
// earlier ones, or nil.
func (h *badgerHealth) readFailuresSince(count int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.readFailures == count {
		return nil
	}
	return h.readErr
}

// compactionFailuresSince returns the latest compaction failure recorded after
// count earlier ones, or nil.
func (h *badgerHealth) compactionFailuresSince(count int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.compactionFailures == count {
		return nil
	}
	return h.compactionErr
}

func (h *badgerHealth) compactionFailureCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.compactionFailures
}
