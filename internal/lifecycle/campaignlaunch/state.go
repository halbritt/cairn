package campaignlaunch

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const RoleLaunchContextSchema = "cairn.role-launch-context/1"

type RoleLaunchBindReceipt struct {
	RequestID   string `json:"request_id,omitempty"`
	AttemptID   string `json:"attempt_id"`
	StartID     string `json:"start_id"`
	Role        string `json:"role"`
	AgentID     string `json:"agent_id"`
	ExecutionID string `json:"execution_id"`
}

type RoleLaunchContext struct {
	Schema             string                 `json:"schema"`
	NativeRegistration bool                   `json:"native_registration"`
	AttemptID          string                 `json:"attempt_id"`
	StartID            string                 `json:"start_id"`
	Role               string                 `json:"role"`
	Collection         string                 `json:"collection"`
	Repo               string                 `json:"repo"`
	Socket             string                 `json:"socket"`
	TokenFile          string                 `json:"token_file,omitempty"`
	Session            *SessionReceipt        `json:"session,omitempty"`
	NativeSessionID    string                 `json:"native_session_id,omitempty"`
	SessionInbox       string                 `json:"session_inbox,omitempty"`
	Bound              *RoleLaunchBindReceipt `json:"bound,omitempty"`
}

type SessionReceipt struct {
	AgentID     string `json:"agent_id"`
	ExecutionID string `json:"execution_id"`
}

type AttemptRecord struct {
	AttemptID           string    `json:"attempt_id"`
	StartID             string    `json:"start_id"`
	Campaign            string    `json:"campaign,omitempty"`
	Role                string    `json:"role"`
	RoleLabel           string    `json:"role_label,omitempty"`
	LauncherID          string    `json:"launcher_id,omitempty"`
	CandidateID         string    `json:"candidate_id,omitempty"`
	SlotID              string    `json:"slot_id,omitempty"`
	Harness             string    `json:"harness,omitempty"`
	Model               string    `json:"model,omitempty"`
	RouteID             string    `json:"route_id,omitempty"`
	Workspace           string    `json:"workspace"`
	InitialPrompt       string    `json:"initial_prompt,omitempty"`
	NativeSessionID     string    `json:"native_session_id,omitempty"`
	AgentID             string    `json:"agent_id,omitempty"`
	ExecutionID         string    `json:"execution_id,omitempty"`
	PreviousExecutionID string    `json:"previous_execution_id,omitempty"`
	BindRequestID       string    `json:"bind_request_id,omitempty"`
	SessionInbox        string    `json:"session_inbox,omitempty"`
	ContextFile         string    `json:"context_file"`
	Status              string    `json:"status"`
	FailureCode         string    `json:"failure_code,omitempty"`
	FailureDetail       string    `json:"failure_detail,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

func validateAttemptID(attemptID string) error {
	u, err := uuid.Parse(attemptID)
	if err != nil || u.String() != attemptID {
		return fmt.Errorf("invalid attempt_id %q", attemptID)
	}
	return nil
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

func readPrivateJSONFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("state file %s must be an owner-only regular file", path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("state file %s is not owned by current user", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("state file %s exceeds %d bytes", path, maxBytes)
	}
	return raw, nil
}

func readAttemptRecord(stateDir, attemptID string) (AttemptRecord, error) {
	var rec AttemptRecord
	if err := validateAttemptID(attemptID); err != nil {
		return rec, err
	}
	raw, err := readPrivateJSONFile(attemptRecordPath(stateDir, attemptID), 256*1024)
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
	raw, err := readPrivateJSONFile(path, 64*1024)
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
	if validateAttemptID(attemptID) != nil {
		return
	}
	_ = os.Remove(stopRequestPath(stateDir, attemptID))
	_ = os.Remove(attemptRecordPath(stateDir, attemptID))
	_ = os.Remove(roleContextPath(stateDir, attemptID))
}
