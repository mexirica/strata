# CLI Reference

For installation and a quick start, see the [project README](../README.md).

This reference describes command arguments, flags, defaults, and restrictions.
For task-oriented workflows, start with the [user guide](user-guide.md).

Examples using `$v1` and `$v2` refer to the manifest CIDs saved in the
[quick start](../README.md#quick-start). Replace them with your stored CIDs
when running examples independently.

## Command reference

| Command | Description |
| --- | --- |
| [`strata init`](#init) | Initialize a repository. |
| [`strata add <file>`](#add) | Store a file and print its manifest CID. |
| [`strata get <cid> [directory]`](#get) | Retrieve a stored file. |
| [`strata list`](#list) | List stored manifests, sizes, and filenames. |
| [`strata info`](#info) | Show repository configuration, storage usage, deduplication, and maintenance history. |
| [`strata inspect`](#inspect) | Inspect chunk storage, sharing, and objects benefiting from deduplication. |
| [`strata similarity <a> <b>`](#similarity) | Compare the chunks shared by two stored objects. |
| [`strata remove <cid>`](#remove) | Remove a manifest. |
| [`strata gc [--dry-run]`](#gc) | Preview or reclaim unreferenced chunks. |
| [`strata scrub [manifest-cid]`](#scrub) | Verify manifests and referenced chunks. |
| [`strata scrub --all-chunks`](#scrub) | Also verify chunks not referenced by readable manifests. |
| [`strata backup <destination>`](#backup) | Create a consistent repository backup. |
| [`strata restore <backup> <data-dir>`](#restore) | Validate and restore a backup. |

In command syntax, `<value>` is required and `[value]` is optional. Commands
operate on the repository selected by the configuration, except `restore`,
whose destination is supplied explicitly. Initialize the repository before
using commands that open it.

### Global flags

These flags are accepted by every command, before or after its name:

| Flag | Default | Explanation |
| --- | --- | --- |
| `--config <path>` | `strata.yaml` | Select the YAML configuration. Relative `data_dir` values are resolved from its directory. |
| `--json` | `false` | Emit the versioned JSON protocol instead of human-readable results; errors go to stderr. |
| `--quiet` | `false` | Disable progress, without suppressing results or errors. |
| `--no-progress` | `false` | Disable terminal progress explicitly, without suppressing results or errors. |
| `--operation-log` | `false` | Emit structured operation logs for `gc`, `scrub`, `backup`, and `restore`; it has no logging effect on the other commands. |
| `-h`, `--help` | `false` | Show command usage, arguments, and flags without running the operation. |

For example, `strata --config ./archive.yaml list --json` selects another
repository and emits a JSON listing. See [CLI automation](automation.md)
for output, exit codes, progress, and operation-log details.

### init

`strata init` creates an empty repository or validates an existing repository
against the requested chunking policy. It creates the default configuration
only when the file is missing; an existing YAML is preserved. On success it
prints the data directory. See [Configuration](configuration.md) for preparing
the YAML before initialization.

| Flag | Default (bytes) | Explanation |
| --- | --- | --- |
| `--min-chunk-size <bytes>` | `262144` (256 KiB) | Minimum FastCDC chunk size; the final chunk may be shorter. |
| `--normal-chunk-size <bytes>` | `1048576` (1 MiB) | Target chunk size, not a fixed size for every chunk. |
| `--max-chunk-size <bytes>` | `4194304` (4 MiB) | Maximum chunk size. |

FastCDC requires `64 <= min < normal < max <= 67108864` (64 MiB), and
`normal` must be a power of two. Repository write limits must also be valid.
Flags override chunking environment variables; YAML does not supply these
sizes. The selected policy cannot be changed on an initialized repository.

### add

`strata add <file>` takes one local file path and stores it using its basename.
It prints the manifest CID only after storage and repository close succeed.
It does not recursively capture directories or replace previous stored files.
Identical names and bytes can reuse an existing manifest; different names can
still share chunks. There are no command-specific flags.

### get

`strata get <cid> [directory]` takes a manifest CID, not a local file path or
raw file hash. Without a directory, it writes into the current directory using
the filename stored in the manifest. A supplied directory must already exist.

| Flag | Default | Explanation |
| --- | --- | --- |
| `--output <path>` | Unset | Write to this exact file path instead of deriving a name from the manifest. The parent directory must exist. |

`--output` must not be empty or combined with the positional directory. An
existing destination file is replaced only after the complete verified stream
is staged successfully. A read failure does not replace it. Plain mode prints
no success message; JSON mode reports the CID and destination.

```bash
strata get "$v1" ./restored
strata get "$v1" --output ./recovered-v1.bin
```

### list

`strata list` lists stored files as CID, size, and manifest name. Names are not
unique identifiers; several manifests can have the same name. There are no
positional arguments or command-specific flags. JSON mode returns the complete
listing in `data.items`.

### info

`strata info` reports effective configuration, persisted chunking, content
counts, disk usage, available space, and the latest recorded maintenance
outcomes. It opens the repository read-only but still verifies stored content
and requires exclusive process access to the repository. It is not just a
cheap filesystem size query. There are no positional arguments or
command-specific flags. See [Storage inspection](storage-inspection.md).

### inspect

`strata inspect` reports logical and unique chunk payload bytes, chunk sharing,
deduplication ratio, and objects benefiting most from reuse. Its reported
physical storage is chunk payload, not allocated database disk space; use
`info` for the latter. There are no positional arguments or command-specific
flags. Full inspection verifies content and uses temporary disk space.

### similarity

`strata similarity <name-or-cid-a> <name-or-cid-b>` compares two stored objects.
Each selector is an exact manifest name or a manifest CID, not a local path.
Use CIDs when a name matches several manifests. Prefix a selector with
`name:` to force a literal name lookup when it resembles a CID or itself
starts with `name:`. There are no command-specific flags.

The result reports shared and unique chunk counts and shared-content
percentage. It compares distinct chunk content, not file positions or a
byte-by-byte diff. See [Storage inspection](storage-inspection.md).

### remove

`strata remove <cid>` deletes only that file manifest and prints its CID on
success. It does not delete its chunks, since other manifests may need them.
Removal of an already absent valid manifest CID is idempotent. There are no
command-specific flags. Review [garbage collection](#gc) before reclaiming
unreferenced chunks.

### gc

`strata gc` marks chunks referenced by all manifests, then sweeps unreferenced
chunks. It takes no positional arguments. A marking failure prevents sweeping;
collection never intentionally deletes reachable chunks.

| Flag | Default | Explanation |
| --- | --- | --- |
| `--dry-run` | `false` | Report candidate deletions without deleting chunks or reclaiming disk space. |

Output includes manifests scanned, referenced chunks, physical chunks scanned,
deleted chunks, and reclaimed bytes. With `--dry-run`, the deletion count means
chunks that would be deleted and reclaimed bytes are `0`. Review it before
running actual collection.

After a successful sweep, GC returns the space of deleted data to the
filesystem: it compacts the database and rewrites storage files that are mostly
deleted data. Reclaimed bytes are the decrease in allocated repository data
files, so they can differ from the size of deleted chunks; space from earlier
runs is reclaimed too. In JSON mode, `data.space` contains
`physical_bytes_before`, `physical_bytes_after`, and `reclaimed_bytes`, and is
`null` for dry runs. If reclamation fails, the command fails and reports the
number of chunks already deleted. GC takes an exclusive operation lock and needs
working space. See [Integrity and maintenance](maintenance.md).

### scrub

`strata scrub [manifest-cid]` verifies all manifests and their referenced
chunks, or only the given manifest when a CID is supplied. It does not repair
or delete content. An absent target is a lookup failure, not an integrity
finding.

| Flag | Default | Explanation |
| --- | --- | --- |
| `--all-chunks` | `false` | Also enumerate and verify all physical chunks, including orphan chunks. Cannot be combined with a manifest CID. |
| `--report <path>` | Unset | Save a JSON result/error envelope to a new report file. The path must not be empty or already exist, and its parent must exist. Does not require `--json` and does not suppress console output. |

A completed scan with integrity findings exits with code `4`. Plain output
lists findings and a summary; JSON output uses the protocol envelope. Storage,
cancellation, or publication errors can prevent a report from being produced;
do not treat a missing report as a clean scan. See
[integrity checks](maintenance.md#verify-repository-integrity) for interpreting reachability.
The maintenance guide also covers [finding types](maintenance.md#finding-types-and-recommended-actions)
and [report publication](maintenance.md#scrub-report-publication), including
diagnostics after a report-save failure.

### backup

`strata backup <destination-base>` exports the complete repository into
`<destination-base>.backup.strata` and writes its SHA-256 sidecar at
`<destination-base>.backup.strata.sha256`. Supply a base path, not a final
extension: the command always appends it. The parent directory must exist and
neither artifact may already exist. There are no command-specific flags.

The command prints the backup path and checksum on success. It holds an
exclusive repository operation lock during export. Keep both artifacts
together, preferably on a separate disk, and test restoring them. See
[Backup and restore](maintenance.md#backup-and-restore).

### restore

`strata restore <backup> <data-dir>` takes the actual `.backup.strata` file and
an explicit destination data directory. The matching `<backup>.sha256`
sidecar is required. This restores a repository, not a single original file;
use `get` to retrieve individual files afterward.

| Flag | Default | Explanation |
| --- | --- | --- |
| `--force` | `false` | Authorize replacement of a non-empty destination without prompting. Use only when that replacement is intentional. |

Without `--force`, replacing a non-empty destination requires confirmation.
JSON mode never prompts: it returns a conflict with
`error.details.confirmation_required: true`. Missing or empty destinations do
not need confirmation. Restore validates the checksum and scrubs a temporary
repository before publishing the destination, then prints its path on success.
It uses the explicit destination rather than the configuration's `data_dir`.
Point your configuration at the restored directory to access it with other
commands. See [Backup and restore](maintenance.md#backup-and-restore).

Use `strata <command> --help` to inspect the installed binary's available
options, especially when using a different release.

