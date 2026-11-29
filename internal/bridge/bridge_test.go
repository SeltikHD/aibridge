package bridge

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func mustGit(test *testing.T, dir string, args ...string) []byte {
	test.Helper()
	data, err := git(dir, args...)
	if err != nil {
		test.Fatal(err)
	}
	return data
}
func put(test *testing.T, root, name string, data []byte) {
	test.Helper()
	full := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0644); err != nil {
		test.Fatal(err)
	}
}
func text(test *testing.T, root, name, value string) {
	test.Helper()
	put(test, root, name, []byte(value))
}
func read(test *testing.T, root, name string) []byte {
	test.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		test.Fatal(err)
	}
	return data
}
func commitAll(test *testing.T, dir string) {
	test.Helper()
	mustGit(test, dir, "add", "-A")
	mustGit(test, dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "test changes")
}
func fixture(test *testing.T) *Repository {
	test.Helper()
	root := test.TempDir()
	mustGit(test, root, "init", "-q", "-b", "main")
	text(test, root, "hello.txt", "baseline\n")
	text(test, root, "unrelated.txt", "keep\n")
	commitAll(test, root)
	repo, err := Init(root)
	if err != nil {
		test.Fatal(err)
	}
	return repo
}
func capture(test *testing.T, repo *Repository, policy Policy) *Snapshot {
	test.Helper()
	session, _ := repo.Session("")
	snapshot, err := repo.Capture(session, policy, false, true)
	if err != nil {
		test.Fatal(err)
	}
	return snapshot
}
func baseline(test *testing.T, repo *Repository) *Snapshot {
	test.Helper()
	session, _ := repo.Session("")
	snapshot := capture(test, repo, session.Policy)
	if err := repo.RecordOutbound(session, snapshot, "export", session.Policy); err != nil {
		test.Fatal(err)
	}
	if err := repo.Acknowledge(session, snapshot.ID); err != nil {
		test.Fatal(err)
	}
	return snapshot
}
func aiPatch(test *testing.T, repo *Repository, source *Snapshot, edit func(string)) []byte {
	test.Helper()
	dir, cleanup, err := repo.tempGit(source)
	if err != nil {
		test.Fatal(err)
	}
	defer cleanup()
	edit(dir)
	mustGit(test, dir, "add", "-A")
	return mustGit(test, dir, "diff", "--cached", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", "HEAD")
}
func review(test *testing.T, repo *Repository, patch []byte) *Review {
	test.Helper()
	session, _ := repo.Session("")
	result, err := repo.ReviewPatch(session, &PatchInput{Patch: patch}, false)
	if err != nil {
		test.Fatal(err)
	}
	return result
}
func apply(test *testing.T, repo *Repository, result *Review, stage bool) *Operation {
	test.Helper()
	session, _ := repo.Session("")
	operation, err := repo.Apply(session, result, stage)
	if err != nil {
		test.Fatal(err)
	}
	return operation
}

func TestInitAndSubdirectory(test *testing.T) {
	repo := fixture(test)
	if err := os.Mkdir(filepath.Join(repo.Root, "nested"), 0755); err != nil {
		test.Fatal(err)
	}
	opened, err := Open(filepath.Join(repo.Root, "nested"))
	if err != nil {
		test.Fatal(err)
	}
	if opened.Root != repo.Root {
		test.Fatal("root detection")
	}
	if _, err := Init(repo.Root); err == nil {
		test.Fatal("reinitialization accepted")
	}
	if len(mustGit(test, repo.Root, "diff", "HEAD")) != 0 {
		test.Fatal("init modified tracked source")
	}
	if !strings.Contains(repo.Local, ".git") {
		test.Fatal("state not Git-local")
	}
}

func TestDeterministicIdentity(test *testing.T) {
	repo := fixture(test)
	first := capture(test, repo, repo.Config.Export)
	second := capture(test, repo, repo.Config.Export)
	if first.ID != second.ID {
		test.Fatal("timestamps affect identity")
	}
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	text(test, repo.Root, "hello.txt", "changed\n")
	third := capture(test, repo, policy)
	if third.ID == first.ID {
		test.Fatal("dirty content not reflected")
	}
	text(test, repo.Root, "hello.txt", "baseline\n")
	fourth := capture(test, repo, policy)
	if third.ID == fourth.ID {
		test.Fatal("content ignored")
	}
	fourth.CreatedAt = "different"
	fourth.BaseCommit = "different"
	fourth.Branch = "different"
	fourth.Session = "other"
	if snapshotID(fourth) != fourth.ID {
		test.Fatal("transport/provenance changes identity")
	}
	fourth.Files[0].Mode = "100755"
	if snapshotID(fourth) == fourth.ID {
		test.Fatal("mode omitted")
	}
}

func TestFilteringAndDirtyPolicies(test *testing.T) {
	repo := fixture(test)
	text(test, repo.Root, "node_modules/dependency.js", "large dependency")
	text(test, repo.Root, "nested/build/result.bin", "generated")
	text(test, repo.Root, "nested/trace.log", "log")
	text(test, repo.Root, ".gitignore", "ignored.txt\n")
	text(test, repo.Root, "ignored.txt", "ignored")
	text(test, repo.Root, "extra ü file.txt", "untracked\n")
	text(test, repo.Root, ".aibridgeignore", "nested/**\n")
	text(test, repo.Root, "hello.txt", "unstaged\n")
	clean := capture(test, repo, repo.Config.Export)
	if string(mustBlob(test, repo, filesByPath(clean)["hello.txt"])) != "baseline\n" {
		test.Fatal("default exports dirty content")
	}
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	dirty := capture(test, repo, policy)
	if _, ok := filesByPath(dirty)["extra ü file.txt"]; ok {
		test.Fatal("included untracked")
	}
	if string(mustBlob(test, repo, filesByPath(dirty)["hello.txt"])) != "unstaged\n" {
		test.Fatal("did not include working content")
	}
	policy.IncludeUntracked = true
	all := capture(test, repo, policy)
	names := filesByPath(all)
	if _, ok := names["extra ü file.txt"]; !ok {
		test.Fatal("missing Unicode untracked")
	}
	for _, name := range []string{"ignored.txt", "node_modules/dependency.js", "nested/trace.log", "nested/build/result.bin"} {
		if _, ok := names[name]; ok {
			test.Fatalf("included %s", name)
		}
	}
	if len(all.Exclusions) < 2 {
		test.Fatal("exclusions not reported")
	}
}
func mustBlob(test *testing.T, repo *Repository, file File) []byte {
	test.Helper()
	data, err := repo.Blob(file)
	if err != nil {
		test.Fatal(err)
	}
	return data
}

func TestStagedDeletionAndNewFile(test *testing.T) {
	repo := fixture(test)
	mustGit(test, repo.Root, "rm", "hello.txt")
	text(test, repo.Root, "new.txt", "staged\n")
	mustGit(test, repo.Root, "add", "new.txt")
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	snapshot := capture(test, repo, policy)
	files := filesByPath(snapshot)
	if _, ok := files["hello.txt"]; ok {
		test.Fatal("staged deletion retained")
	}
	if _, ok := files["new.txt"]; !ok {
		test.Fatal("staged addition missing")
	}
}

func TestExportArchive(test *testing.T) {
	repo := fixture(test)
	source := capture(test, repo, repo.Config.Export)
	output := filepath.Join(test.TempDir(), "context.zip")
	size, err := repo.Export(source, output, 100<<20)
	if err != nil || size < 1 {
		test.Fatal(size, err)
	}
	reader, err := zip.OpenReader(output)
	if err != nil {
		test.Fatal(err)
	}
	defer reader.Close()
	names := map[string]bool{}
	for _, entry := range reader.File {
		names[entry.Name] = true
	}
	for _, name := range []string{"hello.txt", "unrelated.txt", "manifest.json", "AIBRIDGE_INSTRUCTIONS.md", "AIBRIDGE_TREE.txt", "AIBRIDGE_GIT.json"} {
		if !names[name] {
			test.Fatal("missing", name)
		}
	}
	if _, err := repo.Export(source, output, 100<<20); err == nil {
		test.Fatal("overwrote existing archive")
	}
	if source.ID == source.BaseCommit {
		test.Fatal("identity is commit hash")
	}
}

func TestPatchApplyAndRollback(test *testing.T) {
	for _, stage := range []bool{false, true} {
		test.Run(map[bool]string{true: "staged", false: "unstaged"}[stage], func(test *testing.T) {
			repo := fixture(test)
			source := baseline(test, repo)
			patch := aiPatch(test, repo, source, func(dir string) {
				text(test, dir, "hello.txt", "AI changed\n")
				text(test, dir, "added file ü.txt", "new\n")
			})
			text(test, repo.Root, "unrelated.txt", "local unrelated\n")
			mustGit(test, repo.Root, "add", "unrelated.txt")
			beforeIndex := mustGit(test, repo.Root, "diff", "--cached")
			result := review(test, repo, patch)
			operation := apply(test, repo, result, stage)
			if string(read(test, repo.Root, "hello.txt")) != "AI changed\n" {
				test.Fatal("not applied")
			}
			if string(read(test, repo.Root, "unrelated.txt")) != "local unrelated\n" {
				test.Fatal("unrelated overwritten")
			}
			if !stage && !bytes.Equal(mustGit(test, repo.Root, "diff", "--cached"), beforeIndex) {
				test.Fatal("index changed")
			}
			candidate, err := repo.RollbackCandidate(operation.ID)
			if err != nil {
				test.Fatal(err)
			}
			if err = repo.Rollback(candidate); err != nil {
				test.Fatal(err)
			}
			if string(read(test, repo.Root, "hello.txt")) != "baseline\n" {
				test.Fatal("not restored")
			}
			if _, err = os.Stat(filepath.Join(repo.Root, "added file ü.txt")); !os.IsNotExist(err) {
				test.Fatal("addition not removed")
			}
			if !bytes.Equal(mustGit(test, repo.Root, "diff", "--cached"), beforeIndex) {
				test.Fatal("index not restored")
			}
		})
	}
}

func TestBaselineMismatchAndReviewRace(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI\n") })
	session, _ := repo.Session("")
	text(test, repo.Root, "hello.txt", "local\n")
	if _, err := repo.ReviewPatch(session, &PatchInput{Patch: patch}, false); err == nil {
		test.Fatal("overwrote dirty baseline")
	}
	text(test, repo.Root, "hello.txt", "baseline\n")
	result := review(test, repo, patch)
	text(test, repo.Root, "hello.txt", "racing modification\n")
	if _, err := repo.Apply(session, result, false); err == nil {
		test.Fatal("ignored edit after review")
	}
	if string(read(test, repo.Root, "hello.txt")) != "racing modification\n" {
		test.Fatal("race overwrote local edit")
	}
}

func TestRollbackRefusesSubsequentChanges(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI\n") })
	operation := apply(test, repo, review(test, repo, patch), false)
	text(test, repo.Root, "hello.txt", "later\n")
	if _, err := repo.RollbackCandidate(operation.ID); err == nil {
		test.Fatal("unsafe rollback accepted")
	}
}

func TestStageRefusesUnrelatedIndexVersion(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI\n") })
	text(test, repo.Root, "hello.txt", "staged local\n")
	mustGit(test, repo.Root, "add", "hello.txt")
	text(test, repo.Root, "hello.txt", "baseline\n")
	result := review(test, repo, patch)
	session, _ := repo.Session("")
	if _, err := repo.Apply(session, result, true); err == nil {
		test.Fatal("overwrote staged local content")
	}
}

func TestThreeWay(test *testing.T) {
	repo := fixture(test)
	content := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"
	text(test, repo.Root, "hello.txt", content)
	commitAll(test, repo.Root)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", strings.Replace(content, "one", "AI", 1)) })
	text(test, repo.Root, "hello.txt", strings.Replace(content, "ten", "local", 1))
	session, _ := repo.Session("")
	result, err := repo.ReviewPatch(session, &PatchInput{Patch: patch}, true)
	if err != nil {
		test.Fatal(err)
	}
	apply(test, repo, result, false)
	actual := string(read(test, repo.Root, "hello.txt"))
	if !strings.Contains(actual, "AI") || !strings.Contains(actual, "local") {
		test.Fatal(actual)
	}
	if result.Target == result.ActualSnapshot.ID {
		test.Fatal("local merge incorrectly acknowledged as AI state")
	}
}

func TestThreeWayConflictLeavesFilesUntouched(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI\n") })
	text(test, repo.Root, "hello.txt", "local conflicting\n")
	session, _ := repo.Session("")
	if _, err := repo.ReviewPatch(session, &PatchInput{Patch: patch}, true); err == nil {
		test.Fatal("conflict accepted")
	}
	if string(read(test, repo.Root, "hello.txt")) != "local conflicting\n" {
		test.Fatal("conflict touched working tree")
	}
}

func TestPendingAcknowledgmentAndRules(test *testing.T) {
	repo := fixture(test)
	session, _ := repo.Session("")
	source := capture(test, repo, session.Policy)
	if err := repo.RecordOutbound(session, source, "export", session.Policy); err != nil {
		test.Fatal(err)
	}
	if session.Acknowledged != "" || len(session.Pending) != 1 {
		test.Fatal("generation acknowledged delivery")
	}
	if err := repo.RecordOutbound(session, source, "export", session.Policy); err != nil {
		test.Fatal(err)
	}
	if len(session.Pending) != 1 {
		test.Fatal("pending duplication")
	}
	if err := repo.Acknowledge(session, strings.Repeat("0", 64)); err == nil {
		test.Fatal("ack unknown")
	}
	if err := repo.Acknowledge(session, source.ID); err != nil {
		test.Fatal(err)
	}
	if len(session.Pending) != 0 || session.Acknowledged != source.ID {
		test.Fatal("ack failed")
	}
	original, _, _ := repo.Rules(session.Policy)
	repo.Config.Export.Exclude = append(repo.Config.Export.Exclude, "hello.txt")
	changed, _, _ := repo.Rules(session.Policy)
	if changed == original {
		test.Fatal("configured policy change did not invalidate")
	}
}

func TestSessionsAndDivergence(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	if err := repo.CreateSession("network"); err != nil {
		test.Fatal(err)
	}
	other, _ := repo.Session("network")
	other.Acknowledged = source.ID
	other.Policy = repo.Config.Export
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "first\n") })
	apply(test, repo, review(test, repo, patch), false)
	session, _ := repo.Session("")
	newSource, err := repo.LoadSnapshot(session.Acknowledged)
	if err != nil {
		test.Fatal(err)
	}
	next := aiPatch(test, repo, newSource, func(dir string) { text(test, dir, "hello.txt", "second\n") })
	result := review(test, repo, next)
	if len(result.DivergentSessions) != 1 || result.DivergentSessions[0] != "network" {
		test.Fatal("overlap not reported")
	}
	if other.Acknowledged != source.ID {
		test.Fatal("other session advanced")
	}
	for _, name := range []string{"../evil", "", "with space", "a/b"} {
		if err := repo.CreateSession(name); err == nil {
			test.Fatal("unsafe session accepted")
		}
	}
}

func TestInterruptedOperation(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI\n"); text(test, dir, "new.txt", "new\n") })
	operation := apply(test, repo, review(test, repo, patch), true)
	operation.Status = "prepared"
	if err := repo.saveOperation(operation); err != nil {
		test.Fatal(err)
	}
	if err := repo.install(operation.Files[0].Path, operation.Files[0].Before); err != nil {
		test.Fatal(err)
	}
	if err := repo.setIndex(operation.Files[0].Path, operation.Files[0].IndexBefore); err != nil {
		test.Fatal(err)
	}
	if repo.CheckInterrupted() == nil {
		test.Fatal("interruption not detected")
	}
	if Doctor(repo.Root).Healthy {
		test.Fatal("doctor ignored interruption")
	}
	candidate, err := repo.RollbackCandidate(operation.ID)
	if err != nil {
		test.Fatal(err)
	}
	if err = repo.Rollback(candidate); err != nil {
		test.Fatal(err)
	}
	if repo.CheckInterrupted() != nil {
		test.Fatal("not recovered")
	}
}

func TestCorruptMetadataAndLock(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	unlock, err := repo.Lock()
	if err != nil {
		test.Fatal(err)
	}
	if _, err = repo.Lock(); err == nil {
		test.Fatal("double lock allowed")
	}
	if Doctor(repo.Root).Healthy {
		test.Fatal("lock not detected")
	}
	unlock()
	if !Doctor(repo.Root).Healthy {
		test.Fatal("healthy repo failed doctor")
	}
	put(test, repo.Local, "blobs/"+source.Files[0].SHA256, []byte("corrupted"))
	if Doctor(repo.Root).Healthy {
		test.Fatal("blob corruption ignored")
	}
	put(test, repo.Local, "state.json", []byte(`{"schema_version":99}`))
	if _, err = Open(repo.Root); err == nil {
		test.Fatal("state corruption ignored")
	}
}

func TestSnapshotIdentityAndManifestValidation(test *testing.T) {
	repo := fixture(test)
	source := capture(test, repo, repo.Config.Export)
	source.Files[0].Path = "../escape"
	if ValidateSnapshot(source) == nil {
		test.Fatal("unsafe manifest accepted")
	}
	if _, err := repo.LoadSnapshot("../state"); err == nil {
		test.Fatal("unsafe ID accepted")
	}
}

func TestSafePaths(test *testing.T) {
	for _, name := range []string{"../escape", "/tmp/escape", "C:/windows", "a\\b", ".git/config", "nested/.GIT/hooks/pre-commit", "a/../b", "a//b", "a\x00b", "line\nname", "con.txt", "aux", "trailing.", "trailing ", "a:b"} {
		test.Run(name, func(test *testing.T) {
			if SafePath(name) == nil {
				test.Fatal("accepted unsafe path")
			}
		})
	}
	for _, name := range []string{"space name.txt", "日本語/ação.go", "src/main.go"} {
		if err := SafePath(name); err != nil {
			test.Fatal(err)
		}
	}
}

func makeZIP(test *testing.T, entries []struct {
	name string
	data []byte
	mode os.FileMode
}) string {
	test.Helper()
	output := filepath.Join(test.TempDir(), "bundle.zip")
	file, err := os.Create(output)
	if err != nil {
		test.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for _, entry := range entries {
		if err = zipEntry(writer, entry.name, entry.data, entry.mode); err != nil {
			test.Fatal(err)
		}
	}
	if err = writer.Close(); err != nil {
		test.Fatal(err)
	}
	if err = file.Close(); err != nil {
		test.Fatal(err)
	}
	return output
}

func TestMaliciousArchives(test *testing.T) {
	for _, name := range []string{"../escape", "/absolute", ".git/config", "C:/evil"} {
		path := makeZIP(test, []struct {
			name string
			data []byte
			mode os.FileMode
		}{{name, []byte("evil"), 0644}})
		if _, err := ReadPatch(path, 1<<20); err == nil {
			test.Fatal("accepted malicious archive", name)
		}
	}
	duplicate := makeZIP(test, []struct {
		name string
		data []byte
		mode os.FileMode
	}{{"manifest.json", []byte("{}"), 0644}, {"manifest.json", []byte("{}"), 0644}})
	if _, err := ReadPatch(duplicate, 1<<20); err == nil {
		test.Fatal("duplicate accepted")
	}
	symlink := makeZIP(test, []struct {
		name string
		data []byte
		mode os.FileMode
	}{{"changes.patch", []byte("target"), os.ModeSymlink | 0777}})
	if _, err := ReadPatch(symlink, 1<<20); err == nil {
		test.Fatal("symlink accepted")
	}
	bomb := makeZIP(test, []struct {
		name string
		data []byte
		mode os.FileMode
	}{{"changes.patch", bytes.Repeat([]byte("A"), 2<<20), 0644}})
	if _, err := ReadPatch(bomb, 1<<20); err == nil {
		test.Fatal("decompression bomb accepted")
	}
}

func TestSecretScanAndOverride(test *testing.T) {
	repo := fixture(test)
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	policy.IncludeUntracked = true
	text(test, repo.Root, ".env", "DATABASE_URL=private\n")
	session, _ := repo.Session("")
	if _, err := repo.Capture(session, policy, false, true); err == nil {
		test.Fatal("secret exported")
	}
	if _, err := repo.Capture(session, policy, true, true); err != nil {
		test.Fatal(err)
	}
	for _, sample := range []struct{ name, content string }{{"source.txt", "-----BEGIN PRIVATE KEY-----"}, {"id_ed25519", "key"}, {"config.txt", "api_key=" + strings.Repeat("A", 24)}, {"cloud.txt", "AKIA" + strings.Repeat("A", 16)}} {
		if SecretReason(sample.name, []byte(sample.content)) == "" {
			test.Fatal("missed", sample.name)
		}
	}
	if SecretReason("readme.md", []byte("ordinary example")) != "" {
		test.Fatal("false positive")
	}
}

func TestSymlinkEscape(test *testing.T) {
	if runtime.GOOS == "windows" {
		test.Skip("symlink privileges are not generally available")
	}
	repo := fixture(test)
	outside := test.TempDir()
	if err := os.Symlink(outside, filepath.Join(repo.Root, "escape")); err != nil {
		test.Fatal(err)
	}
	if _, err := safeDiskPath(repo.Root, "escape/file"); err == nil {
		test.Fatal("symlink parent escape")
	}
	if err := os.Symlink(filepath.Join(outside, "key"), filepath.Join(repo.Root, "link")); err != nil {
		test.Fatal(err)
	}
	mustGit(test, repo.Root, "add", "link")
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	session, _ := repo.Session("")
	if _, err := repo.Capture(session, policy, true, true); err == nil {
		test.Fatal("symlink snapshot accepted")
	}
}

func TestUnsafePatchModesAndPaths(test *testing.T) {
	repo := fixture(test)
	baseline(test, repo)
	session, _ := repo.Session("")
	for _, patch := range []string{"diff --git a/link b/link\nnew file mode 120000\nindex 0000000..1111111\n--- /dev/null\n+++ b/link\n@@ -0,0 +1 @@\n+../escape\n", "diff --git a/../escape b/../escape\nnew file mode 100644\n--- /dev/null\n+++ b/../escape\n@@ -0,0 +1 @@\n+evil\n"} {
		if _, err := repo.ReviewPatch(session, &PatchInput{Patch: []byte(patch)}, false); err == nil {
			test.Fatal("unsafe patch accepted")
		}
	}
	if err := patchLimits([]byte("GIT binary patch\nliteral 9999999999999\n"), repo.Config.Export); err == nil {
		test.Fatal("binary expansion accepted")
	}
}

func TestLimitsAndReservedPaths(test *testing.T) {
	repo := fixture(test)
	policy := repo.Config.Export
	policy.IncludeUncommitted = true
	policy.IncludeUntracked = true
	policy.MaxFileSizeMB = 1
	put(test, repo.Root, "big.bin", bytes.Repeat([]byte{0}, (1<<20)+1))
	session, _ := repo.Session("")
	if _, err := repo.Capture(session, policy, true, true); err == nil {
		test.Fatal("oversized file accepted")
	}
	os.Remove(filepath.Join(repo.Root, "big.bin"))
	text(test, repo.Root, "manifest.json", "collision")
	if _, err := repo.Capture(session, policy, true, true); err == nil {
		test.Fatal("reserved path accepted")
	}
}

func TestFullWorkflow(test *testing.T) {
	repo := fixture(test)
	put(test, repo.Root, "binary.bin", []byte{0, 1, 255, 3})
	text(test, repo.Root, "delete.txt", "remove me\n")
	text(test, repo.Root, "rename.txt", "rename me\n")
	text(test, repo.Root, "run.sh", "#!/bin/sh\necho ok\n")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(repo.Root, "run.sh"), 0755); err != nil {
			test.Fatal(err)
		}
	}
	commitAll(test, repo.Root)
	source := baseline(test, repo)
	archive := filepath.Join(test.TempDir(), "context.zip")
	if _, err := repo.Export(source, archive, 100<<20); err != nil {
		test.Fatal(err)
	}
	ai := test.TempDir()
	reader, err := zip.OpenReader(archive)
	if err != nil {
		test.Fatal(err)
	}
	for _, entry := range reader.File {
		if reserved(entry.Name) {
			continue
		}
		stream, err := entry.Open()
		if err != nil {
			test.Fatal(err)
		}
		data, err := io.ReadAll(stream)
		stream.Close()
		if err != nil {
			test.Fatal(err)
		}
		put(test, ai, entry.Name, data)
		if err = os.Chmod(filepath.Join(ai, filepath.FromSlash(entry.Name)), entry.Mode().Perm()); err != nil {
			test.Fatal(err)
		}
	}
	reader.Close()
	mustGit(test, ai, "init", "-q")
	commitAll(test, ai)
	text(test, ai, "hello.txt", "AI feature\n")
	text(test, ai, "new 日本語 file.txt", "AI addition\n")
	put(test, ai, "binary.bin", []byte{0, 9, 8, 7, 255})
	if err := os.Remove(filepath.Join(ai, "delete.txt")); err != nil {
		test.Fatal(err)
	}
	if err := os.Rename(filepath.Join(ai, "rename.txt"), filepath.Join(ai, "renamed.txt")); err != nil {
		test.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(ai, "run.sh"), 0644); err != nil {
			test.Fatal(err)
		}
	}
	mustGit(test, ai, "add", "-A")
	patch := mustGit(test, ai, "diff", "--cached", "--binary", "--full-index", "--no-ext-diff", "HEAD")
	result := review(test, repo, patch)
	apply(test, repo, result, false)
	commitAll(test, repo.Root)
	commitAll(test, ai)
	text(test, repo.Root, "hello.txt", "AI feature plus local\n")
	text(test, repo.Root, "local added.txt", "local addition\n")
	put(test, repo.Root, "binary.bin", []byte{0, 7, 7, 7})
	commitAll(test, repo.Root)
	session, _ := repo.Session("")
	ack, err := repo.LoadSnapshot(session.Acknowledged)
	if err != nil {
		test.Fatal(err)
	}
	target := capture(test, repo, session.Policy)
	update, err := repo.GeneratePatch(ack, target)
	if err != nil {
		test.Fatal(err)
	}
	output := filepath.Join(test.TempDir(), "update.zip")
	if _, err := repo.WriteBundle(ack, target, update, output, 100<<20); err != nil {
		test.Fatal(err)
	}
	if err := repo.RecordOutbound(session, target, "sync", session.Policy); err != nil {
		test.Fatal(err)
	}
	if session.Acknowledged == target.ID {
		test.Fatal("sync implicitly acked")
	}
	input, err := ReadPatch(output, 100<<20)
	if err != nil {
		test.Fatal(err)
	}
	if input.Metadata.Target != target.ID {
		test.Fatal("target mismatch")
	}
	if _, err := gitInput(ai, input.Patch, "apply", "--check", "-"); err != nil {
		test.Fatal(err)
	}
	if _, err := gitInput(ai, input.Patch, "apply", "-"); err != nil {
		test.Fatal(err)
	}
	for _, file := range target.Files {
		data := read(test, ai, file.Path)
		if digest(data) != file.SHA256 {
			test.Fatal("round-trip content mismatch", file.Path)
		}
	}
	for _, name := range []string{"delete.txt", "rename.txt"} {
		if _, err := os.Stat(filepath.Join(ai, name)); !os.IsNotExist(err) {
			test.Fatal("deletion mismatch", name)
		}
	}
	if err := repo.Acknowledge(session, target.ID); err != nil {
		test.Fatal(err)
	}
	again := capture(test, repo, session.Policy)
	if len(FileChanges(target, again)) != 0 {
		test.Fatal("sync not idempotent")
	}
}

func TestBundleChecksumAndTargetVerification(test *testing.T) {
	repo := fixture(test)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "AI\n") })
	result := review(test, repo, patch)
	bundle := Bundle{SchemaVersion: Schema, Project: source.Project, Session: source.Session, Source: source.ID, PatchSHA256: strings.Repeat("0", 64)}
	manifest, _ := json.Marshal(bundle)
	bad := makeZIP(test, []struct {
		name string
		data []byte
		mode os.FileMode
	}{{"manifest.json", manifest, 0644}, {"changes.patch", patch, 0644}, {"summary.md", nil, 0644}, {"instructions.md", nil, 0644}})
	if _, err := ReadPatch(bad, 100<<20); err == nil {
		test.Fatal("checksum mismatch accepted")
	}
	bundle.PatchSHA256 = digest(patch)
	bundle.Target = strings.Repeat("0", 64)
	session, _ := repo.Session("")
	if _, err := repo.ReviewPatch(session, &PatchInput{Patch: patch, Metadata: &bundle}, false); err == nil {
		test.Fatal("wrong target accepted")
	}
	bundle.Target = result.Target
	bundle.Source = strings.Repeat("0", 64)
	if _, err := repo.ReviewPatch(session, &PatchInput{Patch: patch, Metadata: &bundle}, false); err == nil {
		test.Fatal("wrong source accepted")
	}
}

func TestAttributesDoNotNormalizeSnapshots(test *testing.T) {
	repo := fixture(test)
	text(test, repo.Root, ".gitattributes", "*.txt text eol=crlf\n")
	commitAll(test, repo.Root)
	source := baseline(test, repo)
	patch := aiPatch(test, repo, source, func(dir string) { text(test, dir, "hello.txt", "changed\n") })
	review(test, repo, patch)
}

func TestIgnoreSemantics(test *testing.T) {
	for _, item := range []struct {
		pattern, name string
		want          bool
	}{{"node_modules/**", "node_modules/x/a.js", true}, {"node_modules/**", "nested/node_modules/x", false}, {"**/node_modules/**", "nested/node_modules/x", true}, {"*.log", "nested/error.log", true}, {"src/?ain.go", "src/main.go", true}, {"folder/", "folder/a/b", true}} {
		actual, err := match(item.pattern, item.name)
		if err != nil || actual != item.want {
			test.Fatal(item, actual, err)
		}
	}
}
