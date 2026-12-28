# Maintenance and Recovery

[User guide](user-guide.md) | [CLI reference](cli-reference.md)

## Contents

- [Verify repository integrity](#verify-repository-integrity)
- [Reclaim unused chunks](#reclaim-unused-chunks)
- [Backup and restore](#backup-and-restore)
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

GC removes only chunks not referenced by any remaining manifest. It needs
working space, and filesystem usage may not decrease immediately afterward.
See [`remove`](cli-reference.md#remove) and [`gc`](cli-reference.md#gc) for
their arguments and output.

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

## Repository safety

Backup, scrub, and garbage collection hold an exclusive repository operation
lock for their duration. Do not open the same repository from multiple Strata
processes or manually modify individual BadgerDB files.

See [Concurrency and integrity](internals/concurrency-and-integrity.md) for
locking, atomicity, and integrity guarantees.
