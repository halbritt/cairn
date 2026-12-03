package coordination

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	procLocksReadSize                = 64 * 1024
	procLocksMaxBytes                = 4 * 1024 * 1024
	procLocksConfirmations           = 3
	procLocksMultiChunkConfirmations = 12
	procLocksAttempts                = 16
	procLocksMultiChunkAttempts      = 96
	procLocksRetryDelay              = 200 * time.Microsecond
)

// Tests may replace the brief pause between multi-chunk or retry rereads.
var procLocksRetrySleep = time.Sleep

func procLocksRetryPause(attempt int) time.Duration {
	return time.Duration(1+attempt%5) * procLocksRetryDelay
}

type procLocksOpen func() (io.ReadCloser, error)

var errProcLocksDuplicate = errors.New("kernel lock table duplicates a selected candidate")

type procLockRow struct {
	fields string // Ordinals are positions in a changing global list, not identity.
	kind   string
	key    string
	inode  uint64
}

func (r *watchDrainRead) openProcLocks() (io.ReadCloser, error) {
	root := r.cli.ProcRoot
	if root == "" {
		root = "/proc"
	}
	return os.Open(filepath.Join(root, "locks"))
}

func procLockIdentity(raw string) (string, uint64, error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return "", 0, errors.New("kernel lock inode is unknown")
	}
	major, a := strconv.ParseUint(parts[0], 16, 32)
	minor, b := strconv.ParseUint(parts[1], 16, 32)
	inode, c := strconv.ParseUint(parts[2], 10, 64)
	if err := errors.Join(a, b, c); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%x:%x:%d", major, minor, inode), inode, nil
}

func (r *watchDrainRead) lockInodes() (map[uint64]bool, error) {
	inodes := map[uint64]bool{}
	for key := range r.locks {
		_, inode, err := procLockIdentity(key)
		if err != nil {
			return nil, err
		}
		inodes[inode] = true
	}
	return inodes, nil
}

// A short seq_file read is not EOF. Never certify a bounded prefix as a table.
func readCompleteProcLocks(open procLocksOpen) (raw []byte, chunks int, err error) {
	return readCompleteProcLocksInto(open, nil)
}

func readCompleteProcLocksInto(open procLocksOpen, buf []byte) (raw []byte, chunks int, err error) {
	file, err := open()
	if err != nil {
		return nil, 0, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if cap(buf) < procLocksReadSize {
		buf = make([]byte, 0, 2*procLocksReadSize)
	} else {
		buf = buf[:0]
	}
	for {
		if cap(buf)-len(buf) < procLocksReadSize {
			nextCap := max(cap(buf)*2, len(buf)+procLocksReadSize)
			nextCap = min(nextCap, procLocksMaxBytes+procLocksReadSize)
			next := make([]byte, len(buf), nextCap)
			copy(next, buf)
			buf = next
		}
		n, readErr := file.Read(buf[len(buf):cap(buf)])
		if n > procLocksMaxBytes-len(buf) {
			return nil, chunks, errors.New("kernel lock table exceeds observation bound")
		}
		if n > 0 {
			chunks++
			buf = buf[:len(buf)+n]
		}
		if readErr == io.EOF {
			return buf, chunks, nil
		}
		if readErr != nil {
			return nil, chunks, readErr
		}
		if n == 0 {
			return nil, chunks, io.ErrNoProgress
		}
	}
}

func selectedProcLocks(raw []byte, inodes map[uint64]bool) ([]procLockRow, bool, error) {
	if len(raw) != 0 && raw[len(raw)-1] != '\n' {
		return nil, false, errors.New("kernel lock table has an incomplete row")
	}
	var rows []procLockRow
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		typeIndex := 1
		if len(fields) > 1 && fields[1] == "->" {
			typeIndex++
		}
		if procLockWithoutInode(fields, typeIndex) {
			continue
		}
		if len(fields) != typeIndex+7 || !strings.HasSuffix(fields[0], ":") {
			return nil, false, errors.New("kernel lock row is malformed")
		}
		numbersErr := procLockNumbers(fields[0], fields[typeIndex+3], fields[typeIndex+5], fields[typeIndex+6])
		key, inode, identityErr := procLockIdentity(fields[typeIndex+4])
		if err := errors.Join(numbersErr, identityErr); err != nil {
			return nil, false, fmt.Errorf("kernel lock row is malformed: %w", err)
		}
		if inodes[inode] {
			if err := procLockKind(fields[typeIndex : typeIndex+3]); err != nil {
				return nil, false, err
			}
			rows = append(rows, procLockRow{strings.Join(fields[1:], " "), fields[typeIndex], key, inode})
		}
	}
	slices.SortFunc(rows, func(a, b procLockRow) int { return strings.Compare(a.fields, b.fields) })
	duplicate := false
	unique := rows[:0]
	for _, row := range rows {
		if len(unique) > 0 && unique[len(unique)-1] == row {
			duplicate = true
			continue
		}
		unique = append(unique, row)
	}
	return unique, duplicate, nil
}

// Kernel access/lease rows can explicitly have no backing inode. Preserve the
// prior exclusion of those unrelated rows, without accepting malformed flocks.
func procLockWithoutInode(fields []string, i int) bool {
	if len(fields) != i+6 || !strings.HasSuffix(fields[0], ":") ||
		!slices.Contains([]string{"READ", "WRITE", "UNLCK"}, fields[i+2]) {
		return false
	}
	switch fields[i] {
	case "POSIX", "OFDLCK", "ACCESS":
		if fields[i+1] != "*NOINODE*" {
			return false
		}
	case "LEASE", "DELEG":
		if fields[i+1] != "BREAKER" && fields[i+1] != "BREAKING" {
			return false
		}
	default:
		return false
	}
	pid := strings.Split(fields[i+3], ":")
	if len(pid) != 2 || pid[1] != "0" {
		return false
	}
	return procLockNumbers(fields[0], pid[0], fields[i+4], fields[i+5]) == nil
}

func procLockNumbers(ordinal, pid, first, last string) error {
	_, ordinalErr := strconv.ParseUint(strings.TrimSuffix(ordinal, ":"), 10, 64)
	_, pidErr := strconv.ParseInt(pid, 10, 64)
	start, startErr := strconv.ParseUint(first, 10, 64)
	if last == "EOF" {
		return errors.Join(ordinalErr, pidErr, startErr)
	}
	end, endErr := strconv.ParseUint(last, 10, 64)
	if err := errors.Join(ordinalErr, pidErr, startErr, endErr); err != nil {
		return err
	}
	if end < start {
		return errors.New("kernel lock range is malformed")
	}
	return nil
}

func procLockKind(fields []string) error {
	if fields[2] != "READ" && fields[2] != "WRITE" && fields[2] != "UNLCK" {
		return errors.New("kernel lock access mode is malformed")
	}
	switch fields[0] {
	case "FLOCK", "POSIX", "OFDLCK", "ACCESS":
		if fields[1] == "ADVISORY" {
			return nil
		}
	case "LEASE", "DELEG":
		if fields[1] == "ACTIVE" || fields[1] == "BREAKING" || fields[1] == "BREAKER" {
			return nil
		}
	}
	return errors.New("kernel lock candidate kind is malformed or unknown")
}

func procLockUnion(seen map[procLockRow]bool) []procLockRow {
	rows := make([]procLockRow, 0, len(seen))
	for row := range seen {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b procLockRow) int { return strings.Compare(a.fields, b.fields) })
	return rows
}

// Agreement concerns selected inode candidates, including device aliases and
// waiters. It is not a claim that /proc/locks provides an atomic snapshot.
// Each read(2) of the seq_file returns at most one buffer (a page), and the
// kernel resumes by row position, so a lock taken or released anywhere on the
// host between reads repeats or skips a row.
//
// A repeated selected row is a torn observation that never pairs with another
// read; duplicates refuse only when every observation shows them. Because a
// torn read can skip an existing lock row but never fabricates a lock on an
// unlocked inode, all selected rows observed across attempts are retained in a
// conservative union. Single-chunk observations require procLocksConfirmations
// consecutive clean observations; multi-chunk tables require
// procLocksMultiChunkConfirmations clean observations before certifying clear
// or only-owned state (and expand the attempt bound to
// procLocksMultiChunkAttempts) because concurrent host flock churn can skip or
// duplicate rows across 4 KiB seq_file boundaries. When requiredOwn is non-nil
// (the caller holds an exclusive flock), a clean read that observes no row on
// requiredOwn.inode is treated as a possible torn skip and retried within the
// attempt bound rather than settling early.
func stableProcLocks(open procLocksOpen, inodes map[uint64]bool) ([]procLockRow, error) {
	return stableProcLocksWithOwn(open, inodes, nil)
}

func procLocksNeedMultiChunkConfirmations(seen map[procLockRow]bool, requiredOwn *procLockRow) bool {
	if requiredOwn == nil {
		return len(seen) == 0
	}
	return len(seen) == 0 || (len(seen) == 1 && seen[*requiredOwn])
}

func stableProcLocksWithOwn(open procLocksOpen, inodes map[uint64]bool, requiredOwn *procLockRow) ([]procLockRow, error) {
	seen := map[procLockRow]bool{}
	var previous []procLockRow
	cleanStreak, cleanCount, duplicates, missingOwn := 0, 0, 0, 0
	sawOwn := false
	lastMultiChunk := false
	anyMultiChunk := false
	maxAttempts := procLocksAttempts
	buf := make([]byte, 0, 2*procLocksReadSize)
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 && (lastMultiChunk || cleanStreak == 0) {
			procLocksRetrySleep(procLocksRetryPause(attempt))
		}
		raw, chunks, err := readCompleteProcLocksInto(open, buf)
		if err != nil {
			return nil, err
		}
		buf = raw
		lastMultiChunk = chunks > 1
		if lastMultiChunk {
			anyMultiChunk = true
			maxAttempts = procLocksMultiChunkAttempts
		}
		rows, duplicate, err := selectedProcLocks(raw, inodes)
		if err != nil {
			return nil, err
		}
		hasOwnInode := false
		for _, row := range rows {
			seen[row] = true
			if requiredOwn != nil {
				if row == *requiredOwn {
					sawOwn = true
				}
				if row.inode == requiredOwn.inode {
					hasOwnInode = true
				}
			}
		}
		if duplicate {
			duplicates++
			if requiredOwn == nil || len(rows) != 1 || rows[0] != *requiredOwn {
				previous, cleanStreak = nil, 0
			}
			continue
		}
		cleanCount++
		if requiredOwn != nil && !hasOwnInode {
			missingOwn++
			if len(rows) != 0 {
				previous, cleanStreak = nil, 0
			}
			continue
		}
		if cleanStreak > 0 && slices.Equal(rows, previous) {
			cleanStreak++
		} else {
			previous, cleanStreak = rows, 1
		}
		needed := procLocksConfirmations
		if anyMultiChunk && procLocksNeedMultiChunkConfirmations(seen, requiredOwn) {
			needed = procLocksMultiChunkConfirmations
		}
		if cleanStreak >= needed {
			return procLockUnion(seen), nil
		}
	}
	if duplicates == maxAttempts {
		return nil, errProcLocksDuplicate
	}
	if requiredOwn != nil && cleanCount > 0 && missingOwn == cleanCount && !sawOwn {
		return procLockUnion(seen), nil
	}
	return nil, errors.New("kernel lock observations are unstable")
}
