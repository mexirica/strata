# Concurrency and Integrity

Strata combines repository-wide coordination in `repository.Repository` with
content-level verification in the manifest and CAS stores.

## Repository Locking

`Repository` owns an `sync.RWMutex` and applies it as follows:

| Operation | Lock | Duration |
| --- | --- | --- |
| Store | Shared | Until manifest creation succeeds or fails |
| Retrieve | Shared | Until the returned reader is closed |
| Delete | Shared | Until the manifest deletion completes |
| List | Shared | For the facade call |
| Scrub (manifest scan, single manifest, or all chunks) | Exclusive | For the complete inspection |
| Backup | Exclusive | For the complete backup stream |
| Inspect and similarity | Exclusive | For name resolution, scanning, and report calculation |
| Info | Exclusive | For verified totals, space measurements, and history reads |
| Garbage collection | Exclusive | For the complete mark-and-sweep run |
| Disk space reclamation | Exclusive | For the Badger reopen, compaction, and value-log rewrite |
| Shutdown / Close | Lifecycle state gate | Until in-flight operations drain and Badger closes |

Store, retrieve, delete, and list can overlap. Scrub and garbage collection
cannot overlap any facade operation. This stabilizes the manifest set and
reachability for the complete scan and prevents stores or deletes from changing
the inspected set.

Non-dry-run GC, scrub, and backup stream export also atomically update optional
latest-attempt metadata while holding their exclusive locks. Scrub remains
non-repairing but is no longer a completely write-free facade operation on a
writable repository. GC dry runs and read-only repository instances do not write
history. History failures propagate without undoing completed operations. CLI
`info` opens Badger read-only, retaining process exclusion but never creating or
rewriting repository files.

Store admission is separately limited by `max_concurrent_ingestions`, and
maintenance admission is separately limited by `max_concurrent_maintenance`.
Waiting for either slot is context-cancellable. These admission limits bound
in-flight write pressure before repository locks are acquired.

Repository lifecycle has three states: accepting, shutting down, and closed.
Its mutex, condition variable, active-operation count, shutdown signals, and
close result are grouped in the private `lifecycle` struct. Operation
gauges and their independent mutex live in `metrics`. Both are owned
by `Repository`; this grouping does not change locking or lifecycle behavior.
When shutdown starts, new operations are rejected with `repository.ErrShuttingDown`.
`Shutdown(ctx)` then drains active operations and closes Badger exactly once;
if `ctx` expires first, it returns `repository.ErrShutdownTimeout` (wrapping
the context error) while shutdown continues in the background. After closure,
operations return `repository.ErrClosed`. `Close` delegates to shutdown with a
background context and is safe to call repeatedly.

A retrieval reader releases automatically at EOF or a terminal read or context
error. Callers must still close it when stopping early. A reader that is
abandoned before EOF can block garbage collection and shutdown completion.

Progress reporter callbacks run synchronously while their repository operation
holds its shared or exclusive lock. They must not call back into `Repository`:
another operation may wait for the lock held by the reporting operation.
`RetrieveWithProgress` invokes its initial event on the caller and later events
on the producer goroutine; its shared lock remains held until the returned reader
is closed. A retrieval reporter must not close that reader, because `Close`
waits for the producer goroutine to finish.

## Atomicity Boundaries

The atomic unit is one storage operation, not one file:

- each chunk insertion is independently atomic and idempotent;
- manifest insertion is atomic only after all chunks exist;
- manifest deletion is one transaction;
- each scan page has its own Badger read snapshot;
- garbage collection's repository lock stabilizes facade reachability, but its pages
  do not form one database transaction;
- garbage collection stores reachable CIDs in temporary disk-backed state and
  removes that state after success, failure, or cancellation;
- scrub uses an exclusive repository lock, so facade stores and deletes cannot
  change the manifest set while the complete scan is in progress; storage pages
  still use separate Badger read snapshots.

This favors bounded transactions and recoverable leaks over a large transaction
covering arbitrary file sizes. Interrupted stores can leak chunks, but cannot
publish a manifest that references a chunk the store never wrote.

## Verification Chain

```mermaid
flowchart LR
    Input[Stored bytes] --> Select[Select algorithm from CID]
    Select --> Hash[Recompute digest]
    Hash --> Compare{Digest matches CID?}
    Compare -->|no| Error[Return integrity error]
    Compare -->|yes, manifest| Decode[Validate and decode manifest]
    Compare -->|yes, chunk| Stream[Release chunk bytes]
```

Manifest bytes are verified before decoding. Chunk bytes are verified before
streaming. Retrieval additionally checks each chunk's length against its
reference, the cumulative bound against the declared size, and exact final
reconstruction. The system fails closed:
hash-invalid data is returned as an error, never as file contents.

## Failure Cases

| Failure point | Observable result | Repository consequence |
| --- | --- | --- |
| Source read or chunking | Store returns an error | Earlier chunks may be orphaned |
| Chunk write | Store returns an error | No manifest is published |
| Manifest write before commit | Store returns an error | No new manifest; unreferenced chunks are orphans |
| Manifest write reports failure after commit | Store returns an error | A complete manifest may already be visible; all its chunks remain reachable |
| Repository close | Close returns an error; CLI does not announce mutation success | Previously committed content may remain complete; recover space and reopen to inspect |
| Manifest corruption | Get/list/scrub reports an error | Chunks remain untouched |
| Missing or corrupt chunk | Retrieval fails while reading | Manifest remains for diagnosis |
| Early retrieval close | Producer is canceled | Lock is released; repository unchanged |
| GC delete failure | GC returns an error | Undeleted garbage remains recoverable |

An add is not a transaction across files: files completed before a later failure
remain retrievable. No failure publishes a partial manifest. A write error does
not necessarily mean nothing was committed, so retrying the same name and bytes
is safe: content addressing reuses existing chunks and the identical manifest.

There is deliberately no immediate chunk rollback. A chunk may already be shared
with another manifest (or become shared by a concurrent store), and deleting it
would break a completed file. The next successful GC marks all published
manifests and removes only unreachable chunks, including orphans from interrupted
adds. A failed mark retains data rather than guessing reachability.

### Disk-full error contract and recovery

The Badger adapter classifies an error as `storage.ErrNoSpace` only when its
received chain matches `syscall.ENOSPC`. The contextual error retains the original
cause, so `errors.Is` can match both identities, and includes the directory for
persistent storage. Already classified errors pass through unchanged. The CLI
adds operation and path context without translating errors: configuration and
destination failures retain their filesystem causes rather than becoming storage
domain errors.

Badger v4.9.6's normal `y.Wrap` and `y.CombineErrors` paths discard error causes.
Strata cannot reconstruct a syscall identity from those errors. They propagate
unchanged rather than being guessed from message text. Therefore full ENOSPC
classification of real Badger open, write, and close failures is not guaranteed;
issue #5 remains only partially addressed without a backend correction.

Recover working space before reopening or collecting: stop writes, free unrelated
files or expand capacity, and never manually delete database files. Reopen,
inspect manifests, and scrub. If integrity or reachability is uncertain, retain
data and stop. Otherwise inspect GC's dry run before collecting orphans. GC needs
space for database writes; logical deletion may not release physical space
immediately. Retrying identical name and bytes is idempotent, including after a
complete commit followed by an error. See the
[full-disk recovery procedure](../maintenance.md#recovering-from-a-full-disk).

## Storage Backend Failures

Badger v4.9.6 reports some failures only through its logger, or not at all.
[`internal/storage`](../../internal/storage/badger_health.go) installs a logger
that writes nothing, drops debug and info messages, and classifies warnings and
errors by their format string. A test checks those strings against the pinned
Badger sources; review this table on every Badger upgrade.

| Badger format string | Strata behavior |
| --- | --- |
| `Ignoring table %s` | Open fails with `storage.ErrCorrupted` |
| `Error while curlf sync: %v\n` (value-log fsync) | Permanent `storage.ErrWriteFailed` |
| `writeRequests: %v` (write batch, including WAL sync) | Permanent `storage.ErrWriteFailed` |
| `error flushing memtable to disk: %v, retrying` | Permanent `storage.ErrWriteFailed`; close may be abandoned |
| `Unable to read: ...`, `While reading key: ...` | `Backup` returns `storage.ErrCorrupted` |
| `While forcing compaction on level 0: %v` | Reclamation returns `storage.ErrReclaimIncomplete` |
| `While running doCompact with %+v. Error: %v\n` | Same, except for flatten workers that found nothing to compact |
| Any other warning or error | Diagnostic only |

A permanent write failure is never retried, because the kernel may discard
dirty pages after a failed `fsync`. It is latched on the storage instance: the
affected write and every later write, deletion, restore, reclamation, and
`Close` return it, so no manifest can be published afterwards. Reads continue
to work. Recover by fixing the underlying fault and opening a new instance.

Badger retries a failed memtable flush forever. After three further failures
while closing, Strata returns `storage.ErrFlushStalled` instead of waiting.
The close continues in the background, keeping the directory lock until it
finishes or the process exits. Acknowledged entries remain in the write-ahead
log for replay.

Diagnostics reach callers through `storage.WithWarningHandler` and
`repository.Config.StorageWarning`. They contain only the format string, never
keys, paths, or other arguments. The CLI emits them with
[`--operation-log`](../automation.md#operation-logs).

### Table verification at open

Badger verifies data block checksums neither at open nor on read by default. A
single damaged block can silently hide every key in a table, and compaction
would then drop them permanently. Before every Badger open, including the
reopens during reclamation, Strata reads the manifest and verifies every block
of every table. A missing or damaged table makes writable and read-only opens
fail with `storage.ErrCorrupted`. This is done outside Badger because its
`ChecksumVerificationMode` panics on some damaged blocks. The cost is
proportional to total table size, roughly 1 ms per MiB on the development
machine; value-log payloads are not read.

### Residual limitations

- **Compaction can lose data silently.** If Badger v4.9.6 fails to create a
  table during compaction (background, forced level 0, or flatten), it discards
  the error without logging and still removes the input tables. Strata cannot
  detect this through the logger, and table verification cannot see keys that
  are no longer listed in the manifest. Keep ample free space, keep verified
  backups, and scrub after storage faults.
- A memtable flush that stalls writes inside one Badger call, such as a large
  restore on a full disk, cannot be interrupted.
- Value-log garbage collection can delete a source file after a failed sync of
  its rewritten copy. Strata reports the failure but cannot prevent the delete.
- Write-ahead log replay truncates at the first invalid record.

## Process Boundary

The repository lock coordinates goroutines in one process only. The supported
operational model is one Strata process per repository. There is no cross-process
operation protocol or distributed lease.

Strata acquires an exclusive, nonblocking lock on the data directory before
opening Badger and bypasses Badger's lock guard. If another process holds that
directory lock, Strata reports `repository is already in use`, includes the
affected directory, and directs the operator to stop the other process and retry.
Strata releases the lock after Badger closes or if opening Badger fails.

## Configuration Validation

[`repository.Init` and `repository.Open`](../../internal/repository/repository.go)
reject unsafe or unrepresentable configurations. Init validates requested
chunking; Open validates and uses chunking loaded from immutable metadata.
Checks include:

- chunk sizes that do not satisfy $0 < min < target < max$;
- a FastCDC minimum below 64 bytes;
- a target size that is not a power of two;
- a maximum chunk size above 64 MiB;
- nonpositive file, chunk-count, or name limits;
- negative concurrent ingestion or maintenance limits (zero selects the default);
- counts or name lengths that cannot fit their manifest fields;
- manifest allocations that cannot fit an `int`;
- a maximum file size greater than `maxChunks * minChunkSize`.

The final rule is conservative: it guarantees the chunk-count limit for any
valid split, but may reject a configuration that would usually fit with larger
average chunks.

For a new initialization, write limits are validated before metadata creation.
For repeated initialization, persisted chunking incompatibility is reported
before requested write-limit incompatibility. Opening with a different hash
algorithm affects new writes only; reads select the verifier from each CID.
