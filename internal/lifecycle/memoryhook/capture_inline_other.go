//go:build !linux

package memoryhook

import "os"

// growPipe leaves the pipe's size to the system.
func growPipe(*os.File, int) {}
