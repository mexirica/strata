# AGENTS.md

## 1. Project Overview

Strata is a local, single-node, content-addressed file storage system written in Go.

It uses:
- **FastCDC** for content-defined chunking.
- **BLAKE3 and SHA-256** for content identification.
- **BadgerDB** as its persistent storage backend.
- **Manifests** to describe files through ordered chunk references.

The system provides deduplication, streaming retrieval, integrity verification, garbage collection, and repository maintenance.

### Project Principles

Prioritize the following principles, in order:

1. Data integrity and correctness.
2. Persistence and storage format safety.
3. Predictable failure behavior.
4. Bounded memory usage and streaming operations.
5. Simplicity and maintainability.
6. Performance, when supported by measurements.

Do not sacrifice data safety for implementation convenience. When a request
conflicts with a storage invariant or requires an irreversible architectural
decision, explain the conflict and obtain explicit approval before proceeding.

## 2. Scope and Product Direction

Strata is currently a local, single-process storage system.

Do not assume that it is:
- A distributed storage system.
- A multi-node database.
- A cloud-native storage service.
- A network-accessible daemon.
- A general-purpose filesystem.

Future capabilities may include snapshots, directory trees, a local daemon, FUSE, and remote storage backends.

These are future architectural directions, not necessarily implemented capabilities.

Do not introduce abstractions, dependencies, or infrastructure for hypothetical features unless explicitly requested.

Keep the current system simple while avoiding decisions that unnecessarily prevent future evolution.

## 3. Architecture

Follow the existing layered architecture and dependency direction.

| Package | Responsibility |
|---|---|
| `cmd/strata` | Executable entrypoint |
| `internal/cli` | Cobra commands, configuration, and local file I/O |
| `internal/repository` | Repository facade, lifecycle, composition, and locking |
| `internal/repository/metadata` | Persisted repository metadata and compatibility validation |
| `internal/file` | File operations and manifest encoding |
| `internal/content/chunker` | FastCDC chunking |
| `internal/content/cas` | Content-addressed chunk storage |
| `internal/content/cid` | Content identifiers |
| `internal/content/hasher` | Hash implementations |
| `internal/storage` | Persistent storage abstraction and BadgerDB adapter |
| `internal/maintenance` | Garbage collection and integrity checks |

### Architectural Rules

- Keep dependencies flowing from CLI to repository orchestration, then to file,
  metadata, and maintenance services, and finally to content and storage primitives.
- Keep BadgerDB-specific behavior inside `internal/storage`.
- Do not introduce direct BadgerDB dependencies into higher-level services.
- Keep CLI commands thin. Business and storage logic belong in internal packages.
- Use `repository.Repository` as the repository coordination and lifecycle boundary.
- Avoid global state and service locators.
- Avoid unnecessary interfaces and abstractions.
- Follow existing package boundaries unless there is a concrete architectural reason to change them.

Before changing architecture, inspect the existing implementation and relevant documentation.

## 4. Core Storage Invariants

These invariants must be preserved unless an explicitly approved design changes them.

### Content Addressing

- A CID identifies content bytes.
- CIDs contain the hash algorithm identifier required to verify their content.
- Reads must use the algorithm encoded in the CID, not the current write configuration.
- Never overwrite existing content-addressed data with different bytes.

### Manifests and Chunks

- Manifests are reachability roots.
- Chunk order in a manifest determines reconstruction order.
- Multiple manifests may reference the same chunk.
- Removing a manifest must never directly delete its chunks.
- Publish a manifest only after every referenced chunk has been successfully persisted.
- Publication is the successful atomic insertion of the encoded manifest, not
  completion of chunking or creation of an in-memory manifest.
- A file write is not one transaction. Failed or interrupted stores may leave
  orphan chunks; do not delete them as rollback because another manifest may
  reference them. Reclamation belongs to garbage collection.

### Integrity

- Verify manifest hashes before decoding manifests.
- Verify chunk hashes before exposing their bytes.
- Validate each chunk's size against its manifest reference before emitting it.
- Enforce the declared total size while streaming and require an exact match at EOF.
- Retrieval may fail after earlier verified chunks have been emitted. Propagate
  read errors; a successful `Retrieve` call alone does not prove a complete retrieval.
- Reject malformed, truncated, overflowing, or unsupported persisted data.
- Never silently ignore integrity failures.

### Streaming

- Keep file operations streaming.
- Do not load entire files into memory unnecessarily.
- Respect chunk buffer ownership and lifetime.
- Handle cancellation and early reader closure correctly. Do not assume context
  cancellation can interrupt a blocked source reader.
- Always close retrieval readers, including after EOF or a read error. Their
  shared repository lock lasts until Close, not until Retrieve returns or EOF.
- Release owned resources and locks on every exit path.

### Repository Coordination

- Store, retrieve, delete, list, and scrub use shared repository locks and may overlap.
- Garbage collection and repository Close require exclusive repository locks and wait
  for active operations, including open retrieval readers.
- Keep production operations behind `repository.Repository`; direct lower-level calls
  do not provide repository-wide coordination.
- Repository locks coordinate one process only. Do not infer cross-process guarantees
  or a stable cross-page snapshot from them.

### Garbage Collection

- Garbage collection must preserve every reachable chunk.
- Shared chunks must remain available while referenced by any manifest.
- Marking must complete successfully before sweeping starts.
- If reachability is uncertain, retain data.
- Preserve dry-run semantics.
- Keep collection mutually exclusive with repository operations through Repository.

## 5. Persisted Data and Compatibility

Persisted formats are compatibility boundaries.

Before modifying any persisted representation, read:

- `docs/internals/storage-format.md`
- `docs/internals/data-flows.md`
- `docs/internals/concurrency-and-integrity.md`

Never casually modify:
- CID encoding.
- Manifest encoding.
- Repository metadata.
- BadgerDB key prefixes.
- Binary field widths or byte order.
- Hash algorithm identifiers.
- Chunking metadata.

When changing a persisted format:

1. Explain why the change is necessary.
2. Identify compatibility implications.
3. Define whether existing repositories remain readable.
4. Add or update independent golden test vectors.
5. Test malformed and unsupported data.
6. Document the resulting format.

Never silently migrate, overwrite, or reinterpret existing repository data.

Do not assume that changing a format version automatically provides backward compatibility.

## 6. Go Development Conventions

Follow [Code Guidelines](CODE_GUIDELINES.md) for detailed code conventions.

- Use the Go standard library whenever practical.
- Follow idiomatic Go.
- Keep functions focused and responsibilities explicit.
- Wrap errors with meaningful context.
- Use `errors.Is` and `errors.As` for error inspection.
- Accept `context.Context` for operations that need cancellation.
- Avoid unnecessary goroutines and shared mutable state.
- Make resource ownership and cleanup explicit.
- Document non-obvious concurrency and buffer-lifetime contracts.

Do not introduce a dependency just to avoid a small amount of straightforward code.

Follow the existing naming, formatting, and testing conventions.

## 7. Testing Requirements

Tests are part of the storage contract, not just implementation verification.

Prefer table-driven tests for multiple independent scenarios.

Select fixtures and checks relevant to the changed behavior:
- Temporary Badger databases.
- Independent fixtures.
- Golden vectors for persisted encodings.
- Fuzz tests for parsers and binary formats.
- Race detection for concurrent operations.
- Integration tests for complete storage workflows.

The following is a scenario checklist, not a required suite for every change:

- Empty files.
- Large files.
- Duplicate chunks.
- Shared chunks across manifests.
- Interrupted writes.
- Missing chunks.
- Corrupted chunks and manifests.
- Invalid CIDs.
- Invalid manifest encodings.
- Integer overflow.
- Cancellation.
- Early reader closure.
- Concurrent writes.
- Garbage collection with shared references.
- Repository reopening and persistence.

Do not weaken or remove tests simply to make an implementation pass.

When fixing a bug, add a focused regression test whenever practical. It should
fail without the fix. Preserve sequential tests when their steps depend on one
another; do not force workflows or single cases into scenario tables.

## 8. Development Workflow

Before implementing a task:

1. Understand the requested behavior.
2. Inspect the relevant packages and existing tests.
3. Read the task-specific documentation in the routing table below. Verify
   relevant contracts against the implementation; if they disagree, surface the
   discrepancy rather than silently choosing a new behavior.
4. Identify affected invariants and compatibility boundaries.
5. Prefer the smallest coherent implementation.

### Validation

- Start with tests for the changed packages and directly affected callers.
- For localized Go changes, run focused tests and vet on the affected packages;
  include race detection when concurrent behavior is involved.
- For storage, persisted formats, repository lifecycle, concurrency, maintenance,
  or cross-package workflow changes, run the full CI checks below after focused tests.
- For documentation-only changes, check accuracy, links, and diff hygiene. Go
  tests are unnecessary unless the change also affects executable examples or code.
- Do not run both full ordinary and race-enabled suites by default: the latter
  already executes the tests. Use a separate ordinary run when diagnosing a
  failure or when specifically required.

Full CI checks (see `.github/workflows/ci.yml`):

```bash
go vet ./...
go test -race -coverprofile=coverage.out ./...
mkdir -p bin
go build -trimpath -o bin/strata ./cmd/strata
```

Report the commands actually executed, their outcomes, and any skipped or
blocked checks. Never claim an unexecuted check passed.

Update internal documentation when architectural behavior, storage contracts, or operational guarantees change.

Keep documentation consistent with implemented behavior.

Before finishing, inspect the diff for unrelated edits and preserve pre-existing
user changes. Summarize the behavior changed, validation results, and remaining
risks or compatibility implications. Do not commit unless requested.

## 9. Important Restrictions

In addition to the storage and architecture rules above:

- Do not ignore storage errors or replace failures with success-shaped defaults.
- Do not perform destructive repository operations without explicit authorization.
- Do not rewrite unrelated packages while implementing a focused task.
- Use temporary repositories for tests; never use a user's repository as a
  disposable fixture or run destructive maintenance against it for validation.

---

## Documentation References

Read the documents relevant to the task rather than the entire documentation set.
Use [the internal documentation index](docs/internals/README.md) for additional topics.

| Change area | Read first | Validation focus |
|---|---|---|
| CLI and user-facing behavior | [README](README.md), [Data flows](docs/internals/data-flows.md) | Command workflows, output, errors, and local file cleanup |
| Package boundaries and composition | [Architecture](docs/internals/architecture.md) | Dependency direction and affected callers |
| CIDs, manifests, metadata, or storage keys | [Storage format](docs/internals/storage-format.md), [Data flows](docs/internals/data-flows.md), [Concurrency and integrity](docs/internals/concurrency-and-integrity.md) | Independent golden vectors, malformed inputs, and compatibility |
| File storage and retrieval | [Data flows](docs/internals/data-flows.md), [Concurrency and integrity](docs/internals/concurrency-and-integrity.md) | Streaming, publication failures, verification, cancellation, and reader Close |
| Lifecycle, locking, GC, or scrub | [Concurrency and integrity](docs/internals/concurrency-and-integrity.md), [Data flows](docs/internals/data-flows.md) | Lock lifetimes, shared references, marking failures, dry runs, and partial results |
| Tests and tooling | [Development](docs/internals/development.md), [CI workflow](.github/workflows/ci.yml) | Existing fixtures, test conventions, and required checks |