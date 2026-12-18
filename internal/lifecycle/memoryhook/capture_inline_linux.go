package memoryhook

import (
	"os"

	"golang.org/x/sys/unix"
)

// growPipe lets a pipe hold size bytes where the system allows it, so a
// writer need not wait for its reader. A smaller pipe still works.
func growPipe(f *os.File, size int) {
	if raw, err := f.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) {
			if _, err := unix.FcntlInt(fd, unix.F_SETPIPE_SZ, size); err != nil {
				_, _ = unix.FcntlInt(fd, unix.F_SETPIPE_SZ, 1<<20)
			}
		})
	}
}
