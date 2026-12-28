# Snapshot and Directory Tree Semantics

## 1. Identities and immutability

| Object | Identity | What it identifies |
| --- | --- | --- |
| Chunk | Chunk CID | Raw chunk bytes under the algorithm encoded in the CID |
| File manifest | Manifest CID | Canonical file manifest, including its name and ordered chunk references |
| Directory tree | Tree CID | Canonical directory node, including its metadata and direct entries |
| Snapshot | Snapshot ID | One immutable capture record referring to a root Tree CID |

A snapshot has an independent, unique Snapshot ID, one root Tree CID, a
creation time, at most one optional parent Snapshot ID, and optional user
metadata. Its record is immutable after publication: changing any record field
requires a new snapshot. ID generation and record serialization are specified
by the catalog, not inferred from a path or a root CID.

Snapshot identity and tree identity are different. Two separate captures of
the same tree receive different Snapshot IDs and can share the same root Tree
CID. Creation time, parent, Snapshot ID, and user metadata are not part of the
directory tree encoding and do not change its CID.

Content objects are immutable. With the same canonical format, hash algorithm,
and encoded data, an object reuses the same CID. This does not imply the same
CID across different hash algorithms or format versions. A shared object may
be referenced from multiple paths and snapshots; a CID is not a path identity.

## 2. Parent relationships

A snapshot may have no parent or exactly one parent. A parent must identify an
already published snapshot in the same repository when the child is published.
Missing parents, self-parenting, and cycles are invalid.

The parent records capture lineage only. Each snapshot's root completely
describes its own tree: lookup never falls back to a parent, and a child does
not inherit files omitted from its root. The parent field cannot be changed
after publication and does not change the root Tree CID.

Parent deletion and retention rules belong to the catalog/retention design.
This contract does not authorize cascading deletion, imply that all ancestors
are retained forever, or permit deletion of shared content reachable from a
retained snapshot.

## 3. Directory tree model

A directory node describes one directory and only its direct children:

```text
DirectoryNode
  format version
  directory metadata: permission bits, mtime
  entries sorted by UTF-8 name bytes

FileEntry
  name
  type: file
  target: file-manifest CID
  file metadata: permission bits, mtime

DirectoryEntry
  name
  type: directory
  target: child Tree CID
```

Directory metadata belongs to its node, including the root node, not to a
second copy on the parent's entry. File metadata belongs to its file entry;
the current file manifest has no permission or timestamp fields.

The directory's own name belongs to its parent's entry and is not encoded in
the child node. The root has no name. Empty directories are nodes with zero
entries and their own metadata; they must not disappear during capture.

Every entry target must have the declared object type. A file target must be a
valid file manifest; a directory target must be a valid directory node.
Dangling references and directory-reference cycles are invalid. Structural
sharing is allowed: the same valid child tree can occur in multiple branches.
That makes the stored representation a DAG, not a global path-to-file index.

The Tree CID hashes the complete canonical node. Entry order, names, types,
targets, and included metadata all affect its identity. Writers sort entries
before encoding; readers reject duplicate names and non-canonical ordering
rather than reinterpret them. Reads verify each object's CID before using its
contents. Exact encoding and resource limits are defined by the tree format.

## 4. Canonical paths and names

A logical snapshot path is distinct from an operating-system input path:

- The root path is the empty string (`""`).
- Non-root paths consist of one or more name components separated by `/`.
- Paths are relative to the snapshot root, never to the process working
  directory or the source machine's absolute capture path.
- Each component must be nonempty valid UTF-8, not `.` or `..`, and contain
  neither `/` nor NUL. Backslash is an ordinary name character.
- Names are case-sensitive. No Unicode normalization or case folding occurs.
- Exact duplicate names in one directory are invalid. The same name in
  different directories is valid; visually similar but byte-distinct names
  are distinct entries.
- Absolute logical paths, leading/trailing separators, repeated separators,
  and dot components are rejected, not silently cleaned or resolved.

The logical namespace uses `/` even where local filesystem paths use another
separator. Ingestion derives canonical paths relative to its selected source
root and validates each component. Local source-path resolution is not an
excuse to normalize an invalid logical snapshot path.

Lookup begins at the root Tree CID and resolves one direct-child name at a
time. An absent name is not found; an intermediate file cannot be traversed as
a directory. Direct-child listing uses UTF-8 byte order, regardless of locale
or filesystem enumeration order. The empty path resolves to the root node.

## 5. Entry types and skipped symlinks

Only regular files and directories are represented. Hard-linked regular files
are independent path entries that can share content CIDs; hard-link topology
and inode identity are not preserved.

Symlinks are skipped, never followed, and never encoded as entries. This
applies to file links, directory links, broken links, links outside the source,
and link cycles. Every skipped symlink inside the selected tree is reported
by its canonical relative path and a skipped-symlink reason. Reports are
ordered by canonical path bytes. A symlink cannot serve as the selected root,
because a capture requires a directory root; root validation fails rather than
following it or publishing an empty capture.

Skipping a symlink is a supported omission, not an ingestion error. It can
still indirectly affect identity: adding or removing a symlink can change the
containing directory's `mtime`, and directory `mtime` is included in its node.
The report itself is not part of the tree encoding.

Sockets, FIFOs, device nodes, and other unsupported entry types fail ingestion.
They are not silently skipped or opened as regular files. Invalid paths,
unreadable entries, and inconsistent metadata also fail ingestion.

## 6. Metadata and manifest compatibility

The included metadata for both files and directories is:

| Field | Contract |
| --- | --- |
| Permission bits | Only the `0o777` read/write/execute bits |
| Modification time | Unix seconds plus nanoseconds, where nanoseconds are in `[0, 999999999]` |

Timestamps denote UTC instants, without timezone or monotonic-clock data.
Seconds may be negative for instants before the Unix epoch. A zero timestamp
is not a marker for missing metadata. Source filesystems with coarse precision
retain the precision they actually report; no finer precision is invented.
Unavailable or unrepresentable required metadata is an ingestion error.

Access time, change time, ownership, ACLs, extended attributes, inode/device
numbers, and setuid/setgid/sticky bits are excluded. Changing only an excluded
field does not change the tree if all included fields and content stay equal.
Excluded fields are not promised to round-trip through restore or FUSE.

File metadata changes affect the containing tree, not the file manifest CID.
Directory metadata changes affect that directory node and its ancestors.
Directory metadata is applied after creating its descendants on restore so
those writes do not replace the captured `mtime`.

Keep the existing file manifest format: a file entry's name must exactly match
its manifest name. A different file basename therefore requires a different
manifest, even if bytes and chunks are unchanged. Moving a file to another
directory with the same basename can reuse the manifest. No full logical path
is inserted into the manifest name. See the existing
[manifest encoding](storage-format.md#manifest-encoding).

## 7. Changes and rename inference

Snapshot comparison operates on paths, entry types, target CIDs, and included
metadata. It does not require stable File IDs or independent file histories.

- At a path present only on the new side, an entry was added.
- At a path present only on the old side, an entry was removed.
- At a shared path, a type, target, or included metadata difference is a change.
- An identical subtree CID allows comparison to skip its unchanged descendants
  under the same format and hash policy.

A rename or move is inferred by comparing removals and additions. It is not
an intrinsic persisted event. Equal target CIDs can suggest a move, but shared
content can produce multiple candidates. Renaming a file changes its manifest
name and CID, so content comparison may need the validated chunk references
rather than a manifest-CID match. Neither equality nor similarity proves a
unique rename. A comparison must not report an ambiguous match as certain;
reporting it as removal/addition is valid. Matching heuristics belong to future
diff functionality, not this contract.

Renaming a directory changes its parent's entry and CID, then propagates to
ancestors. Its child Tree CID stays equal only when that node's included
metadata and descendants stay equal. Filesystem operations can change included
metadata, so a rename does not unconditionally preserve a child CID.

## 8. Capture and publication boundary

Build the candidate tree bottom-up: persist file chunks and manifests, finish
child directories, then persist each parent. Publish a snapshot record only
after the complete supported tree and all references are successfully stored
and validated. Skipped symlinks are the only intentional omissions.

Any other entry, read, validation, cancellation, or storage failure prevents
publication of a partial snapshot. Return failure explicitly, with skipped
symlinks and any discovered entry failures reported in deterministic path
order. This does not require continuing after an unrecoverable storage failure
or cancellation, or reporting entries never visited. Already written objects
are not deleted as rollback: other roots may reference them. Unreachable
objects are reclaimed by GC, not by the failed ingestion.

Publication makes the capture immutable; it does not make the source
filesystem a point-in-time snapshot. Repository locks do not freeze source
files. Detected source changes or inconsistent reads must fail rather than
claim a coherent capture. Without filesystem snapshot support, undetected
concurrent source changes cannot be ruled out.

When snapshots are implemented, their retained records must be reachability
roots through trees, manifests, and chunks. GC must preserve content reachable
from every retained root, including existing standalone manifests while that
workflow is supported. This is a requirement for future GC integration, not a
claim that the current collector traverses snapshot trees.

## 9. Restore and read-only FUSE namespace

Snapshot tree restoration is distinct from the current Badger backup
[`restore` contract](storage-format.md#restore-contract). It materializes a
tree under a user-selected destination; that destination represents the
restored root, not a parent into which the original source directory name is
inserted.

Resolve a relative destination against the working directory once. Thereafter,
resolve all snapshot paths under that destination. Never use the original
absolute source path as the destination. Before writing, reject invalid names,
target-platform name collisions, and unrepresentable paths instead of merging
or overwriting distinct entries. Existing destination symlinks must not allow
writes to escape that destination; lexical path validation alone is insufficient.
Overwrite and staging policies belong to the restoration feature.

A read-only FUSE mount exposes the same root Tree CID as its mount root.
`lookup` resolves child names through tree nodes; listing exposes direct
children; file reads use manifests and verified chunks. Neither relative paths
nor content sharing require persistent per-file IDs. Mount-local inode
assignment belongs to FUSE implementation, not snapshot identity. No writable
FUSE behavior is defined here.

## 10. Examples and acceptance evidence

For a source root `/home/ana/site`, the logical tree is:

```text
root Tree CID
  index.html -> file manifest CID
  docs -> child Tree CID
    guide.txt -> file manifest CID
  src -> child Tree CID
    guide.txt -> file manifest CID
  empty -> child Tree CID with zero entries
```

`docs/guide.txt` and `src/guide.txt` are distinct paths. Their manifests may
share a CID if names and encoded content are identical; their path entries
remain distinct. A destination `/mnt/recovered` contains
`/mnt/recovered/docs/guide.txt`, not `/mnt/recovered/site/docs/guide.txt`.
A mount at `/mnt/snapshot` exposes `/mnt/snapshot/docs/guide.txt` by looking up
`docs` from the root, then `guide.txt` from the child node.

### Path and entry cases

| Input or condition | Required result |
| --- | --- |
| `""` | Resolve root |
| `docs/guide.txt` | Resolve components from root |
| `/docs`, `docs/`, `docs//guide.txt` | Reject non-canonical path |
| `.`, `..`, `docs/../src`, `./docs` | Reject dot components, do not clean |
| Invalid UTF-8 or NUL in a component | Reject name |
| Backslash in a component | Literal logical name; reject restore if not representable on target |
| `A` and `a` as siblings | Distinct names; reject target collisions on restore |
| Canonically equivalent Unicode names with different UTF-8 bytes | Distinct names; no normalization |
| Exact duplicate sibling names | Reject directory node |
| Same basename in separate directories | Valid distinct paths |
| Missing lookup component | Not found |
| File as intermediate component | Not a directory |
| Empty directory | Preserve zero-entry node and metadata |
| Symlink encountered inside source root | Skip, report, never traverse |
| Source root itself is a symlink | Reject root |
| Socket, FIFO, device, or unreadable entry | Fail capture, do not publish |
| Dangling target, wrong object type, directory cycle | Reject invalid tree |

### Identity, lineage, and change cases

| Condition | Required result |
| --- | --- |
| Two captures, identical trees under the same hash/format policy | Distinct Snapshot IDs, equal root Tree CIDs |
| Different capture time, parent, or snapshot user metadata | No tree CID change solely from those fields |
| Different filesystem enumeration order | Equal canonical encoding and Tree CID |
| Changed file permissions or mtime only | Equal manifest CID; changed containing tree and ancestors |
| Changed directory permissions or mtime only | Changed directory Tree CID and ancestors |
| Changed excluded metadata only | No CID change if included fields and bytes stay equal |
| Renamed file basename, unchanged bytes | Changed manifest and parent tree; reusable chunks |
| Moved file with unchanged basename and content | Reusable manifest; changed source/destination parent trees |
| Renamed directory, unchanged node metadata and descendants | Equal child Tree CID; changed parent entry and ancestors |
| Added skipped symlink | No new entry; directory mtime may still change its Tree CID |
| Multiple equal-content rename candidates | Do not assert a unique rename |
| No parent | Valid independent capture |
| One existing parent in same repository | Valid lineage; no lookup inheritance |
| Missing/foreign parent, self-parent, or cycle | Reject publication |
| Entry failure after some objects are stored | No partial snapshot publication; no object rollback |