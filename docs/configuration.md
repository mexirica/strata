# Configuration

[User guide](user-guide.md) | [`init` reference](cli-reference.md#init)

## Prepare settings before init

Strata uses `strata.yaml` by default. You can create or edit this file before
running `init` to choose the data directory, hash algorithm, write limits, and
concurrency limits. An existing configuration is preserved. If it is missing,
`init` creates the defaults below. Omitted settings use defaults; `STRATA_*`
environment variables override YAML values.

```yaml
data_dir: .strata/data
hash_algorithm: blake3
max_file_size: 10737418240
max_chunks: 40960
max_name_bytes: 4096
max_concurrent_ingestions: 4
max_concurrent_maintenance: 1
```

Initialize using the prepared configuration:

```bash
strata --config ./strata.yaml init
```

## YAML settings

| Setting | Default | Description |
| --- | --- | --- |
| `data_dir` | `.strata/data` | Location of the BadgerDB repository. |
| `hash_algorithm` | `blake3` | Hash for new writes: `blake3` or `sha256`. |
| `max_file_size` | `10737418240` | Maximum accepted file size in bytes. |
| `max_chunks` | `40960` | Maximum chunks in a new manifest. |
| `max_name_bytes` | `4096` | Maximum UTF-8 filename length. |
| `max_concurrent_ingestions` | `4` | Maximum simultaneous ingestion operations. |
| `max_concurrent_maintenance` | `1` | Maximum simultaneous maintenance operations. |

Relative `data_dir` values are resolved from the configuration file's directory.
See [strata.yaml.example](../strata.yaml.example) for the example configuration.

## Environment overrides

```bash
STRATA_DATA_DIR=/mnt/archive/strata strata list
STRATA_HASH_ALGORITHM=sha256 strata add ./dataset.bin
```

Use the uppercase setting name with the `STRATA_` prefix for YAML overrides.
The selected configuration file is still required for commands that open a
repository; environment overrides do not replace initialization.

## Chunking configuration

Chunk sizes are not read from YAML. Set them when initializing a new
repository using `init` flags or `STRATA_MIN_CHUNK_SIZE`,
`STRATA_NORMAL_CHUNK_SIZE`, and `STRATA_MAX_CHUNK_SIZE`. Explicit flags override
environment values; otherwise defaults apply. See the
[`init` flag table](cli-reference.md#init) for defaults and constraints.

```bash
strata init \
  --min-chunk-size 262144 \
  --normal-chunk-size 1048576 \
  --max-chunk-size 4194304
```

The chosen chunking policy is persisted and immutable. Repeating `init`
validates requested sizes rather than changing them. Use the same sizes when
repeating `init` on a repository initialized with custom chunk sizes.

## Changes after initialization

Hash algorithm, write limits, and concurrency limits can be adjusted in YAML
for subsequent commands. Hash changes affect new writes only; reads verify
using the algorithm in each CID. Changing write limits does not invalidate
existing objects, but the configuration must remain valid, including
`max_file_size <= max_chunks * persisted min_chunk_size`.
