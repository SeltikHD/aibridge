package bridge

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDirtyBaselineInboundAndUntrackedRoundTrip(test *testing.T) {
	repo := fixture(test)
	session, _ := repo.Session("")
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	policy.IncludeUntracked = true
	text(test, repo.Root, "hello.txt", "staged content\n")
	mustGit(test, repo.Root, "add", "hello.txt")
	text(test, repo.Root, "hello.txt", "staged plus unstaged\n")
	text(test, repo.Root, "local new.txt", "untracked baseline\n")
	source := capture(test, repo, policy)
	if err := repo.RecordOutbound(session, source, "export", policy); err != nil {
		test.Fatal(err)
	}
	if err := repo.Acknowledge(session, source.ID); err != nil {
		test.Fatal(err)
	}
	beforeIndex := mustGit(test, repo.Root, "diff", "--cached")
	patch := aiPatch(test, repo, source, func(dir string) {
		text(test, dir, "hello.txt", "AI on dirty baseline\n")
		text(test, dir, "local new.txt", "AI modified untracked baseline\n")
	})
	apply(test, repo, review(test, repo, patch), false)
	if !bytes.Equal(beforeIndex, mustGit(test, repo.Root, "diff", "--cached")) {
		test.Fatal("dirty index not preserved")
	}
	if string(read(test, repo.Root, "local new.txt")) != "AI modified untracked baseline\n" {
		test.Fatal("untracked baseline not applied")
	}
	current := capture(test, repo, session.Policy)
	if current.ID != session.Acknowledged {
		test.Fatal("AI and local dirty snapshots differ")
	}
}

func TestAcknowledgeRestoresSelectedPendingPolicy(test *testing.T) {
	repo := fixture(test)
	session, _ := repo.Session("")
	first := capture(test, repo, repo.Config.Export)
	if err := repo.RecordOutbound(session, first, "export", repo.Config.Export); err != nil {
		test.Fatal(err)
	}
	different := repo.Config.Export
	different.IncludeUncommitted = true
	second := capture(test, repo, different)
	if err := repo.RecordOutbound(session, second, "export", different); err != nil {
		test.Fatal(err)
	}
	if err := repo.Acknowledge(session, first.ID); err != nil {
		test.Fatal(err)
	}
	if session.Policy.IncludeUncommitted {
		test.Fatal("ack kept another pending export policy")
	}
	current := capture(test, repo, session.Policy)
	if current.ID != first.ID {
		test.Fatal("pending policy restore mismatch")
	}
}

func TestWorktreeIsolation(test *testing.T) {
	repo := fixture(test)
	worktree := filepath.Join(test.TempDir(), "linked")
	mustGit(test, repo.Root, "worktree", "add", "-q", "-b", "linked", worktree)
	test.Cleanup(func() { _, _ = git(repo.Root, "worktree", "remove", "--force", worktree) })
	linked, err := Init(worktree)
	if err != nil {
		test.Fatal(err)
	}
	if linked.Local == repo.Local || !strings.Contains(linked.Local, "worktrees") {
		test.Fatal("linked worktree state not isolated")
	}
	snapshot := baseline(test, linked)
	patch := aiPatch(test, linked, snapshot, func(dir string) { text(test, dir, "hello.txt", "linked change\n") })
	apply(test, linked, review(test, linked, patch), false)
	if string(read(test, repo.Root, "hello.txt")) != "baseline\n" {
		test.Fatal("other worktree changed")
	}
}

func TestExecutableModesAndRenameStats(test *testing.T) {
	if runtime.GOOS == "windows" {
		test.Skip("Windows does not expose Unix executable permissions")
	}
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) {
		if err := os.Rename(filepath.Join(dir, "hello.txt"), filepath.Join(dir, "renamed ü.txt")); err != nil {
			test.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, "unrelated.txt"), 0755); err != nil {
			test.Fatal(err)
		}
	})
	result := review(test, repo, patch)
	if len(result.Renames) != 1 {
		test.Fatal("rename missing from structured review")
	}
	if !strings.Contains(result.Statistics, "rename") || !strings.Contains(result.Statistics, "mode change") {
		test.Fatal(result.Statistics)
	}
	operation := apply(test, repo, result, false)
	info, err := os.Stat(filepath.Join(repo.Root, "unrelated.txt"))
	if err != nil || info.Mode()&0111 == 0 {
		test.Fatal("executable bit missing", err)
	}
	candidate, err := repo.RollbackCandidate(operation.ID)
	if err != nil {
		test.Fatal(err)
	}
	if err = repo.Rollback(candidate); err != nil {
		test.Fatal(err)
	}
	info, err = os.Stat(filepath.Join(repo.Root, "unrelated.txt"))
	if err != nil || info.Mode()&0111 != 0 {
		test.Fatal("executable bit not restored", err)
	}
}

func TestFileDirectoryReplacementRefused(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) {
		if err := os.Remove(filepath.Join(dir, "hello.txt")); err != nil {
			test.Fatal(err)
		}
		text(test, dir, "hello.txt/child", "directory replacement\n")
	})
	session, _ := repo.Session("")
	if _, err := repo.ReviewPatch(session, &PatchInput{Patch: patch}, false); err == nil {
		test.Fatal("file-directory collision should fail before writing")
	}
	if string(read(test, repo.Root, "hello.txt")) != "baseline\n" {
		test.Fatal("file-directory validation changed source")
	}
}

func TestArchiveAggregateLimitIncludesMetadata(test *testing.T) {
	repo := fixture(test)
	source := capture(test, repo, repo.Config.Export)
	output := filepath.Join(test.TempDir(), "small.zip")
	if _, err := repo.Export(source, output, 1024); err == nil {
		test.Fatal("metadata bypassed archive size limit")
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		test.Fatal("failed archive was published")
	}
	if err := repo.ValidateOutput(filepath.Join(repo.Root, ".git", "untrusted.zip")); err == nil {
		test.Fatal("Git output accepted")
	}
}

func TestManifestCaseCollisionAndCorruption(test *testing.T) {
	repo := fixture(test)
	source := capture(test, repo, repo.Config.Export)
	duplicate := source.Files[0]
	duplicate.Path = strings.ToUpper(duplicate.Path)
	source.Files = append([]File{duplicate}, source.Files...)
	source.ID = snapshotID(source)
	if ValidateSnapshot(source) == nil {
		test.Fatal("case collision accepted")
	}
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	policy.IncludeUntracked = true
	text(test, repo.Root, ".aibridgeignore", "!unsafe-negation\n")
	session, _ := repo.Session("")
	if _, err := repo.Capture(session, policy, true, false); err == nil {
		test.Fatal("ignore negation accepted")
	}
}

func TestNoAcknowledgmentOnFailedApply(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI\n") })
	result := review(test, repo, patch)
	text(test, repo.Root, "hello.txt", "local after review\n")
	session, _ := repo.Session("")
	if _, err := repo.Apply(session, result, false); err == nil {
		test.Fatal("race accepted")
	}
	if session.Acknowledged != source.ID {
		test.Fatal("failed apply advanced AI state")
	}
	if len(session.History) == 0 || session.History[len(session.History)-1].Kind != "ack" {
		test.Fatal("failed apply recorded success")
	}
}

func FuzzSafePath(test *testing.F) {
	for _, seed := range []string{"src/main.go", "../escape", "a\\b", ".git/config", "日本語.txt"} {
		test.Add(seed)
	}
	test.Fuzz(func(test *testing.T, name string) {
		if SafePath(name) == nil {
			if filepath.IsAbs(filepath.FromSlash(name)) || strings.Contains(name, "\\") || strings.Contains(name, "\x00") {
				test.Fatal("unsafe accepted path")
			}
		}
	})
}

func TestCaptureNeverRunsConfiguredFilters(test *testing.T) {
	repo := fixture(test)
	text(test, repo.Root, ".gitattributes", "hello.txt filter=aibridge-test\n")
	mustGit(test, repo.Root, "config", "filter.aibridge-test.process", "aibridge-command-that-must-not-be-executed")
	mustGit(test, repo.Root, "config", "filter.aibridge-test.required", "true")
	text(test, repo.Root, "hello.txt", "modified bytes\n")
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	snapshot := capture(test, repo, policy)
	if string(mustBlob(test, repo, filesByPath(snapshot)["hello.txt"])) != "modified bytes\n" {
		test.Fatal("filter changed source bytes")
	}
	if strings.Contains(WorkingStatus(repo.Root), "must-not-be-executed") {
		test.Fatal("status attempted to run filter")
	}
}

func TestRollbackRecreatesPrunedIndexObject(test *testing.T) {
	repo := fixture(test)
	text(test, repo.Root, "hello.txt", "uncommitted staged baseline\n")
	mustGit(test, repo.Root, "add", "hello.txt")
	session, _ := repo.Session("")
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	source := capture(test, repo, policy)
	if err := repo.RecordOutbound(session, source, "export", policy); err != nil {
		test.Fatal(err)
	}
	if err := repo.Acknowledge(session, source.ID); err != nil {
		test.Fatal(err)
	}
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI replaces staged baseline\n") })
	operation := apply(test, repo, review(test, repo, patch), true)
	mustGit(test, repo.Root, "prune", "--expire=now")
	candidate, err := repo.RollbackCandidate(operation.ID)
	if err != nil {
		test.Fatal(err)
	}
	if err = repo.Rollback(candidate); err != nil {
		test.Fatal(err)
	}
	if string(read(test, repo.Root, "hello.txt")) != "uncommitted staged baseline\n" {
		test.Fatal("pruned baseline not restored")
	}
	data := mustGit(test, repo.Root, "show", ":hello.txt")
	if string(data) != "uncommitted staged baseline\n" {
		test.Fatal("index not restored after pruning")
	}
}

func TestRollbackRetainsAcknowledgedAIState(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI knows this state\n") })
	result := review(test, repo, patch)
	operation := apply(test, repo, result, false)
	candidate, err := repo.RollbackCandidate(operation.ID)
	if err != nil {
		test.Fatal(err)
	}
	if err = repo.Rollback(candidate); err != nil {
		test.Fatal(err)
	}
	session, _ := repo.Session("")
	if session.Acknowledged != result.Target {
		test.Fatal("rollback falsely assumed AI reverted")
	}
	current := capture(test, repo, session.Policy)
	reverse, err := repo.GeneratePatch(result.TargetSnapshot, current)
	if err != nil {
		test.Fatal(err)
	}
	ai, cleanup, err := repo.tempGit(result.TargetSnapshot)
	if err != nil {
		test.Fatal(err)
	}
	defer cleanup()
	if _, err = gitInput(ai, reverse, "apply", "--index", "-"); err != nil {
		test.Fatal(err)
	}
	restored, err := repo.snapshotFromGit(ai, result.TargetSnapshot)
	if err != nil {
		test.Fatal(err)
	}
	if restored.ID != source.ID {
		test.Fatal("rollback differences cannot be sent back to AI")
	}
}

func TestPortableGitAliasesAndInvalidUTF8(test *testing.T) {
	for _, name := range []string{".g\u200cit/config", ".git\ufeff/config", string([]byte{'a', 0xff})} {
		if SafePath(name) == nil {
			test.Fatalf("unsafe portable path accepted: %q", name)
		}
	}
}

func TestMetadataLimitsAreSymmetric(test *testing.T) {
	path := filepath.Join(test.TempDir(), "large.json")
	if err := atomicJSON(path, strings.Repeat("x", metadataLimit)); err == nil {
		test.Fatal("writer created metadata its reader cannot accept")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		test.Fatal("oversized metadata published")
	}
	file, err := os.Create(path)
	if err != nil {
		test.Fatal(err)
	}
	if err = file.Truncate(metadataLimit + 1); err != nil {
		file.Close()
		test.Fatal(err)
	}
	file.Close()
	var value any
	if err = readJSON(path, &value); err == nil {
		test.Fatal("oversized metadata read")
	}
}

func TestEmptyFilteredSnapshotAndPortableZIPDates(test *testing.T) {
	repo := fixture(test)
	repo.Config.Export.Exclude = []string{"**"}
	session, _ := repo.Session("")
	session.Policy = repo.Config.Export
	source := baseline(test, repo)
	if len(source.Files) != 0 {
		test.Fatal("expected empty filtered state")
	}
	if !strings.Contains(Instructions, "git commit --allow-empty") {
		test.Fatal("empty-baseline instructions missing")
	}
	output := filepath.Join(test.TempDir(), "empty.zip")
	if _, err := repo.Export(source, output, 100<<20); err != nil {
		test.Fatal(err)
	}
	archive, err := zip.OpenReader(output)
	if err != nil {
		test.Fatal(err)
	}
	defer archive.Close()
	for _, entry := range archive.File {
		if entry.Modified.Year() != 1980 || entry.Modified.Month() != 1 || entry.Modified.Day() != 1 {
			test.Fatal("invalid portable ZIP timestamp")
		}
	}
	dir, cleanup, err := repo.tempGit(source)
	if err != nil {
		test.Fatal(err)
	}
	defer cleanup()
	if string(bytes.TrimSpace(mustGit(test, dir, "ls-files"))) != "" {
		test.Fatal("empty baseline contains files")
	}
}

func TestKnownAIAdditionsRemainInDirtyPolicy(test *testing.T) {
	repo := fixture(test)
	session, _ := repo.Session("")
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	session.Policy = policy
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "AI new file.txt", "known to AI but not Git\n") })
	result := review(test, repo, patch)
	apply(test, repo, result, false)
	text(test, repo.Root, "unknown untracked.txt", "do not export\n")
	current := capture(test, repo, session.Policy)
	if current.ID != result.Target {
		test.Fatal("known AI addition was treated as deleted")
	}
	if _, ok := filesByPath(current)["unknown untracked.txt"]; ok {
		test.Fatal("unknown untracked file leaked into selection")
	}
	if index, err := repo.indexEntry("AI new file.txt"); err != nil || index != nil {
		test.Fatal("default apply staged its addition", err)
	}
}

func TestCommittedSyncCannotReverseUnstagedAIWork(test *testing.T) {
	for _, kind := range []string{"modify", "add", "delete"} {
		test.Run(kind, func(test *testing.T) {
			repo := fixture(test)
			source := baseline(test, repo)
			patch := aiPatch(test, repo, source, func(dir string) {
				switch kind {
				case "modify":
					text(test, dir, "hello.txt", "AI change\n")
				case "add":
					text(test, dir, "AI addition.txt", "new\n")
				case "delete":
					if err := os.Remove(filepath.Join(dir, "hello.txt")); err != nil {
						test.Fatal(err)
					}
				}
			})
			result := review(test, repo, patch)
			apply(test, repo, result, false)
			session, _ := repo.Session("")
			head := capture(test, repo, session.Policy)
			if err := repo.ValidateSync(result.TargetSnapshot, head, session.Policy); err == nil {
				test.Fatal("sync would reverse uncommitted inbound application")
			}
			commitAll(test, repo.Root)
			head = capture(test, repo, session.Policy)
			if err := repo.ValidateSync(result.TargetSnapshot, head, session.Policy); err != nil {
				test.Fatal(err)
			}
		})
	}
}
