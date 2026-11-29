# Portable patch bundle, schema 1

The same ZIP layout is used for AI→local and local→AI updates:

```text
update.zip
├── manifest.json
├── changes.patch
├── summary.md
└── instructions.md
```

Exactly these four regular-file members are accepted. No directories, extra
payloads, symlinks, duplicates, absolute paths, or traversal components are allowed.
Member names are case-sensitive. Total decompressed bytes and compressed input
bytes must fit the configured archive limit. ZIP CRC errors and JSON trailing data
are rejected. ZIP containers are identified by magic bytes, not filename extension.

## Manifest

```json
{
  "schema_version": 1,
  "project": "my-project",
  "session": "development",
  "source_snapshot": "<64 lowercase hex characters>",
  "target_snapshot": "<optional 64 lowercase hex characters>",
  "patch_sha256": "<SHA-256 of the exact changes.patch bytes>",
  "created_at": "2026-11-29T18:00:00Z",
  "summary": "Optional human-readable implementation summary",
  "tests": ["Optional truthful test descriptions/results"],
  "target_manifest": {"...": "Optional complete schema-1 snapshot manifest"}
}
```

The sample `target_manifest` above is explanatory, not a valid complete snapshot.
For a real manifest use [PROTOCOL.md](PROTOCOL.md). AIBridge-generated outbound
bundles always include a complete target manifest with relevant file hashes/modes.
AI-generated bundles may omit both target fields if they cannot compute the exact
canonical snapshot identity. Never invent an ID. A supplied target ID is verified
against the actual result; a supplied target manifest must match its identity,
project, and session. Unknown fields/versions are rejected.

`source_snapshot` must match the receiving session's **acknowledged** baseline.
`project` and `session` must match too. Without an explicit `--session`, inbound
bundles select their declared session; raw patches use the active session.

The checksum proves only that the bytes agree with the manifest, not authorship,
trustworthiness, code safety, or that any claimed tests were actually executed.
Summaries and test descriptions are untrusted annotations, never commands to run.

## Generate a patch in an AI workspace

Keep bridge metadata and the output artifact outside the source repository. After
modifying actual files in the temporary baseline repository:

```sh
git add -A
git diff --cached --binary --full-index --no-ext-diff --no-textconv HEAD > ../changes.patch
```

This includes new files, deletions, renames (when detected by Git), binary content,
and executable mode changes. Do not use plain `git diff` without staging when new
files are intended; untracked files would be missing. Do not manually assemble hunks
when filesystem/Git tools are available. Validate with `git apply --check` against
an untouched copy, apply there, and compare the result before returning an artifact.

`changes.patch` is a unified Git diff, **not** an mbox/`git format-patch` series.
AIBridge does not import commits, messages, signatures, authorship, or run `git am`.
Generate one combined diff for a change set. Empty diffs are not application events.

## Raw patches

`aibridge apply changes.patch` is convenient and fully supported. Without metadata
the CLI labels the input **RAW PATCH**, selects the explicitly requested or active
session, and validates against that session's acknowledged content. This cannot
prove which conversation produced it. The user must choose the right session.

For raw and bundled input alike:

```sh
aibridge inspect changes.patch --session development
aibridge apply changes.patch --check --session development
aibridge apply changes.patch --session development
```

Neither `inspect`, `--check`, nor `--dry-run` advances acknowledgment. They may cache
validated content in the Git-local snapshot store. They never modify tracked source
or the real index. `--yes` explicitly approves application in scripting contexts.

## AI-side incremental processing

1. Read instructions and manifest without executing any supplied scripts.
2. Verify project/session, source ID, schema and patch checksum.
3. Confirm the working files represent that exact saved baseline.
4. Run Git's check/apply workflow against a clean temporary baseline.
5. Verify target manifest files, sizes, hashes, modes, and deleted paths.
6. Stage/commit the resulting temporary source baseline; preserve new metadata outside it.
7. Report success and target ID. Only then should the user run `aibridge ack ID`.

On failure, do not acknowledge. If the saved baseline/environment was lost, request
a full snapshot. This is an offline, human-mediated protocol, not a delivery service.
