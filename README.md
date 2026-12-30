<div align="center">
<p align="center"><img src="assets/strata.png" alt="Strata logo" width="120" /></p>

# Strata

**Local, deduplicated file storage for Linux.**

</div>

Strata uses FastCDC content-defined chunking and content-addressed deduplication to reuse identical chunks across files and versions. Keep datasets, recurring exports, and other large files, then retrieve each exact stored version by its content ID (CID).

<div align="center">

[![CI](https://github.com/mexirica/strata/actions/workflows/ci.yml/badge.svg)](https://github.com/mexirica/strata/actions/workflows/ci.yml)
[![Release](https://github.com/mexirica/strata/actions/workflows/release.yml/badge.svg)](https://github.com/mexirica/strata/actions/workflows/release.yml)
[![Latest release](https://img.shields.io/github/v/release/mexirica/strata?sort=semver)](https://github.com/mexirica/strata/releases/latest)
[![Go version](https://img.shields.io/github/go-mod/go-version/mexirica/strata)](go.mod)

</div>

Strata is a single-node content-addressed store built in Go and backed by BadgerDB. It uses content-defined chunking to identify reusable data even when edits shift bytes within a file.

It provides a CLI for storing, retrieving, inspecting, verifying, and maintaining repository data.

## Why Strata

Traditional file storage treats each file as an independent object. When storing multiple versions of similar files, this can lead to duplicated data.

Strata uses content-defined chunking to identify reusable portions of files.

For example, when a dataset changes slightly, unchanged chunks can be reused instead of storing the entire file again.

Deduplication depends on the actual bytes shared between files. Two exports that look almost identical can still share little data if the exporter rewrites or recompresses most of their contents.

**Key capabilities:**

- **Content-defined chunking:** FastCDC identifies stable chunk boundaries, allowing unchanged content to be reused after insertions or deletions.
- **Automatic deduplication:** Identical chunks share a single storage entry.
- **Content verification:** BLAKE3 or SHA-256 hashes identify chunks and verify retrieved data.
- **Streaming retrieval:** Files are reconstructed chunk by chunk without loading the entire file into memory.
- **Storage inspection:** Understand repository usage, chunk sharing, and similarity between stored objects.
- **Integrity checks:** Detect missing or corrupted manifests and chunks.
- **Garbage collection:** Reclaim chunks no longer referenced by any manifest and return their disk space.
- **Backup and restore:** Create checksummed repository backups and validate them before publishing a restored repository.
- **CLI automation:** Structured JSON output, stable exit codes, and operation logs.

## How it works

Strata separates file metadata from the actual content.

Each file is split into chunks using FastCDC. Chunks are hashed and stored by their content IDs, allowing identical chunks to share the same storage entry.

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

The storage lifecycle consists of four main steps:

1. **Split:** FastCDC identifies chunk boundaries based on file content.
2. **Deduplicate:** Each chunk is hashed using BLAKE3 or SHA-256. Identical chunks share a storage entry.
3. **Record:** A manifest stores the original filename, total size, and ordered chunk references.
4. **Retrieve:** Strata verifies the manifest and streams verified chunks in order to reconstruct the original file.

The CID returned by `strata add` identifies the manifest, not the raw file contents. Files with different names can share chunks while having different manifest CIDs.

Chunks are written before their manifest is published. An interrupted ingestion can leave unreferenced chunks, which can later be reclaimed by garbage collection.

## Installation

### Debian and Ubuntu

```bash
curl -fsSL https://rodrigomecheri.dev/strata/cli/public-key.gpg |
  sudo gpg --dearmor --yes -o /usr/share/keyrings/strata-cli-archive-keyring.gpg

echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/strata-cli-archive-keyring.gpg] https://rodrigomecheri.dev/strata/cli stable main" |
  sudo tee /etc/apt/sources.list.d/strata-cli.list

sudo apt update
sudo apt install strata
```

### Release binaries

Download a build for your Linux architecture from [GitHub Releases](https://github.com/mexirica/strata/releases).

Verify the downloaded archive against the published release checksums before extracting the binary and adding it to your `PATH`.

### Go

```bash
go install github.com/mexirica/strata/cmd/strata@latest
```

This installs an executable named `strata` in `GOBIN` (or `$(go env GOPATH)/bin`
when `GOBIN` is unset). Add that directory to your `PATH`.

### Build from source

Requires Go 1.27.4 or newer.

```bash
git clone https://github.com/mexirica/strata.git
cd strata

mkdir -p bin
go build -trimpath -o bin/strata ./cmd/strata

./bin/strata --help
```

## Quick start

Create a repository in your working directory:

```bash
strata init
```

This creates `strata.yaml` and the `.strata/data` directory.

Store two versions of a file:

```bash
v1=$(strata add ./dataset-v1.bin)
v2=$(strata add ./dataset-v2.bin)
```

Inspect the stored objects:

```bash
strata list
strata similarity "$v1" "$v2"
strata info
```

Retrieve the first version:

```bash
strata get "$v1" --output ./recovered-v1.bin

cmp ./dataset-v1.bin ./recovered-v1.bin
```

Adding a new version does not replace the previous one. Both remain independently retrievable through their manifest CIDs.

To restore using the original stored filename:

```bash
mkdir -p ./restored
strata get "$v1" ./restored
```

The second positional argument is a destination directory, not a filename. Use `--output` when an exact destination path is required.

## Documentation

The [user guide](docs/user-guide.md) contains the detailed reference:

- [Commands and flags](docs/cli-reference.md).
- [Storage inspection](docs/storage-inspection.md).
- [Integrity and maintenance](docs/maintenance.md).
- [Backup and restore](docs/maintenance.md#backup-and-restore).
- [Configuration](docs/configuration.md).
- [CLI automation](docs/automation.md).

Keep backups on a separate disk and test recovery. Integrity checks do not
repair data or replace backups; never manually delete repository database files.
If storage fills up, follow [Recovering from a full disk](docs/maintenance.md#recovering-from-a-full-disk)
before reopening or running garbage collection.

For contributing and understanding the implementation, see the
[development guide](docs/internals/development.md),
[internal documentation](docs/internals/README.md), and
[code guidelines](CODE_GUIDELINES.md).

## License

Strata is available under the [MIT License](LICENSE).
