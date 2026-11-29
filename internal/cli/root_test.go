package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SeltikHD/aibridge/internal/bridge"
)

func commandGit(test *testing.T, dir string, args ...string) []byte {
	test.Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	output, err := command.CombinedOutput()
	if err != nil {
		test.Fatalf("git %v: %v %s", args, err, output)
	}
	return output
}
func run(test *testing.T, args ...string) (string, error) {
	test.Helper()
	command := New("test", "123", "today")
	var output, diagnostics bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&diagnostics)
	command.SetIn(strings.NewReader("no\n"))
	command.SetArgs(args)
	err := command.Execute()
	return output.String(), err
}
func setup(test *testing.T) string {
	test.Helper()
	root := test.TempDir()
	commandGit(test, root, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("baseline\n"), 0644); err != nil {
		test.Fatal(err)
	}
	commandGit(test, root, "add", "-A")
	commandGit(test, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "initial")
	previous, err := os.Getwd()
	if err != nil {
		test.Fatal(err)
	}
	if err = os.Chdir(root); err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { _ = os.Chdir(previous) })
	if _, err = run(test, "init", "--json"); err != nil {
		test.Fatal(err)
	}
	return root
}
func decode(test *testing.T, text string) map[string]any {
	test.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		test.Fatal(text, err)
	}
	return value
}

func TestCLICommandsAndWorkflow(test *testing.T) {
	root := setup(test)
	for _, args := range [][]string{{"--help"}, {"--version"}, {"completion", "bash"}, {"completion", "zsh"}, {"completion", "fish"}, {"completion", "powershell"}, {"session", "list", "--json"}, {"session", "show", "--json"}, {"history", "--json"}, {"status", "--json"}, {"doctor", "--json"}} {
		if output, err := run(test, args...); err != nil || output == "" {
			test.Fatal(args, output, err)
		}
	}
	before, err := os.ReadFile(filepath.Join(root, ".git", "aibridge", "state.json"))
	if err != nil {
		test.Fatal(err)
	}
	dry, err := run(test, "export", "--dry-run", "--json")
	if err != nil {
		test.Fatal(err)
	}
	if decode(test, dry)["generated"] != false {
		test.Fatal(dry)
	}
	after, _ := os.ReadFile(filepath.Join(root, ".git", "aibridge", "state.json"))
	if !bytes.Equal(before, after) {
		test.Fatal("dry run mutated state")
	}
	output := filepath.Join(test.TempDir(), "context.zip")
	export, err := run(test, "export", "--output", output, "--json")
	if err != nil {
		test.Fatal(err)
	}
	snapshot := decode(test, export)["snapshot"].(map[string]any)["snapshot_id"].(string)
	status, err := run(test, "status", "--json")
	if err != nil {
		test.Fatal(err)
	}
	session := decode(test, status)["session"].(map[string]any)
	if session["acknowledged_snapshot"] != nil {
		test.Fatal("auto acknowledged")
	}
	if _, err = run(test, "ack", snapshot); err != nil {
		test.Fatal(err)
	}
	ai := test.TempDir()
	commandGit(test, ai, "init", "-q")
	if err = os.WriteFile(filepath.Join(ai, "file.txt"), []byte("baseline\n"), 0644); err != nil {
		test.Fatal(err)
	}
	commandGit(test, ai, "add", "-A")
	commandGit(test, ai, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "baseline")
	if err = os.WriteFile(filepath.Join(ai, "file.txt"), []byte("AI feature\n"), 0644); err != nil {
		test.Fatal(err)
	}
	patch := commandGit(test, ai, "diff", "--binary", "--full-index")
	patchPath := filepath.Join(test.TempDir(), "changes.patch")
	if err = os.WriteFile(patchPath, patch, 0600); err != nil {
		test.Fatal(err)
	}
	for _, args := range [][]string{{"inspect", patchPath, "--json"}, {"apply", patchPath, "--check", "--json"}, {"apply", patchPath, "--dry-run", "--json"}} {
		result, err := run(test, args...)
		if err != nil {
			test.Fatal(args, err)
		}
		if !decode(test, result)["baseline_compatible"].(bool) {
			test.Fatal(result)
		}
	}
	if _, err = run(test, "apply", patchPath, "--json"); err == nil {
		test.Fatal("noninteractive write lacked approval")
	}
	applied, err := run(test, "apply", patchPath, "--yes", "--json")
	if err != nil {
		test.Fatal(err)
	}
	operation := decode(test, applied)["operation"].(map[string]any)["id"].(string)
	if _, err = run(test, "rollback", "--id", operation, "--yes", "--json"); err != nil {
		test.Fatal(err)
	}
	if _, err = run(test, "session", "create", "other"); err != nil {
		test.Fatal(err)
	}
	if _, err = run(test, "session", "use", "other"); err != nil {
		test.Fatal(err)
	}
	if _, err = run(test, "session", "delete", "other", "--yes"); err == nil {
		test.Fatal("active session deleted")
	}
	if _, err = run(test, "session", "use", "default"); err != nil {
		test.Fatal(err)
	}
	if _, err = run(test, "session", "delete", "other", "--yes"); err != nil {
		test.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "file.txt"), []byte("local commit\n"), 0644); err != nil {
		test.Fatal(err)
	}
	commandGit(test, root, "add", "file.txt")
	commandGit(test, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "local change")
	if _, err = run(test, "diff", "--json"); err != nil {
		test.Fatal(err)
	}
	synced, err := run(test, "sync", "--output", filepath.Join(test.TempDir(), "update.zip"), "--json")
	if err != nil {
		test.Fatal(err)
	}
	target := decode(test, synced)["snapshot"].(map[string]any)["snapshot_id"].(string)
	if _, err = run(test, "ack", target); err != nil {
		test.Fatal(err)
	}
	result, err := run(test, "sync", "--json")
	if err != nil {
		test.Fatal(err)
	}
	if decode(test, result)["generated"] != false {
		test.Fatal("sync not idempotent")
	}
	opened, err := bridge.Open(root)
	if err != nil {
		test.Fatal(err)
	}
	if len(opened.State.Sessions) != 1 {
		test.Fatal("session management failed")
	}
}

func TestInvalidConfigurationAndUsage(test *testing.T) {
	root := setup(test)
	if _, err := run(test, "ack"); err == nil {
		test.Fatal("missing args accepted")
	}
	if _, err := run(test, "sync"); err == nil {
		test.Fatal("missing baseline accepted")
	}
	if err := os.WriteFile(filepath.Join(root, bridge.ConfigName), []byte(`{"schema_version":1,"project":"x","export":{"max_file_size_mb":0,"max_archive_size_mb":100}}`), 0600); err != nil {
		test.Fatal(err)
	}
	if _, err := run(test, "status"); err == nil {
		test.Fatal("invalid config accepted")
	}
	output, err := run(test, "doctor", "--json")
	if err == nil || decode(test, output)["healthy"] != false {
		test.Fatal(output, err)
	}
}

func TestConfirmationAndUnknownFlags(test *testing.T) {
	command := New("test", "", "")
	command.SetIn(strings.NewReader("yes\n"))
	command.SetErr(&bytes.Buffer{})
	if err := confirm(command, false, "Approve?"); err != nil {
		test.Fatal(err)
	}
	command.SetIn(strings.NewReader("no\n"))
	if err := confirm(command, false, "Approve?"); err != errDeclined {
		test.Fatal(err)
	}
	if _, err := run(test, "--not-a-real-flag"); err == nil {
		test.Fatal("unknown flag accepted")
	}
}

func TestBranchDivergenceStatus(test *testing.T) {
	root := setup(test)
	export, err := run(test, "export", "--output", filepath.Join(test.TempDir(), "baseline.zip"), "--json")
	if err != nil {
		test.Fatal(err)
	}
	snapshot := decode(test, export)["snapshot"].(map[string]any)["snapshot_id"].(string)
	if _, err = run(test, "ack", snapshot); err != nil {
		test.Fatal(err)
	}
	commandGit(test, root, "checkout", "-qb", "different-history")
	if err = os.WriteFile(filepath.Join(root, "file.txt"), []byte("branch change\n"), 0644); err != nil {
		test.Fatal(err)
	}
	commandGit(test, root, "add", "file.txt")
	commandGit(test, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "divergent history")
	output, err := run(test, "status", "--json")
	if err != nil {
		test.Fatal(err)
	}
	if decode(test, output)["status"] != "divergent" {
		test.Fatal(output)
	}
}

func TestColorAndJSONPolicy(test *testing.T) {
	previous, wasSet := os.LookupEnv("NO_COLOR")
	if err := os.Unsetenv("NO_COLOR"); err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() {
		if wasSet {
			_ = os.Setenv("NO_COLOR", previous)
		} else {
			_ = os.Unsetenv("NO_COLOR")
		}
	})
	command := New("test", "", "")
	var output bytes.Buffer
	command.SetOut(&output)
	application := &app{color: "always"}
	if err := application.emit(command, map[string]bool{"ok": true}, "Header\nWARNING: review this"); err != nil {
		test.Fatal(err)
	}
	if !strings.Contains(output.String(), "\x1b[") {
		test.Fatal("forced styling absent")
	}
	output.Reset()
	application.json = true
	if err := application.emit(command, map[string]bool{"ok": true}, "Header"); err != nil {
		test.Fatal(err)
	}
	if strings.Contains(output.String(), "\x1b[") {
		test.Fatal("JSON styled")
	}
	application.json = false
	test.Setenv("NO_COLOR", "1")
	if application.style(command, "Header") != "Header" {
		test.Fatal("NO_COLOR ignored")
	}
	application.color = "never"
	if application.style(command, "Header") != "Header" {
		test.Fatal("color never ignored")
	}
}
