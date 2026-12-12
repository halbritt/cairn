package campaignlaunch

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// CheckProfiles is offline. At bind time the API must also authenticate the
// native profile against the exact agent and execution returned by the hook.
func CheckProfiles(cfg Config) error {
	var first os.FileInfo
	for _, item := range []struct{ field, path string }{{"token_file", cfg.TokenFile}, {"session_token_file", cfg.SessionTokenFile}} {
		if !filepath.IsAbs(item.path) || filepath.Clean(item.path) != item.path {
			return fmt.Errorf("%s requires a canonical absolute path", item.field)
		}
		info, err := os.Lstat(item.path)
		if err != nil {
			return fmt.Errorf("%s: %w", item.field, err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Mode().Perm()&0400 == 0 || info.Size() == 0 || info.Size() > 512 {
			return fmt.Errorf("%s must be a readable, nonempty, owner-only token file", item.field)
		}
		if first != nil && os.SameFile(first, info) {
			return fmt.Errorf("session_token_file must be distinct from the launcher token_file")
		}
		first = info
	}
	return nil
}
