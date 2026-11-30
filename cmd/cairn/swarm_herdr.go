package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

type swarmPane struct {
	workspaceNumber, tabNumber int64
	workspaceLabel, tabLabel   string
	PaneID                     string `json:"pane_id"`
	TabID                      string `json:"tab_id,omitempty"`
	WorkspaceID                string `json:"workspace_id,omitempty"`
	AgentStatus                string `json:"agent_status"`
	TerminalTitle              string `json:"terminal_title,omitempty"`
	Focused                    bool   `json:"focused,omitempty"`
	FocusCommand               string `json:"focus_command"`
}

type swarmPaneObservation struct {
	namesRequested    bool
	family            map[string][]stationHelperRef
	Helpers           map[string]string    `json:"-"`
	ObservedAt        time.Time            `json:"observed_at"`
	Status            string               `json:"status"`
	Error             string               `json:"error,omitempty"`
	Sessions          int                  `json:"sessions"`
	SkippedStateFiles int                  `json:"skipped_state_files,omitempty"`
	Panes             map[string]swarmPane `json:"panes"`
}

type swarmPaneReader func(ctx context.Context) swarmPaneObservation

func newHerdrPaneReader(bindingsDir, procRoot string, stationUsers ...func() int32) swarmPaneReader {
	return func(ctx context.Context) swarmPaneObservation {
		observation := swarmPaneObservation{Status: "unavailable", Panes: make(map[string]swarmPane)}
		scan, err := swarmHerdrSessions(ctx, bindingsDir, procRoot)
		observation.Sessions = len(scan.sessions)
		observation.SkippedStateFiles = scan.skippedStateFiles
		if err != nil {
			observation.Error = err.Error()
			return observation
		}
		if scan.unreadableStateFile {
			observation.Error = "could not read Cairn session state"
			return observation
		}
		if scan.client.Executable == "" {
			observation.Error = "no Cairn binding has an absolute Herdr executable"
			return observation
		}
		observation.Helpers = map[string]string{}
		scan.client.PaneNames = len(stationUsers) > 0 && stationUsers[0]() > 0
		observation.namesRequested = scan.client.PaneNames
		if scan.client.PaneNames {
			observation.family = stationFamilies(scan.sessions)
		}
		sessions := make([]wake.PaneSession, 0, len(scan.sessions))
		for _, session := range scan.sessions {
			if session.HelperExecution != "" {
				observation.Helpers[session.AgentID] = session.HelperExecution
			}
			sessions = append(sessions, session.PaneSession)
		}
		matches, err := scan.client.ObservePanes(ctx, sessions, os.Environ())
		if err != nil {
			var hostErr *wake.HerdrError
			switch {
			case ctx.Err() != nil:
				observation.Error = ctx.Err().Error()
			case errors.As(err, &hostErr):
				observation.Error = hostErr.Message
			default:
				observation.Error = "could not inspect Herdr session processes"
			}
			return observation
		}
		for _, match := range matches {
			if err := ctx.Err(); err != nil {
				observation.Error = err.Error()
				clear(observation.Panes)
				return observation
			}
			observation.Panes[match.AgentID] = swarmPane{
				workspaceNumber: match.WorkspaceNumber, tabNumber: match.TabNumber, workspaceLabel: match.WorkspaceLabel, tabLabel: match.TabLabel,
				PaneID:        match.PaneID,
				TabID:         match.TabID,
				WorkspaceID:   match.WorkspaceID,
				AgentStatus:   match.AgentStatus,
				TerminalTitle: match.TerminalTitle,
				Focused:       match.Focused,
				FocusCommand:  swarmPaneFocusCommand(match.PaneID),
			}
		}
		observation.Status = "ok"
		return observation
	}
}

type swarmHerdrBinding struct {
	Harness    string `json:"harness"`
	StateDir   string `json:"state_dir"`
	IdleWakeup string `json:"idle_wakeup"`
	ConfigHome string `json:"config_home"`
	AgyHome    string `json:"agy_home"`
}

type swarmHerdrState struct {
	Helper *struct {
		Parent string `json:"parent_native_session_id"`
		State  string `json:"registry_state"`
	} `json:"agy_subagent_leave_pending"`
	Retired   swarmStateFlag  `json:"retired"`
	Ending    swarmStateFlag  `json:"ending"`
	Process   wake.ProcessRef `json:"process"`
	Workspace string          `json:"workspace"`
	Agent     struct {
		Execution string `json:"execution_id"`
		ID        string `json:"agent_id"`
		NativeID  string `json:"native_session_id"`
		Metadata  struct {
			Harness string `json:"harness"`
		} `json:"metadata"`
	} `json:"agent"`
}

// Keep the watcher's truth semantics for lifecycle files from older bindings.
type swarmStateFlag bool

func (flag *swarmStateFlag) UnmarshalJSON(data []byte) error {
	state, err := value.DecodeBytes(data, 0)
	if err != nil {
		return err
	}
	*flag = swarmStateFlag(value.Truth(state))
	return nil
}

type swarmHerdrScan struct {
	client              wake.HerdrClient
	sessions            []swarmLocalSession
	skippedStateFiles   int
	unreadableStateFile bool
}

type swarmLocalSession struct {
	execution, helperParent, helperState string
	HelperExecution                      string
	wake.PaneSession
	ConfigHome string
	AgyHome    string
	Workspace  string
}

func swarmHerdrSessions(ctx context.Context, bindingsDir, procRoot string) (swarmHerdrScan, error) {
	if err := ctx.Err(); err != nil {
		return swarmHerdrScan{}, err
	}
	type result struct {
		scan swarmHerdrScan
		err  error
	}
	done := make(chan result, 1)
	go func() {
		scan, err := scanSwarmHerdrSessions(ctx, bindingsDir, procRoot)
		done <- result{scan, err}
	}()
	select {
	case <-ctx.Done():
		return swarmHerdrScan{}, ctx.Err()
	case scanned := <-done:
		return scanned.scan, scanned.err
	}
}

func scanSwarmHerdrSessions(ctx context.Context, bindingsDir, procRoot string) (swarmHerdrScan, error) {
	scan := swarmHerdrScan{client: wake.HerdrClient{ProcRoot: procRoot}}
	if bindingsDir == "" {
		home, err := dataDirectory()
		if err != nil {
			return scan, errors.New("could not find Cairn's bindings directory")
		}
		bindingsDir = filepath.Join(home, "coordination", "bindings")
	}
	bindings, err := os.ReadDir(bindingsDir)
	if err != nil {
		return scan, errors.New("could not list Cairn bindings")
	}
	stateDirs := make(map[string]bool)
	for _, entry := range bindings {
		if err := ctx.Err(); err != nil {
			return scan, err
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		var binding swarmHerdrBinding
		data, err := readSwarmHerdrFile(filepath.Join(bindingsDir, entry.Name()))
		if err != nil || json.Unmarshal(data, &binding) != nil {
			return scan, errors.New("could not read a Cairn binding")
		}
		if scan.client.Executable == "" && filepath.IsAbs(binding.IdleWakeup) {
			scan.client.Executable = binding.IdleWakeup
		}
		if binding.StateDir == "" {
			return scan, errors.New("a Cairn binding has no session state directory")
		}
		directory := filepath.Clean(binding.StateDir)
		if stateDirs[directory] {
			continue
		}
		stateDirs[directory] = true
		if err := appendSwarmHerdrSessions(ctx, &scan, directory, binding); err != nil {
			return scan, err
		}
	}
	if err := ctx.Err(); err != nil {
		return scan, err
	}
	return scan, nil
}

func appendSwarmHerdrSessions(ctx context.Context, scan *swarmHerdrScan, directory string, binding swarmHerdrBinding) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return errors.New("could not list Cairn session state")
	}
	live := make(map[wake.ProcessRef]bool)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		data, err := readSwarmHerdrFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			scan.unreadableStateFile = true
			continue
		}
		var state swarmHerdrState
		if err := json.Unmarshal(data, &state); err != nil {
			scan.skippedStateFiles++
			continue
		}
		if state.Retired || state.Ending {
			continue
		}
		if state.Agent.ID == "" || state.Agent.NativeID == "" {
			continue
		}
		alive, seen := live[state.Process]
		if !seen {
			alive = scan.client.ProcessAlive(state.Process)
			live[state.Process] = alive
		}
		if !alive {
			continue
		}
		harness := state.Agent.Metadata.Harness
		if harness == "" {
			harness = binding.Harness
		}
		helper, parent, helperState := "", "", ""
		if harness == "agy" && state.Helper != nil && state.Helper.Parent != "" && (state.Helper.State == "SUBAGENT_STATE_KILLED" || state.Helper.State == "SUBAGENT_STATE_ALIVE") {
			helper = state.Agent.Execution
			parent = state.Helper.Parent
			helperState = state.Helper.State
		}
		scan.sessions = append(scan.sessions, swarmLocalSession{execution: state.Agent.Execution, HelperExecution: helper, helperParent: parent, helperState: helperState,
			PaneSession: wake.PaneSession{
				AgentID: state.Agent.ID, NativeSessionID: state.Agent.NativeID, Harness: harness,
				Process: state.Process, StateDir: directory, StatePath: path,
			},
			ConfigHome: binding.ConfigHome, AgyHome: binding.AgyHome, Workspace: state.Workspace,
		})
	}
	return nil
}

func readSwarmHerdrFile(path string) ([]byte, error) {
	const maxBytes = 4 << 20
	data, err := readRegularFilePrefix(path, maxBytes+1)
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, errors.New("Cairn lifecycle file exceeds size limit")
	}
	return data, nil
}

var plainSwarmPaneID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`)

func swarmPaneFocusCommand(paneID string) string {
	if plainSwarmPaneID.MatchString(paneID) {
		return "herdr agent focus " + paneID
	}
	return "herdr agent focus -- '" + strings.ReplaceAll(paneID, "'", "'\"'\"'") + "'"
}

type stationHelperRef struct{ ID, Execution, State string }

func stationFamilies(sessions []swarmLocalSession) map[string][]stationHelperRef {
	type key struct{ home, native string }
	owners := map[key][]string{}
	for _, s := range sessions {
		if s.Harness == "agy" {
			k := key{s.StateDir, s.NativeSessionID}
			owners[k] = append(owners[k], s.AgentID+"/"+s.execution)
		}
	}
	out := map[string][]stationHelperRef{}
	for _, ids := range owners {
		if len(ids) == 1 {
			out[ids[0]] = nil
		}
	}
	for _, s := range sessions {
		parents := owners[key{s.StateDir, s.helperParent}]
		if s.HelperExecution != "" && len(parents) == 1 {
			state := "active"
			if s.helperState == "SUBAGENT_STATE_KILLED" {
				state = "ended"
			}
			out[parents[0]] = append(out[parents[0]], stationHelperRef{s.AgentID, s.HelperExecution, state})
		}
	}
	return out
}
