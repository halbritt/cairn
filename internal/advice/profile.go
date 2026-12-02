package advice

import "time"

// Profile represents a registered immutable advice provider configuration stored in PostgreSQL.
type Profile struct {
	Name                   string    `json:"name"`
	Route                  string    `json:"route"`
	ExecutablePath         string    `json:"executable_path"`
	BinarySHA256           string    `json:"binary_sha256"`
	ExpectedUpstreamCommit string    `json:"expected_upstream_commit"`
	ExpectedPatchSHA256    string    `json:"expected_patch_sha256"`
	CodexHome              string    `json:"codex_home"`
	Model                  string    `json:"model"`
	TimeoutMs              int64     `json:"timeout_ms,omitempty"`
	MaxOutputBytes         int64     `json:"max_output_bytes,omitempty"`
	CreatedAt              time.Time `json:"created_at,omitempty"`
}
