package bridge

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func gitInput(dir string, input []byte, args ...string) ([]byte, error) {
	options := []string{"--literal-pathspecs", "-c", "core.hooksPath=" + filepath.Join(os.TempDir(), "aibridge-disabled-hooks"), "-c", "core.fsmonitor=false", "-c", "core.autocrlf=false", "-c", "core.quotePath=false", "-c", "core.protectHFS=true", "-c", "core.protectNTFS=true"}
	if len(args) > 0 && args[0] == "status" {
		keys, err := git(dir, "config", "--null", "--name-only", "--get-regexp", `^filter\.`)
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				return nil, err
			}
		}
		filters := map[string]bool{}
		for _, key := range bytes.Split(keys, []byte{0}) {
			name := string(key)
			separator := strings.LastIndex(name, ".")
			if separator > len("filter.") {
				filters[name[:separator]] = true
			}
		}
		for name := range filters {
			for _, setting := range []string{"clean=", "smudge=", "process=", "required=false"} {
				options = append(options, "-c", name+"."+setting)
			}
		}
	}
	command := exec.Command("git", append(options, args...)...)
	command.Dir = dir
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "GIT_") {
			command.Env = append(command.Env, variable)
		}
	}
	command.Env = append(command.Env, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "LC_ALL=C")
	command.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(stderr.String()), err)
	}
	return output, nil
}

func git(dir string, args ...string) ([]byte, error) { return gitInput(dir, nil, args...) }
func gitText(dir string, args ...string) (string, error) {
	data, err := git(dir, args...)
	return strings.TrimSpace(string(data)), err
}

type Repository struct {
	Root   string
	Local  string
	Config Config
	State  State
}

func Locate(dir string) (*Repository, error) {
	root, err := gitText(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("run inside a non-bare Git repository: %w", err)
	}
	local, err := gitText(root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	return &Repository{Root: root, Local: filepath.Join(local, "aibridge")}, nil
}

func Open(dir string) (*Repository, error) {
	repo, err := Locate(dir)
	if err != nil {
		return nil, err
	}
	configPath, pathErr := safeDiskPath(repo.Root, ConfigName)
	if pathErr != nil {
		return nil, pathErr
	}
	if err = readJSON(configPath, &repo.Config); err != nil {
		return nil, fmt.Errorf("read configuration (run aibridge init): %w", err)
	}
	if err = repo.ValidateConfig(); err != nil {
		return nil, err
	}
	if err = readJSON(filepath.Join(repo.Local, "state.json"), &repo.State); err != nil {
		return nil, fmt.Errorf("read synchronization state (run doctor): %w", err)
	}
	if repo.State.SchemaVersion != Schema || repo.State.Sessions == nil {
		return nil, fmt.Errorf("unsupported or corrupt state schema")
	}
	for name, session := range repo.State.Sessions {
		if session == nil || session.Name != name || !validSession(name) {
			return nil, fmt.Errorf("corrupt session %q", name)
		}
		if session.Acknowledged != "" && !validID(session.Acknowledged) {
			return nil, fmt.Errorf("corrupt acknowledged snapshot in %s", name)
		}
		if err := validatePolicy(session.Policy); err != nil {
			return nil, fmt.Errorf("corrupt policy in session %s: %w", name, err)
		}
		for _, pending := range session.Pending {
			if !validID(pending.Target) || pending.Source != "" && !validID(pending.Source) || pending.Kind != "export" && pending.Kind != "sync" {
				return nil, fmt.Errorf("corrupt pending update in %s", name)
			}
			if err := validatePolicy(pending.Policy); err != nil {
				return nil, err
			}
		}
	}
	return repo, nil
}

func (repo *Repository) ValidateConfig() error {
	if repo.Config.SchemaVersion != Schema {
		return fmt.Errorf("unsupported configuration schema")
	}
	if repo.Config.Project == "" || len(repo.Config.Project) > 256 {
		return fmt.Errorf("invalid project name")
	}
	if err := validatePolicy(repo.Config.Export); err != nil {
		return err
	}
	if repo.Config.UI.Color != "auto" && repo.Config.UI.Color != "never" && repo.Config.UI.Color != "always" {
		return fmt.Errorf("ui.color must be auto, never or always")
	}
	return nil
}

func validatePolicy(policy Policy) error {
	if policy.MaxFileSizeMB < 1 || policy.MaxFileSizeMB > 1024 || policy.MaxArchiveSizeMB < 1 || policy.MaxArchiveSizeMB > 4096 {
		return fmt.Errorf("size limits must be 1..1024 MiB per file and 1..4096 MiB total")
	}
	if policy.IncludeUntracked && !policy.IncludeUncommitted {
		return fmt.Errorf("include_untracked requires include_uncommitted")
	}
	return nil
}

func (repo *Repository) Lock() (func(), error) {
	if err := os.MkdirAll(repo.Local, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(repo.Local, "lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("repository is locked; if no AIBridge process is running, use doctor and remove %s: %w", path, err)
	}
	fmt.Fprintf(file, "pid=%d started=%s\n", os.Getpid(), now())
	file.Close()
	return func() { _ = os.Remove(path) }, nil
}
func (repo *Repository) Save() error {
	return atomicJSON(filepath.Join(repo.Local, "state.json"), repo.State)
}
func (repo *Repository) Head() (string, string, error) {
	head, err := gitText(repo.Root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("repository needs an initial commit: %w", err)
	}
	branch, err := gitText(repo.Root, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil {
		branch = "(detached)"
	}
	return head, branch, nil
}
func validSession(name string) bool {
	if len(name) == 0 || len(name) > 80 {
		return false
	}
	for _, char := range name {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-' || char == '_') {
			return false
		}
	}
	return true
}
func (repo *Repository) Session(name string) (*Session, error) {
	if name == "" {
		name = repo.State.Active
	}
	session, ok := repo.State.Sessions[name]
	if !ok {
		return nil, fmt.Errorf("unknown session %q; use session create NAME", name)
	}
	return session, nil
}
func (repo *Repository) CreateSession(name string) error {
	if !validSession(name) {
		return fmt.Errorf("session name must contain 1..80 letters, digits, hyphens or underscores")
	}
	if _, ok := repo.State.Sessions[name]; ok {
		return fmt.Errorf("session %q already exists", name)
	}
	_, branch, err := repo.Head()
	if err != nil {
		return err
	}
	repo.State.Sessions[name] = &Session{Name: name, Branch: branch, Policy: repo.Config.Export, Pending: []Pending{}, History: []Event{}}
	return nil
}

func Init(dir string) (*Repository, error) {
	repo, err := Locate(dir)
	if err != nil {
		return nil, err
	}
	if _, _, err = repo.Head(); err != nil {
		return nil, err
	}
	unlock, err := repo.Lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if _, err = os.Stat(filepath.Join(repo.Local, "state.json")); err == nil {
		return nil, fmt.Errorf("already initialized")
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	configPath, err := safeDiskPath(repo.Root, ConfigName)
	if err != nil {
		return nil, err
	}
	if _, err = os.Lstat(configPath); os.IsNotExist(err) {
		repo.Config = DefaultConfig(filepath.Base(repo.Root))
		if err = atomicJSON(configPath, repo.Config); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if err = readJSON(configPath, &repo.Config); err != nil {
		return nil, err
	}
	if err = repo.ValidateConfig(); err != nil {
		return nil, err
	}
	repo.State = State{SchemaVersion: Schema, Active: "default", Sessions: map[string]*Session{}}
	if err = repo.CreateSession("default"); err != nil {
		return nil, err
	}
	return repo, repo.Save()
}
