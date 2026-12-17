// Package cairn embeds the repository's shared plugin renderer inputs.
package cairn

import (
	"embed"
	"io/fs"
)

//go:embed skills/cairn skills/cairn-coordinator integrations/opencode/plugin.js integrations/hermes/__init__.py integrations/hermes/commands.py integrations/hermes/commands-plugin.yaml integrations/hermes/controls.py integrations/hermes/coordination.py
var pluginAssets embed.FS

// PluginAssets returns an fs.FS containing the embedded plugin renderer inputs
// under their repository paths: skills/cairn, skills/cairn-coordinator and
// the OpenCode and Hermes adapters under integrations/.
func PluginAssets() fs.FS {
	return pluginAssets
}
