package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SeltikHD/aibridge/internal/bridge"
	"github.com/spf13/cobra"
)

var errDeclined = errors.New("operation cancelled (use --yes for non-interactive approval)")

type app struct {
	json    bool
	verbose bool
	session string
	color   string
}

func Run(args []string, version, commit, date string) int {
	root := New(version, commit, date)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(root.ErrOrStderr(), "Error:", err)
		if errors.Is(err, errDeclined) {
			return 3
		}
		return 1
	}
	return 0
}

func New(version, commit, date string) *cobra.Command {
	application := &app{}
	root := &cobra.Command{Use: "aibridge", Short: "Local-first Git-based code exchange with conversational AI", Long: "Exchange portable Git snapshots and patches through manual uploads and downloads.\nNo AI APIs, servers, browser automation, commits or pushes.", Version: fmt.Sprintf("%s (commit %s, built %s)", version, commit, date), SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().BoolVar(&application.json, "json", false, "Emit machine-readable JSON")
	root.PersistentFlags().BoolVarP(&application.verbose, "verbose", "v", false, "Print local diagnostic context on stderr")
	root.PersistentFlags().StringVar(&application.session, "session", "", "Synchronization session (defaults to active)")
	root.AddCommand(application.initCommand(), application.exportCommand(false), application.exportCommand(true), application.ackCommand(), application.patchCommand("apply"), application.patchCommand("inspect"), application.sessionCommand(), application.statusCommand(), application.diffCommand(), application.historyCommand(), application.rollbackCommand(), application.doctorCommand())
	return root
}

func (application *app) emit(command *cobra.Command, value any, text string) error {
	if application.json {
		return json.NewEncoder(command.OutOrStdout()).Encode(value)
	}
	_, err := fmt.Fprintln(command.OutOrStdout(), application.style(command, text))
	return err
}

func (application *app) style(command *cobra.Command, text string) string {
	if _, disabled := os.LookupEnv("NO_COLOR"); disabled || application.color == "never" {
		return text
	}
	enabled := application.color == "always"
	if !enabled {
		if file, ok := command.OutOrStdout().(*os.File); ok {
			info, err := file.Stat()
			enabled = err == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("TERM") != "" && os.Getenv("TERM") != "dumb"
		}
	}
	if !enabled {
		return text
	}
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		if strings.Contains(line, "WARNING:") || strings.HasPrefix(line, "ERROR:") {
			lines[index] = "\x1b[1;33m" + line + "\x1b[0m"
		} else if index == 0 && line != "" {
			lines[index] = "\x1b[1;36m" + line + "\x1b[0m"
		}
	}
	return strings.Join(lines, "\n")
}
func confirm(command *cobra.Command, yes bool, message string) error {
	if yes {
		return nil
	}
	input := command.InOrStdin()
	if file, ok := input.(*os.File); ok {
		info, err := file.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return errDeclined
		}
	}
	fmt.Fprintf(command.ErrOrStderr(), "%s [y/N] ", message)
	line, err := bufio.NewReader(input).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(line), "y") || strings.EqualFold(strings.TrimSpace(line), "yes") {
		return nil
	}
	return errDeclined
}
func (application *app) open(command *cobra.Command) (*bridge.Repository, func(), error) {
	repo, err := bridge.Open(".")
	if err != nil {
		return nil, nil, err
	}
	unlock, err := repo.Lock()
	if err != nil {
		return nil, nil, err
	}
	repo, err = bridge.Open(".")
	if err != nil {
		unlock()
		return nil, nil, err
	}
	if application.verbose {
		fmt.Fprintf(command.ErrOrStderr(), "Repository: %s\nLocal state: %s\n", repo.Root, repo.Local)
	}
	application.color = repo.Config.UI.Color
	return repo, unlock, nil
}

func (application *app) initCommand() *cobra.Command {
	return &cobra.Command{Use: "init", Short: "Initialize configuration and Git-local synchronization state", Args: cobra.NoArgs, RunE: func(command *cobra.Command, args []string) error {
		repo, err := bridge.Init(".")
		if err != nil {
			return err
		}
		application.color = repo.Config.UI.Color
		return application.emit(command, map[string]string{"root": repo.Root, "config": filepath.Join(repo.Root, bridge.ConfigName), "state": repo.Local}, "Initialized AIBridge. Edit "+filepath.Join(repo.Root, bridge.ConfigName)+" to configure export rules.\nSynchronization state stays in "+repo.Local)
	}}
}

func (application *app) exportCommand(incremental bool) *cobra.Command {
	name, description := "export", "Export a portable source snapshot; delivery requires explicit acknowledgment"
	if incremental {
		name = "sync"
		description = "Generate an incremental update from the acknowledged AI baseline"
	}
	var output string
	var dirty, untracked, dry, allowSecrets bool
	command := &cobra.Command{Use: name, Short: description, Args: cobra.NoArgs, RunE: func(command *cobra.Command, args []string) error {
		repo, unlock, err := application.open(command)
		if err != nil {
			return err
		}
		defer unlock()
		if err = repo.CheckInterrupted(); err != nil {
			return err
		}
		session, err := repo.Session(application.session)
		if err != nil {
			return err
		}
		policy := repo.Config.Export
		if incremental {
			policy = session.Policy
		}
		if command.Flags().Changed("include-uncommitted") {
			policy.IncludeUncommitted = dirty
		}
		if command.Flags().Changed("include-untracked") {
			policy.IncludeUntracked = untracked
		}
		if policy.IncludeUntracked {
			policy.IncludeUncommitted = true
		}
		var source *bridge.Snapshot
		if incremental {
			if session.Acknowledged == "" {
				return fmt.Errorf("no acknowledged baseline; export, upload and ack first")
			}
			source, err = repo.LoadSnapshot(session.Acknowledged)
			if err != nil {
				return err
			}
			rules, _, err := repo.Rules(policy)
			if err != nil {
				return err
			}
			if rules != source.RulesHash {
				return fmt.Errorf("export policy changed; export and acknowledge a new full snapshot")
			}
		}
		if !dry && !application.json {
			fmt.Fprintln(command.ErrOrStderr(), "Building "+name+" from Git and selected files…")
		}
		snapshot, err := repo.Capture(session, policy, allowSecrets, !dry)
		if err != nil {
			return err
		}
		var changed []string
		if incremental {
			changed = bridge.FileChanges(source, snapshot)
			if err := repo.ValidateSync(source, snapshot, policy); err != nil {
				return err
			}
			if len(changed) == 0 {
				return application.emit(command, map[string]any{"changed_files": []string{}, "snapshot_id": snapshot.ID, "generated": false}, "No exported file changes since acknowledged snapshot.")
			}
		}
		if output == "" {
			output = fmt.Sprintf("aibridge-%s-%s-%s.zip", name, session.Name, time.Now().UTC().Format("20060102T150405.000000000"))
		}
		var archiveSize int64
		if !dry {
			if incremental {
				patch, err := repo.GeneratePatch(source, snapshot)
				if err != nil {
					return err
				}
				archiveSize, err = repo.WriteBundle(source, snapshot, patch, output, policy.MaxArchiveSizeMB<<20)
				if err != nil {
					return err
				}
			} else {
				archiveSize, err = repo.Export(snapshot, output, policy.MaxArchiveSizeMB<<20)
				if err != nil {
					return err
				}
			}
			if err = repo.RecordOutbound(session, snapshot, name, policy); err != nil {
				return fmt.Errorf("archive created but state update failed: %w", err)
			}
		}
		var size int64
		for _, file := range snapshot.Files {
			size += file.Size
		}
		result := map[string]any{"snapshot": snapshot, "output": output, "dry_run": dry, "file_count": len(snapshot.Files), "uncompressed_bytes": size, "archive_bytes": archiveSize, "approximate_text_tokens": (size + 3) / 4, "changed_files": changed, "generated": !dry}
		text := fmt.Sprintf("%s: %s\nFiles: %d | uncompressed: %d bytes | archive: %d bytes\nBranch: %s | base commit: %s\nSnapshot: %s\nApproximate text tokens (bytes/4, not a tokenizer): %d\n", name, output, len(snapshot.Files), size, archiveSize, snapshot.Branch, snapshot.BaseCommit, snapshot.ID, (size+3)/4)
		if dry {
			for _, file := range snapshot.Files {
				text += "  include " + file.Path + "\n"
			}
		}
		for _, excluded := range snapshot.Exclusions {
			text += "  excluded " + excluded.Path + ": " + excluded.Reason + "\n"
		}
		if !dry {
			text += "Upload this ZIP manually. After the AI applies it successfully, run:\n  aibridge ack " + snapshot.ID + " --session " + session.Name
		} else {
			text += "Dry run: no archive or synchronization state written."
		}
		return application.emit(command, result, text)
	}}
	command.Flags().StringVarP(&output, "output", "o", "", "Archive output path (never overwritten)")
	command.Flags().BoolVar(&dirty, "include-uncommitted", false, "Export staged and unstaged working files")
	command.Flags().BoolVar(&untracked, "include-untracked", false, "Include non-ignored untracked files (implies dirty export)")
	command.Flags().BoolVar(&dry, "dry-run", false, "List selected files without storing a snapshot or archive")
	command.Flags().BoolVar(&allowSecrets, "allow-secrets", false, "Explicitly bypass heuristic secret blocking; review carefully")
	return command
}

func (application *app) ackCommand() *cobra.Command {
	return &cobra.Command{Use: "ack SNAPSHOT_ID", Short: "Acknowledge a pending snapshot ONLY after the AI has applied it", Args: cobra.ExactArgs(1), RunE: func(command *cobra.Command, args []string) error {
		repo, unlock, err := application.open(command)
		if err != nil {
			return err
		}
		defer unlock()
		if err = repo.CheckInterrupted(); err != nil {
			return err
		}
		session, err := repo.Session(application.session)
		if err != nil {
			return err
		}
		if err = repo.Acknowledge(session, args[0]); err != nil {
			return err
		}
		return application.emit(command, session, "Acknowledged AI snapshot "+session.Acknowledged)
	}}
}

func (application *app) patchCommand(name string) *cobra.Command {
	var check, dry, yes, threeWay, stage bool
	command := &cobra.Command{Use: name + " PATCH_OR_BUNDLE", Short: "Validate and review an untrusted Git patch or AIBridge ZIP", Args: cobra.ExactArgs(1), RunE: func(command *cobra.Command, args []string) error {
		repo, unlock, err := application.open(command)
		if err != nil {
			return err
		}
		defer unlock()
		input, err := bridge.ReadPatch(args[0], repo.Config.Export.MaxArchiveSizeMB<<20)
		if err != nil {
			return err
		}
		sessionName := application.session
		if sessionName == "" && input.Metadata != nil {
			sessionName = input.Metadata.Session
		}
		session, err := repo.Session(sessionName)
		if err != nil {
			return err
		}
		review, err := repo.ReviewPatch(session, input, threeWay)
		if err != nil {
			return err
		}
		text := "RAW PATCH: no synchronization metadata or sender authentication.\n"
		if review.VerifiedBundle {
			text = "BUNDLE: checksum and baseline verified; sender is NOT authenticated.\n"
		}
		text += review.Statistics + "\n"
		for _, change := range review.Changes {
			text += fmt.Sprintf("  %s %s", change.Kind, change.Path)
			if len(change.Warnings) > 0 {
				text += " — WARNING: " + strings.Join(change.Warnings, ", ")
			}
			text += "\n"
		}
		if len(review.DivergentSessions) > 0 {
			text += "WARNING: overlapping divergent sessions: " + strings.Join(review.DivergentSessions, ", ") + "\n"
		}
		if name == "inspect" || check || dry {
			return application.emit(command, review, text+"Validated without modifying repository files or advancing the session.")
		}
		if application.json {
			if !yes {
				return errDeclined
			}
		} else {
			fmt.Fprint(command.OutOrStdout(), application.style(command, text))
		}
		if err = confirm(command, yes, "Apply these changes (no commit or push)?"); err != nil {
			return err
		}
		operation, err := repo.Apply(session, review, stage)
		if err != nil {
			return err
		}
		return application.emit(command, map[string]any{"operation": operation, "review": review}, "Applied operation "+operation.ID+". Changes are "+map[bool]string{true: "staged", false: "unstaged"}[stage]+"; nothing committed.\nAI baseline: "+session.Acknowledged+"\nRecovery: aibridge rollback --id "+operation.ID)
	}}
	command.Flags().BoolVar(&check, "check", false, "Validate only")
	command.Flags().BoolVar(&dry, "dry-run", false, "Review without applying")
	command.Flags().BoolVarP(&yes, "yes", "y", false, "Explicitly approve application without prompting")
	command.Flags().BoolVar(&threeWay, "3way", false, "Merge against baseline blobs in isolation; conflicts leave local files untouched")
	command.Flags().BoolVar(&stage, "stage", false, "Also update affected Git index entries")
	return command
}

func (application *app) sessionCommand() *cobra.Command {
	parent := &cobra.Command{Use: "session", Short: "Manage independent AI conversations without changing Git branches"}
	for _, action := range []string{"create", "list", "use", "show", "delete"} {
		var yes bool
		command := &cobra.Command{Use: action, Args: cobra.NoArgs, RunE: func(command *cobra.Command, args []string) error {
			repo, unlock, err := application.open(command)
			if err != nil {
				return err
			}
			defer unlock()
			switch action {
			case "create":
				if err = repo.CreateSession(args[0]); err != nil {
					return err
				}
				if err = repo.Save(); err != nil {
					return err
				}
				return application.emit(command, repo.State.Sessions[args[0]], "Created session "+args[0]+". Switch with: aibridge session use "+args[0])
			case "use":
				if _, err = repo.Session(args[0]); err != nil {
					return err
				}
				repo.State.Active = args[0]
				if err = repo.Save(); err != nil {
					return err
				}
				return application.emit(command, map[string]string{"active_session": args[0]}, "Active session: "+args[0])
			case "delete":
				if err = repo.CheckInterrupted(); err != nil {
					return err
				}
				if _, err = repo.Session(args[0]); err != nil {
					return err
				}
				if args[0] == repo.State.Active {
					return fmt.Errorf("switch to another session before deleting the active session")
				}
				if err = confirm(command, yes, "Delete only synchronization history for "+args[0]+"?"); err != nil {
					return err
				}
				delete(repo.State.Sessions, args[0])
				if err = repo.Save(); err != nil {
					return err
				}
				return application.emit(command, map[string]string{"deleted": args[0]}, "Deleted session metadata; repository files, commits and branches are untouched.")
			case "show":
				session, err := repo.Session(application.session)
				if err != nil {
					return err
				}
				data, _ := json.MarshalIndent(session, "", "  ")
				return application.emit(command, session, string(data))
			default:
				names := []string{}
				for name := range repo.State.Sessions {
					names = append(names, name)
				}
				sort.Strings(names)
				sessions := []*bridge.Session{}
				var text strings.Builder
				for _, name := range names {
					session := repo.State.Sessions[name]
					sessions = append(sessions, session)
					marker := " "
					if name == repo.State.Active {
						marker = "*"
					}
					fmt.Fprintf(&text, "%s %s  branch=%s  ack=%s  pending=%d\n", marker, name, session.Branch, session.Acknowledged, len(session.Pending))
				}
				return application.emit(command, sessions, strings.TrimSpace(text.String()))
			}
		}}
		if action == "create" || action == "use" || action == "delete" {
			command.Use += " NAME"
			command.Args = cobra.ExactArgs(1)
		}
		if action == "delete" {
			command.Flags().BoolVarP(&yes, "yes", "y", false, "Confirm metadata deletion")
		}
		parent.AddCommand(command)
	}
	return parent
}

func (application *app) statusCommand() *cobra.Command {
	return &cobra.Command{Use: "status", Short: "Show local changes, acknowledgments, pending updates and divergence", Args: cobra.NoArgs, RunE: func(command *cobra.Command, args []string) error {
		repo, unlock, err := application.open(command)
		if err != nil {
			return err
		}
		defer unlock()
		session, err := repo.Session(application.session)
		if err != nil {
			return err
		}
		head, branch, err := repo.Head()
		if err != nil {
			return err
		}
		policy := session.Policy
		policy.IncludeUncommitted = true
		snapshot, err := repo.Capture(session, policy, true, false)
		if err != nil {
			return err
		}
		changed := []string{}
		state := "uninitialized"
		rulesChanged := false
		if session.Acknowledged != "" {
			baseline, err := repo.LoadSnapshot(session.Acknowledged)
			if err != nil {
				return err
			}
			changed = bridge.FileChanges(baseline, snapshot)
			rules, _, err := repo.Rules(session.Policy)
			if err != nil {
				return err
			}
			rulesChanged = rules != baseline.RulesHash
			state = "synchronized"
			if len(changed) > 0 {
				state = "local_changes"
			}
			if branch != session.Branch || rulesChanged || len(changed) > 0 && len(session.DivergentWith) > 0 {
				state = "divergent"
			}
		}
		if len(session.Pending) > 0 && state == "synchronized" {
			state = "pending_outbound"
		}
		working := bridge.WorkingStatus(repo.Root)
		return application.emit(command, map[string]any{"session": session, "branch": branch, "head": head, "working_tree": working, "changed_files": changed, "status": state, "export_rules_changed": rulesChanged, "pending_inbound": "not observable until a patch is supplied"}, fmt.Sprintf("Session: %s | branch: %s | HEAD: %s\nStatus: %s | pending outbound: %d | changed exported files: %d\nAcknowledged AI snapshot: %s\nWorking tree:\n%s\nChanged paths: %s\nInbound artifacts cannot be observed until supplied to inspect/apply.", session.Name, branch, head, state, len(session.Pending), len(changed), session.Acknowledged, working, strings.Join(changed, ", ")))
	}}
}

func (application *app) diffCommand() *cobra.Command {
	return &cobra.Command{Use: "diff", Short: "Show differences from the acknowledged AI snapshot under the session policy", Args: cobra.NoArgs, RunE: func(command *cobra.Command, args []string) error {
		repo, unlock, err := application.open(command)
		if err != nil {
			return err
		}
		defer unlock()
		session, err := repo.Session(application.session)
		if err != nil {
			return err
		}
		source, err := repo.LoadSnapshot(session.Acknowledged)
		if err != nil {
			return err
		}
		target, err := repo.Capture(session, session.Policy, true, true)
		if err != nil {
			return err
		}
		if err := repo.ValidateSync(source, target, session.Policy); err != nil {
			return err
		}
		patch, err := repo.GeneratePatch(source, target)
		if err != nil {
			return err
		}
		return application.emit(command, map[string]any{"source_snapshot": source.ID, "target_snapshot": target.ID, "patch": string(patch)}, string(patch))
	}}
}

func (application *app) historyCommand() *cobra.Command {
	return &cobra.Command{Use: "history", Short: "Show generated, acknowledged, applied and rolled-back operations", Args: cobra.NoArgs, RunE: func(command *cobra.Command, args []string) error {
		repo, unlock, err := application.open(command)
		if err != nil {
			return err
		}
		defer unlock()
		session, err := repo.Session(application.session)
		if err != nil {
			return err
		}
		var text strings.Builder
		for _, event := range session.History {
			fmt.Fprintf(&text, "%s  %-10s %s %s\n", event.At, event.Kind, event.ID, event.Detail)
		}
		return application.emit(command, session.History, text.String())
	}}
}

func (application *app) rollbackCommand() *cobra.Command {
	var id string
	var yes bool
	command := &cobra.Command{Use: "rollback", Short: "Restore only affected files after compatibility checks (never reset the repository)", Args: cobra.NoArgs, RunE: func(command *cobra.Command, args []string) error {
		repo, unlock, err := application.open(command)
		if err != nil {
			return err
		}
		defer unlock()
		operation, err := repo.RollbackCandidate(id)
		if err != nil {
			return err
		}
		if err = confirm(command, yes, "Restore files affected by operation "+operation.ID+"?"); err != nil {
			return err
		}
		if err = repo.Rollback(operation); err != nil {
			return err
		}
		return application.emit(command, operation, "Rolled back "+operation.ID+"; unrelated files and index entries preserved.\nAI acknowledgment is unchanged: use status and sync, or a full export, to tell the AI about local recovery.")
	}}
	command.Flags().StringVar(&id, "id", "", "Operation ID (defaults to latest eligible operation)")
	command.Flags().BoolVarP(&yes, "yes", "y", false, "Confirm restoration without prompting")
	return command
}

func (application *app) doctorCommand() *cobra.Command {
	return &cobra.Command{Use: "doctor", Short: "Diagnose configuration, content integrity, locks and interrupted operations", Args: cobra.NoArgs, RunE: func(command *cobra.Command, args []string) error {
		report := bridge.Doctor(".")
		if err := application.emit(command, report, strings.Join(report.Messages, "\n")); err != nil {
			return err
		}
		if !report.Healthy {
			return fmt.Errorf("doctor found problems; see diagnostics")
		}
		return nil
	}}
}
