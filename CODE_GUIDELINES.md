# Code Guidelines

This guide defines how Strata code should be designed, written, and tested.
It is not a contribution guide: issue management, pull requests, approvals,
and release procedures are outside its scope.

Use these conventions for new and modified code. Do not rewrite unrelated code
just to make it conform. Explain necessary deviations where the contract lives.
Storage integrity and compatibility take precedence over stylistic preferences.

## Contents

- [Design and package boundaries](#design-and-package-boundaries)
- [Formatting and naming](#formatting-and-naming)
- [Configuration and constructors](#configuration-and-constructors)
- [Interfaces and dependencies](#interfaces-and-dependencies)
- [Errors and validation](#errors-and-validation)
- [Context, concurrency, and ownership](#context-concurrency-and-ownership)
- [Streaming and memory](#streaming-and-memory)
- [Persisted data](#persisted-data)
- [Tests](#tests)
- [Documentation and validation](#documentation-and-validation)

## Design and Package Boundaries

- Prefer straightforward, idiomatic Go over frameworks or speculative abstractions.
- Keep functions focused on one responsibility. Extract helpers around meaningful
  operations or contracts, not merely to shorten a function.
- Keep orchestration in `internal/repository`, file behavior in `internal/file`,
  and backend-specific details in `internal/storage`. Follow the
  [architecture guide](docs/internals/architecture.md) for dependency direction.
- Keep CLI commands responsible for arguments, configuration, local file I/O,
  and presentation. Do not put storage policy in command handlers.
- Use `repository.Repository` for production repository operations so lifecycle and
  locking guarantees are preserved.
- Prefer explicit dependency construction. Avoid globals, service locators,
  and dependencies added for hypothetical future features.

## Formatting and Naming

- Format Go files with `gofmt`; use its output rather than manual alignment.
- Keep package names short, lowercase, and specific to their responsibility.
  Avoid catch-all packages such as `utils` or `common`.
- Use descriptive identifiers without repeating the package name unnecessarily.
  Keep common initialisms consistent: `CID`, `ID`, `CLI`, and `UTF8`.
- Use short, consistent receiver names. Avoid renaming existing receivers unless
  it improves the code being changed.
- Keep declarations near their use and limit mutable variables to the scope that
  owns them. Prefer early error returns over deeply nested success paths.
- Name constants for format widths, limits, and meaningful shared values. Do not
  replace every literal with a constant, particularly obvious loop values.
- Keep encoding test vectors literal and independent of production constants.

## Configuration and Constructors

- Follow the existing typed `Config` structs and explicit constructors. Do not
  introduce functional options or a generic configuration layer without a need.
- Give each component configuration appropriate to its responsibility; translate
  repository settings into component configs at the composition boundary.
- Validate required dependencies, ranges, and representability before use.
  Return a descriptive error instead of constructing an unusable component.
- Do not silently replace invalid input with defaults. Apply documented defaults
  at the boundary responsible for user configuration.
- Preserve the separation between immutable repository formats, persisted
  chunking policy, invocation preferences, and write safety limits. See the
  [configuration model](README.md#configuration).
- Constructors that acquire resources must release them on failure. On success,
  make the caller's ownership and cleanup obligations explicit.

## Interfaces and Dependencies

- Start with concrete types. Introduce an interface when a consumer needs a real
  substitution boundary, not automatically for every struct.
- Keep interfaces small and aligned with their consumers. Reuse existing
  contracts such as `storage.ObjectStorage` rather than creating parallel ones.
- Name interface parameters when names clarify semantics or ownership.
- Treat interface changes as changes to every implementation, decorator, and
  directly dependent caller, including test implementations.
- Prefer the standard library and existing dependencies. Evaluate a new
  dependency's necessity, maintenance cost, and effect on storage guarantees.
- Test infrastructure under `internal/testkit` must remain outside production
  dependency graphs. Internal visibility alone does not make code test-only.

## Errors and Validation

- Return errors to callers with enough context to identify the failed operation.
  Use `%w` when wrapping an error whose identity callers need to inspect.
- Use `errors.Is` and `errors.As`; do not compare error strings for control flow.
- Follow existing domain errors and backend error translation. Do not expose
  Badger-specific errors as new higher-level contracts.
- Preserve validation order when it affects observable errors or side effects.
- Check lengths, bounds, and arithmetic overflow before allocation or integer
  conversion. Reject unsupported encodings and algorithms explicitly.
- Do not suppress storage or integrity errors, or return success-shaped defaults
  after failure. Reserve panic for broken programmer invariants, not malformed
  input, cancellation, or ordinary I/O failures.
- Document whether failure can leave committed state or partial output. Avoid
  rollback that can remove content shared by another operation.
- Handle cleanup errors according to the caller's contract; do not hide the
  primary failure or turn a failed operation into success.

## Context, Concurrency, and Ownership

- Pass `context.Context` as the first parameter for cancellable operations.
  Propagate the caller's context instead of replacing it with a background one.
- Do not use context values as configuration or store request contexts in
  long-lived service structs.
- Check cancellation at meaningful operation boundaries. Context cancellation
  alone cannot interrupt an arbitrary blocked `io.Reader`.
- Start goroutines only when the operation needs them. Define how they terminate
  on success, error, cancellation, and early reader closure.
- Document which component owns each resource, who closes it, and whether byte
  slices are owned or borrowed. Copy borrowed data before retaining it.
- Close retrieval readers even after EOF: their repository lock lasts until
  `Close`, and an unclosed reader can block GC and shutdown.
- Protect shared mutable state with the existing synchronization mechanism.
  Avoid changing lock scopes or adding parallel work without examining lifetime
  and atomicity guarantees.
- Do not hold locks across unrelated work. Keep GC exclusive with facade
  operations and remember that repository locks coordinate only one process.
- See [concurrency and integrity](docs/internals/concurrency-and-integrity.md)
  for the operation-specific lock and failure contracts.

## Streaming and Memory

- Keep file storage and retrieval streaming. Do not buffer a complete file to
  simplify validation or error handling.
- Respect chunk buffer lifetimes and keep allocations bounded by validated
  limits. Do not retain a pooled chunk buffer beyond its callback.
- Verify each chunk's hash and reference size before emitting its bytes. Enforce
  the declared total size and require an exact final match.
- A retrieval may emit verified chunks before a later read fails. Callers must
  handle read errors as well as errors returned when opening the stream.
- Distinguish bounded file streaming from maintenance disk-backed reachability:
  GC stores reachable chunk CIDs in temporary on-disk state.
- Optimize only with evidence. Use benchmarks for the relevant workload and
  preserve correctness, ownership, and persisted bytes when optimizing.

## Persisted Data

- Treat CIDs, manifests, metadata, key prefixes, field widths, and byte order as
  compatibility contracts, not implementation details.
- Read [storage format](docs/internals/storage-format.md) and
  [data flows](docs/internals/data-flows.md) before changing those contracts.
- Use the hash algorithm encoded in a CID for verification, independently of
  the algorithm configured for new writes.
- Never overwrite a content-addressed key with different bytes.
- Publish a manifest only after its referenced chunks have been persisted.
  Failed stores may leave orphans; reclaim them through GC, not ad hoc rollback.
- Removing a manifest must not directly delete its shared chunks.
- Complete reachability marking before sweeping. If marking fails or reachability
  is uncertain, retain data. Preserve dry-run behavior and partial-result semantics.
- For format changes, define readability of existing repositories, add independent
  golden vectors and malformed-input tests, and update the format documentation.
  Do not silently migrate or reinterpret existing bytes.

## Tests

- Keep tests beside the package they exercise and follow existing test naming.
  Use `testing` and standard-library assertions unless an existing helper fits.
- Use table-driven subtests for independent scenarios. Give cases descriptive
  names and create mutable fixtures inside each subtest.
- Keep sequential lifecycle and persistence workflows sequential. Do not force
  single scenarios, setup loops, or concurrency loops into tables.
- Test observable behavior and contracts rather than private implementation
  structure. A regression test should fail without its corresponding fix.
- Use temporary in-memory databases for isolated storage tests and temporary
  directories when reopening and durability matter. Never use real user data.
- Check expected errors and returned data. Do not ignore setup failures that
  could make a test pass for the wrong reason.
- Clean up readers, databases, and goroutines even when assertions fail. Use
  `t.Cleanup` and helper functions with `t.Helper` where appropriate.
- Synchronize concurrency tests with channels or other explicit coordination,
  rather than relying on sleeps to establish ordering.
- Exercise relevant corruption, overflow, cancellation, and shared-reference
  cases. Use golden vectors for encodings and fuzz tests for parsers.
- Use the existing [failure injection helpers](docs/internals/development.md#failure-injection-and-recovery)
  to target backend failures and inspect persisted state after reopening.
- Keep tests focused on the behavior introduced or repaired. Do not weaken
  assertions or remove tests to make a change pass.

## Documentation and Validation

- Keep code comments and engineering documentation in English, consistent with
  the repository. Explain non-obvious contracts, not statements visible in code.
- Document exported behavior and ownership with concise GoDoc. Put longer
  architectural explanations in the relevant internal guide.
- When changing behavior, update its directly related documentation and tests.
  Preserve documented errors, output, and compatibility during refactoring.
- Run focused tests first, then the checks appropriate to the change's risk.
  Use the [development guide](docs/internals/development.md#local-validation)
  for commands and [agent workflow](AGENTS.md#validation) for validation scope.
- Report only checks actually executed. Formatting and a successful build are
  not substitutes for behavioral tests.

For general Go idioms, consult [Effective Go](https://go.dev/doc/effective_go)
and [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments).
