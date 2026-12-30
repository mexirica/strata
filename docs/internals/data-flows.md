# Data Flows

This guide follows the high-level operations from `repository.Repository` to persisted
objects. Storage and retrieval are streaming; neither requires the complete
file in memory.

## Initialize and Open

`repository.Init` validates configuration, opens Badger, and loads repository
metadata. If metadata is absent, it checks write limits before creating metadata
in an empty database. Existing metadata must match the requested chunking before
the persisted policy is checked against operational write limits.

`repository.Open` requires existing metadata and constructs the chunker from
its persisted policy. Opening a missing or empty data directory fails without
creating database files. Neither path rewrites existing metadata. Composition
failures close Badger; on success the caller owns the Repository and must Close it.
If composition and cleanup both fail, both error causes are retained.

## Store

```mermaid
sequenceDiagram
    participant Caller
    participant Repository
    participant FileService
    participant FastCDC
    participant CAS
    participant ManifestStore

    Caller->>Repository: Store(ctx, name, reader)
    Repository->>Repository: acquire shared lock
    Repository->>FileService: Store
    FileService->>FastCDC: Split(reader)
    loop each chunk
        FastCDC-->>FileService: raw bytes
        FileService->>CAS: Put(chunk)
        CAS->>CAS: hash and PutIfNotExists
        CAS-->>FileService: chunk CID
    end
    FileService->>ManifestStore: Put(name, size, ordered [CID, size] references)
    ManifestStore->>ManifestStore: encode, hash, PutIfNotExists
    ManifestStore-->>Caller: manifest CID
```

`FileService.Store` validates context, reader, UTF-8 name, total size, and
chunk count while streaming. FastCDC uses a pooled maximum-sized buffer.
Each callback receives borrowed bytes valid only until it returns; Store
persists them synchronously and records their actual length. Cancellation is
checked between reads, not by interrupting a blocked source reader.
Chunks become durable before the manifest makes them reachable. If reading,
chunking, or a write fails before manifest publication, unreferenced chunks are
harmless orphans eligible for the next successful garbage collection. Shared
chunks remain reachable; they must not be deleted as rollback. A manifest write
that commits before reporting an error can leave a complete, retrievable file,
never an incomplete manifest. Retrying the same name and bytes is idempotent.
The CLI emits add's CID only after Store and repository Close both succeed.
An operation error and a close error are returned together, with the operation
error first. A close failure does not roll back a previously committed file.
`StoreWithProgress` reports cumulative bytes and successfully persisted chunks,
then the published manifest. A reporter failure stops chunking before manifest
publication when possible; a failure reporting the final event can happen after
the manifest commit.

## Retrieve

```mermaid
sequenceDiagram
    participant Caller
    participant Repository
    participant FileService
    participant ManifestStore
    participant CAS

    Caller->>Repository: Retrieve(ctx, manifest CID)
    Repository->>Repository: acquire shared lock
    Repository->>FileService: Retrieve
    FileService->>ManifestStore: Get and verify manifest
    Repository-->>Caller: locked streaming reader
    loop ordered [CID, size] references
        FileService->>CAS: Get and verify chunk
        CAS-->>FileService: verified bytes
        FileService->>FileService: check reference length and total bound
        FileService-->>Caller: stream bytes through io.Pipe
    end
    Caller->>Repository: Read EOF or terminal error
    Repository->>Repository: cancel producer and release lock
    Caller->>Repository: Close reader early
    Repository->>Repository: cancel producer and release lock
```

The producer rejects a chunk whose length differs from its reference before
emitting any of that chunk, then rejects totals exceeding the declared file size
and requires the final reconstructed size to match exactly. Errors may therefore
surface while the caller reads, not only when `Retrieve` returns.

The returned reader releases its repository lock and cancels the producer on EOF
or a terminal read error. Callers must still close it when stopping before EOF;
closing is idempotent and also cancels and releases resources exactly once.
`RetrieveWithProgress` reports only verified chunks delivered through the stream,
including the manifest's declared total byte size.
The CLI restores to the manifest's stored filename under the requested directory
(the current directory by default). It rejects manifest names that are not safe
single path components; `--output` explicitly selects a different destination.
Output remains staged beside the destination and is renamed only after the
verified stream has been fully read.

Progress callbacks use `internal/progress.Event`, a cumulative snapshot scoped to
one operation. Callbacks run synchronously in the operation and may abort it by
returning an error. GC reports manifest marking and physical-chunk sweep; scrub
reports verified manifest references and, in all-chunks mode, physical chunks;
backup reports bytes written to its stream. These events do not change persisted
formats. The CLI renders them to stderr only when both output streams are
interactive terminals; JSON mode and redirections disable rendering. Renderer
cleanup always finishes an active terminal line, including on cancellation.

## List

Manifest listing scans `manifest:` keys in CID order. A cursor is the last CID
from the previous page and is exclusive. The implementation inspects one extra
key to determine whether another page exists. Every result is loaded,
hash-verified, and decoded; one corrupt manifest aborts the page rather than
returning untrusted metadata.

The repository facade and CLI use pages of at most 1,000 manifests.
JSON CLI listings encode each page into a temporary file rather than retaining
the complete listing in memory. The single result envelope reaches stdout only
after listing and repository Close succeed. Temporary files are closed and
removed on every exit path; staging failures leave stdout empty.

## Storage Inspection and Content Similarity

`Repository.Info` uses the same exclusive lock and inspector index but skips
ranking. It combines verified manifest/chunk totals with immutable repository
metadata, effective configuration, allocated storage-file bytes, available
filesystem bytes, and optional maintenance history. CLI `info` uses
`repository.OpenReadOnly`, retaining directory-lock exclusion without creating
or changing database files. Output is emitted only after successful repository
close. The temporary inspection index remains outside the repository.

Inspector construction requires both the chunk and manifest stores and a
positive page size. Invalid setup returns `maintenance.ErrInvalidConfig`
without starting a scan.

Under the repository's exclusive lock, inspection pages through stored chunk
CIDs, verifies each payload, and records its size in a disposable disk-backed
index. A paginated manifest scan verifies references and records whether each
chunk belongs to zero, one, or multiple manifests. A second manifest pass uses
that index to build the bounded ranking without keeping repository-wide chunk
or manifest maps in memory. The index is outside the repository and cleaned up
before the report is returned.

Similarity uses the same lock to resolve exact names or load the supplied
manifest CIDs, then compares the two distinct chunk sets. It verifies the
payload and size for each chunk in their union, reading shared payloads only
once. Neither operation changes the storage format or repairs data. The CLI
emits a result only after the repository closes successfully.

## Delete

Delete removes only the manifest key. It is idempotent at the Badger layer and
does not inspect or delete chunks because other manifests may reference them.
Chunk reclamation belongs exclusively to garbage collection.

## Garbage Collection

```mermaid
flowchart TD
    Start[Acquire exclusive repository lock] --> Mark[Page through verified manifests]
    Mark --> Live[Build temporary disk-backed set of referenced chunk CIDs]
    Live --> Sweep[Page through chunk keys]
    Sweep --> Check{CID in live set?}
    Check -->|yes| Keep[Keep chunk]
    Check -->|no, dry run| Report[Count candidate]
    Check -->|no| Delete[Delete chunk]
    Keep --> Sweep
    Report --> Sweep
    Delete --> Sweep
```

The exclusive lock prevents stores and deletes from changing reachability
during collection. Reachable CIDs are held in temporary disk-backed state, so
GC heap usage is bounded independently of the number of unique reachable chunks.
The temporary state is removed on success, failure, and cancellation. In
dry-run mode, `ChunksDeleted` in the result means chunks that would be deleted.

Mark and sweep are separate phases. Any marking failure prevents sweeping;
`ManifestsScanned` retains completed pages, while `ChunksReferenced` is assigned
only after marking succeeds. A sweep failure retains counters for completed
work; a failed deletion does not increment `ChunksDeleted`.

### Disk space reclamation

Sweeping deletes keys, but Badger frees their space only later: an LSM
compaction must meet each deletion tombstone with the value it shadows, and
value-log GC never rewrites the active value-log file. Without help this may
never happen in a short-lived CLI process. After a successful non-dry-run sweep,
the `gc` command therefore calls `Repository.ReclaimSpace`, which holds the
exclusive repository lock while [`storage.Badger.ReclaimSpace`](../../internal/storage/badger_reclaim.go):

1. measures allocated data-directory bytes;
2. closes Badger, flushing the memtable and its tombstones to level 0;
3. opens and closes it once with `CompactL0OnClose`, compacting level 0 into the
   lower levels so tombstones remove the values they delete;
4. reopens it normally, which also starts a new active value-log file;
5. flattens the LSM tree and rewrites value-log files that are at least half
   garbage until none remain, checking cancellation before flattening and
   between rewrites;
6. measures allocated bytes again.

The directory lock is held throughout. Reclamation changes how values are
stored, never which keys or values exist. If a reopen fails, storage remains
closed: later operations fail with `storage.ErrClosed` and repository close
only releases the directory lock. Deletions already committed by the sweep are
not undone. Reclamation is not part of `RunGC`, so the logical GC report is
identical for dry and real runs; it also recovers space left by earlier runs.

Chunk-sized values (at least 1 KiB) are written to Badger's value log in
128 MiB files rather than inline in LSM tables. On a 257 MiB sample, measured
with the same threshold and 64 MiB files, this reduced ingestion disk writes
from 2.73x to 1.87x of the logical bytes, and reclamation after deleting 75%
wrote about 5 MiB instead of at least 72 MiB. The 128 MiB size was not
benchmarked separately.
Values already written inline are still read normally and reclaimed by compaction.

## Scrub

Scrub is a non-repairing diagnostic pass (the writable facade records its outcome):

1. enumerate manifest keys for a full scan, or fetch only the requested manifest
   by CID for a targeted check;
2. hash-verify and decode each selected manifest;
3. load and hash-verify every referenced chunk and compare its reference size;
4. compare the total successfully read bytes with the manifest size;
5. distinguish hash-corrupted manifests, invalid manifest contents, unsupported
   manifest versions, missing or corrupted chunks, and size mismatches.

An absent target CID is a lookup error, not evidence of damage. The targeted
check does not enumerate other manifests, even when they reference the same chunks.

The repository facade holds an exclusive repository lock for the complete pass.
This prevents stores and deletes from changing the manifest set while scrub
enumerates and inspects it. Each storage page remains a separate read snapshot.

Scrub neither repairs nor quarantines data. By default it only follows manifest
roots. With `--all-chunks`, it also records references from verified manifests in
a temporary disk-backed set and then enumerates and hash-verifies physical
chunks. A chunk is reachable if any readable manifest references it, orphan if
no manifest references it and all roots were readable, or unknown otherwise.
Physical hash failures are counted once per chunk. Missing and bad-size
references remain per-manifest findings; missing or corrupt chunks can also
produce reconstructed-size mismatches. GC alone reclaims orphan chunks.

Integrity findings do not stop traversal. Storage or cancellation errors stop
the scan with partial diagnostics. All-chunks findings are streamed to temporary
files by the CLI rather than kept in memory. Both temporary reachability and
reporting state are cleaned up on success, failure, or cancellation.

## Maintenance history

The facade records each completed non-dry-run GC, scrub (any mode), and backup
stream attempt under its existing exclusive lock. History writes use a bounded
cleanup context so cancellation can still record failure. Recording errors are
joined with operation errors; already committed work is never rolled back.
Read-only repository instances skip history writes, and GC dry runs never record.
Backup records stream completion after export, independently of CLI artifact
publication. Missing records in existing repositories are valid; malformed or
unsupported records cause `Info` to fail rather than silently dropping history.
