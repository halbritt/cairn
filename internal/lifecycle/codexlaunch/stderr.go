package codexlaunch

import (
	"fmt"
	"io"
	"os"
)

// serverStderr is written only by os/exec's stderr copier and read after
// Wait. Logs can contain full commands. Keep only a bounded tail in memory
// during the session, and never replay its bytes on the terminal.
type serverStderr []byte

func (s *serverStderr) Write(p []byte) (int, error) {
	const limit = 16 * 1024
	n := len(p)
	if n >= limit {
		*s = append((*s)[:0], p[n-limit:]...)
	} else {
		if excess := len(*s) + n - limit; excess > 0 {
			copy(*s, (*s)[excess:])
			*s = (*s)[:limit-n]
		}
		*s = append(*s, p...)
	}
	return n, nil
}

func (s serverStderr) save(dir string, diagnostic io.Writer) {
	if len(s) == 0 {
		return
	}
	file, err := os.CreateTemp(dir, "codex-server-*.log")
	if err == nil {
		_, err = file.Write(s)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(file.Name())
		}
	}
	if err != nil {
		fmt.Fprintf(diagnostic, "cairn codex launcher: cannot save server diagnostics: %v\n", err)
		return
	}
	fmt.Fprintf(diagnostic, "cairn codex launcher: private server diagnostics: %s\n", file.Name())
}
