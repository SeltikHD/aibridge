package bridge

import (
	"fmt"
	"os"
	"path/filepath"
)

type Diagnosis struct {
	Healthy  bool     `json:"healthy"`
	Messages []string `json:"messages"`
}

func Doctor(dir string) Diagnosis {
	report := Diagnosis{Healthy: true, Messages: []string{}}
	problem := func(message string) {
		report.Healthy = false
		report.Messages = append(report.Messages, "ERROR: "+message)
	}
	version, err := gitText(dir, "--version")
	if err != nil {
		problem("Git unavailable: " + err.Error())
		return report
	}
	report.Messages = append(report.Messages, version)
	var major, minor int
	if _, err := fmt.Sscanf(version, "git version %d.%d", &major, &minor); err != nil || major < 2 || major == 2 && minor < 30 {
		problem("Git 2.30 or later is required")
	}
	located, err := Locate(dir)
	if err != nil {
		problem(err.Error())
		return report
	}
	if data, err := os.ReadFile(filepath.Join(located.Local, "lock")); err == nil {
		problem("lock present: " + string(data) + "Remove the lock ONLY after verifying no AIBridge process is running: " + filepath.Join(located.Local, "lock"))
	}
	repo, err := Open(dir)
	if err != nil {
		problem(err.Error())
		return report
	}
	if _, ok := repo.State.Sessions[repo.State.Active]; !ok {
		problem("active session does not exist")
	}
	entries, err := os.ReadDir(filepath.Join(repo.Local, "snapshots"))
	if err != nil && !os.IsNotExist(err) {
		problem(err.Error())
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		id := entry.Name()
		if filepath.Ext(id) != ".json" {
			continue
		}
		snapshot, err := repo.LoadSnapshot(id[:len(id)-5])
		if err != nil {
			problem(err.Error())
			continue
		}
		for _, file := range snapshot.Files {
			if _, err := repo.Blob(file); err != nil {
				problem(err.Error())
			}
		}
	}
	for name, session := range repo.State.Sessions {
		for _, id := range append([]string{session.Acknowledged}, pendingIDs(session.Pending)...) {
			if id != "" {
				if _, err := repo.LoadSnapshot(id); err != nil {
					problem(fmt.Sprintf("session %s missing snapshot: %s", name, id))
				}
			}
		}
		_, branch, err := repo.Head()
		if err != nil {
			problem(err.Error())
			continue
		}
		if branch != session.Branch {
			report.Messages = append(report.Messages, fmt.Sprintf("WARNING: session %s was created on branch %s; current branch is %s", name, session.Branch, branch))
		}
		if session.Acknowledged != "" {
			snapshot, err := repo.LoadSnapshot(session.Acknowledged)
			if err == nil {
				rules, _, err := repo.Rules(session.Policy)
				if err != nil {
					problem(err.Error())
				} else if rules != snapshot.RulesHash {
					problem("session " + name + " has incompatible export rules; export and ack a fresh full snapshot")
				}
			}
		}
	}
	operations, err := repo.Operations()
	if err != nil {
		problem(err.Error())
	} else {
		for _, operation := range operations {
			if operation.Status != "applied" && operation.Status != "rolled_back" {
				problem("interrupted operation " + operation.ID + " (" + operation.Status + "); use rollback --id " + operation.ID)
			}
			for _, file := range operation.Files {
				for _, version := range []*File{file.Before, file.After} {
					if version != nil {
						if _, err := repo.Blob(*version); err != nil {
							problem("recovery content missing: " + err.Error())
						}
					}
				}
			}
		}
	}
	if report.Healthy {
		report.Messages = append(report.Messages, "OK: configuration, snapshot content, sessions and operation journals verified. No automatic repairs performed.")
	}
	return report
}
func pendingIDs(pending []Pending) []string {
	result := []string{}
	for _, update := range pending {
		result = append(result, update.Target)
	}
	return result
}

func WorkingStatus(root string) string {
	status, err := gitText(root, "status", "--short")
	if err != nil {
		return err.Error()
	}
	if status == "" {
		return "clean"
	}
	return status
}
