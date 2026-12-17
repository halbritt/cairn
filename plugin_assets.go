// Package cairn embeds the repository's shared plugin renderer inputs.
package cairn

import (
	"embed"
	"io/fs"
)

//go:embed skills/cairn skills/cairn-coordinator integrations/opencode/plugin.js
var pluginAssets embed.FS

// PluginAssets returns an fs.FS containing the embedded plugin renderer inputs
// under their repository paths: skills/cairn, skills/cairn-coordinator and
// integrations/opencode/plugin.js.
func PluginAssets() fs.FS {
	return pluginAssets
}
