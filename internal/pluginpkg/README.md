# Cairn plugin renderer

Call `pluginpkg.Render(source, opts)` with an asset filesystem containing
`skills/cairn/`, `skills/cairn-coordinator/` and, for OpenCode,
`integrations/opencode/plugin.js`. `cairn.PluginAssets()` returns the embedded
`fs.FS` in that shape. The renderer
takes the harness and access strings from the installation record, its ID, and
the stable absolute paths of `cairn` and `cairn-lifecycle`.

Write the returned `Packages` to one directory per package name. Each
`Files` map contains regular file contents keyed by slash-separated paths
relative to that package. Messaging access includes the coordinator skill.
Memory and read-only access use memory descriptions in their manifests, skill
front matter and agent metadata. The shared skill body retains its guarded
messaging sections. The installation record governs the tool and hook roles.

| Harness | Runtime package | Skill package |
| --- | --- | --- |
| Claude Code | Claude manifest, MCP config and command hooks | Claude manifest and skills |
| Codex | Codex manifest, MCP config and command hooks | Codex manifest and skills |
| Muse | Native manifest with MCP and argv hooks | Native manifest listing the skills |
| Antigravity (`agy`) | Antigravity manifest, MCP config and hooks | Antigravity manifest and skills |
| OpenCode | ES module package with the supplied adapter and its command vectors | ES module package with a generated skill registrar and the skill files |
| Hermes | Installed separately by the installer from the existing Python plugins | Agent Plugins 1.0 package with skills and MCP |

The MCP command is `cairn mcp --installation ID`. Native command hooks call
`cairn-lifecycle hook --installation ID --event EVENT`. The shell checks that
the executable is available before running it. Muse passes the shell and its
arguments as a vector and expresses its timeouts in milliseconds. The other
native formats use shell commands and seconds.

**Release dependency.** Ship these Linux packages only after CAIRN-1139 hands
capture off to a detached process on every harness. The hook returns after
handing off the save. Its timeout covers the handoff and any synchronous inbox
reply required by the event. Codex Stop stays synchronous for inbox replies.

OpenCode's adapter is copied byte for byte as `plugin.js`. The runtime
package's entry point is `package.js`, one line that selects the adapter's
package route; the skill package's entry point is its `plugin.js`. OpenCode 2
finds the entry of a plugin directory through `exports` in `package.json` and
ignores `main`, so each package names its entry in both. The package route
reads the single `cairn.json` file next to `plugin.js` (see
[OpenCode lifecycle](../../docs/opencode-lifecycle.md#installed-package)) and
says once when it is missing. The file is a JSON object with two arrays of
strings and the collection. In each array the first element is an absolute
executable path and the remaining elements are individual arguments.

```json
{
  "mcpCommand": ["/opt/cairn/bin/cairn", "mcp", "--installation", "opencode-example"],
  "hookCommand": ["/opt/cairn/bin/cairn-lifecycle", "hook", "--installation", "opencode-example"],
  "collection": "example-collection"
}
```

`collection` names the Cairn collection the permission check asks under, the
same resource the native adapter asserts, so saved approvals still match. It
holds 1-256 UTF-8 bytes without NUL and is neither blank nor `*` once
surrounding white space is removed. The renderer and the adapter apply the same
rule; `testdata/collections.json` holds the cases both tests check.

The adapter runs `mcpCommand` as given and appends `"--event", EVENT` to
`hookCommand` for each hook invocation. A failing hook command is named once
per fault until a call works again. Install the runtime and skill packages through
their own package roots.

For local Claude Code and Codex installations, call
`pluginpkg.RenderMarketplace(harness, name)` using the stable marketplace name
chosen by the installer. It returns the matching catalog with entries under
`./plugins/cairn` and `./plugins/cairn-skill`. The public Git catalogs carry the
Windows packages. Hook approvals remain with the harness and user.

The Linux runtime manifest version describes the package format. The installer
can update the checked generation without regenerating any package bytes as
long as it keeps the ID and program paths stable. Reinstall the skill package
when its bytes change so the harness refreshes its cached copy.

## Windows packages

`pluginpkg.RenderWindows(source)` returns repository-relative files for the
three existing `cairn-windows` packages and both public marketplace catalogs.
It renders the canonical skill tree with memory metadata, the Antigravity logo from
`docs/images/cairn.svg`, and the guides in [windows](windows/). The packages
use the existing Windows OpenSSH alias and a forced-command memory server.
The shared skill is now `cairn`, including in the Claude Code
`/cairn-windows:cairn` invocation. Bump the Windows manifest version when
publishing changed package contents so marketplace clients refresh them.

Regenerate the committed Windows files from the repository root.

```sh
go test ./internal/pluginpkg -run '^TestWindowsPackagesCurrent$' -args -update-windows-plugins
```

## Checks

The default Go tests compare every Linux file against snapshots and every
Windows file against the checked-in packages and catalogs. They also check
skill edit isolation and coordinator gating across all six harnesses. For an
intended Linux format change, regenerate the snapshots and review the diff.

```sh
go test ./internal/pluginpkg -run '^TestRenderedPackages$' -args -update-plugin-fixtures
```

Run the native validators against both packages for Claude Code, Antigravity
and Muse, and check the generated OpenCode skill registrar in Node.

```sh
mise run test:unit -- ./internal/pluginpkg -count=1 -v -args -validate-native-plugins -validate-opencode-skill
```

The validation uses disposable homes, no Cairn store and no model account.
It validates package structure and the generated skill registration. The
installed harness behavior belongs to the real-client check.
