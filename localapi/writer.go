package localapi

import (
	"encoding/base64"
	"encoding/json"

	"github.com/halbritt/cairn/core"
)

// WriterHeader names the registered session a managed client writes ordinary
// memory for: unpadded base64url of one core.MemoryWriter JSON object. It
// selects a session of the authenticated profile for campaign routing and is
// not a credential. It is transport metadata, so request bodies and their
// mutation identities are unchanged.
const WriterHeader = "Cairn-Writer"

const maxWriterEncoded = 1024

func EncodeWriter(w core.MemoryWriter) string {
	raw, err := json.Marshal(w)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeWriter(encoded string) (core.MemoryWriter, error) {
	var w core.MemoryWriter
	invalid := &core.Error{Code: "INVALID_REQUEST", Message: "invalid " + WriterHeader + " header"}
	if encoded == "" || len(encoded) > maxWriterEncoded {
		return w, invalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return w, invalid
	}
	if err = DecodeRequest(raw, &w); err != nil {
		return w, invalid
	}
	return w, nil
}

// ForWriter attributes this client's ordinary memory writes to a registered
// session of the same profile. The returned client shares the transport.
func (c *Client) ForWriter(w core.MemoryWriter) *Client {
	view := *c
	view.writer = EncodeWriter(w)
	return &view
}
