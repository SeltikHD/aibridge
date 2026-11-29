# AIBridge synchronization protocol, version 1

## Boundary and authority

Git plus the selected local worktree state is the source of truth. AIBridge does
not send or receive files over a network. A person transfers artifacts and confirms
successful application. A session's acknowledged state represents what the person
has confirmed the AI knows, not necessarily the repository's HEAD or worktree.

This version uses strict JSON, UTF-8 portable slash-separated paths, SHA-256 content
hashes, and native Git binary patches. Unknown fields/schema versions are rejected
to avoid silently misinterpreting a future protocol. Version 1 field names and
canonical identity encoding will not change without a schema-version change.

## Snapshot archive

```text
context.zip
├── <selected files at original repository-relative paths>
├── manifest.json
├── AIBRIDGE_INSTRUCTIONS.md
├── AIBRIDGE_TREE.txt
└── AIBRIDGE_GIT.json
```

The four generated root paths are reserved. A repository containing one must rename
it explicitly. Files are sorted byte-lexicographically by their UTF-8 paths. Symlinks
and Gitlinks are rejected unless explicitly excluded. `.git` is never exported.
Archive filenames and snapshots do not include Git credentials or remote URLs.

Representative manifest (hashes abbreviated here, not valid wire values):

```json
{
  "schema_version": 1,
  "project": "my-project",
  "session": "development",
  "snapshot_id": "64-lowercase-hex-digits",
  "parent_snapshot_id": "optional-acknowledged-snapshot-id",
  "branch": "main",
  "base_commit": "original-Git-HEAD-object-id",
  "created_at": "2026-11-29T18:00:00Z",
  "dirty": false,
  "rules_hash": "64-lowercase-hex-digits",
  "files": [
    {"path": "src/main.go", "sha256": "64-lowercase-hex-digits", "size": 1024, "mode": "100644"}
  ],
  "exclusions": [{"path": "build/cache.bin", "reason": "export exclusion: build/**"}]
}
```

`parent_snapshot_id` is optional transport provenance, omitted without an
acknowledged baseline. `dirty` describes whether Git reported worktree/index or
eligible untracked changes when captured; a default HEAD export can therefore
contain committed bytes even with `dirty=true`. The tree is a flat path listing,
not a claim that empty directories or excluded content were transferred.

### Canonical snapshot identity

`snapshot_id = lowercase_hex(SHA256(canonical_identity_json))`.

The exact identity object uses this field order:

```json
{"schema_version":1,"project":"my-project","rules_hash":"...","files":[{"path":"src/main.go","sha256":"...","size":1024,"mode":"100644"}]}
```

Use compact Go `encoding/json.Marshal` semantics, including its default escaping of
HTML-sensitive characters and U+2028/U+2029. No trailing newline or insignificant
whitespace. All four file fields are present in the shown order. Files are sorted
by path, no duplicate or case-colliding paths. Empty files use SHA-256 of empty bytes;
empty snapshots use `files:[]`, not `null`. Modes are `100644` and `100755` only.

Creation time, branch, original commit, session, parent, exclusions, and archive
compression do not affect identity. They annotate transport and provenance; they
are not exported source state. Identical selected state and policy in two sessions
has the same identity. Stored manifest annotations may reflect its latest capture;
session event history records transport separately. A changed file, size, mode,
path, project identifier, or policy fingerprint changes identity.

`rules_hash` is an opaque SHA-256 fingerprint over effective policy, configured
policy, ordered exclusions/ignore lines, and secret-scan setting. Consumers preserve
it rather than trying to infer local configuration. Even a size limit or inclusion
policy change invalidates a baseline. This is intentionally conservative.

### Exact baseline storage

The Git-local AIBridge directory contains:

```text
aibridge/
├── state.json
├── lock                       # O_EXCL advisory process lock, only while running
├── snapshots/<sha256>.json
├── blobs/<sha256>              # raw selected file bytes
└── operations/<operation-id>.json
```

Blob bytes and sizes are verified when read. Manifests are verified against their
identity and filename. Shared snapshots are not garbage-collected when deleting
sessions. Keep this directory private: it may contain source history, including
explicitly approved sensitive content. It is local, not part of the wire protocol.

## Session transitions

1. **No acknowledged state:** full export is possible; incremental sync/inbound
   application is refused until a pending full export is acknowledged.
2. **Generated:** a successful archive write records a pending target and event.
   Dry runs do not persist snapshots or register delivery.
3. **Pending outbound:** one or more alternative updates target snapshots from the
   same acknowledged source. These are not assumed delivered and are not chained.
4. **Acknowledged:** `ack ID` must reference a pending target. Incremental source
   must still equal current acknowledgment; full exports may establish a new source.
   Successful acknowledgment clears all pending alternatives.
5. **Inbound applied:** after approval, journaling, local write, and verification,
   the AI baseline advances to the state obtained by applying the patch to the old
   AI baseline. Other local edits are not falsely attributed to the AI.
6. **Divergence:** changed policy requires a full export. Different branch context
   is reported; exact affected bytes, not branch names, determine patch safety.
   Other sessions are not advanced by any of these transitions.

`status` distinguishes `uninitialized`, `synchronized`, `local_changes`,
`pending_outbound`, and `divergent`. It also reports all pending targets and changed
paths. With default committed-only policy, status deliberately examines tracked
worktree bytes so local dirty changes remain visible, whereas `diff`/`sync` follow
the persisted export policy. Git worktree status is reported separately.

For working-state selection, acknowledged file paths are bridge-tracked even before
they enter Git's index. They remain eligible unless deleted or explicitly excluded;
other new untracked files still require opt-in. For committed-only incremental
selection, every changed target path must match the actual working file before an
update is generated. Otherwise the command refuses and recommends committing or
establishing a working-state baseline. This prevents reversing an uncommitted inbound
application merely because HEAD has not yet advanced to it.

Inbound files are external artifacts; “pending inbound” cannot be discovered before
the user provides one. Successful `apply` events are the inbound history.

### Branches and overlapping conversations

Branch/HEAD provenance is advisory. A snapshot remains available after rebases,
branch deletion, or original-object pruning. A patch touching files identical to
the acknowledged baseline may be compatible on another branch; it still requires
review. Changed affected bytes are refused unless an isolated three-way merge
succeeds. Overlap with other acknowledged sessions is warned about in review.

Three-way merging constructs baseline blobs and a local version in an isolated Git
repository. The acknowledged target remains the AI-only result. Independent local
merge content remains a difference to send back, never an implicit acknowledgment.
Conflicts are reported with Git diagnostics without changing real source or index.

## Recovery transaction

There is no portable atomic transaction across multiple source files and a Git
index. A durable journal makes interruptions explicit and recoverable instead:

1. Validate input and compute expected results in isolation.
2. Recheck affected local bytes after confirmation; capture affected index entries.
3. Store before/after content-addressed file records and index object/mode records.
4. Save operation `prepared` before touching source.
5. Replace/delete only affected files, optionally update only those index entries.
6. Verify resulting source; save operation `files_applied`.
7. Atomically replace state with the inbound acknowledgment and event.
8. Save operation `applied`.

Metadata and replacement files are flushed before rename. Filesystem power-loss
guarantees depend on the OS/filesystem; no claim of distributed or multi-file atomicity
is made. Files are installed from verified blobs, not by running bundle commands.

Interrupted statuses (`prepared`, `files_applied`, `rolling_back`) block further
application and export/sync/ack. `doctor` reports them. Rollback checks every affected
file/index version against the recorded after state; for interrupted operations it
also permits the before state, allowing partial completion. Any third state is a
subsequent edit and makes automatic rollback unsafe. Rollback writes `rolling_back`,
restores the before versions, clears stale pending deliveries, then marks
`rolled_back`. The acknowledged AI state is deliberately retained: local recovery
cannot revert the AI's files or memory. The restored local files are differences
to communicate with a subsequent sync or full export. If an interrupted operation
had not yet durably advanced acknowledgment, its earlier acknowledgment remains.
Rollback never restores an entire index or resets a repository.

Before-index objects are recreated from verified recovery content when necessary,
so ordinary Git pruning does not invalidate recovery of a staged dirty baseline.

Do not edit files or run other Git writers while applying or rolling back. The lock
serializes AIBridge processes but cannot prevent an external editor or Git command.
