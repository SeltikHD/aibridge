package bridge

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

type Change struct {
	Path       string   `json:"path"`
	Kind       string   `json:"kind"`
	BeforeMode string   `json:"before_mode,omitempty"`
	AfterMode  string   `json:"after_mode,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
}
type Rename struct {
	From string `json:"from"`
	To   string `json:"to"`
}
type Review struct {
	VerifiedBundle     bool             `json:"verified_bundle"`
	Metadata           *Bundle          `json:"metadata,omitempty"`
	Source             string           `json:"source_snapshot"`
	Target             string           `json:"target_snapshot"`
	Changes            []Change         `json:"changes"`
	Statistics         string           `json:"statistics"`
	Insertions         int              `json:"insertions"`
	Deletions          int              `json:"deletions"`
	BinaryFiles        int              `json:"binary_files"`
	Renames            []Rename         `json:"renames"`
	BaselineCompatible bool             `json:"baseline_compatible"`
	DivergentSessions  []string         `json:"divergent_sessions,omitempty"`
	SourceSnapshot     *Snapshot        `json:"-"`
	TargetSnapshot     *Snapshot        `json:"-"`
	ActualSnapshot     *Snapshot        `json:"-"`
	ReviewedFiles      map[string]*File `json:"-"`
}

func patchLimits(patch []byte, policy Policy) error {
	if len(patch) == 0 {
		return fmt.Errorf("patch is empty")
	}
	var expanded int64
	for _, line := range bytes.Split(patch, []byte{'\n'}) {
		text := string(line)
		if strings.HasPrefix(text, "literal ") || strings.HasPrefix(text, "delta ") {
			size, err := strconv.ParseInt(strings.SplitN(text, " ", 2)[1], 10, 64)
			if err != nil || size < 0 || size > policy.MaxFileSizeMB<<20 {
				return fmt.Errorf("binary patch expansion exceeds file limit")
			}
			expanded += size
			if expanded > policy.MaxArchiveSizeMB<<20 {
				return fmt.Errorf("binary patch expansion exceeds total limit")
			}
		}
		for _, prefix := range []string{"new file mode ", "old mode ", "new mode ", "deleted file mode "} {
			if strings.HasPrefix(text, prefix) {
				mode := strings.TrimPrefix(text, prefix)
				if mode != "100644" && mode != "100755" {
					return fmt.Errorf("unsupported or unsafe patch mode %s", mode)
				}
			}
		}
	}
	return nil
}

func (repo *Repository) snapshotFromGit(dir string, source *Snapshot) (*Snapshot, error) {
	copySnapshot := *source
	copySnapshot.Files = []File{}
	copySnapshot.Parent = source.ID
	copySnapshot.CreatedAt = now()
	copySnapshot.Dirty = true
	data, err := git(dir, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	_, patterns, err := repo.Rules(repo.Config.Export)
	if err != nil {
		return nil, err
	}
	var total int64
	for _, record := range bytes.Split(data, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		parts := bytes.SplitN(record, []byte{'\t'}, 2)
		meta := strings.Fields(string(parts[0]))
		name := string(parts[1])
		if len(meta) != 3 || meta[2] != "0" {
			return nil, fmt.Errorf("patch has conflicts; no repository files were changed")
		}
		if err := SafePath(name); err != nil {
			return nil, err
		}
		if reserved(name) {
			return nil, fmt.Errorf("patch modifies reserved metadata %s", name)
		}
		for _, pattern := range patterns {
			if matched, _ := match(pattern, name); matched {
				return nil, fmt.Errorf("patch creates excluded file %s", name)
			}
		}
		if meta[0] != "100644" && meta[0] != "100755" {
			return nil, fmt.Errorf("patch creates unsupported file mode %s", meta[0])
		}
		size, err := gitText(dir, "cat-file", "-s", meta[1])
		if err != nil {
			return nil, err
		}
		length, err := strconv.ParseInt(size, 10, 64)
		if err != nil {
			return nil, err
		}
		if length > repo.Config.Export.MaxFileSizeMB<<20 {
			return nil, fmt.Errorf("patched file exceeds limit")
		}
		total += length
		if total > repo.Config.Export.MaxArchiveSizeMB<<20 {
			return nil, fmt.Errorf("patched snapshot exceeds limit")
		}
		content, err := git(dir, "cat-file", "blob", meta[1])
		if err != nil {
			return nil, err
		}
		file := File{Path: name, Mode: meta[0], Size: int64(len(content)), SHA256: digest(content)}
		copySnapshot.Files = append(copySnapshot.Files, file)
		if err := atomicWrite(repo.blobPath(file.SHA256), content, 0600); err != nil {
			return nil, err
		}
	}
	sort.Slice(copySnapshot.Files, func(first, second int) bool { return copySnapshot.Files[first].Path < copySnapshot.Files[second].Path })
	copySnapshot.ID = snapshotID(&copySnapshot)
	if err := ValidateSnapshot(&copySnapshot); err != nil {
		return nil, err
	}
	if err := atomicJSON(filepath.Join(repo.Local, "snapshots", copySnapshot.ID+".json"), &copySnapshot); err != nil {
		return nil, err
	}
	return &copySnapshot, nil
}

func filesByPath(snapshot *Snapshot) map[string]File {
	result := map[string]File{}
	for _, file := range snapshot.Files {
		result[file.Path] = file
	}
	return result
}

func (repo *Repository) diskFile(name string, fallback string) (*File, error) {
	return repo.readDiskFile(name, fallback, true)
}

func (repo *Repository) readDiskFile(name string, fallback string, persist bool) (*File, error) {
	full, err := safeDiskPath(repo.Root, name)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(full)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", name)
	}
	if info.Size() > repo.Config.Export.MaxFileSizeMB<<20 {
		return nil, fmt.Errorf("file exceeds limit: %s", name)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	mode := "100644"
	if runtime.GOOS == "windows" && fallback != "" {
		mode = fallback
	} else if info.Mode()&0111 != 0 {
		mode = "100755"
	}
	file := &File{Path: name, SHA256: digest(data), Size: int64(len(data)), Mode: mode}
	if persist {
		if err := atomicWrite(repo.blobPath(file.SHA256), data, 0600); err != nil {
			return nil, err
		}
	}
	return file, nil
}

func equalFile(first, second *File) bool {
	return first == nil && second == nil || first != nil && second != nil && *first == *second
}
func filePointer(files map[string]File, name string) *File {
	file, ok := files[name]
	if !ok {
		return nil
	}
	return &file
}

func (repo *Repository) ReviewPatch(session *Session, input *PatchInput, threeWay bool) (*Review, error) {
	if session.Acknowledged == "" {
		return nil, fmt.Errorf("no acknowledged baseline; export, upload, then run aibridge ack SNAPSHOT_ID")
	}
	source, err := repo.LoadSnapshot(session.Acknowledged)
	if err != nil {
		return nil, err
	}
	source.Session = session.Name
	rules, _, err := repo.Rules(session.Policy)
	if err != nil {
		return nil, err
	}
	if rules != source.RulesHash {
		return nil, fmt.Errorf("export rules changed; create and acknowledge a new full export")
	}
	if input.Metadata != nil {
		metadata := input.Metadata
		if metadata.Project != repo.Config.Project || metadata.Session != session.Name || metadata.Source != source.ID {
			return nil, fmt.Errorf("bundle project, session or source baseline mismatch")
		}
	}
	if err = patchLimits(input.Patch, repo.Config.Export); err != nil {
		return nil, err
	}
	dir, cleanup, err := repo.tempGit(source)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if _, err = gitInput(dir, input.Patch, "apply", "--check", "--index", "--binary", "-"); err != nil {
		return nil, fmt.Errorf("patch does not apply to acknowledged baseline: %w", err)
	}
	if _, err = gitInput(dir, input.Patch, "apply", "--index", "--binary", "-"); err != nil {
		return nil, err
	}
	target, err := repo.snapshotFromGit(dir, source)
	if err != nil {
		return nil, err
	}
	if input.Metadata != nil && input.Metadata.Target != "" && input.Metadata.Target != target.ID {
		return nil, fmt.Errorf("expected target snapshot mismatch")
	}
	statistics, err := gitText(dir, "diff", "--cached", "--stat", "--summary", "--no-ext-diff", "--no-textconv", "HEAD", "--")
	if err != nil {
		return nil, err
	}
	review := &Review{VerifiedBundle: input.Metadata != nil, Metadata: input.Metadata, Source: source.ID, Target: target.ID, Statistics: statistics, BaselineCompatible: true, SourceSnapshot: source, TargetSnapshot: target, ActualSnapshot: target, Changes: []Change{}}
	review.ReviewedFiles = map[string]*File{}
	if err := review.gitStatistics(dir); err != nil {
		return nil, err
	}
	before, after := filesByPath(source), filesByPath(target)
	local := *source
	local.Files = append([]File{}, source.Files...)
	localMap := filesByPath(source)
	for _, name := range FileChanges(source, target) {
		previous, next := filePointer(before, name), filePointer(after, name)
		change := Change{Path: name, Kind: "modified"}
		if previous == nil {
			change.Kind = "added"
		} else {
			change.BeforeMode = previous.Mode
		}
		if next == nil {
			change.Kind = "deleted"
			change.Warnings = append(change.Warnings, "deletion")
		} else {
			change.AfterMode = next.Mode
			change.Warnings = append(change.Warnings, SecurityWarnings(name, next.Mode)...)
		}
		if change.BeforeMode != "" && change.AfterMode != "" && change.BeforeMode != change.AfterMode {
			change.Warnings = append(change.Warnings, "permission change")
		}
		current, err := repo.diskFile(name, change.BeforeMode)
		if err != nil {
			return nil, err
		}
		review.ReviewedFiles[name] = current
		if !equalFile(previous, current) {
			review.BaselineCompatible = false
			if !threeWay {
				return nil, fmt.Errorf("local file %s differs from acknowledged baseline; preserve your changes and sync/ack first, or review --3way", name)
			}
		}
		if current == nil {
			delete(localMap, name)
		} else {
			localMap[name] = *current
		}
		review.Changes = append(review.Changes, change)
	}
	if len(review.Changes) == 0 {
		return nil, fmt.Errorf("patch contains no exported file changes")
	}
	if !review.BaselineCompatible && threeWay {
		local.Files = []File{}
		for _, file := range localMap {
			local.Files = append(local.Files, file)
		}
		sort.Slice(local.Files, func(first, second int) bool { return local.Files[first].Path < local.Files[second].Path })
		if err = repo.populateIndex(dir, &local); err != nil {
			return nil, err
		}
		if _, err = git(dir, "checkout-index", "-a", "-f", "-u"); err != nil {
			return nil, err
		}
		for name := range after {
			if _, ok := localMap[name]; !ok {
				_ = os.Remove(filepath.Join(dir, filepath.FromSlash(name)))
			}
		}
		if _, err = gitInput(dir, input.Patch, "apply", "--3way", "--index", "--binary", "-"); err != nil {
			return nil, fmt.Errorf("three-way conflict; local repository untouched. Sync your changes or resolve in a separate worktree, then export a fresh baseline: %w", err)
		}
		review.ActualSnapshot, err = repo.snapshotFromGit(dir, source)
		if err != nil {
			return nil, err
		}
	}
	for name, other := range repo.State.Sessions {
		if name == session.Name || other.Acknowledged == "" {
			continue
		}
		otherSnapshot, err := repo.LoadSnapshot(other.Acknowledged)
		if err != nil {
			return nil, err
		}
		otherFiles := filesByPath(otherSnapshot)
		for _, change := range review.Changes {
			if !equalFile(filePointer(after, change.Path), filePointer(otherFiles, change.Path)) {
				review.DivergentSessions = append(review.DivergentSessions, name)
				break
			}
		}
	}
	sort.Strings(review.DivergentSessions)
	return review, nil
}

func (review *Review) gitStatistics(dir string) error {
	numstat, err := git(dir, "diff", "--cached", "--numstat", "-z", "--find-renames", "--no-ext-diff", "--no-textconv", "HEAD", "--")
	if err != nil {
		return err
	}
	records := bytes.Split(numstat, []byte{0})
	for index := 0; index < len(records); index++ {
		if len(records[index]) == 0 {
			continue
		}
		fields := bytes.SplitN(records[index], []byte{'\t'}, 3)
		if len(fields) != 3 {
			return fmt.Errorf("invalid Git numstat")
		}
		if string(fields[0]) == "-" {
			review.BinaryFiles++
		} else {
			added, err := strconv.Atoi(string(fields[0]))
			if err != nil {
				return err
			}
			removed, err := strconv.Atoi(string(fields[1]))
			if err != nil {
				return err
			}
			review.Insertions += added
			review.Deletions += removed
		}
		if len(fields[2]) == 0 {
			index += 2
		}
	}
	names, err := git(dir, "diff", "--cached", "--name-status", "-z", "--find-renames", "--no-ext-diff", "--no-textconv", "HEAD", "--")
	if err != nil {
		return err
	}
	review.Renames = []Rename{}
	entries := bytes.Split(names, []byte{0})
	for index := 0; index < len(entries); {
		if len(entries[index]) == 0 {
			index++
			continue
		}
		status := string(entries[index])
		index++
		if index >= len(entries) {
			return fmt.Errorf("invalid Git name-status")
		}
		if strings.HasPrefix(status, "R") {
			if index+1 >= len(entries) {
				return fmt.Errorf("invalid Git rename record")
			}
			review.Renames = append(review.Renames, Rename{From: string(entries[index]), To: string(entries[index+1])})
			index += 2
		} else {
			index++
		}
	}
	return nil
}

type IndexEntry struct {
	Mode   string `json:"mode"`
	Object string `json:"object"`
}
type RecoveryFile struct {
	Path        string      `json:"path"`
	Before      *File       `json:"before"`
	After       *File       `json:"after"`
	IndexBefore *IndexEntry `json:"index_before"`
	IndexAfter  *IndexEntry `json:"index_after"`
}
type Operation struct {
	SchemaVersion int            `json:"schema_version"`
	ID            string         `json:"id"`
	Session       string         `json:"session"`
	Status        string         `json:"status"`
	CreatedAt     string         `json:"created_at"`
	Source        string         `json:"source_snapshot"`
	Target        string         `json:"target_snapshot"`
	Staged        bool           `json:"staged"`
	Files         []RecoveryFile `json:"files"`
}

func (repo *Repository) indexEntry(name string) (*IndexEntry, error) {
	data, err := git(repo.Root, "ls-files", "--stage", "-z", "--", name)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	records := bytes.Split(bytes.TrimSuffix(data, []byte{0}), []byte{0})
	if len(records) != 1 {
		return nil, fmt.Errorf("index conflict for %s", name)
	}
	parts := bytes.SplitN(records[0], []byte{'\t'}, 2)
	meta := strings.Fields(string(parts[0]))
	if len(parts) != 2 || string(parts[1]) != name || len(meta) != 3 || meta[2] != "0" {
		return nil, fmt.Errorf("index collision/conflict for %s", name)
	}
	return &IndexEntry{Mode: meta[0], Object: meta[1]}, nil
}
func equalIndex(first, second *IndexEntry) bool {
	return first == nil && second == nil || first != nil && second != nil && *first == *second
}
func (repo *Repository) saveOperation(operation *Operation) error {
	return atomicJSON(filepath.Join(repo.Local, "operations", operation.ID+".json"), operation)
}

func (repo *Repository) install(name string, file *File) error {
	full, err := safeDiskPath(repo.Root, name)
	if err != nil {
		return err
	}
	if file == nil {
		err = os.Remove(full)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	data, err := repo.Blob(*file)
	if err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if file.Mode == "100755" {
		mode = 0755
	}
	return atomicWrite(full, data, mode)
}
func (repo *Repository) setIndex(name string, entry *IndexEntry) error {
	if entry == nil {
		_, err := git(repo.Root, "update-index", "--force-remove", "--", name)
		return err
	}
	_, err := gitInput(repo.Root, []byte(entry.Mode+" "+entry.Object+"\t"+name+"\x00"), "update-index", "-z", "--index-info")
	return err
}

func (repo *Repository) Apply(session *Session, review *Review, stage bool) (*Operation, error) {
	if err := repo.CheckInterrupted(); err != nil {
		return nil, err
	}
	operation := &Operation{SchemaVersion: Schema, ID: digest([]byte(now() + review.Source + review.Target))[:24], Session: session.Name, Status: "prepared", CreatedAt: now(), Source: review.Source, Target: review.Target, Staged: stage, Files: []RecoveryFile{}}
	after := filesByPath(review.ActualSnapshot)
	for _, change := range review.Changes {
		before, err := repo.diskFile(change.Path, change.BeforeMode)
		if err != nil {
			return nil, err
		}
		if !equalFile(before, review.ReviewedFiles[change.Path]) {
			return nil, fmt.Errorf("%s changed after review; inspect again", change.Path)
		}
		index, err := repo.indexEntry(change.Path)
		if err != nil {
			return nil, err
		}
		entry := RecoveryFile{Path: change.Path, Before: before, After: filePointer(after, change.Path), IndexBefore: index, IndexAfter: index}
		if stage {
			if index != nil {
				data, err := git(repo.Root, "cat-file", "blob", index.Object)
				if err != nil {
					return nil, err
				}
				if before == nil || digest(data) != before.SHA256 || index.Mode != before.Mode {
					return nil, fmt.Errorf("staged changes differ in %s; refusing to overwrite the index", change.Path)
				}
			}
			if entry.After == nil {
				entry.IndexAfter = nil
			} else {
				data, err := repo.Blob(*entry.After)
				if err != nil {
					return nil, err
				}
				object, err := gitInput(repo.Root, data, "hash-object", "-w", "--stdin", "--no-filters")
				if err != nil {
					return nil, err
				}
				entry.IndexAfter = &IndexEntry{Mode: entry.After.Mode, Object: strings.TrimSpace(string(object))}
			}
		}
		operation.Files = append(operation.Files, entry)
	}
	if err := repo.saveOperation(operation); err != nil {
		return nil, err
	}
	for _, file := range operation.Files {
		if err := repo.install(file.Path, file.After); err != nil {
			return operation, fmt.Errorf("interrupted operation %s: %w; use rollback --id %s", operation.ID, err, operation.ID)
		}
		if stage {
			if err := repo.setIndex(file.Path, file.IndexAfter); err != nil {
				return operation, fmt.Errorf("interrupted operation %s: %w; use rollback", operation.ID, err)
			}
		}
	}
	for _, file := range operation.Files {
		current, err := repo.diskFile(file.Path, modeOf(file.After))
		if err != nil {
			return operation, err
		}
		if !equalFile(current, file.After) {
			return operation, fmt.Errorf("post-application verification failed; run doctor")
		}
	}
	operation.Status = "files_applied"
	if err := repo.saveOperation(operation); err != nil {
		return operation, err
	}
	session.Acknowledged = review.Target
	session.LastSync = now()
	session.Pending = []Pending{}
	session.RulesHash = review.TargetSnapshot.RulesHash
	session.DivergentWith = nil
	for _, name := range review.DivergentSessions {
		other := repo.State.Sessions[name]
		found := false
		for _, existing := range other.DivergentWith {
			if existing == session.Name {
				found = true
			}
		}
		if !found {
			other.DivergentWith = append(other.DivergentWith, session.Name)
		}
	}
	session.History = append(session.History, Event{ID: operation.ID, Kind: "apply", Snapshot: review.Target, At: now()})
	if err := repo.Save(); err != nil {
		return operation, err
	}
	operation.Status = "applied"
	return operation, repo.saveOperation(operation)
}
func modeOf(file *File) string {
	if file == nil {
		return ""
	}
	return file.Mode
}

func (repo *Repository) Operations() ([]Operation, error) {
	entries, err := os.ReadDir(filepath.Join(repo.Local, "operations"))
	if os.IsNotExist(err) {
		return []Operation{}, nil
	}
	if err != nil {
		return nil, err
	}
	result := []Operation{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		var operation Operation
		if err := readJSON(filepath.Join(repo.Local, "operations", entry.Name()), &operation); err != nil {
			return nil, err
		}
		if operation.SchemaVersion != Schema || !regexp.MustCompile(`^[a-f0-9]{24}$`).MatchString(operation.ID) || entry.Name() != operation.ID+".json" || !validID(operation.Source) || !validID(operation.Target) || !validSession(operation.Session) {
			return nil, fmt.Errorf("corrupt operation journal")
		}
		switch operation.Status {
		case "prepared", "files_applied", "applied", "rolling_back", "rolled_back":
		default:
			return nil, fmt.Errorf("invalid operation status")
		}
		for _, file := range operation.Files {
			if err := SafePath(file.Path); err != nil {
				return nil, err
			}
			for _, version := range []*File{file.Before, file.After} {
				if version != nil && (version.Path != file.Path || !validID(version.SHA256) || version.Size < 0 || version.Size > 1<<30 || version.Mode != "100644" && version.Mode != "100755") {
					return nil, fmt.Errorf("corrupt recovery record")
				}
			}
			for _, entry := range []*IndexEntry{file.IndexBefore, file.IndexAfter} {
				if entry != nil && (!regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`).MatchString(entry.Object) || entry.Mode != "100644" && entry.Mode != "100755") {
					return nil, fmt.Errorf("corrupt recovery index entry")
				}
			}
		}
		result = append(result, operation)
	}
	sort.Slice(result, func(first, second int) bool { return result[first].CreatedAt < result[second].CreatedAt })
	return result, nil
}
func (repo *Repository) CheckInterrupted() error {
	operations, err := repo.Operations()
	if err != nil {
		return err
	}
	for _, operation := range operations {
		if operation.Status != "applied" && operation.Status != "rolled_back" {
			return fmt.Errorf("interrupted operation %s (%s); use doctor and rollback --id %s", operation.ID, operation.Status, operation.ID)
		}
	}
	return nil
}
func (repo *Repository) RollbackCandidate(id string) (*Operation, error) {
	operations, err := repo.Operations()
	if err != nil {
		return nil, err
	}
	for index := len(operations) - 1; index >= 0; index-- {
		operation := &operations[index]
		if id != "" && operation.ID != id || operation.Status == "rolled_back" {
			continue
		}
		if _, err = repo.Session(operation.Session); err != nil {
			return nil, err
		}
		for _, file := range operation.Files {
			current, err := repo.diskFile(file.Path, modeOf(file.After))
			if err != nil {
				return nil, err
			}
			if !equalFile(current, file.After) && (operation.Status == "applied" || !equalFile(current, file.Before)) {
				return nil, fmt.Errorf("subsequent change in %s; refusing unsafe rollback", file.Path)
			}
			if operation.Staged {
				currentIndex, err := repo.indexEntry(file.Path)
				if err != nil {
					return nil, err
				}
				if !equalIndex(currentIndex, file.IndexAfter) && (operation.Status == "applied" || !equalIndex(currentIndex, file.IndexBefore)) {
					return nil, fmt.Errorf("subsequent staged change in %s; refusing rollback", file.Path)
				}
			}
		}
		return operation, nil
	}
	return nil, fmt.Errorf("no rollback operation found")
}
func (repo *Repository) Rollback(operation *Operation) error {
	current, err := repo.RollbackCandidate(operation.ID)
	if err != nil {
		return err
	}
	*operation = *current
	operation.Status = "rolling_back"
	if err := repo.saveOperation(operation); err != nil {
		return err
	}
	for _, file := range operation.Files {
		if err := repo.install(file.Path, file.Before); err != nil {
			return err
		}
		if operation.Staged {
			if file.IndexBefore != nil {
				if file.Before == nil {
					return fmt.Errorf("missing recovery data for staged file %s", file.Path)
				}
				data, err := repo.Blob(*file.Before)
				if err != nil {
					return err
				}
				object, err := gitInput(repo.Root, data, "hash-object", "-w", "--stdin", "--no-filters")
				if err != nil {
					return err
				}
				if strings.TrimSpace(string(object)) != file.IndexBefore.Object {
					return fmt.Errorf("recovery index/content mismatch for %s", file.Path)
				}
			}
			if err := repo.setIndex(file.Path, file.IndexBefore); err != nil {
				return err
			}
		}
	}
	session, _ := repo.Session(operation.Session)
	session.Pending = []Pending{}
	session.History = append(session.History, Event{ID: operation.ID, Kind: "rollback", Snapshot: session.Acknowledged, At: now(), Detail: "local recovery; AI acknowledgment unchanged"})
	if err := repo.Save(); err != nil {
		return err
	}
	operation.Status = "rolled_back"
	return repo.saveOperation(operation)
}
