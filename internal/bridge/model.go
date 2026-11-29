package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const Schema = 1
const ConfigName = ".aibridge.json"
const metadataLimit = 32 << 20

type Policy struct {
	IncludeUncommitted bool     `json:"include_uncommitted"`
	IncludeUntracked   bool     `json:"include_untracked"`
	MaxFileSizeMB      int64    `json:"max_file_size_mb"`
	MaxArchiveSizeMB   int64    `json:"max_archive_size_mb"`
	Exclude            []string `json:"exclude"`
}

type Config struct {
	SchemaVersion int    `json:"schema_version"`
	Project       string `json:"project"`
	Export        Policy `json:"export"`
	Security      struct {
		ScanSecrets bool `json:"scan_secrets"`
	} `json:"security"`
	UI struct {
		Color string `json:"color"`
	} `json:"ui"`
}

func DefaultConfig(project string) Config {
	config := Config{SchemaVersion: Schema, Project: project, Export: Policy{MaxFileSizeMB: 10, MaxArchiveSizeMB: 100, Exclude: []string{"node_modules/**", "target/**", "dist/**", "build/**", ".godot/**", "*.log", "*.tmp"}}}
	config.Security.ScanSecrets = true
	config.UI.Color = "auto"
	return config
}

type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   string `json:"mode"`
}

type Exclusion struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type Snapshot struct {
	SchemaVersion int         `json:"schema_version"`
	Project       string      `json:"project"`
	Session       string      `json:"session"`
	ID            string      `json:"snapshot_id"`
	Parent        string      `json:"parent_snapshot_id,omitempty"`
	Branch        string      `json:"branch"`
	BaseCommit    string      `json:"base_commit"`
	CreatedAt     string      `json:"created_at"`
	Dirty         bool        `json:"dirty"`
	RulesHash     string      `json:"rules_hash"`
	Files         []File      `json:"files"`
	Exclusions    []Exclusion `json:"exclusions,omitempty"`
}

type Pending struct {
	Source    string `json:"source_snapshot,omitempty"`
	Target    string `json:"target_snapshot"`
	Kind      string `json:"kind"`
	CreatedAt string `json:"created_at"`
	Policy    Policy `json:"policy"`
}
type Event struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Snapshot string `json:"snapshot,omitempty"`
	At       string `json:"at"`
	Detail   string `json:"detail,omitempty"`
}
type Session struct {
	Name          string    `json:"name"`
	Acknowledged  string    `json:"acknowledged_snapshot,omitempty"`
	Branch        string    `json:"branch"`
	Policy        Policy    `json:"policy"`
	RulesHash     string    `json:"rules_hash,omitempty"`
	Pending       []Pending `json:"pending"`
	History       []Event   `json:"history"`
	LastSync      string    `json:"last_sync,omitempty"`
	DivergentWith []string  `json:"divergent_with,omitempty"`
}
type State struct {
	SchemaVersion int                 `json:"schema_version"`
	Active        string              `json:"active_session"`
	Sessions      map[string]*Session `json:"sessions"`
}

type Bundle struct {
	SchemaVersion  int       `json:"schema_version"`
	Project        string    `json:"project"`
	Session        string    `json:"session"`
	Source         string    `json:"source_snapshot"`
	Target         string    `json:"target_snapshot,omitempty"`
	PatchSHA256    string    `json:"patch_sha256"`
	CreatedAt      string    `json:"created_at"`
	Summary        string    `json:"summary,omitempty"`
	Tests          []string  `json:"tests,omitempty"`
	TargetManifest *Snapshot `json:"target_manifest,omitempty"`
}

func now() string               { return time.Now().UTC().Format(time.RFC3339Nano) }
func digest(data []byte) string { hash := sha256.Sum256(data); return hex.EncodeToString(hash[:]) }
func hashJSON(value any) string { data, _ := json.Marshal(value); return digest(data) }

func atomicJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if len(data)+1 > metadataLimit {
		return fmt.Errorf("metadata exceeds the 32 MiB safety limit; reduce the export scope or archive old local history")
	}
	return atomicWrite(path, append(data, '\n'), 0600)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err = temp.Chmod(mode); err == nil {
		_, err = temp.Write(data)
	}
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temp.Name(), path)
}

func readJSON(path string, value any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > metadataLimit {
		return fmt.Errorf("JSON metadata must be a regular file within the 32 MiB limit: %s", path)
	}
	decoder := json.NewDecoder(io.LimitReader(file, metadataLimit))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(value); err != nil {
		return fmt.Errorf("invalid JSON %s: %w", path, err)
	}
	var extra any
	if err = decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("trailing data in %s", path)
	}
	return nil
}
