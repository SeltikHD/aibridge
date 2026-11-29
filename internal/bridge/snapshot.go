package bridge

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

func (repo *Repository) Rules(policy Policy) (string, []string, error) {
	patterns := append([]string{}, policy.Exclude...)
	ignorePath, err := safeDiskPath(repo.Root, ".aibridgeignore")
	if err != nil {
		return "", nil, err
	}
	data, err := os.ReadFile(ignorePath)
	if err != nil && !os.IsNotExist(err) {
		return "", nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "!") {
			return "", nil, fmt.Errorf(".aibridgeignore does not support negation: %s", line)
		}
		patterns = append(patterns, line)
	}
	return hashJSON(struct {
		Policy           Policy
		ConfiguredPolicy Policy
		Project          string
		Patterns         []string
		ScanSecrets      bool
	}{policy, repo.Config.Export, repo.Config.Project, patterns, repo.Config.Security.ScanSecrets}), patterns, nil
}

func snapshotID(snapshot *Snapshot) string {
	return hashJSON(struct {
		Schema  int    `json:"schema_version"`
		Project string `json:"project"`
		Rules   string `json:"rules_hash"`
		Files   []File `json:"files"`
	}{snapshot.SchemaVersion, snapshot.Project, snapshot.RulesHash, snapshot.Files})
}

func validID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, char := range id {
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f') {
			return false
		}
	}
	return true
}

func (repo *Repository) blobPath(hash string) string { return filepath.Join(repo.Local, "blobs", hash) }
func (repo *Repository) Blob(file File) ([]byte, error) {
	if !validID(file.SHA256) {
		return nil, fmt.Errorf("invalid content hash for %s", file.Path)
	}
	data, err := os.ReadFile(repo.blobPath(file.SHA256))
	if err != nil {
		return nil, err
	}
	if digest(data) != file.SHA256 || int64(len(data)) != file.Size {
		return nil, fmt.Errorf("corrupt content for %s", file.Path)
	}
	return data, nil
}

func (repo *Repository) LoadSnapshot(id string) (*Snapshot, error) {
	if !validID(id) {
		return nil, fmt.Errorf("invalid snapshot ID %q", id)
	}
	var snapshot Snapshot
	if err := readJSON(filepath.Join(repo.Local, "snapshots", id+".json"), &snapshot); err != nil {
		return nil, err
	}
	if err := ValidateSnapshot(&snapshot); err != nil {
		return nil, err
	}
	if snapshot.ID != id {
		return nil, fmt.Errorf("snapshot filename/identity mismatch")
	}
	return &snapshot, nil
}

func ValidateSnapshot(snapshot *Snapshot) error {
	if snapshot.SchemaVersion != Schema || !validID(snapshot.ID) || !validID(snapshot.RulesHash) || snapshotID(snapshot) != snapshot.ID {
		return fmt.Errorf("unsupported/corrupt snapshot manifest")
	}
	seen := map[string]bool{}
	previous := ""
	for _, file := range snapshot.Files {
		if err := SafePath(file.Path); err != nil {
			return err
		}
		if reserved(file.Path) || !validID(file.SHA256) || file.Size < 0 || file.Size > 1<<30 || file.Mode != "100644" && file.Mode != "100755" {
			return fmt.Errorf("invalid snapshot file %s", file.Path)
		}
		if file.Path <= previous || seen[strings.ToLower(file.Path)] {
			return fmt.Errorf("unsorted or case-colliding snapshot paths")
		}
		previous = file.Path
		seen[strings.ToLower(file.Path)] = true
		for parent := filepath.ToSlash(filepath.Dir(file.Path)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
			if seen[strings.ToLower(parent)] {
				return fmt.Errorf("file/directory collision %s", file.Path)
			}
		}
	}
	return nil
}

func (repo *Repository) Capture(session *Session, policy Policy, allowSecrets, persist bool) (*Snapshot, error) {
	head, branch, err := repo.Head()
	if err != nil {
		return nil, err
	}
	rules, patterns, err := repo.Rules(policy)
	if err != nil {
		return nil, err
	}
	status, err := git(repo.Root, "status", "--porcelain=v1", "-z", "--untracked-files=normal")
	if err != nil {
		return nil, err
	}
	snapshot := &Snapshot{SchemaVersion: Schema, Project: repo.Config.Project, Session: session.Name, Parent: session.Acknowledged, Branch: branch, BaseCommit: head, CreatedAt: now(), Dirty: len(status) > 0, RulesHash: rules, Files: []File{}}
	type candidate struct{ name, mode, object string }
	var candidates []candidate
	if policy.IncludeUncommitted {
		index, err := git(repo.Root, "ls-files", "--stage", "-z")
		if err != nil {
			return nil, err
		}
		for _, entry := range bytes.Split(index, []byte{0}) {
			if len(entry) == 0 {
				continue
			}
			fields := bytes.SplitN(entry, []byte{'\t'}, 2)
			if len(fields) != 2 {
				return nil, fmt.Errorf("invalid Git index record")
			}
			meta := strings.Fields(string(fields[0]))
			if len(meta) != 3 || meta[2] != "0" {
				return nil, fmt.Errorf("resolve Git index conflicts before exporting")
			}
			candidates = append(candidates, candidate{string(fields[1]), meta[0], ""})
		}
		if policy.IncludeUntracked {
			untracked, err := git(repo.Root, "ls-files", "--others", "--exclude-standard", "-z")
			if err != nil {
				return nil, err
			}
			for _, entry := range bytes.Split(untracked, []byte{0}) {
				if len(entry) > 0 {
					candidates = append(candidates, candidate{string(entry), "100644", ""})
				}
			}
		}
	} else {
		tree, err := git(repo.Root, "ls-tree", "-rz", "--full-tree", head)
		if err != nil {
			return nil, err
		}
		for _, entry := range bytes.Split(tree, []byte{0}) {
			if len(entry) == 0 {
				continue
			}
			fields := bytes.SplitN(entry, []byte{'\t'}, 2)
			meta := strings.Fields(string(fields[0]))
			candidates = append(candidates, candidate{string(fields[1]), meta[0], meta[2]})
		}
	}
	if policy.IncludeUncommitted && session.Acknowledged != "" {
		known, err := repo.LoadSnapshot(session.Acknowledged)
		if err != nil {
			return nil, err
		}
		existing := map[string]bool{}
		for _, candidate := range candidates {
			existing[candidate.name] = true
		}
		for _, file := range known.Files {
			if !existing[file.Path] {
				candidates = append(candidates, candidate{file.Path, file.Mode, ""})
			}
		}
	}
	sort.Slice(candidates, func(first, second int) bool { return candidates[first].name < candidates[second].name })
	seen := map[string]bool{}
	var total int64
	for _, candidate := range candidates {
		if err := SafePath(candidate.name); err != nil {
			return nil, err
		}
		if reserved(candidate.name) {
			return nil, fmt.Errorf("repository contains reserved archive path %s; rename it explicitly", candidate.name)
		}
		reason := ""
		for _, pattern := range patterns {
			matches, err := match(pattern, candidate.name)
			if err != nil {
				return nil, err
			}
			if matches {
				reason = "export exclusion: " + pattern
				break
			}
		}
		if reason != "" {
			snapshot.Exclusions = append(snapshot.Exclusions, Exclusion{candidate.name, reason})
			continue
		}
		if candidate.mode == "160000" {
			return nil, fmt.Errorf("submodule %s is not a portable file snapshot; explicitly exclude it or vendor its contents", candidate.name)
		}
		if candidate.mode == "120000" {
			return nil, fmt.Errorf("symlink %s is unsupported; explicitly exclude it", candidate.name)
		}
		var data []byte
		if policy.IncludeUncommitted {
			full, err := safeDiskPath(repo.Root, candidate.name)
			if err != nil {
				return nil, err
			}
			info, err := os.Lstat(full)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("not a regular file: %s", candidate.name)
			}
			if info.Size() > policy.MaxFileSizeMB<<20 {
				return nil, fmt.Errorf("file exceeds size limit: %s", candidate.name)
			}
			if runtime.GOOS != "windows" {
				if info.Mode()&0111 != 0 {
					candidate.mode = "100755"
				} else {
					candidate.mode = "100644"
				}
			}
			data, err = os.ReadFile(full)
			if err != nil {
				return nil, err
			}
		} else {
			size, err := gitText(repo.Root, "cat-file", "-s", candidate.object)
			if err != nil {
				return nil, err
			}
			length, err := strconv.ParseInt(size, 10, 64)
			if err != nil {
				return nil, err
			}
			if length > policy.MaxFileSizeMB<<20 {
				return nil, fmt.Errorf("file exceeds size limit: %s", candidate.name)
			}
			data, err = git(repo.Root, "cat-file", "blob", candidate.object)
			if err != nil {
				return nil, err
			}
		}
		if int64(len(data)) > policy.MaxFileSizeMB<<20 {
			return nil, fmt.Errorf("file exceeds size limit: %s", candidate.name)
		}
		total += int64(len(data))
		if total > policy.MaxArchiveSizeMB<<20 {
			return nil, fmt.Errorf("snapshot exceeds uncompressed size limit")
		}
		if repo.Config.Security.ScanSecrets && !allowSecrets {
			if reason := SecretReason(candidate.name, data); reason != "" {
				return nil, fmt.Errorf("secret scan blocked %s (%s); review and exclude it, or explicitly use --allow-secrets; detection is not exhaustive", candidate.name, reason)
			}
		}
		lower := strings.ToLower(candidate.name)
		if seen[lower] {
			return nil, fmt.Errorf("case-colliding filename %s", candidate.name)
		}
		seen[lower] = true
		file := File{Path: candidate.name, SHA256: digest(data), Size: int64(len(data)), Mode: candidate.mode}
		snapshot.Files = append(snapshot.Files, file)
		if persist {
			if err := atomicWrite(repo.blobPath(file.SHA256), data, 0600); err != nil {
				return nil, err
			}
		}
	}
	snapshot.ID = snapshotID(snapshot)
	if err := ValidateSnapshot(snapshot); err != nil {
		return nil, err
	}
	if persist {
		if err := atomicJSON(filepath.Join(repo.Local, "snapshots", snapshot.ID+".json"), snapshot); err != nil {
			return nil, err
		}
	}
	return snapshot, nil
}

func FileChanges(source, target *Snapshot) []string {
	before := map[string]File{}
	after := map[string]File{}
	changed := map[string]bool{}
	for _, file := range source.Files {
		before[file.Path] = file
	}
	for _, file := range target.Files {
		after[file.Path] = file
		if previous, ok := before[file.Path]; !ok || previous != file {
			changed[file.Path] = true
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			changed[name] = true
		}
	}
	result := []string{}
	for name := range changed {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

func (repo *Repository) tempGit(snapshot *Snapshot) (string, func(), error) {
	dir, err := os.MkdirTemp("", "aibridge-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if _, err = git(dir, "init", "-q"); err != nil {
		cleanup()
		return "", nil, err
	}
	if err = atomicWrite(filepath.Join(dir, ".git", "info", "attributes"), []byte("* -text -filter -ident -working-tree-encoding\n"), 0600); err != nil {
		cleanup()
		return "", nil, err
	}
	if err = repo.populateIndex(dir, snapshot); err != nil {
		cleanup()
		return "", nil, err
	}
	tree, err := gitText(dir, "write-tree")
	if err != nil {
		cleanup()
		return "", nil, err
	}
	commit, err := gitText(dir, "-c", "user.name=AIBridge", "-c", "user.email=aibridge@localhost", "commit-tree", tree, "-m", "AIBridge baseline")
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if _, err = git(dir, "update-ref", "HEAD", commit); err != nil {
		cleanup()
		return "", nil, err
	}
	if _, err = git(dir, "checkout-index", "-a", "-f", "-u"); err != nil {
		cleanup()
		return "", nil, err
	}
	return dir, cleanup, nil
}

func (repo *Repository) populateIndex(dir string, snapshot *Snapshot) error {
	if _, err := git(dir, "read-tree", "--empty"); err != nil {
		return err
	}
	var records bytes.Buffer
	for _, file := range snapshot.Files {
		data, err := repo.Blob(file)
		if err != nil {
			return err
		}
		object, err := gitInput(dir, data, "hash-object", "-w", "--stdin", "--no-filters")
		if err != nil {
			return err
		}
		fmt.Fprintf(&records, "%s %s\t%s\x00", file.Mode, strings.TrimSpace(string(object)), file.Path)
	}
	_, err := gitInput(dir, records.Bytes(), "update-index", "-z", "--index-info")
	return err
}

func (repo *Repository) GeneratePatch(source, target *Snapshot) ([]byte, error) {
	dir, cleanup, err := repo.tempGit(source)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if err = repo.populateIndex(dir, target); err != nil {
		return nil, err
	}
	return git(dir, "diff", "--cached", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", "--find-renames", "HEAD", "--")
}

func (repo *Repository) ValidateSync(source, target *Snapshot, policy Policy) error {
	if policy.IncludeUncommitted {
		return nil
	}
	files := filesByPath(target)
	for _, name := range FileChanges(source, target) {
		expected := filePointer(files, name)
		current, err := repo.readDiskFile(name, modeOf(expected), false)
		if err != nil {
			return err
		}
		if !equalFile(expected, current) {
			return fmt.Errorf("committed-only update would send %s differently from your working files; commit intended changes first, or export and acknowledge a new --include-uncommitted baseline", name)
		}
	}
	return nil
}

func (repo *Repository) Acknowledge(session *Session, id string) error {
	var pending *Pending
	for index := range session.Pending {
		if session.Pending[index].Target == id {
			pending = &session.Pending[index]
			break
		}
	}
	if pending == nil {
		return fmt.Errorf("snapshot is not a pending update for this session")
	}
	if pending.Kind != "export" && pending.Source != session.Acknowledged {
		return fmt.Errorf("update was generated from a superseded baseline; export a new snapshot")
	}
	snapshot, err := repo.LoadSnapshot(id)
	if err != nil {
		return err
	}
	if snapshot.Project != repo.Config.Project {
		return fmt.Errorf("project mismatch")
	}
	session.Acknowledged = id
	session.Branch = snapshot.Branch
	session.RulesHash = snapshot.RulesHash
	session.Policy = pending.Policy
	session.DivergentWith = nil
	session.LastSync = now()
	session.Pending = []Pending{}
	session.History = append(session.History, Event{ID: id, Kind: "ack", Snapshot: id, At: now()})
	return repo.Save()
}

func (repo *Repository) RecordOutbound(session *Session, snapshot *Snapshot, kind string, policy Policy) error {
	for _, pending := range session.Pending {
		if pending.Target == snapshot.ID && pending.Kind == kind {
			return nil
		}
	}
	session.Policy = policy
	session.Pending = append(session.Pending, Pending{Source: session.Acknowledged, Target: snapshot.ID, Kind: kind, CreatedAt: now(), Policy: policy})
	session.History = append(session.History, Event{ID: snapshot.ID, Kind: kind, Snapshot: snapshot.ID, At: now()})
	return repo.Save()
}
