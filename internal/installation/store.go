package installation

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/halbritt/cairn/internal/statefile"
	"golang.org/x/sys/unix"
)

// DefaultConfigDir returns Cairn's configuration directory ($XDG_CONFIG_HOME/cairn
// or ~/.config/cairn). It never reads or creates files in the directory.
func DefaultConfigDir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		if !canonicalPath(xdg) {
			return "", errors.New("XDG_CONFIG_HOME must be a canonical absolute UTF-8 path")
		}
		return filepath.Join(xdg, "cairn"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if !canonicalPath(home) {
		return "", errors.New("user home directory must be a canonical absolute UTF-8 path")
	}
	return filepath.Join(home, ".config", "cairn"), nil
}

// Store manages owner-only installation records under a single directory.
type Store struct {
	Dir string
}

// DefaultStore opens a Store rooted at <DefaultConfigDir>/installations.
func DefaultStore() (*Store, error) {
	cfgDir, err := DefaultConfigDir()
	if err != nil {
		return nil, err
	}
	return NewStore(filepath.Join(cfgDir, "installations"))
}

// NewStore creates a Store for dir after verifying dir is canonical and UTF-8.
func NewStore(dir string) (*Store, error) {
	if !canonicalPath(dir) || !utf8.ValidString(dir) {
		return nil, errors.New("installation store directory must be a canonical absolute UTF-8 path")
	}
	return &Store{Dir: dir}, nil
}

// Path returns the canonical record path for id after validating id.
func (s *Store) Path(id string) (string, error) {
	if s == nil || !canonicalPath(s.Dir) {
		return "", errors.New("invalid installation store")
	}
	if !ValidID(id) {
		return "", fmt.Errorf("invalid installation id %q", id)
	}
	return filepath.Join(s.Dir, id+".json"), nil
}

// Load reads, verifies custody of, and strictly decodes the record for id.
func (s *Store) Load(id string) (Record, error) {
	path, err := s.Path(id)
	if err != nil {
		return Record{}, err
	}
	dirFile, err := openPrivateStoreDir(s.Dir, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Record{}, fmt.Errorf("installation %q: %w", id, os.ErrNotExist)
		}
		return Record{}, err
	}
	defer dirFile.Close()
	return readRecordFromDir(dirFile, path, id+".json")
}

// Create atomically writes a new record, failing if id already exists.
func (s *Store) Create(rec Record) error {
	path, err := s.Path(rec.ID)
	if err != nil {
		return err
	}
	raw, err := EncodeRecord(rec)
	if err != nil {
		return err
	}
	unlock, err := s.lock(path, true)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("installation %q: %w", rec.ID, os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return statefile.Replace(path, raw)
}

// Save validates and atomically writes rec under the record's file lock.
func (s *Store) Save(rec Record) error {
	path, err := s.Path(rec.ID)
	if err != nil {
		return err
	}
	raw, err := EncodeRecord(rec)
	if err != nil {
		return err
	}
	unlock, err := s.lock(path, true)
	if err != nil {
		return err
	}
	defer unlock()
	return statefile.Replace(path, raw)
}

// Update loads an existing record under lock, runs fn, validates, and atomically saves it.
func (s *Store) Update(id string, fn func(*Record) error) (Record, error) {
	path, err := s.Path(id)
	if err != nil {
		return Record{}, err
	}
	unlock, err := s.lock(path, false)
	if err != nil {
		return Record{}, err
	}
	defer unlock()
	dirFile, err := openPrivateStoreDir(s.Dir, false)
	if err != nil {
		return Record{}, err
	}
	defer dirFile.Close()
	rec, err := readRecordFromDir(dirFile, path, id+".json")
	if err != nil {
		return Record{}, err
	}
	if err := fn(&rec); err != nil {
		return Record{}, err
	}
	if rec.ID != id {
		return Record{}, errors.New("installation update cannot change id")
	}
	raw, err := EncodeRecord(rec)
	if err != nil {
		return Record{}, err
	}
	if err := statefile.Replace(path, raw); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// SetState updates an installation's state atomically.
func (s *Store) SetState(id string, state State) (Record, error) {
	if !ValidState(state) {
		return Record{}, fmt.Errorf("invalid installation state %q", state)
	}
	return s.Update(id, func(rec *Record) error {
		rec.State = state
		return nil
	})
}

// RollbackGeneration restores Previous as Generation and clears Previous.
func (s *Store) RollbackGeneration(id string) (Record, error) {
	return s.Update(id, func(rec *Record) error {
		if rec.Previous == nil {
			return errors.New("installation has no previous generation to restore")
		}
		prev := *rec.Previous
		rec.Generation = &prev
		rec.Previous = nil
		return nil
	})
}

// Delete removes the installation record and its lock file under lock.
func (s *Store) Delete(id string) error {
	path, err := s.Path(id)
	if err != nil {
		return err
	}
	unlock, err := s.lock(path, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer unlock()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// List returns all installation records in the store, sorted by ID.
func (s *Store) List() ([]Record, error) {
	if s == nil || !canonicalPath(s.Dir) {
		return nil, errors.New("invalid installation store")
	}
	dirFile, err := openPrivateStoreDir(s.Dir, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer dirFile.Close()
	names, err := dirFile.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var records []Record
	for _, name := range names {
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !ValidID(id) {
			return nil, fmt.Errorf("unexpected installation record filename %q", name)
		}
		rec, err := readRecordFromDir(dirFile, filepath.Join(s.Dir, name), name)
		if err != nil {
			return nil, err
		}
		if rec.ID != id {
			return nil, fmt.Errorf("installation file %q contains mismatched id %q", name, rec.ID)
		}
		records = append(records, rec)
	}
	return records, nil
}

// FindByHome locates the installation record matching harness and canonical home.
func (s *Store) FindByHome(harness Harness, home string) (Record, bool, error) {
	if !ValidHarness(harness) {
		return Record{}, false, fmt.Errorf("unsupported harness %q", harness)
	}
	if !canonicalPath(home) {
		return Record{}, false, errors.New("home must be a canonical absolute UTF-8 path")
	}
	records, err := s.List()
	if err != nil {
		return Record{}, false, err
	}
	for _, rec := range records {
		if rec.Harness == harness && rec.Home == home {
			return rec, true, nil
		}
	}
	return Record{}, false, nil
}

func (s *Store) lock(recordPath string, createDir bool) (func(), error) {
	dirFile, err := openPrivateStoreDir(s.Dir, createDir)
	if err != nil {
		return nil, err
	}
	defer dirFile.Close()
	lockFD, err := unix.Openat(int(dirFile.Fd()), filepath.Base(recordPath)+".lock", unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(lockFD), recordPath+".lock")
	var st unix.Stat_t
	if err := unix.Fstat(int(lock.Fd()), &st); err != nil {
		lock.Close()
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Getuid()) || st.Mode&0o077 != 0 {
		lock.Close()
		return nil, errors.New("installation lock file must be an owner-only regular file")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	}, nil
}

func openPrivateStoreDir(dir string, create bool) (*os.File, error) {
	if create {
		parent := filepath.Dir(dir)
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return nil, err
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), dir)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		file.Close()
		return nil, err
	}
	if st.Uid != uint32(os.Getuid()) || st.Mode&0o077 != 0 {
		file.Close()
		return nil, errors.New("installation store directory must be owner-only (0700)")
	}
	return file, nil
}

func readRecordFromDir(dirFile *os.File, fullPath, name string) (Record, error) {
	fd, err := unix.Openat(int(dirFile.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return Record{}, err
	}
	file := os.NewFile(uintptr(fd), fullPath)
	defer file.Close()
	before, err := statOwnerOnlyFile(file)
	if err != nil {
		return Record{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if err != nil {
		return Record{}, err
	}
	if int64(len(raw)) > maxRecordBytes {
		return Record{}, errors.New("installation record exceeds size limit")
	}
	after, err := statOwnerOnlyFile(file)
	if err != nil {
		return Record{}, err
	}
	if before.Dev != after.Dev || before.Ino != after.Ino || before.Size != after.Size || before.Mtim != after.Mtim || before.Ctim != after.Ctim || int64(len(raw)) != before.Size {
		return Record{}, errors.New("installation record changed during read")
	}
	rec, err := DecodeRecord(raw)
	if err != nil {
		return Record{}, err
	}
	expectedID := strings.TrimSuffix(name, ".json")
	if rec.ID != expectedID {
		return Record{}, fmt.Errorf("installation file %q contains mismatched id %q", name, rec.ID)
	}
	return rec, nil
}

func statOwnerOnlyFile(file *os.File) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &st); err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Getuid()) || st.Nlink != 1 || st.Mode&0o077 != 0 {
		return st, errors.New("installation record must be an owner-only singly linked regular file")
	}
	if st.Size > maxRecordBytes {
		return st, errors.New("installation record exceeds size limit")
	}
	return st, nil
}
