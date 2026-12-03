package localapi

import (
	"context"

	"github.com/halbritt/cairn/core"
)

// WriteCapabilitiesSchema versions the write capabilities a server declares.
const WriteCapabilitiesSchema = "cairn.write-capabilities/1"

// WriteCapabilities is the protocol for campaign write routing that this
// server binary speaks. Like the rest of the version reply it describes the
// binary and reads no database. A client that needs one of these uses it only
// on this evidence; a refusal or a missing endpoint is never read as the
// absence of a feature.
type WriteCapabilities struct {
	Schema string `json:"schema"`
	// Writer: the server reads the Cairn-Writer header.
	Writer bool `json:"writer"`
	// WorkstreamCheckpoint: the workstream-checkpoint operation is served. On
	// a database that lacks its schema the operation answers SCHEMA_MISMATCH.
	WorkstreamCheckpoint bool `json:"workstream_checkpoint"`
}

func CurrentWriteCapabilities() *WriteCapabilities {
	return &WriteCapabilities{Schema: WriteCapabilitiesSchema, Writer: true, WorkstreamCheckpoint: true}
}

// ServesWorkstreamCheckpoint reads the server's declaration. A server that
// predates the declaration answers the version operation without it, and only
// that absence selects the ordinary write. A declaration in a schema this
// client does not know is an error, never a reason to fall back.
func (c *Client) ServesWorkstreamCheckpoint(ctx context.Context) (bool, error) {
	var version VersionResponse
	if err := c.Call(ctx, "version", struct{}{}, &version); err != nil {
		return false, err
	}
	return version.WriteCapabilities.servesWorkstreamCheckpoint()
}

func (caps *WriteCapabilities) servesWorkstreamCheckpoint() (bool, error) {
	if caps == nil {
		return false, nil
	}
	if caps.Schema != WriteCapabilitiesSchema {
		return false, &core.Error{Code: "PROTOCOL_UNSUPPORTED", Message: "server declares write capabilities in a schema this client does not know: " + caps.Schema}
	}
	return caps.WorkstreamCheckpoint, nil
}
