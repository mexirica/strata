# Development

This guide covers the checks and code paths most relevant to internal changes.
The project requires Go 1.27.4 or newer, uses standard Go tooling, and keeps
tests beside each package.

See [Code Guidelines](../../CODE_GUIDELINES.md) for code-level design and style
rules. This guide covers validation commands and implementation checklists.

## Local Validation

Run the complete suite:

```bash
go test ./...
```

Run the same core checks as CI:

```bash
git ls-files -z '*.go' | xargs -0 gofmt -l # Must print no files.
go mod tidy -diff
go mod verify
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
go vet ./...
go test -race -timeout=10m -coverprofile=coverage.out ./...
mkdir -p bin
go build -trimpath -o bin/strata ./cmd/strata
```

Focused examples:

```bash
go test ./internal/repository/... ./internal/maintenance
go test ./internal/content/cas ./internal/file ./internal/storage
go test -run TestFileService_StoreAndRetrieve_Roundtrip ./internal/file
go test -fuzz=FuzzParseCIDBytes -fuzztime=10s ./internal/content/cid
```

The [CI workflow](../../.github/workflows/ci.yml) runs these checks on pushes to
`main` and `develop` and on pull requests. It preserves the required
`build-and-test` check, cancels superseded PR runs, and limits job execution to
20 minutes. Formatting and module checks do not rewrite source or module files.
Reachable vulnerability findings fail validation; available diagnostics remain
visible in the job log and artifacts.

The CLI (`strata-linux-amd64`), coverage (`coverage`), and vulnerability report
(`govulncheck`) are separate artifacts retained for seven days. Available
coverage and vulnerability reports are uploaded even when later checks fail.

CI also checks GoReleaser configuration and builds unpublished snapshot packages.
With GoReleaser v2.20.3 installed, reproduce this gate locally:

```bash
goreleaser check
goreleaser release --snapshot --clean --skip=publish --timeout=10m
bash .github/scripts/check-release.sh
```

The [package check](../../.github/scripts/check-release.sh) verifies Linux
amd64/arm64, disabled CGO, version injection, and matching binary contents in
both tar archives and Debian packages. Snapshot version injection follows the
tag in GoReleaser metadata, not the snapshot package version.

The [fuzz workflow](../../.github/workflows/fuzz.yml) runs weekly and supports
manual dispatch. Each existing CID, manifest, and cursor target runs for 60
seconds with two workers, a five-minute test timeout, and a ten-minute job limit.
Failing corpus inputs are retained for 14 days. Reproduce the targets locally:

```bash
go test -run='^$' -fuzz='^FuzzParseCIDBytes$' -fuzztime=60s -parallel=2 -timeout=5m ./internal/content/cid
go test -run='^$' -fuzz='^FuzzManifestDecode$' -fuzztime=60s -parallel=2 -timeout=5m ./internal/file
go test -run='^$' -fuzz='^FuzzBadgerListKeysPageCursor$' -fuzztime=60s -parallel=2 -timeout=5m ./internal/storage
```

### Release Gate

The [release workflow](../../.github/workflows/release.yml) still publishes on
`v*` tags. A read-only job validates the triggering commit with the Go checks
and snapshot package checks before publication. Both jobs check out that exact
commit and reject a tag that has moved. Only the publishing job receives
`contents: write`; the existing GPG secrets and signed APT deployment to
`gh-pages` are unchanged. Release concurrency does not cancel active publication;
GitHub may replace a pending run when multiple releases are queued.

GitHub Release creation and APT deployment are not transactional: a later
failure can leave a published release awaiting APT deployment. Local checks do
not verify hosted triggers, required-status integration, or signing/deployment.
Verify those through GitHub Actions after pushing the changes. Actions are pinned
to commit SHAs and maintained by weekly Dependabot updates, alongside Go modules.

## Test Map

| Area | Main test package | Important behavior |
| --- | --- | --- |
| CID | [`internal/content/cid`](../../internal/content/cid) | Binary/text round trips, invalid encodings, fuzzing |
| Hashing | [`internal/content/hasher`](../../internal/content/hasher) | Algorithm selection and known digests |
| Chunking | [`internal/content/chunker`](../../internal/content/chunker) | Reconstruction, deterministic boundaries, cancellation |
| Storage | [`internal/storage`](../../internal/storage) | Persistence, atomic races, cursors, closed state, fuzzing |
| CAS | [`internal/content/cas`](../../internal/content/cas) | Concurrent puts, algorithm-aware verification, corruption |
| Manifests | [`internal/file`](../../internal/file) | Encoding, CRUD, pagination, limits, corruption, fuzzing |
| File service | [`internal/file`](../../internal/file) | Round trips, limits, streaming, early close |
| Maintenance | [`internal/maintenance`](../../internal/maintenance) | Shared chunks, orphan collection, dry runs, scrub issues |
| Repository | [`internal/repository`](../../internal/repository) | Composition, locking, retrieval lifetime, close behavior |
| Metadata | [`internal/repository/metadata`](../../internal/repository/metadata) | Empty-only initialization, persisted chunking, compatibility |
| CLI | [`internal/cli`](../../internal/cli) | End-to-end command workflow and configuration |

Most storage tests use temporary in-memory Badger instances. Persistence and
restart scenarios use temporary directories.

## Test Style

Use table-driven tests whenever an operation has multiple input or expected-result
scenarios. Define a `tests` slice with descriptive case names and run each case
with `t.Run(tc.name, ...)`, keeping the execution and assertions in the subtest.
Include expected errors in the table and compare them with `errors.Is`.

Create mutable fixtures inside each subtest so cases remain independent. Only
share fixtures when cases do not change their state. Keep tables local to their
test and avoid generic test runners or one-row tables.

## CLI Protocol Tests

CLI output contracts use independent JSON golden files under
`internal/cli/testdata/`. Decode each golden and the generated value before
comparing; do not derive expected JSON from Go structs or constants.

Test stdout and stderr separately. JSON success must produce exactly one result
object on stdout and no human text on stdout; JSON errors must produce exactly
one error object on stderr and no result on stdout. Plain-text tests continue to
assert existing human-readable strings and channel behavior.

Subprocess tests must cover stable exit codes, JSON validity, prompt/channel
ownership, cancellation, ENOSPC, and mutation success suppression after close
failure. A new command-specific JSON field may be additive within `strata.v1`;
a field removal or semantic change requires an envelope schema version bump.

Preserve sequential integration tests when later steps depend on earlier ones,
including lifecycle, persistence, pagination, and concurrency workflows. Keep
single-scenario tests and fuzz targets in their natural form. Setup, assertion,
and concurrency loops are not scenario tables.

## Change Checklists

### Failure Injection and Recovery

[`internal/testkit/storage`](../../internal/testkit/storage) provides a
`FailureStore` decorator for `storage.ObjectStorage`. It is imported only by
tests, not by the CLI dependency graph; do not import it from production code.

- Select an operation and one-based call numbers with `Rule.FailOn`, or use
  `Every` for periodic failures. Counters are independent per operation and
  include failed calls. Rules are copied, including their call-number slices.
- `Before` prevents the backend call. `After` injects an error only after a
  successful backend call, leaving committed writes or deletes intact. Backend
  errors take precedence over after-phase injection.
- Use `errors.Is(err, ErrInjectedFailure)` to distinguish injected errors from
  domain errors, and `errors.As` with `*InjectedError` to inspect operation,
  call number, and phase. `Once` fires at most once per decorator instance.
- Set optional `Rule.Cause` to inject a nested syscall or domain error.
  `InjectedError` preserves both that cause and `ErrInjectedFailure` through
  `errors.Is`; rules without a cause retain their existing behavior.
- Concurrent calls have synchronized counters and rule state, but their ordering
  depends on scheduling. Use sequential calls when targeting a specific write.
- Use `NewHarness` with a temporary directory for persistent tests. `Raw` permits
  inspection without consuming injected calls. `Reopen` preserves disk contents
  but resets counters and rule state, including `Once`.
- Initialize repository metadata before using `ReopenRepository`. This helper
  closes raw storage and opens the harness path through `repository.Open`
  without injection. Use the returned Repository's `Retrieve`, `Scrub`, and `RunGC`
  to verify recovery. Close readers even after EOF, and close the Repository before
  reopening the harness. Harness Close bypasses injection for reliable cleanup.

Examples cover both phases of every operation, backend error precedence,
concurrent periodic failures, and retrieval, scrub, and GC after a committed
chunk write reports failure:

```bash
go test -race ./internal/testkit/storage
```

The interrupted-add recovery matrix exercises source-read failures, chunk-count
limits during splitting, chunk writes, and manifest writes (before and after
commit). It reopens persistent storage through Repository, verifies complete published
files and shared chunks, collects all orphans, and retries without duplication:

```bash
go test -race -run TestFileService_StoreFailureRecovery ./internal/file
```

The matrix also injects ENOSPC during chunk and manifest writes, before and after
commit. Persistent close tests exercise both phases and reopen through Repository;
before-close injection leaves the backend open, so harness cleanup closes it
without injection. CLI tests inject a close error after actually closing Repository
and verify that mutation success output is suppressed. On Linux the executable
test directs output to `/dev/full` to verify I/O exit code 6 without filling a disk.

These are deterministic failure-propagation and persisted-state tests, not
certification of actual filesystem exhaustion or Badger shutdown recovery.
Badger v4.9.6 discards syscall identities on some error paths; local mapping tests
verify that such message-only errors are not falsely classified. No dependency
patch is included, and complete issue #5 acceptance is not claimed.

### Readability and Technical Contracts

Use private constants for binary widths and technical limits, deriving offsets
where the relation between fields matters. Keep golden vectors literal and
independent of production constants. Do not rename every zero, loop increment,
or already meaningful default.

Document non-obvious method contracts: borrowed buffer lifetime, verification
before emission, ownership and mandatory Close, validation priority, atomicity,
and partial results on failure. Keep GoDoc concise; explain longer flows in
these guides. Refactoring must preserve errors, validation boundaries, output,
persisted bytes, and lock lifetimes.

### Persisted Formats

1. Read [Storage Format](storage-format.md).
2. Preserve existing vectors or add a versioned reader.
3. Add malformed, truncated, oversized, and unsupported-version cases.
4. Verify both configured hash algorithms.
5. Explain repository compatibility in the pull request.

### Storage Backend Behavior

1. Preserve atomic `PutIfNotExists` behavior under concurrency.
2. Never overwrite an existing content key with different bytes.
3. Keep cursors exclusive and prefix scans ordered.
4. Map backend closed and missing-key states consistently.
5. Exercise persistence, cancellation, and concurrent writers.

### File Operations

1. Keep large files streaming and memory bounded by chunk size.
2. Check limits before unbounded allocation or integer conversion.
3. Publish the manifest only after all chunks are durable.
4. Verify every read before exposing bytes.
5. Test cancellation and early reader close.

### Maintenance

1. In the current manifest-only format, treat manifests as reachability roots.
   In the planned snapshot format, traverse every retained snapshot through its
   directory trees and manifests before considering chunks unreachable.
2. Keep collection mutually exclusive with facade operations.
3. Make dry-run and destructive results distinguishable to callers.
4. Fail toward retaining data when reachability is uncertain.
5. Include shared-chunk, shared-subtree, removed-snapshot, and interrupted-store
   scenarios as the corresponding formats are implemented.

## Known Gaps

Areas where new work should begin with a design decision rather than an
implicit behavior change:

- repository format migrations;
- stable cross-page snapshots for maintenance scans;
- repair or quarantine after scrub findings;
- local daemon lifecycle and Unix-socket access;
- cross-process coordination through the repository daemon.
- immutable snapshot and content-addressed directory-tree formats;
- snapshot retention, selectors, structural diff, and reachability roots;
- read-only FUSE views for selected and retained snapshots;
- local snapshot metadata with remote S3-compatible chunks.
