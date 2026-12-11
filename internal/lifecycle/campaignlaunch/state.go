package campaignlaunch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const RoleLaunchContextSchema = "cairn.role-launch-context/1"

type RoleLaunchContext struct {
	Schema             string          `json:"schema"`
	NativeRegistration bool            `json:"native_registration"`
	AttemptID          string          `json:"attempt_id"`
	StartID            string          `json:"start_id"`
	Role               string          `json:"role"`
	Collection         string          `json:"collection"`
	Repo               string          `json:"repo"`
	Socket             string          `json:"socket"`
	TokenFile          string          `json:"token_file"`
	Session            *SessionReceipt `json:"session,omitempty"`
	NativeSessionID    string          `json:"native_session_id,omitempty"`
	SessionInbox       string          `json:"session_inbox,omitempty"`
}

type SessionReceipt struct {
	AgentID     string `json:"agent_id"`
	ExecutionID string `json:"execution_id"`
}

type AttemptRecord struct {
	AttemptID       string    `json:"attempt_id"`
	StartID         string    `json:"start_id"`
	Campaign        string    `json:"campaign,omitempty"`
	Role            string    `json:"role"`
	RoleLabel       string    `json:"role_label,omitempty"`
	LauncherID      string    `json:"launcher_id,omitempty"`
	CandidateID     string    `json:"candidate_id,omitempty"`
	SlotID          string    `json:"slot_id,omitempty"`
	Harness         string    `json:"harness,omitempty"`
	Model           string    `json:"model,omitempty"`
	RouteID         string    `json:"route_id,omitempty"`
	Workspace       string    `json:"workspace"`
	InitialPrompt   string    `json:"initial_prompt,omitempty"`
	NativeSessionID string    `json:"native_session_id,omitempty"`
	AgentID         string    `json:"agent_id,omitempty"`
	ExecutionID     string    `json:"execution_id,omitempty"`
	SessionInbox    string    `json:"session_inbox,omitempty"`
	ContextFile     string    `json:"context_file"`
	Status          string    `json:"status"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func attemptRecordPath(stateDir, attemptID string) string {
	return filepath.Join(stateDir, "attempts", attemptID+".json")
}

func roleContextPath(stateDir, attemptID string) string {
	return filepath.Join(stateDir, "contexts", attemptID+".json")
}

func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	dirFD, err := syscall.Open(filepath.Dir(path), syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err == nil {
		_ = syscall.Fsync(dirFD)
		_ = syscall.Close(dirFD)
	}
	return nil
}

func readAttemptRecord(stateDir, attemptID string) (AttemptRecord, error) {
	var rec AttemptRecord
	raw, err := os.ReadFile(attemptRecordPath(stateDir, attemptID))
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return rec, fmt.Errorf("invalid attempt record %s: %w", attemptID, err)
	}
	return rec, nil
}

func readRoleContext(path string) (RoleLaunchContext, error) {
	var rc RoleLaunchContext
	raw, err := os.ReadFile(path)
	if err != nil {
		return rc, err
	}
	if err := json.Unmarshal(raw, &rc); err != nil {
		return rc, err
	}
	return rc, nil
}

func listAttemptRecords(stateDir string) ([]AttemptRecord, error) {
	dir := filepath.Join(stateDir, "attempts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []AttemptRecord
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || len(name) <= 5 || name[len(name)-5:] != ".json" {
			continue
		}
		rec, err := readAttemptRecord(stateDir, name[:len(name)-5])
		if err != nil || rec.AttemptID == "" {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

func removeAttemptFiles(stateDir, attemptID string) {
	if attemptID == "" {
		return
	}
	_ = os.Remove(attemptRecordPath(stateDir, attemptID))
	_ = os.Remove(roleContextPath(stateDir, attemptID))
}
