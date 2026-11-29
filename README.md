# AIBridge

**Your repository stays local. Your conversation stays yours. Git carries the changes.**

AIBridge is a local-first Go CLI for bidirectional, incremental code exchange between
Git repositories and conversational AI tools such as the ChatGPT web interface.
Upload a portable source snapshot, download a real Git patch, review it locally,
and send only subsequent changes back to the conversation.

**AIBridge never communicates with ChatGPT, reads conversations, calls an AI API,
or automates a browser.** Uploads, downloads, and delivery acknowledgment are manual.
No API keys, servers, subscriptions, MCP servers, extensions, or other coding agents
are required. Your chosen AI platform may have its own access requirements.

## Why

Pasting code into chat loses filenames, binary assets, deletions, executable modes,
and the baseline that a change was made against. AIBridge gives an AI actual files
and teaches it to use Git to return changes. Content-addressed local baselines make
this reliable even with filtered exports and uncommitted work. If a conversation's
execution environment disappears, upload a fresh full export.

## Features

- Portable ZIP snapshots with source files, SHA-256 hashes, a tree, provenance, and AI instructions.
- Deterministic identities for the **exported file state**, not just the commit.
- Raw patches and checksum-verified versioned ZIP bundles; binary and full-index support.
- Explicit delivery acknowledgment, independent sessions, and incremental updates.
- Isolated patch checking and three-way merging, with per-file recovery journals.
- Conservative path, mode, archive-size, secret, and local-change safeguards.
- JSON output, scripting approvals, shell completion, and Linux/macOS/Windows builds.
- No automatic commits, pushes, repository-wide resets, or execution of bundle commands.

## Installation

Requires Git 2.30+ on `PATH`. Building requires **Go 1.27+**.

```sh
go install github.com/SeltikHD/aibridge/cmd/aibridge@latest
aibridge --version
```

Or clone and build:

```sh
git clone https://github.com/SeltikHD/aibridge.git
cd aibridge
go build -o aibridge ./cmd/aibridge
```

Release automation produces checksummed binaries for Linux, Windows, and macOS,
on both AMD64 and ARM64. Tagged releases appear on the repository's Releases page.
The default development version is `dev`; release builds inject version, commit,
and build date. Add `$(go env GOPATH)/bin` to `PATH` when using `go install`.

## Quick start

Inside an existing Git repository with at least one commit:

```sh
aibridge init
aibridge session create development
aibridge session use development
aibridge export --output ../context.zip
```

1. Upload `context.zip` to your AI conversation.
2. Ask it to read `AIBRIDGE_INSTRUCTIONS.md`, verify the manifest, and initialize its baseline.
3. **After it confirms successful preparation**, acknowledge the ID printed by export:

```sh
aibridge ack <snapshot-id>
```

4. Ask for an implementation and a downloadable Git patch. Download the artifact.

```sh
aibridge inspect ~/Downloads/changes.patch
aibridge apply ~/Downloads/changes.patch --check
aibridge apply ~/Downloads/changes.patch
git diff
# Run your project's tests, then commit when satisfied:
git add -A
git commit -m "Implement feature"
```

`apply` prompts for approval. Its default leaves changes **unstaged and uncommitted**.
New files are untracked until you stage them. `--stage` explicitly updates only
affected index entries, refusing to overwrite a different staged version.

Tell the AI that application succeeded and give it the new acknowledged snapshot
ID from `aibridge status --json`. It should commit its matching changes as its next
temporary baseline. Do not keep generating patches against an obsolete baseline.

### Full snapshot boundary

```mermaid
sequenceDiagram
    participant Local as Local repository
    participant CLI as AIBridge
    participant User
    participant AI as AI conversation
    Local->>CLI: HEAD or explicitly selected working files
    CLI->>User: ZIP + pending snapshot ID
    User->>AI: Manually upload ZIP
    AI->>AI: Verify hashes and prepare temporary Git baseline
    AI->>User: Confirm baseline prepared
    User->>CLI: ack snapshot-id
    Note over CLI,AI: No direct connection exists
```

### Patch review and recovery

```mermaid
flowchart LR
    AI[AI modifies real files] --> GP[Git generates binary full-index patch]
    GP --> DL[User downloads artifact]
    DL --> V[Isolated baseline validation]
    V --> R[Local compatibility and security review]
    R --> A{User approves?}
    A -->|No| N[No source changes]
    A -->|Yes| J[Persist per-file recovery journal]
    J --> W[Apply affected files and verify]
    W --> S[Advance AI baseline only after success]
    W --> RB[Compatible per-file rollback]
```

## Incremental synchronization

After independent local development, commit your changes (default policy), then:

```sh
aibridge sync --output ../local-update.zip
# Manually upload the ZIP. Ask the AI to follow instructions.md.
# After it confirms hashes, application, and its new baseline:
aibridge ack <target-snapshot-id>
```

Generating a ZIP **never acknowledges delivery**. Repeating `sync` uses the same
acknowledged source until `ack` advances it. Pending updates are alternatives from
that source, not a chain. Acknowledging one clears the superseded alternatives.
A repeated synchronization with no exported file changes produces no archive.

```mermaid
stateDiagram-v2
    [*] --> NoBaseline
    NoBaseline --> PendingExport: export
    PendingExport --> Acknowledged: manual upload and ack
    Acknowledged --> LocalChanges: local edits or commits
    LocalChanges --> PendingUpdate: sync
    PendingUpdate --> Acknowledged: AI applies update, user runs ack
    Acknowledged --> Acknowledged: reviewed inbound patch succeeds
    PendingUpdate --> PendingUpdate: repeated generation, no implicit ack
    Acknowledged --> Divergent: incompatible rules or branch context
    Divergent --> PendingExport: fresh export
    Acknowledged --> PendingExport: AI environment lost
```

### Uncommitted and untracked files

```sh
aibridge export --include-uncommitted --output ../dirty-context.zip
aibridge export --include-untracked --output ../working-context.zip
```

Default exports use tracked files **from HEAD**. `--include-uncommitted` selects
current working bytes of index-tracked files, including staged additions and
working deletions. It is a snapshot of the worktree, not a separate staging-area
backup. `--include-untracked` implies uncommitted inclusion and also selects
non-ignored untracked files. Tracked files remain tracked even if `.gitignore`
matches them, consistent with Git's semantics.

Working-state exports also retain files already known to the acknowledged AI
snapshot, including AI-created files you have not staged yet. This does not opt
unrelated new untracked files into the export. Committed-only `sync` and `diff`
refuse any changed target path whose actual working bytes differ from HEAD,
preventing an update from accidentally reversing unstaged AI work. Commit first,
or establish a new working-state baseline with `export --include-uncommitted`.

The last generated full export stores the session's policy. Keep that policy
consistent for incremental updates. Changing configuration, `.aibridgeignore`, or
effective inclusion flags requires a fresh full export and acknowledgment.
`sync --include-uncommitted` is available, but changing this policy mid-session
is intentionally rejected. Configure it at the full-export stage instead.

Keep archives and downloaded patches **outside** the project when including
untracked files, or explicitly exclude them. AIBridge does not silently hide a
file simply because its extension is `.zip` or `.patch`.

## Command reference

| Command | Purpose |
| --- | --- |
| `init` | Create shareable configuration and Git-local state; preserve existing configuration |
| `export [-o FILE]` | Generate a full ZIP and register pending delivery |
| `sync [-o FILE]` | Generate a patch ZIP against the acknowledged snapshot |
| `ack SNAPSHOT_ID` | Explicitly record successful AI receipt/application |
| `apply FILE` | Validate, review, confirm, apply, journal, and advance inbound state |
| `inspect FILE` | Show verified metadata, paths, Git statistics, modes, binaries, and warnings |
| `status` | Show branch, HEAD, worktree, acknowledged state, pending outbound updates, and changed paths |
| `diff` | Emit a binary/full-index patch under the session export policy |
| `history` | Show full-export, sync, ack, inbound-apply, and rollback events |
| `session create/list/use/show/delete` | Manage independent conversation metadata |
| `rollback [--id ID]` | Restore affected files only after checking for subsequent changes |
| `doctor` | Diagnose state, snapshots, blob hashes, policy incompatibility, locks, and interrupted operations |
| `completion bash/zsh/fish/powershell` | Generate shell completions |

Global flags: `--session NAME`, `--json`, `--verbose`, `--help`, `--version`.
Exports: `--include-uncommitted`, `--include-untracked`, `--dry-run`, `--allow-secrets`.
Application: `--check`, `--dry-run`, `--yes`, `--3way`, `--stage`.
Rollback and session deletion accept `--yes`. No interactive prompt is needed for
read-only commands. Non-terminal stdin is never treated as approval; automation
must explicitly pass `--yes`. JSON application also requires `--yes`.

Exit codes: **0** success, **1** error (including usage, validation, conflicts,
doctor findings, and unsafe input), **3** declined/missing approval. JSON results
go to stdout; errors and progress go to stderr. Headings and warnings use lightweight
color on capable interactive terminals. `NO_COLOR` always disables color; redirected
output is plain by default. There is no full-screen interface to impede scripting.

## Sessions

```sh
aibridge session create networking
aibridge session use networking
aibridge export --output ../networking.zip
aibridge status --session development --json
aibridge session show
aibridge history --session development
aibridge session use development
aibridge session delete networking --yes
```

Sessions do not create or switch Git branches. They maintain separate acknowledged
snapshots, pending deliveries, policies, branch context, and history. Changes from
one session remain ordinary local files and can make another session diverge.
Reviews warn about overlap with other acknowledged sessions. An inbound patch
never advances another session. An active session cannot be deleted; switch first.
Deleting session metadata does not delete shared snapshots, files, or Git history.

## Configuration

`init` creates `.aibridge.json` at the repository root. It is intentionally
**not automatically added to Git**; commit it if your team wants shared rules.

```json
{
  "schema_version": 1,
  "project": "my-project",
  "export": {
    "include_uncommitted": false,
    "include_untracked": false,
    "max_file_size_mb": 10,
    "max_archive_size_mb": 100,
    "exclude": ["node_modules/**", "target/**", "dist/**", "build/**", ".godot/**", "*.log", "*.tmp"]
  },
  "security": {"scan_secrets": true},
  "ui": {"color": "auto"}
}
```

Sizes are MiB (1,048,576 bytes). Limits are 1–1024 MiB per file and 1–4096 MiB
per archive. Total limits apply to both compressed and uncompressed ZIP sizes,
including metadata. Files exceeding limits cause an error, not silent omission.
`include_untracked` requires `include_uncommitted` in configuration. The project
name is a shareable logical identifier; set it before starting sessions.
`ui.color` accepts `auto`, `never`, or `always`. Auto requires a character-device
output and a nonempty, non-dumb `TERM`; always explicitly enables ANSI styling even
when redirected. `NO_COLOR` takes precedence in every mode. JSON is never styled.
No extra terminal dependency is needed for these lightweight headings and warnings.

Optional `.aibridgeignore` adds exclusions, one per line. Empty lines and lines
beginning with `#` are ignored; surrounding whitespace is trimmed. Matching is
case-sensitive on portable `/` paths. `*` matches within a component, `?` one
character, and `**` crosses directories. Patterns containing `/` are root-relative;
a leading `/` is optional. Patterns without `/`, such as `*.log`, match a basename
at any depth. A trailing `/` means `/**`. Use `**/node_modules/**` for nested caches.
Negation (`!`), escaping, and bracket character classes are **not supported**.
This is deliberately simpler than `.gitignore`, not a partial claim of compatibility.

```sh
aibridge export --dry-run
aibridge export --dry-run --json
```

Dry runs show all selected paths and explicit exclusions without storing an archive
or snapshot. Filters apply consistently to full and incremental snapshots. Snapshot
identity includes the policy fingerprint, so policy migrations require re-export.

## Security model

Treat every upload as disclosure and every downloaded patch as untrusted code.
Read the [security model](docs/SECURITY.md) before using AIBridge with sensitive work.

- Secret heuristics block `.env*`, SSH keys, private key material, common token patterns,
  and credential files by default. **Detection is not exhaustive.** Review dry runs.
- `--allow-secrets` is an explicit bypass for that invocation, not a session-wide exemption.
- ZIP parsing bounds entry count, compressed size, and total decompressed bytes; rejects
  traversal, absolute paths, duplicate entries, symlinks, and unexpected bundle members.
- Snapshots reject symlinks, submodules, unsafe paths, case collisions, and unsupported
  modes rather than pretending they were reproduced. Explicit exclusions are reported.
- Checksums detect corruption and mismatched baselines; **they do not authenticate an AI**.
- `apply` validates in an isolated temporary Git repository before changing local source.
  Three-way conflicts never leave conflict markers in your real worktree.
- Script, workflow, Git/bridge configuration, dependency, deletion, and permission changes
  receive explicit warnings. AIBridge does not run project tests or bundle commands.
- Locking is advisory among AIBridge processes, not a system-wide lock against editors.

Machine-local state lives in `$(git rev-parse --absolute-git-dir)/aibridge/`, including
worktree-specific Git directories. It includes source blobs needed for recovery and
should be treated as sensitive. Do not upload it or commit it. Archives are created
with restrictive permissions where the OS supports them, and existing outputs are
never overwritten. There are no network calls in the application.

## Troubleshooting and recovery

**No baseline:** export, upload, have the AI verify it, then `ack` the printed ID.
**Lost AI environment:** do a fresh full export, not a chain of missing deltas.
**Local file differs:** preserve changes; sync and acknowledge them first. A fresh
export is always a recovery option. `apply --3way` can merge independent edits using
stored baseline blobs; the session acknowledges only the AI's state, not local merge
content the AI has never seen. Send any merged differences back with `sync`.
**Branch changed:** status marks different branch context divergent. File-compatible
patches may still be applied after review; branch names are not proof of identical content.
**Conflict:** source files are untouched. Resolve in a separate worktree/environment,
or send a fresh full snapshot. AIBridge never invokes `git reset --hard`.
**Rules changed:** full export and acknowledge again; never relabel an old snapshot.

```sh
aibridge doctor
aibridge rollback                  # latest eligible operation; confirmation required
aibridge rollback --id <operation-id>
```

An interrupted write leaves a journal that blocks further patch application and
outbound synchronization until recovered. Rollback accepts a mixture of recorded
before/after files from an interrupted operation, but refuses unrelated subsequent
changes. Preserve those changes manually and retry; do not blindly delete journals.
For an orphaned lock, first verify no AIBridge process is running, then remove only
the exact lock path reported by `doctor`. Doctor diagnoses rather than automatically
resetting state. Rollback does not pretend the AI reverted its own workspace: its
acknowledged baseline stays unchanged. Send the restored local differences with
`sync` (under your export policy), or upload a fresh full export.
If metadata is corrupt, keep a backup of the Git-local directory;
do not guess an acknowledgment or delete recovery content you still need.

## Architecture and protocol

```text
cmd/aibridge/          Entry point and build-time version fields
internal/cli/          Cobra commands, JSON output, review and approval
internal/bridge/       Git adapter, snapshots, archives, policies, sessions,
                       patch validation, operations, recovery, and diagnostics
docs/                  Wire protocol, bundle format, and security guarantees
```

The engine is independent of terminal rendering. Native Git is called with direct
argument arrays, not a shell. Go's standard library handles ZIP, JSON, SHA-256,
filesystem operations, and confirmations. Cobra is the only direct dependency.

Each snapshot stores a canonical sorted manifest plus content-addressed SHA-256
blobs, outside tracked source. Incremental generation constructs a temporary Git
index from exact stored bytes, compares it to the next snapshot, and asks Git to
generate binary, full-index diffs. It does not depend on original commits continuing
to exist or on the AI keeping its filesystem. Temporary repositories disable
hooks, filters, external diff drivers, and automatic text conversions.

See [synchronization protocol](docs/PROTOCOL.md) and [patch bundles](docs/BUNDLES.md).

## Known limitations

- Symlinks, submodule contents, unresolved index conflicts, and file↔directory
  replacements are rejected. Vendor contents, explicitly exclude them, or split
  structural changes into separate reviewed updates. No metadata is silently dropped.
- File state includes regular-file bytes and the Git executable bit, not ownership,
  timestamps, ACLs, extended attributes, empty directories, LFS expansion, or other modes.
  LFS pointers are ordinary Git blobs; no LFS fetch is performed.
- Windows preserves index mode metadata, but native executable bits cannot be inferred
  for untracked files. Default HEAD exports use Git's canonical bytes; use a dirty
  baseline for a checkout whose CRLF bytes intentionally differ from HEAD.
- Portable paths are conservatively restricted; control characters, backslashes,
  Windows reserved names and case collisions are rejected even on Linux.
- Snapshot storage/history has no automatic garbage collector. Repositories with many
  large binary versions need manual disk monitoring. Individual local JSON metadata
  documents are bounded to 32 MiB; overly broad exports or very long histories fail
  explicitly before writing unreadable metadata. Git subprocesses are not a CPU/
  memory sandbox. Archive creation needs a filesystem supporting hard links (NTFS,
  APFS, ext4, etc.) for atomic no-overwrite publication; FAT-like filesystems fail safely.
- Inbound availability and the AI's filesystem cannot be observed automatically.
  An incorrect manual acknowledgment can misrepresent remote state. Recover by export.
- Full-screen TUI, TOML, cryptographic signing, automatic three-way conflict resolution,
  and provider-specific features are intentionally omitted in favor of a small engine.
- `inspect` needs an initialized repository and an acknowledged session baseline;
  validation may populate reusable Git-local content storage but never changes source
  or advances synchronization state. `diff` also caches local snapshot content.

## Contributing

MIT licensed. See [CONTRIBUTING.md](CONTRIBUTING.md). Before a pull request:

```sh
gofmt -w cmd internal
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
go test -race -cover ./...
go build ./cmd/aibridge
```

Tests use real temporary Git repositories, including an end-to-end simulated AI
workspace. CI runs tests on Linux, macOS, and Windows, and verifies six cross-builds.
Do not add network/AI dependencies or make “generated” mean “delivered.”
