# Security model

## What AIBridge protects

- **Local filesystem boundaries:** portable relative paths only; no `.git` path
  component, absolute path, traversal, Windows alternate streams, reserved device
  names, control characters, or symlink ancestors. Symlinks/Gitlinks are not written.
- **Untrusted ZIP input:** never extracted into the real repository. Only four
  allowlisted bundle files are read, with entry-count and decompression bounds.
- **Baseline integrity:** content hashes, canonical manifest identities, source
  identity, optional target identity, and patch checksum are independently checked.
- **Local edits:** every touched file must match the acknowledged baseline, or a
  three-way merge must succeed in isolation. Files are rechecked after review.
  `--stage` refuses a different affected staged version. Unrelated index entries
  and working files are never restored from a repository-wide backup/reset.
- **Recoverability:** before/after blobs and affected index records are saved before
  writes. Interrupted operations are visible and block further synchronization.
- **Command execution:** direct `exec.Command` argument arrays, no shell interpolation.
  Git hooks, global/system Git config, fsmonitor, external diff/textconv drivers,
  inherited `GIT_*` variables, and temporary-repository content filters are disabled.
  Bundle scripts, summaries, and test strings are never executed.
- **Accidental disclosure:** conservative filename/content secret scan blocks an
  export unless the user explicitly bypasses it. Metadata excludes remote URLs and
  authentication values. Errors do not print scanned secret contents.

## What it does not guarantee

1. **No exhaustive secret detection.** Encoded/obfuscated/custom credentials may be
   missed. False positives happen. Exclude sensitive files, inspect dry runs and
   archive contents, and follow your organization's disclosure rules.
2. **No sender authentication.** A malicious party can construct a valid manifest
   and checksum. Review the patch and test locally before committing/running code.
3. **No safe-code guarantee.** A harmless-looking source change can be malicious.
   Warnings about scripts, workflow configuration, dependency manifests and modes
   are prompts for review, not complete vulnerability analysis.
4. **No Git process resource sandbox.** Git parses patches in temporary repositories.
   Use a supported, patched Git version. Input and binary-size checks reduce risks
   but are not a guarantee against a Git parser vulnerability or CPU/memory exhaustion.
5. **No protection against a hostile local account.** A same-user process can edit
   the worktree or Git-local metadata. The advisory lock prevents simultaneous
   AIBridge writers, not arbitrary external filesystem races. Stop other writers
   during application/recovery. This tool is not designed for hostile shared roots.
6. **No multi-file atomicity or universal power-loss guarantee.** Journaling and
   fsync-before-rename support recovery, but filesystem/OS semantics still apply.
7. **No encrypted snapshot store.** Git-local blobs can retain sensitive history,
   including content from explicit secret overrides and inbound recovery records.
   Disk encryption, backups, and access controls are your responsibility.
8. **No automatic verification of AI claims.** A summary stating “tests passed” is
   not evidence of execution. Generated instructions explicitly prohibit fabrication.

## Secret patterns and overrides

Sensitive names include `.env` and `.env.*`, SSH private-key filenames and `.ssh/`
paths, `.aws/credentials`, `credentials.json`, `.key`, `.p12`, and `.pfx`. Content
heuristics include private-key PEM markers, common GitHub/OpenAI token shapes,
AWS access-key IDs, and long apparent assignments to common credential variable names.
Public example files may trigger the conservative filename rule; explicitly exclude
them or use `--allow-secrets` **only after review**. Prefer exclusions to disabling
`security.scan_secrets` globally. Neither bypass changes the fact that uploading a
snapshot discloses those bytes to the recipient.

## Reporting vulnerabilities

Please use the repository's GitHub security reporting channel when available, or
contact the maintainer through their GitHub profile without publicly posting real
secrets or exploit artifacts. For public bug reports use synthetic data. Include
AIBridge/Go/Git versions, OS, sanitized configuration, and a minimal reproduction.
