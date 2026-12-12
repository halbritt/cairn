// Package collection defines the collection names used by local API profiles.
package collection

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidName checks the exact identifier. Even names that look like paths
// must match the provisioned collection byte for byte.
func ValidName(name string) bool {
	return name != "" && name != "*" && len(name) <= 256 && utf8.ValidString(name) &&
		strings.TrimSpace(name) == name && !strings.ContainsFunc(name, unicode.IsControl)
}
