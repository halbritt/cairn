//go:build linux

package plugininstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/statefile"
	"golang.org/x/sys/unix"
)

const maxSettings = 4 << 20

type snapshot struct {
	Bytes []byte      `json:"bytes"`
	Mode  fs.FileMode `json:"mode"`
}

func readFile(path string) (_ snapshot, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", path, err)
		}
	}()
	fd, err := unix.Open(path, unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return snapshot{}, nil
	}
	if err != nil {
		return snapshot{}, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return snapshot{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 || info.Size() > maxSettings {
		return snapshot{}, fmt.Errorf("%s must be a regular settings file of at most 4 MiB", path)
	}
	var owner unix.Stat_t
	if err := unix.Fstat(fd, &owner); err != nil {
		return snapshot{}, err
	}
	if owner.Uid != uint32(os.Geteuid()) || owner.Nlink != 1 {
		return snapshot{}, fmt.Errorf("%s must belong to the current user and have one link", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSettings+1))
	if err != nil {
		return snapshot{}, err
	}
	if len(raw) > maxSettings {
		return snapshot{}, fmt.Errorf("%s exceeds the settings size limit", path)
	}
	return snapshot{Bytes: raw, Mode: info.Mode().Perm()}, nil
}

func sameFile(a, b snapshot) bool {
	return (a.Bytes == nil) == (b.Bytes == nil) && a.Mode == b.Mode && bytes.Equal(a.Bytes, b.Bytes)
}

func writeFile(id, path string, before, after snapshot) error {
	temp := filepath.Join(filepath.Dir(path), ".cairn-"+id+"-"+digest([]byte(path))[:12]+".tmp")
	if err := os.Remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	recheck := func() error {
		current, err := readFile(path)
		if err != nil {
			return err
		}
		if !sameFile(current, before) {
			return fmt.Errorf("%s changed during publication; rerun the command", path)
		}
		return nil
	}
	if sameFile(before, after) {
		return recheck()
	}
	if after.Bytes != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		return statefile.ReplaceUsing(path, temp, after.Bytes, after.Mode, recheck)
	}
	if err := recheck(); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return statefile.SyncDir(filepath.Dir(path))
}

func jsonObject(raw []byte, dst any) error {
	v, err := value.DecodeBytesWithObjectPolicy(raw, 0, value.DuplicateReject)
	if err != nil || v == nil || v.Kind != value.Object {
		return errors.New("expected a JSON object without duplicate keys")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(dst)
}

func privateDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	dir, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !dir.IsDir() || dir.Mode().Perm() != 0700 {
		return fmt.Errorf("%s must be an owner-only directory", path)
	}
	return nil
}
