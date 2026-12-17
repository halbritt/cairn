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
	"golang.org/x/sys/unix"
)

const maxSettings = 4 << 20

type snapshot struct {
	Bytes []byte      `json:"bytes"`
	Mode  fs.FileMode `json:"mode"`
}

type edit struct {
	Path   string   `json:"path"`
	Before snapshot `json:"before"`
	After  snapshot `json:"after"`
}

func readFile(path string) (snapshot, error) {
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

func writeFile(path string, before, after snapshot) error {
	current, err := readFile(path)
	if err != nil {
		return err
	}
	if !sameFile(current, before) {
		return fmt.Errorf("%s was edited", path)
	}
	if sameFile(before, after) {
		return nil
	}
	if after.Bytes == nil {
		err = os.Remove(path)
	} else {
		err = atomicFile(path, after)
	}
	if err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func atomicFile(path string, after snapshot) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cairn-plugin-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(after.Bytes)
	err = errors.Join(writeErr, tmp.Chmod(after.Mode), tmp.Sync(), tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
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
