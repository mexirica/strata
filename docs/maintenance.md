# Maintenance and Recovery

[User guide](user-guide.md) | [CLI reference](cli-reference.md)

## Contents

- [Verify repository integrity](#verify-repository-integrity)
  - [Finding types and recommended actions](#finding-types-and-recommended-actions)
  - [Scrub report publication](#scrub-report-publication)
- [Reclaim unused chunks](#reclaim-unused-chunks)
- [Backup and restore](#backup-and-restore)
- [Failures after completed work](#failures-after-completed-work)
- [Recovering from a full disk](#recovering-from-a-full-disk)
- [Damaged or failing storage](#damaged-or-failing-storage)
- [Repository safety](#repository-safety)

Examples using `$v1` and `$v2` refer to manifest CIDs saved in the
[quick start](../README.md#quick-start). Substitute your stored CIDs when
running these workflows independently.

## Verify repository integrity

Check all stored manifests and their referenced chunks:

```bash
strata scrub
```

Check one file:

```bash
strata scrub "$v1"
```

Also check physical chunks, including orphans, and save a new report:

```bash
strata scrub --all-chunks --json --report ./scrub.json
```

Scrub verifies manifest encoding, chunk availability, hashes, reference sizes,
and reconstructed file sizes. It does not repair or delete data. A completed
scan with findings exits with code `4`. See
[`scrub` options](cli-reference.md#scrub) for report restrictions and failure
behavior, and [CLI automation](automation.md) for machine-readable errors.

Interpret reachability carefully:

- **Reachable:** Referenced by a readable manifest.
- **Orphan:** Unreferenced, with all manifest roots readable and verified.
- **Unknown:** Reachability cannot be established because a manifest could
  not be verified or decoded.

Corruption in a reachable chunk can affect every file referencing it. Damage
limited to confirmed orphans does not necessarily indicate file loss. If a
manifest cannot be read, do not assume unreached chunks are safe to delete.
Recover damaged files from a verified backup or the original source.

### Finding types and recommended actions

Each finding has a stable `kind` and a human-readable `error`, plus the affected
`manifest_cid` and/or `chunk_cid` when available. A missing target manifest is a
lookup failure, not an integrity finding. A full scrub can reveal other files
affected by shared chunks.

| Finding `kind` | Recommended action |
| --- | --- |
| `corrupted_manifest` | Verify a known-good backup and recover the file from it; the stored manifest bytes could not be verified. |
| `invalid_manifest` | Preserve the repository for diagnosis and recover the file from a trusted backup or original source. |
| `unsupported_manifest_version` | Use a Strata release that supports the reported manifest version before treating the data as damaged. |
| `missing_chunk` | Recover the affected file from a verified backup or original source; check other affected files with a full scrub. |
| `corrupted_chunk` | For reachable damage, recover affected files from a verified backup or original source. For confirmed orphans, preview reclamation with `strata gc --dry-run`. Preserve chunks with unknown reachability for diagnosis. |
| `chunk_size_mismatch` | Compare the file with a verified source or backup; the verified chunk length disagrees with its manifest reference. |
| `manifest_size_mismatch` | Address related chunk findings first, then verify the file against a trusted source or backup. |

In `--all-chunks` mode, the summary counts physical chunks and hash failures by
reachability. Missing chunks and size mismatches are per-manifest findings;
missing or corrupt chunks can also produce a reconstructed-size mismatch.
Orphan-only corruption still exits with code `4`, but does not by itself mean
a stored file is lost. Unreached chunks are **unknown**, not safe-to-delete
orphans, if any manifest root cannot be verified and decoded.

### Scrub report publication

Save a targeted check to a new file:

```bash
strata scrub "$v1" --json --report ./scrub.json
```

`--report` also works for full and all-chunks scans and does not require
`--json`. The report contains the JSON success or error envelope, even in plain
mode. Its parent directory must exist and the destination must be new: Strata
stages, syncs, and closes a temporary file beside it, then publishes without
overwriting an existing path.

Healthy scans and completed scans with findings publish a report only after
the scan and repository close succeed. Storage, maintenance-history, close,
or cancellation errors can leave diagnostics from an incomplete command but
do not publish a report. A missing report is not evidence of a clean scan.
All-chunks scans use temporary disk space for reachability and detailed findings;
Ctrl+C stops the scan with partial diagnostics and no report publication.

If saving the report fails, the command returns the save error, not a healthy
result. After a completed `--all-chunks` scan, it still emits the findings and
summary: in the JSON error on stderr with `--json`, or as text on stdout
otherwise. Default and targeted checks preserve findings in the error details,
but a save failure occurs before their normal plain-text result output.
Console-output or temporary-cleanup errors can happen after publication; a
published report does not guarantee that the entire command exited successfully.
See [CLI automation](automation.md) for envelopes, channels, and exit codes.

## Reclaim unused chunks

Removing a manifest does not immediately delete its chunks; other manifests
may still reference them. Only remove a version you no longer need:

```bash
strata remove "$v2"
strata gc --dry-run
```

Review candidate deletions before running collection:

```bash
strata gc
```

GC removes only chunks not referenced by any remaining manifest, then returns
the space they occupied to the filesystem and reports the reclaimed bytes.
Reclamation compacts the database and rewrites storage files that are mostly
deleted data, so it needs working space and can take time on large
repositories. It also reclaims space left by deletions from earlier GC runs.
`--dry-run` neither deletes chunks nor reclaims space. `remove` alone never
frees disk space. See [`remove`](cli-reference.md#remove) and
[`gc`](cli-reference.md#gc) for their arguments and output.

## Backup and restore

Create a backup on a separate disk using an existing destination directory:

```bash
strata backup /mnt/backup/strata-daily
```

This creates two artifacts; keep both together:

```text
strata-daily.backup.strata
strata-daily.backup.strata.sha256
```

Test recovery into a new data directory, leaving the original untouched:

```bash
strata restore /mnt/backup/strata-daily.backup.strata ./recovered-data
```

Restore validates the checksum, loads a temporary repository, and scrubs it
before publishing the destination. Truncated, incompatible, or corrupt
backups do not publish a partial repository. Non-empty destinations require
confirmation or intentional replacement with `--force`; JSON mode does not
prompt. See [`backup`](cli-reference.md#backup) and
[`restore`](cli-reference.md#restore) for all restrictions.

Use a separate [configuration](configuration.md) pointing `data_dir` to the
recovered directory. List stored files and retrieve samples with `get`;
compare them with known originals. A successful backup command is not a
substitute for testing recovery.

## Failures after completed work

A command failure does not necessarily mean nothing was committed:

- Each chunk insertion is independent. A failed `add` can leave orphan chunks;
  a manifest write that commits before reporting an error can leave a complete,
  retrievable file. No incomplete manifest is published.
- `add` prints its success CID only after storage and repository close succeed.
  A close failure does not undo a committed file. Retrying the same name and
  bytes reuses existing chunks and the identical manifest.
- Manifest removal and GC deletions already committed are not rolled back by
  a later failure. A GC marking failure prevents sweeping; a sweep failure can
  leave some orphan chunks already deleted and others still present. If disk
  space reclamation fails after a successful sweep, the deleted chunks stay
  deleted and the error reports how many; a later `strata gc` retries reclamation.
- Writable repositories record scrub, non-dry-run GC, and backup-stream attempts.
  A history-write failure is reported without undoing completed work. Backup
  history describes stream export, not later CLI backup/checksum publication;
  it is not proof that both backup artifacts were saved successfully.
- Progress reporting, result output, or cleanup can fail after the operation
  has completed. Inspect repository state and any published artifacts before
  retrying; an error is not a rollback guarantee.

Never delete chunks as ad hoc rollback: another manifest may reference them.
Use GC only after reachability can be established. See
[atomicity and failure cases](internals/concurrency-and-integrity.md#atomicity-boundaries)
for implementation guarantees.

## Recovering from a full disk

When an underlying error retains `ENOSPC`, Strata reports no space left on
device with operation/path context and uses I/O exit code `6`. This can affect
repository storage, configuration, output files, or temporary maintenance state.
A failure during repository close can occur after a file has been committed.

1. Stop writes and free space **outside** the repository, or increase its storage
   capacity. **Never manually delete BadgerDB files inside `data_dir`.**
2. After recovering working space, reopen with `strata list` and run
   `strata scrub`, using your usual `--config` argument. Inspect before retrying:
   a failed command may already have committed a complete file.
3. If reopening or integrity checks fail, stop and retain the data for diagnosis.
   Do not remove manifests or database files to make GC succeed. If integrity or
   reachability is uncertain, preserve the data and recover from a verified backup
   or original source.
4. Review `strata gc --dry-run` before running `strata gc`. Only unreachable
   chunks are collectible; shared and committed content must remain. GC needs
   working space for its temporary index and database writes. Reclaiming space
   afterward temporarily writes compacted tables and copies of surviving data
   before old files are deleted, so free some space first; if reclamation fails,
   retry `strata gc` once more space is available.
5. Retry the same file with the same name and bytes; existing chunks and the
   identical manifest are reused.

Free-space checks cannot guarantee completion: other processes, quotas, inode
exhaustion, and database maintenance can still cause a write to fail. Badger
v4.9.6 converts some errors to text, discarding their syscall cause. Those errors
remain visible but cannot be reliably classified as `ENOSPC` by Strata. This is
a backend limitation, not a guarantee of complete disk-full handling or recovery.

## Damaged or failing storage

Strata verifies the database tables each time it opens a repository, so opening
takes slightly longer as a repository grows. No command writes Badger's own log
to the terminal.

| Error | Exit code | Meaning | What to do |
| --- | --- | --- | --- |
| `corrupted storage` | `4` | A database table is damaged or missing, or a backup found an unreadable value. A repository with a damaged table does not open at all, including for `list` and `get`. | Keep the directory unchanged for diagnosis and [restore a verified backup](#backup-and-restore) into a new directory. Check the disk. |
| `storage write failed` | `6` | A sync, write, or flush failed. Nothing further is written by that process, and the command does not report success. | Fix the disk or free space, run `strata scrub`, then retry. |
| `storage close abandoned while memtable flush keeps failing` | `6` | Pending data could not be written out. It remains in the write-ahead log and is replayed at the next open. | Free space or fix the disk, then reopen and scrub. |
| `disk space reclamation incomplete` | `6` | Garbage collection deleted the chunks, but compaction did not fully succeed. | Run `strata scrub`, free space, and rerun `strata gc`. |

Never edit or delete files inside `data_dir` to get past these errors.

One known failure is **not** reported: if the storage engine (BadgerDB v4.9.6)
cannot create a file while compacting, for example on a full or failing disk, it
can discard records without an error. Keep free space available, keep verified
backups, and run `strata scrub` after any disk fault. See
[residual limitations](internals/concurrency-and-integrity.md#residual-limitations).

## Repository safety

Backup, scrub, and garbage collection hold an exclusive repository operation
lock for their duration. Do not open the same repository from multiple Strata
processes or manually modify individual BadgerDB files.

See [Concurrency and integrity](internals/concurrency-and-integrity.md) for
locking, atomicity, and integrity guarantees.
