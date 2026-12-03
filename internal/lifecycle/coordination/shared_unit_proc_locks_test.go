package coordination

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func disableProcLocksRetrySleep(t *testing.T) {
	t.Helper()
	prev := procLocksRetrySleep
	procLocksRetrySleep = func(time.Duration) {}
	t.Cleanup(func() { procLocksRetrySleep = prev })
}

type procLocksFixture struct {
	t      *testing.T
	tables []string
	opened int
	closed int
	eof    int
}

func (f *procLocksFixture) open() (io.ReadCloser, error) {
	f.t.Helper()
	if f.opened == len(f.tables) {
		f.t.Fatal("lock reader exceeded expected complete observations")
	}
	body := f.tables[f.opened]
	f.opened++
	return &procLocksChunk{fixture: f, raw: []byte(body)}, nil
}

type procLocksChunk struct {
	fixture *procLocksFixture
	raw     []byte
}

func (c *procLocksChunk) Read(p []byte) (int, error) {
	if len(p) < 64*1024 {
		c.fixture.t.Fatalf("read buffer = %d, want at least 64KiB", len(p))
	}
	if len(c.raw) == 0 {
		c.fixture.eof++
		return 0, io.EOF
	}
	// Even a large request can return a short chunk without reaching EOF.
	n := copy(p[:min(len(p), 512)], c.raw)
	c.raw = c.raw[n:]
	return n, nil
}

func (c *procLocksChunk) Close() error { c.fixture.closed++; return nil }

func TestProcLockDrainReadsThroughEOF(t *testing.T) {
	disableProcLocksRetrySleep(t)
	unrelated := strings.Repeat("1: FLOCK ADVISORY WRITE 123 00:af:789 0 EOF\n", 220)
	selected := "2: FLOCK ADVISORY WRITE 123 00:c0:456 0 EOF\n"
	f := &procLocksFixture{t: t, tables: []string{unrelated + selected, selected, selected}}
	r := &watchDrainRead{locks: map[string]string{"0:c0:456": "/selected.lock"}}
	if err := r.lockOwnersFrom(f.open); err == nil || !strings.Contains(err.Error(), "owner or waiter") {
		t.Fatalf("selected owner after short chunks was lost: %v", err)
	}
	if f.opened != 3 || f.closed != 3 || f.eof != 3 {
		t.Fatalf("incomplete observations: %+v", f)
	}
}

func TestProcLockDrainUnionRefusesSkippedOwner(t *testing.T) {
	disableProcLocksRetrySleep(t)
	owner := "1: FLOCK ADVISORY WRITE 123 00:c0:456 0 EOF\n"
	torn := owner + strings.Replace(owner, "1:", "7:", 1)
	for _, tc := range []struct {
		name   string
		tables []string
	}{
		{"owner-then-three-skips", []string{owner, "", "", ""}},
		{"torn-owner-then-three-skips", []string{torn, "", "", ""}},
		{"skip-then-owner-then-three-skips", []string{"", owner, "", "", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &procLocksFixture{t: t, tables: tc.tables}
			r := &watchDrainRead{locks: map[string]string{"0:c0:456": "/selected.lock"}}
			if err := r.lockOwnersFrom(f.open); err == nil || !strings.Contains(err.Error(), "owner or waiter") {
				t.Fatalf("skipped owner became false clear (%s): %v", tc.name, err)
			}
			if f.opened != len(tc.tables) || f.closed != f.opened || f.eof != f.opened {
				t.Fatalf("incomplete observations: %+v", f)
			}
		})
	}
}

func TestProcLockDrainRequiresConsecutiveClearObservations(t *testing.T) {
	disableProcLocksRetrySleep(t)
	f := &procLocksFixture{t: t, tables: []string{"", "", ""}}
	r := &watchDrainRead{locks: map[string]string{"0:c0:456": "/selected.lock"}}
	if err := r.lockOwnersFrom(f.open); err != nil {
		t.Fatal("three complete clear observations refused:", err)
	}
	if f.opened != 3 || f.closed != 3 || f.eof != 3 {
		t.Fatalf("clear result without three consecutive complete observations: %+v", f)
	}
}

func TestProcLockDrainTornDuplicateNeverPairs(t *testing.T) {
	disableProcLocksRetrySleep(t)
	owner := "1: FLOCK ADVISORY WRITE 123 00:c0:456 0 EOF\n"
	torn := owner + strings.Replace(owner, "1:", "7:", 1)
	alternating := make([]string, procLocksAttempts)
	for i := range alternating {
		if i%2 == 0 {
			alternating[i] = ""
		} else {
			alternating[i] = torn
		}
	}
	mostlyTorn := slices.Repeat([]string{torn}, procLocksAttempts)
	mostlyTorn[procLocksAttempts-1] = owner
	for _, tc := range []struct {
		name   string
		tables []string
		reason string
	}{
		// Neither torn read may count as the first of agreeing observations.
		{"owner-after-torn", []string{torn, "", owner, owner, owner}, "owner or waiter"},
		{"torn-between", alternating, "unstable"},
		{"mostly-torn", mostlyTorn, "unstable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &procLocksFixture{t: t, tables: tc.tables}
			r := &watchDrainRead{locks: map[string]string{"0:c0:456": "/selected.lock"}}
			err := r.lockOwnersFrom(f.open)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("torn observation %s: %v", tc.name, err)
			}
			if f.opened != len(tc.tables) || f.closed != f.opened || f.eof != f.opened {
				t.Fatalf("incomplete observations: %+v", f)
			}
		})
	}
}

func TestProcLockDrainWiredRefusals(t *testing.T) {
	row := "1: FLOCK ADVISORY WRITE 123 00:c0:456 0 EOF\n"
	for _, tc := range []struct{ name, table, reason string }{
		{"duplicate", row + strings.Replace(row, "1:", "2:", 1), "duplicates"},
		{"missing-field", "1: FLOCK ADVISORY WRITE 123 00:c0:456 0\n", "malformed"},
		{"invalid-inode", strings.Replace(row, ":456", ":bad", 1), "malformed"},
		{"invalid-pid", strings.Replace(row, "123", "bad", 1), "malformed"},
		{"unknown-kind", strings.Replace(row, "FLOCK", "UNKNOWN", 1), "unknown"},
		{"invalid-mode", strings.Replace(row, "WRITE", "UNKNOWN", 1), "malformed"},
		{"partial-row", strings.TrimSuffix(row, "\n"), "incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proc := t.TempDir()
			if err := os.WriteFile(filepath.Join(proc, "locks"), []byte(tc.table), 0600); err != nil {
				t.Fatal(err)
			}
			r := &watchDrainRead{cli: &CLI{ProcRoot: proc}, locks: map[string]string{"0:c0:456": "/selected.lock"}}
			if err := r.lockOwners(); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("wired reader did not refuse %s: %v", tc.reason, err)
			}
		})
	}
}

func TestProcLockDrainInodelessKernelRows(t *testing.T) {
	disableProcLocksRetrySleep(t)
	for _, tc := range []struct {
		row string
		ok  bool
	}{
		{"1: POSIX *NOINODE* WRITE 123:0 0 EOF\n", true},
		{"1: LEASE BREAKER UNLCK 123:0 0 EOF\n", true},
		{"1: -> DELEG BREAKING READ 123:0 0 EOF\n", true},
		{"1: POSIX *NOINODE* WRITE bad:0 0 EOF\n", false},
		{"1: FLOCK ADVISORY WRITE 123:0 0 EOF\n", false},
	} {
		f := &procLocksFixture{t: t, tables: []string{tc.row, tc.row, tc.row}}
		r := &watchDrainRead{locks: map[string]string{"0:c0:456": "/selected.lock"}}
		if err := r.lockOwnersFrom(f.open); (err == nil) != tc.ok {
			t.Fatalf("inode-less row %q: %v", tc.row, err)
		}
	}
}

func procLocksOwnedFixture(t *testing.T) (*watchDrainRead, *LockLease, string) {
	t.Helper()
	dir := t.TempDir()
	lease, err := TryAcquireIntentLock(dir, "reader")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mustRelease(t, lease) })
	r := &watchDrainRead{cli: &CLI{ProcRoot: "/proc"}, locks: map[string]string{}, facts: map[string]string{}}
	if err := r.lockFile(IntentLockPath(dir, "reader")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", lease.file.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "lock:") {
			return r, lease, strings.TrimSpace(strings.TrimPrefix(line, "lock:")) + "\n"
		}
	}
	t.Fatal("private owned fixture flock not visible on its descriptor")
	return nil, nil, ""
}

func TestProcLockBootstrapRequiresUniqueStableOwnedRow(t *testing.T) {
	disableProcLocksRetrySleep(t)
	for _, name := range []string{"unique", "missing", "duplicate", "torn-duplicate", "torn-skip", "waiter", "skipped-waiter", "device-alias", "other-owner", "unstable", "unrelated-change", "other-selected-owner"} {
		t.Run(name, func(t *testing.T) {
			r, lease, own := procLocksOwnedFixture(t)
			inode, err := strconv.ParseUint(strings.Split(strings.Fields(own)[5], ":")[2], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			otherKey := fmt.Sprintf("0:c0:%d", inode^1)
			otherRow := fmt.Sprintf("8: FLOCK ADVISORY WRITE 123 00:c0:%d 0 EOF\n", inode^1)
			shifted := strings.Fields(own)
			shifted[0] = "999:"
			renumbered := strings.Join(shifted, " ") + "\n"
			before := maps.Clone(r.locks)
			tables, reason := []string{own, own, own}, ""
			switch name {
			case "missing":
				tables, reason = slices.Repeat([]string{""}, procLocksAttempts), "not uniquely observed"
			case "duplicate":
				dup := own + renumbered
				tables, reason = slices.Repeat([]string{dup}, procLocksAttempts), "duplicates"
			case "torn-duplicate":
				// Host lock churn between seq_file reads repeats the owned row once.
				tables = []string{own + renumbered, own, own, own}
			case "torn-skip":
				// Host lock churn between seq_file reads skips the held owned row twice before settling.
				tables = []string{"", "", own, own, own}
			case "waiter":
				waiter := strings.Replace(own, " FLOCK", " -> FLOCK", 1)
				tables, reason = []string{own + waiter, own + waiter, own + waiter}, "another owner/waiter"
			case "skipped-waiter":
				// A waiter observed once cannot be erased by later reads that skip it.
				waiter := strings.Replace(own, " FLOCK", " -> FLOCK", 1)
				tables, reason = []string{own + waiter, own, own, own}, "another owner/waiter"
			case "device-alias", "other-owner":
				fields := strings.Fields(own)
				if name == "device-alias" {
					inode := strings.Split(fields[5], ":")[2]
					fields[5] = "ffff:ffff:" + inode
				} else {
					fields[4] = "-1"
				}
				body := strings.Join(fields, " ") + "\n"
				tables, reason = []string{body, body, body}, "another owner/waiter"
			case "unstable":
				alt := make([]string, procLocksAttempts)
				alt[0] = own
				alt[1] = own
				tables, reason = alt, "unstable"
			case "unrelated-change":
				tables = []string{own, otherRow + renumbered, own}
			case "other-selected-owner":
				r.locks[otherKey] = "/other.lock"
				before = maps.Clone(r.locks)
				body := own + otherRow
				tables, reason = []string{body, body, body}, "owner or waiter"
			}
			f := &procLocksFixture{t: t, tables: tables}
			err = bootstrapLockOwnersFrom(r, lease, f.open)
			if (reason == "" && err != nil) || (reason != "" && (err == nil || !strings.Contains(err.Error(), reason))) {
				t.Fatalf("bootstrap %s: %v", name, err)
			}
			if f.opened != len(tables) || f.closed != f.opened || f.eof != f.opened || !maps.Equal(before, r.locks) {
				t.Fatalf("incomplete observations or mutated selection: opens=%d closes=%d EOF=%d locks=%v", f.opened, f.closed, f.eof, r.locks)
			}
		})
	}
}

type procLockReadError struct{ err, closeErr error }

func (r procLockReadError) Read([]byte) (int, error) { return 0, r.err }
func (r procLockReadError) Close() error             { return r.closeErr }

func TestProcLockDrainRefusesIncompleteObservations(t *testing.T) {
	for _, tc := range []struct {
		name string
		open procLocksOpen
	}{
		{"read-error", func() (io.ReadCloser, error) { return procLockReadError{err: errors.New("read failed")}, nil }},
		{"no-progress", func() (io.ReadCloser, error) { return procLockReadError{}, nil }},
		{"close-error", func() (io.ReadCloser, error) {
			return procLockReadError{err: io.EOF, closeErr: errors.New("close failed")}, nil
		}},
		{"oversize", func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(strings.Repeat(" ", procLocksMaxBytes+1))), nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &watchDrainRead{locks: map[string]string{}}
			if err := r.lockOwnersFrom(tc.open); err == nil {
				t.Fatal("incomplete observation became a clear lock table")
			}
		})
	}
}

func TestProcLockDrainAcceptsExactBoundOnlyAfterEOF(t *testing.T) {
	disableProcLocksRetrySleep(t)
	open := func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(strings.Repeat(" ", procLocksMaxBytes-1) + "\n")), nil
	}
	if err := (&watchDrainRead{}).lockOwnersFrom(open); err != nil {
		t.Fatal("complete exact-bound empty table refused:", err)
	}
}

func TestProcLockMultiChunkClearAndSkippedOwner(t *testing.T) {
	disableProcLocksRetrySleep(t)
	unrelated := strings.Repeat("1: FLOCK ADVISORY WRITE 123 00:af:789 0 EOF\n", 20)
	selected := "2: FLOCK ADVISORY WRITE 123 00:c0:456 0 EOF\n"

	t.Run("clear-requires-multi-chunk-confirmations", func(t *testing.T) {
		tables := slices.Repeat([]string{unrelated}, procLocksMultiChunkConfirmations)
		f := &procLocksFixture{t: t, tables: tables}
		r := &watchDrainRead{locks: map[string]string{"0:c0:456": "/selected.lock"}}
		if err := r.lockOwnersFrom(f.open); err != nil {
			t.Fatalf("multi-chunk clear table refused: %v", err)
		}
		if f.opened != procLocksMultiChunkConfirmations || f.closed != f.opened || f.eof != f.opened {
			t.Fatalf("multi-chunk clear did not require %d observations: %+v", procLocksMultiChunkConfirmations, f)
		}
	})

	t.Run("five-skips-then-owner-refuses", func(t *testing.T) {
		// Five consecutive skips of a held lock on a multi-chunk table must not falsely clear.
		tables := append(slices.Repeat([]string{unrelated}, 5), unrelated+selected, unrelated, unrelated, unrelated)
		f := &procLocksFixture{t: t, tables: tables}
		r := &watchDrainRead{locks: map[string]string{"0:c0:456": "/selected.lock"}}
		if err := r.lockOwnersFrom(f.open); err == nil || !strings.Contains(err.Error(), "owner or waiter") {
			t.Fatalf("multi-chunk skipped owner became false clear: %v", err)
		}
		if f.opened != len(tables) || f.closed != f.opened || f.eof != f.opened {
			t.Fatalf("incomplete observations: %+v", f)
		}
	})
}

func TestProcLockMultiChunkBootstrapUnderHeavyTears(t *testing.T) {
	disableProcLocksRetrySleep(t)
	unrelated := strings.Repeat("1: FLOCK ADVISORY WRITE 123 00:af:789 0 EOF\n", 20)

	for _, name := range []string{"heavy-torn-converges", "waiter-once-refuses", "all-duplicates-refuses", "unstable-refuses"} {
		t.Run(name, func(t *testing.T) {
			r, lease, own := procLocksOwnedFixture(t)
			shifted := strings.Fields(own)
			shifted[0] = "999:"
			renumbered := strings.Join(shifted, " ") + "\n"
			dup := unrelated + own + renumbered
			clean := unrelated + own
			waiter := unrelated + own + strings.Replace(own, " FLOCK", " -> FLOCK", 1)

			var tables []string
			reason := ""
			switch name {
			case "heavy-torn-converges":
				// 20 torn skips/dups exceed the single-chunk attempt bound (16) before reaching multi-chunk confirmations.
				for i := 0; i < 10; i++ {
					tables = append(tables, unrelated, dup)
				}
				tables = append(tables, slices.Repeat([]string{clean}, procLocksMultiChunkConfirmations)...)
			case "waiter-once-refuses":
				tables = append([]string{unrelated, waiter}, slices.Repeat([]string{clean}, procLocksConfirmations)...)
				reason = "another owner/waiter"
			case "all-duplicates-refuses":
				tables = slices.Repeat([]string{dup}, procLocksMultiChunkAttempts)
				reason = "duplicates"
			case "unstable-refuses":
				tables = slices.Repeat([]string{dup}, procLocksMultiChunkAttempts)
				tables[0] = clean
				reason = "unstable"
			}
			f := &procLocksFixture{t: t, tables: tables}
			err := bootstrapLockOwnersFrom(r, lease, f.open)
			if (reason == "" && err != nil) || (reason != "" && (err == nil || !strings.Contains(err.Error(), reason))) {
				t.Fatalf("multi-chunk bootstrap %s: %v", name, err)
			}
			if f.opened != len(tables) || f.closed != f.opened || f.eof != f.opened {
				t.Fatalf("incomplete observations: %+v", f)
			}
		})
	}
}

func TestProcLockRealKernelUnderHostFlockChurn(t *testing.T) {
	dir := t.TempDir()
	owned, err := TryAcquireIntentLock(dir, "owned")
	if err != nil {
		t.Fatal(err)
	}
	defer mustRelease(t, owned)
	foreign, err := TryAcquireIntentLock(dir, "foreign")
	if err != nil {
		t.Fatal(err)
	}
	defer mustRelease(t, foreign)

	bootstrapRead := &watchDrainRead{cli: &CLI{ProcRoot: "/proc"}, locks: map[string]string{}, facts: map[string]string{}}
	if err := bootstrapRead.lockFile(IntentLockPath(dir, "owned")); err != nil {
		t.Fatal(err)
	}
	drainRead := &watchDrainRead{cli: &CLI{ProcRoot: "/proc"}, locks: map[string]string{}, facts: map[string]string{}}
	if err := drainRead.lockFile(IntentLockPath(dir, "foreign")); err != nil {
		t.Fatal(err)
	}

	freeRead := &watchDrainRead{cli: &CLI{ProcRoot: "/proc"}, locks: map[string]string{}, facts: map[string]string{}}
	freePath := IntentLockPath(dir, "free")
	if err := os.WriteFile(freePath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := freeRead.lockFile(freePath); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		files := make([]*os.File, 25)
		for i := range files {
			f, err := os.Create(filepath.Join(dir, fmt.Sprintf("churn-%d-%d.lock", worker, i)))
			if err != nil {
				t.Fatal(err)
			}
			files[i] = f
			t.Cleanup(func() { _ = f.Close() })
		}
		wg.Add(1)
		go func(fs []*os.File) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, f := range fs {
					_ = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
				}
				for _, f := range fs {
					_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				}
			}
		}(files)
	}
	defer func() {
		close(stop)
		wg.Wait()
	}()

	for i := 0; i < 15; i++ {
		if err := bootstrapLockOwners(bootstrapRead, owned); err != nil {
			t.Fatalf("bootstrapLockOwners failed under churn on iter %d: %v", i, err)
		}
		if err := drainRead.lockOwners(); err == nil {
			t.Fatalf("lockOwners falsely cleared held foreign lock under churn on iter %d", i)
		}
		if err := freeRead.lockOwners(); err != nil {
			t.Fatalf("lockOwners refused free lock under churn on iter %d: %v", i, err)
		}
	}
}
