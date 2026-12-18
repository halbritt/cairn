package memoryhook

// Pending handoffs. Before an OpenCode or Hermes hook hands its dialogue to a
// worker it writes a marker that names the session and event, never the
// dialogue. The worker that takes the event locks the marker for as long as
// it runs and removes it when it has saved or recorded why it could not. So
// every accepted handoff ends in a save or a warning:
//   - a worker that refuses or cannot read the event records why;
//   - a marker whose worker died or never took it, found unlocked at a later
//     session start, becomes a warning;
//   - nothing replays the save, which may have been partly stored.
//
// A hook that saw no start report but finds its marker held by a worker
// counts the event as taken.
//
// Markers also order a session's captures. A worker runs only when no older
// marker of its session is still owned, so overlapping compactions and exits
// save in the order the harness sent them and the last saved digest never
// moves back to an older dialogue.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"golang.org/x/sys/unix"
)

const (
	capturePendingSchema = "cairn.capture-pending/1"
	// capturePendingEnv names the marker of the handoff a worker was
	// started for.
	capturePendingEnv = "CAIRN_CAPTURE_PENDING"
	// An unlocked marker younger than this may belong to a worker that is
	// still starting; an older one has no worker.
	capturePendingStart = 30 * time.Second
	// How often a worker looks again for an older capture of its session.
	capturePendingPoll = time.Second
	// The reason a marker without a worker is warned about.
	capturePendingLost = "its background worker stopped before it finished, so this save may be missing"
	// The reason a worker that started too late does not save.
	capturePendingLate = "its background worker started too late to save in order, so this save is missing"
)

type capturePending struct {
	Schema  string    `json:"schema"`
	Harness string    `json:"harness"`
	Session string    `json:"session"`
	Event   string    `json:"event"`
	Created time.Time `json:"created"`
}

// captureStateSession is the name of a session's capture state and lock.
// Hermes session names may hold any text, so they are hashed.
func captureStateSession(config *value.Value, session string) string {
	if value.SameText(config.Get("harness"), "hermes") {
		return hashText(session)
	}
	return session
}

func capturePendingDir(config *value.Value) (string, error) {
	id, queue, err := captureInstallation(config)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(filepath.Dir(queue)), "capture-pending", id), nil
}

// createCapturePending writes the marker of a handoff and returns its name.
func createCapturePending(config *value.Value, session, event string, now time.Time) (string, error) {
	dir, err := capturePendingDir(config)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	raw, err := json.Marshal(capturePending{Schema: capturePendingSchema, Harness: text(config.Get("harness")),
		Session: session, Event: event, Created: now.UTC()})
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("%020d-%s.json", now.UnixNano(), captureRandom(8))
	return name, captureWriteFile(filepath.Join(dir, name), ".pending-", raw)
}

func validPendingName(name string) bool {
	return name != "" && filepath.Base(name) == name && strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".")
}

func removeCapturePending(config *value.Value, name string) {
	if dir, err := capturePendingDir(config); err == nil && validPendingName(name) {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// ownedPending is a marker that a worker holds locked while it runs.
type ownedPending struct {
	name   string
	path   string
	file   *os.File
	marker capturePending
}

// ownCapturePending locks the named marker for this worker. It reports nil
// when the marker is gone (its hook gave up and warned, or a session start
// warned about it) or expired. An expired marker may already have been
// passed over by a later capture of its session, so its worker must not
// save: it warns instead, and keeps the marker if it could not.
func ownCapturePending(config *value.Value, name string) *ownedPending {
	dir, err := capturePendingDir(config)
	if err != nil || !validPendingName(name) {
		return nil
	}
	path := filepath.Join(dir, name)
	held := lockCapturePending(path, unix.LOCK_EX)
	if held == nil {
		return nil
	}
	if time.Since(held.marker.Created) >= capturePendingStart {
		expireCapturePending(config, held, capturePendingLate)
		return nil
	}
	return held
}

// lockCapturePending opens and locks a marker, and reads it once it holds
// the lock. It reports nil when the marker was removed or replaced before
// the lock was taken, or does not parse.
func lockCapturePending(path string, how int) *ownedPending {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	if unix.Flock(int(f.Fd()), how) != nil {
		f.Close()
		return nil
	}
	opened, err := f.Stat()
	current, err2 := os.Lstat(path)
	if err != nil || err2 != nil || !os.SameFile(opened, current) {
		f.Close()
		return nil
	}
	var marker capturePending
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &marker) != nil || marker.Schema != capturePendingSchema {
		f.Close()
		return nil
	}
	return &ownedPending{name: filepath.Base(path), path: path, file: f, marker: marker}
}

// expireCapturePending turns a locked marker into a warning. The marker is
// removed only when the warning was recorded, so a later session start
// tries again.
func expireCapturePending(config *value.Value, held *ownedPending, reason string) {
	if recordCaptureProblem(config, captureProblemFor(pendingProblemJob(held.marker), reason)) != "" {
		_ = os.Remove(held.path)
	}
	held.file.Close()
}

// unlock lets the marker go without removing it.
func (p *ownedPending) unlock() {
	if p != nil {
		p.file.Close()
	}
}

// release removes the marker and then unlocks it.
func (p *ownedPending) release() {
	if p == nil {
		return
	}
	_ = os.Remove(p.path)
	p.file.Close()
}

type pendingEntry struct {
	name   string
	marker capturePending
	owned  bool // locked by a live worker
}

// capturePendingEntries lists the installation's markers, oldest first.
func capturePendingEntries(config *value.Value) []pendingEntry {
	dir, err := capturePendingDir(config)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && validPendingName(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	var out []pendingEntry
	for _, name := range names {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|unix.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		var marker capturePending
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || json.Unmarshal(raw, &marker) != nil {
			f.Close()
			continue
		}
		owned := false
		if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); errors.Is(err, unix.EWOULDBLOCK) {
			owned = true
		}
		f.Close() // closing releases a lock this check took
		out = append(out, pendingEntry{name: name, marker: marker, owned: owned})
	}
	return out
}

// olderCapturePending reports whether an older capture of the same session
// may still run: its worker holds it, or may still be starting.
func olderCapturePending(config *value.Value, own *ownedPending, now time.Time) bool {
	for _, entry := range capturePendingEntries(config) {
		if entry.name >= own.name {
			break
		}
		if entry.marker.Session != own.marker.Session || entry.marker.Harness != own.marker.Harness {
			continue
		}
		if entry.owned || now.Sub(entry.marker.Created) < capturePendingStart {
			return true
		}
	}
	return false
}

// sweepCapturePending turns markers that no worker holds, and that no
// worker may take any more, into warnings for this session start. Each is
// checked and removed under its lock, so a worker cannot take one that is
// being removed.
func sweepCapturePending(config *value.Value, now time.Time) {
	dir, err := capturePendingDir(config)
	if err != nil {
		return
	}
	for _, entry := range capturePendingEntries(config) {
		if entry.owned || now.Sub(entry.marker.Created) < capturePendingStart {
			continue
		}
		held := lockCapturePending(filepath.Join(dir, entry.name), unix.LOCK_EX|unix.LOCK_NB)
		if held == nil {
			continue // taken or removed meanwhile
		}
		if now.Sub(held.marker.Created) < capturePendingStart {
			held.file.Close()
			continue
		}
		expireCapturePending(config, held, capturePendingLost)
	}
}

func pendingProblemJob(marker capturePending) *captureJob {
	job := &captureJob{Harness: marker.Harness, Session: marker.Session, QueuedAt: marker.Created}
	job.Event, _ = json.Marshal(map[string]string{"hook_event_name": marker.Event})
	return job
}

// capturePendingOwned reports whether a worker holds the named marker.
func capturePendingOwned(config *value.Value, name string) bool {
	for _, entry := range capturePendingEntries(config) {
		if entry.name == name {
			return entry.owned
		}
	}
	return false
}
