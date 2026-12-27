<div align="center">
<p align="center"><img src="assets/strata.png" alt="Strata logo" width="120" /></p>

# Strata

**Local, content-addressed file storage built in Go.**

Split files into stable chunks, deduplicate their contents, and retrieve them
later from a single manifest CID.

[![CI](https://github.com/mexirica/strata/actions/workflows/ci.yml/badge.svg)](https://github.com/mexirica/strata/actions/workflows/ci.yml)
[![Release](https://github.com/mexirica/strata/actions/workflows/release.yml/badge.svg)](https://github.com/mexirica/strata/actions/workflows/release.yml)
[![Latest release](https://img.shields.io/github/v/release/mexirica/strata?sort=semver)](https://github.com/mexirica/strata/releases/latest)
[![Go version](https://img.shields.io/github/go-mod/go-version/mexirica/strata)](go.mod)
[![Go Report Card](https://goreportcard.com/badge/github.com/mexirica/strata)](https://goreportcard.com/report/github.com/mexirica/strata)

</div>

Strata is a single-node content-addressed store backed by
[BadgerDB](https://github.com/dgraph-io/badger). It uses content-defined
chunking to avoid storing duplicate data and keeps a compact manifest for each
file. The CLI provides the complete lifecycle: add, discover, restore, remove,
collect, and verify.

## Features

- **Content-defined chunking** - FastCDC finds stable chunk boundaries, so
	small edits do not require storing an entire file again.
- **Automatic deduplication** - identical chunks share the same content ID and
	storage entry.
- **Verifiable content** - choose BLAKE3 or SHA-256; reads verify data against
	its CID.
- **Streaming retrieval** - files are reconstructed chunk by chunk instead of
	being loaded entirely into memory.
- **Repository maintenance** - garbage collection removes unreferenced chunks,
	while scrubbing detects missing or corrupted data.
- **Portable configuration** - YAML configuration, command-line path override,
	and `STRATA_*` environment variables through Viper.

## How It Works

```mermaid
flowchart LR
		F[File] --> C[FastCDC chunker]
		C --> H[Hash each chunk]
		H --> CAS[(Content-addressed storage)]
		H --> M[File manifest]
		M --> MCID[Manifest CID]
		MCID --> R[Retrieve file]
		CAS --> R
```

Each manifest records the original name, byte size, and ordered chunk CIDs.
The CID printed by `strata add` identifies that manifest and is the handle used
by `get` and `remove`.

## Project Structure

The internal packages are grouped around the main concepts and responsibilities:

- `internal/content` - CIDs, hashing, chunking, and content-addressed chunk storage.
- `internal/file` - file operations and manifest encoding/storage.
- `internal/repository` - repository lifecycle, configuration, and persisted metadata.
- `internal/maintenance` - garbage collection and integrity checks.
- `internal/storage` - persistent object storage implementation.
- `internal/cli` - command-line interface and configuration loading.

## Installation

### APT (Debian/Ubuntu)

```bash
curl -fsSL https://rodrigomecheri.dev/strata/cli/public-key.gpg | sudo gpg --dearmor --yes -o /usr/share/keyrings/strata-cli-archive-keyring.gpg
echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/strata-cli-archive-keyring.gpg] https://rodrigomecheri.dev/strata/cli stable main" | sudo tee /etc/apt/sources.list.d/strata-cli.list
sudo apt update && sudo apt install strata
```

The `/cli` repository path is intentionally separate so future Strata
executables can have independent package repositories.

Existing installations that still use the previous GitHub Pages URL can
migrate the repository with:

```bash
sudo grep -rlZ 'https://mexirica.github.io/strata' \
    /etc/apt/sources.list \
    /etc/apt/sources.list.d 2>/dev/null |
    sudo xargs -0r sed -i \
        -e 's|https://mexirica.github.io/strata|https://rodrigomecheri.dev/strata|g'

sudo apt update
```

### Go

```bash
go install github.com/mexirica/strata/cmd/cli@latest
```

### Build From Source

Requires Go 1.27.1 or newer.

```bash
git clone https://github.com/mexirica/strata.git
cd strata
mkdir -p bin
go build -trimpath -o bin/strata ./cmd/cli
```

Optionally install the binary somewhere on your `PATH`:

```bash
install -Dm755 bin/strata "$HOME/.local/bin/strata"
```

For development, the CLI can be run directly:

```bash
go run ./cmd/cli --help
```

## Quick Start

Create a repository in the current directory:

```bash
strata init
```

This writes `strata.yaml` and creates `.strata/data`. You can then store and
restore a file:

```bash
# Store a file and capture its manifest CID.
CID=$(strata add ./document.pdf)

# Discover stored files.
strata list

# Restore under its stored name in a destination directory.
mkdir -p ./restored
strata get "$CID" ./restored

# Or choose an exact output filename.
strata get "$CID" --output ./renamed.pdf
```

Remove the manifest when it is no longer needed, then reclaim its unreferenced
chunks:

```bash
strata remove "$CID"
strata gc --dry-run
strata gc
```

## Commands

| Command | Description |
| --- | --- |
| `strata init` | Create the configuration file and data directory |
| `strata add <file>` | Store a file and print its manifest CID |
| `strata get <cid> [directory]` | Restore under the manifest filename in the current or specified directory |
| `strata list` | List manifest CIDs, human-readable sizes, and file names |
| `strata info` | Show repository configuration, capacity, deduplication, and latest maintenance attempts |
| `strata remove <cid>` | Remove a file manifest |
| `strata backup <destination>` | Create a consistent, checksummed repository backup |
| `strata restore <backup> <data-dir>` | Validate and restore a backup into a data directory |
| `strata gc` | Remove chunks that are not referenced by any manifest |
| `strata gc --dry-run` | Report unreferenced chunks without deleting them |
| `strata scrub [manifest-cid]` | Verify all manifests and their referenced chunks, or check a single manifest by CID |
| `strata scrub --all-chunks` | Also verify unreferenced chunks and distinguish orphan damage from file damage |
| `strata inspect` | Report storage usage and the objects that benefit most from deduplication |
| `strata similarity <name-or-cid-a> <name-or-cid-b>` | Compare chunks shared by two stored objects |

Every command accepts `--config <path>`. The default path is `strata.yaml`.

`get` uses the filename stored in the manifest and defaults to the current
directory. The optional directory must already exist. Use `--output <path>` to
choose an exact file path. The second positional argument is now a directory,
not a destination filename; use `--output` to retain the previous exact-path
behavior.

### JSON output and exit codes

Add `--json` to any command for the versioned Strata CLI protocol. The default
human-readable output remains unchanged.

Long-running `add`, `get`, `gc`, `scrub`, and `backup` operations display
progress on stderr only while both stdout and stderr are interactive terminals.
Progress is automatically disabled for JSON output and whenever either stream
is redirected, so it cannot contaminate pipelines or command results. `--quiet`
and `--no-progress` both disable progress; command results and errors are still
emitted. `--no-progress` is intended for callers that want normal command
results without terminal updates; `--quiet` is a concise alias for suppressing
progress/status output.

Service operations also expose synchronous, cumulative progress events with
operation, phase, bytes, chunks, and manifest counters. The CLI currently renders
those events only in interactive sessions; callbacks may be used by other
internal consumers without coupling storage services to terminal output.

Successful results are written as one JSON object to stdout:

```json
{"schema":"strata.v1","ok":true,"command":"add","data":{"cid":"..."}}
```

Errors are written as one JSON object to stderr:

```json
{"schema":"strata.v1","ok":false,"error":{"code":"corruption","message":"..."}}
```

Stdout is reserved for command results. Prompts, warnings, and diagnostics use
stderr. In JSON mode, restore prompts are replaced by a structured
`confirmation_required` error unless `--force` is supplied.

Stable exit codes are:

| Code | Category | Meaning |
| --- | --- | --- |
| `0` | success | The command completed successfully |
| `1` | unknown | An unclassified internal or operational failure |
| `2` | invalid_input | Invalid arguments or configuration |
| `3` | conflict | Repository incompatibility or conflicting destination state |
| `4` | corruption | Corrupt repository or backup data |
| `5` | cancellation | Context cancellation or restore cancellation |
| `6` | io | Storage, filesystem, backup, or restore I/O failure |

The `schema` value identifies the CLI envelope version. `error.code` and command
payload field names are stable machine-readable contracts; human-readable
`error.message` text is not. `error.details` is optional and omitted when no
structured diagnostics are available. JSON listings are staged in a temporary
file and emitted only after listing and repository close succeed; memory usage
is bounded by one page, while temporary disk usage grows with the result size.
Additive fields may be introduced within the same schema version. Removing or
changing an existing field requires a new schema version. These rules apply only
to CLI JSON and do not change persisted CID,
manifest, metadata, or Badger formats.

### Repository information

```bash
strata info
strata info --json
```

`info` opens an existing repository in read-only mode and reports its format
versions, creation timestamp, effective invocation configuration, and persisted
chunking policy. It verifies and counts manifests and chunks under an exclusive
repository lock. Scans are paginated and use a temporary disk-backed index outside
the repository, rather than repository-sized in-memory maps.

`logical_bytes` is the sum of file sizes across stored manifests. `unique_bytes`
is the sum of stored chunk payload sizes, including orphans. `deduplication_ratio`
is `logical_bytes / unique_bytes`; it is JSON `null` (human-readable `n/a`) when
unique bytes are zero. Repeated chunks within and across files are counted once
in unique bytes. Physical space is allocated regular-file storage in the flat
Badger data directory, including database overhead, not just chunk payloads.
Available space is filesystem space available to the current user. All space
and size fields use bytes (`B` in human output). Physical space need not shrink
immediately after GC.

Latest GC, scrub, and backup-stream attempts have UTC start/completion timestamps
and `success`, `failure`, or `findings` outcomes. Missing history is JSON `null`
or human-readable `unavailable`; older repositories have no history until a new
attempt completes. GC dry runs never update history. Scrub does not repair data,
but records its outcome; targeted and all-chunk scans share the latest scrub
record. Backup history describes stream export, not later CLI artifact/checksum
publication, and the stream contains history from before that export. Failed
history writes are reported and do not undo already completed work. Abrupt
process termination may leave the previous record. `info` itself never updates
history, creates a missing repository, or rewrites database files; repositories
requiring write recovery must first be opened normally.

### Storage inspection and content similarity

```sh
strata inspect
strata similarity dataset-v1.bin dataset-v2.bin
```

`inspect` sums manifest file sizes for logical storage and counts each stored
chunk payload once for physical storage, including orphan chunks. Physical
storage is not filesystem disk usage: it excludes manifests, repository
metadata, and Badger overhead. Space saved is logical minus physical and can
be negative. The deduplication ratio is logical divided by physical (`n/a`, or
`null` in JSON, when physical storage is zero).

Total objects counts manifests. Unique chunks counts stored chunk CIDs, while
shared chunks counts those referenced by at least two distinct manifests. The
ranking shows up to three objects with the highest positive percentage of
reused bytes. A chunk shared with another object contributes every occurrence;
for chunks used by only one object, repeated occurrences after the first count
as reused. Empty objects are not ranked.

`similarity` accepts exact stored names or manifest CIDs, not local file paths.
Use a CID when several objects have the same name. A valid CID takes precedence
as a selector; use `name:<stored-name>` to select a literal name that looks like
a CID or begins with `name:`. The report counts shared and exclusive chunk CIDs
without repeats. Shared content is the bytes in the intersection divided by
bytes in the union (100% for two empty objects; 0% for just one empty object).
It measures overlap in chunks, not byte-level matches inside different chunks.

Both commands support `--json`. They verify the manifests and chunk payloads
used in the report and return an error rather than a partial report if those
data cannot be read or verified. They do not change stored objects. `inspect`
scans the whole repository, using temporary disk space for its chunk index.

### Operation logs

Add `--operation-log` to `gc`, `scrub`, `backup`, or `restore` to emit two JSON
log lines to stderr:

```sh
strata gc --dry-run --operation-log
```

Each record has a timestamp (`time`), an `operation` name, and a `msg` of
`operation_start` or `operation_complete`. The completion record adds
`duration_ms` (elapsed command time in whole milliseconds), `result` (`success`
or `failure`), and `success_count` and `failure_count` for that operation.
Failures also include `error`, which contains only the error category, not the
original message, paths, or diagnostic details. For example, a scrub with
integrity findings counts as a failure.

Counters are in memory, separate for each operation, and reset on each CLI
invocation. Collect completion records to count outcomes across invocations.
Timing starts after Cobra accepts the flags and positional arguments and includes
command work such as repository open and close, any restore prompt, and writing
the command result. Help and errors rejected before the operation starts do not
emit operation logs.

The flag leaves stdout, command errors, and exit codes unchanged. With both
`--json` and `--operation-log`, stderr includes the log lines in addition to any
normal error envelope; log records can be identified by `operation` and `msg`.
Without `--operation-log`, the default output and JSON protocol are unchanged.

### Integrity checks with scrub

Run `strata scrub` for a full scan, or `strata scrub <manifest-cid>` to
check only that manifest and the chunks it references. To also verify physical
chunks that are not referenced, run `strata scrub --all-chunks` without a
manifest CID. Scrub does not repair or delete data; only `strata gc` removes
orphans.

In JSON mode a healthy check exits `0` and writes a `strata.v1` result to
stdout with `data.issues: []` and, for a targeted check, `data.manifest_cid`.
A completed check with findings exits `4`, leaves stdout empty, and writes a
`strata.v1` error to stderr with `error.code: "corruption"` and an array in
`error.details` for default and targeted checks. Each finding has a stable
`kind` and a human-readable `error` describing the cause. Manifest and chunk
findings identify the affected objects with `manifest_cid` and/or `chunk_cid`.
An invalid CID exits `2`; a valid but absent target exits `6`, not
`4`. Other operational failures use the shared exit codes and may include
findings from the incomplete scan in `error.details`.

With `--all-chunks`, JSON puts `all_chunks: true`, `summary`, and an `issues`
array under `data` on success or `error.details` on failure. The summary counts
physical chunks and hash failures by reachability; missing chunks and size
mismatches appear as per-manifest findings instead. Chunk findings include
`reachability: "reachable"`, `"orphan"`, or `"unknown"`. If any manifest cannot be
verified and decoded, chunks not reached from a readable manifest are `unknown`,
not orphans. Orphan-only corruption exits `4` because stored bytes failed
verification, but it does not indicate file loss. Scrub uses temporary disk
space for reachability and detailed findings. Interrupt an all-chunks scan with
Ctrl+C; cancellation returns a partial summary and does not publish a report file.

Use `strata scrub <manifest-cid> --json --report scrub.json` to save the same
JSON envelope to a new file. `--report` also works for full scans and without
`--json`. It saves healthy and damaged results only after the scan and repository
close complete and never overwrites an existing path. If saving the report fails,
the command returns the save error. After a completed `--all-chunks` scan, it
still emits the findings and summary: in the JSON error on stderr with `--json`,
or as text on stdout otherwise.

| Finding `kind` | Recommended action |
| --- | --- |
| `corrupted_manifest` | Verify a known-good backup and recover the manifest from it; the stored bytes could not be verified. |
| `invalid_manifest` | Preserve the repository for diagnosis and recover the file from a trusted backup or original source. |
| `unsupported_manifest_version` | Use a Strata release that supports the reported manifest version before treating the data as damaged. |
| `missing_chunk` | Recover the affected file from a verified backup or original source; check fan-out with a full scrub. |
| `corrupted_chunk` | For reachable damage, recover affected files from a verified backup or original source. For confirmed orphans, preview reclamation with `strata gc --dry-run`. Preserve chunks with unknown reachability for diagnosis. |
| `chunk_size_mismatch` | Compare the file with a verified source or backup; the verified chunk length disagrees with its reference. |
| `manifest_size_mismatch` | Address any related chunk findings first, then verify the file against a trusted source or backup. |

### Backup and restore

Create a repository backup and its SHA-256 sidecar:

```bash
strata backup ./daily
# Writes daily.backup.strata and daily.backup.strata.sha256
```

Restore into a new or empty data directory:

```bash
strata restore ./daily.backup.strata ./recovered/data
```

Restore validates the sidecar checksum, loads the Badger backup into a temporary
directory, opens and scrubs the restored repository, and publishes the directory
only after validation succeeds. Truncated, modified, incompatible, or corrupt
backups do not publish a partial repository.

Restore refuses a non-empty destination by default. Confirm replacement at the
interactive prompt, or use `--force` when the destination replacement is intentional:

```bash
strata restore --force ./daily.backup.strata ./recovered/data
```

For a restored repository to become the default repository, point `data_dir` in
the configuration used by Strata to the restored directory.

### Recovering from a full disk

Commands return the categorized exit codes above on failure. When the underlying
error retains `ENOSPC`, Strata returns I/O exit code 6 and reports no space left
on device and the affected repository, configuration, or destination directory.
A failure during repository close is reported even if the file was already
committed; `add` prints its success CID
only after the repository closes successfully.

1. Stop writes and free space outside the repository, or increase its storage
   capacity. **Never manually delete Badger files inside `data_dir`.**
2. After recovering working space, reopen with `strata list` and run
   `strata scrub` (use your usual `--config` argument). A failed command may have
   committed a complete file; inspect before retrying.
3. If reopening or integrity checks fail, stop and retain the data for diagnosis.
   Do not remove manifests or database files to make GC succeed.
4. Inspect `strata gc --dry-run` before running `strata gc`. Only unreachable
   chunks are collectible; shared and committed content must be retained. GC
   also needs working space, and deleting chunks does not guarantee immediate
   filesystem space reclamation by Badger.
5. Retry the same file with the same name and bytes; existing chunks and the
   identical manifest are reused.

Free-space checks cannot guarantee completion: other processes, quotas, inodes,
and database maintenance can still cause a write to fail. Badger v4.9.6 also
converts some errors to text, discarding their syscall cause. Such errors remain
visible but cannot be reliably classified as `ENOSPC` by Strata. This is an
existing backend limitation, not a guarantee of complete disk-full handling.

## Configuration

Running `strata init` creates the default configuration. A complete copy is
also available in [strata.yaml.example](strata.yaml.example).

```yaml
data_dir: .strata/data
hash_algorithm: blake3
max_file_size: 10737418240
max_chunks: 40960
max_name_bytes: 4096
max_concurrent_ingestions: 4
max_concurrent_maintenance: 1
```

| Setting | Default | Description |
| --- | ---: | --- |
| `data_dir` | `.strata/data` | BadgerDB repository directory |
| `hash_algorithm` | `blake3` | Content hash for new writes: `blake3` or `sha256` |
| `max_file_size` | `10737418240` | Maximum accepted size for a new file |
| `max_chunks` | `40960` | Maximum chunks in a new file manifest |
| `max_name_bytes` | `4096` | Maximum UTF-8 name length for a new manifest |
| `max_concurrent_ingestions` | `4` | Maximum simultaneous `add` operations per process |
| `max_concurrent_maintenance` | `1` | Maximum simultaneous maintenance operations per process |

The concurrency defaults are intentionally conservative: they bound ingestion
pressure while keeping one dedicated maintenance lane.
Setting either concurrency value to `0` selects its default.

Settings can be overridden with environment variables prefixed by `STRATA_`:

```bash
STRATA_DATA_DIR=/mnt/archive/strata strata list
STRATA_HASH_ALGORITHM=sha256 strata --config ./archive.yaml init
```

Relative `data_dir` values are resolved from the directory containing the
configuration file.

Chunking is selected only when the repository is initialized and is persisted
in repository metadata. To override the FastCDC defaults for a new repository:

```bash
strata init --min-chunk-size 262144 --normal-chunk-size 1048576 --max-chunk-size 4194304
```

The equivalent `STRATA_MIN_CHUNK_SIZE`, `STRATA_NORMAL_CHUNK_SIZE`, and
`STRATA_MAX_CHUNK_SIZE` environment variables are also accepted by `init`.
Explicit flags take precedence over environment values. Running `init` again
keeps the existing YAML and validates the requested chunking against repository
metadata.

Configuration has four compatibility classes:

| Class | Examples | Policy |
| --- | --- | --- |
| Immutable format | Repository and manifest format versions | Persisted and validated when opening |
| Persisted write policy | Chunking algorithm and sizes | Selected by `init`; metadata is the source of truth |
| Operational preference | Data directory, hash algorithm, and concurrency limits | May change between invocations; hash affects only new CIDs |
| Write safety limit | Maximum file size, chunk count, and name size | Applies to new writes and does not invalidate existing objects |

## Repository Maintenance

### Garbage Collection

Removing a manifest does not immediately remove its chunks because another
manifest may still reference them. Preview collection first:

```bash
strata gc --dry-run
```

Run `strata gc` without the flag to delete unreferenced chunks.

### Integrity Check

```bash
strata scrub
```

The command verifies manifest encoding, chunk availability, chunk hashes,
individual reference sizes, and the reconstructed file size. It exits with an
error when an integrity issue is found.

### Data Directory

The configured data directory contains BadgerDB files such as `.sst`, `.vlog`,
`MANIFEST`, `DISCARD`, and `KEYREGISTRY`. They are implementation details:

> [!WARNING]
> Do not edit individual database files or open the same repository from
> multiple Strata processes. Back up or move the complete data directory only
> while Strata is not running.

## Development

See [Project Structure](#project-structure) for the package layout and the
[development guide](docs/internals/development.md) for focused test commands.
Follow the [code guidelines](CODE_GUIDELINES.md) for design, Go conventions,
error handling, ownership, and test style.

Run the complete test suite:

```bash
go test ./...
```

Run the same checks used by CI:

```bash
go vet ./...
go test -race -coverprofile=coverage.out ./...
mkdir -p bin
go build -trimpath -o bin/strata ./cmd/cli
```

The [CI workflow](.github/workflows/ci.yml) runs these checks on every push and
pull request and publishes the compiled CLI and coverage profile as artifacts.

Contributors changing storage behavior or persisted formats should start with
the [internals documentation](docs/internals/README.md), which covers the
architecture, data flows, concurrency model, integrity guarantees, and test
expectations.


## License

Strata is available under the [MIT License](LICENSE).