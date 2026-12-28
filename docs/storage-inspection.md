# Storage Inspection

[User guide](user-guide.md) | [CLI reference](cli-reference.md)

## Choose a measurement

Strata provides three commands for understanding storage usage and deduplication:

```bash
strata info
strata inspect
strata similarity dataset-v1.bin dataset-v2.bin
```

| Command | Purpose |
| --- | --- |
| [`info`](cli-reference.md#info) | Effective configuration, logical file bytes, unique chunk bytes, and actual disk usage. |
| [`inspect`](cli-reference.md#inspect) | Stored payload usage, shared chunks, and objects benefiting most from reuse. |
| [`similarity`](cli-reference.md#similarity) | Unique chunk content shared between two stored objects. |

## Interpret storage totals

- **Logical bytes:** Sum of the original file sizes across manifests.
- **Unique chunk bytes:** Sum of stored chunk payloads, counting each chunk CID once.
- **Physical disk usage:** Allocated storage occupied by repository files, including BadgerDB overhead.

A high deduplication ratio does not mean the filesystem uses proportionally
less space. Database overhead and other repository files also consume space.
Use `info` for actual repository disk usage, not the payload total in `inspect`.

## Compare files

`similarity` measures overlap in unique chunks, not byte-by-byte similarity.
Its selectors are exact stored names or manifest CIDs, not local paths. Use a
CID when several stored objects share a name. See the
[selector rules](cli-reference.md#similarity) for literal `name:` lookups.

Full inspection verifies stored content and needs temporary disk space. For
findings or verification failures, see [Maintenance and recovery](maintenance.md).
