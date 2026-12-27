// Package progress defines operation-neutral service progress events.
package progress

// Event is a cumulative snapshot of work completed by a storage operation.
// Counters are scoped to one operation; Phase explains which work is progressing.
type Event struct {
	Operation          string
	Phase              string
	BytesProcessed     int64
	ChunksProcessed    int64
	ManifestsProcessed int64
	TotalBytes         int64
}

// Reporter receives progress snapshots synchronously. A reporter error stops
// the operation, but cannot roll back work already committed.
type Reporter func(Event) error
