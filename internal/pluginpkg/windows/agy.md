# Cairn for Windows Antigravity

Use shared Cairn memory in native Windows Antigravity (Desktop or CLI). The plugin connects using your Windows OpenSSH host alias `cairn-mcp`. Configure this alias for a verified host key and a dedicated identity whose public key runs a fixed `cairn mcp` command on the Cairn host. The token stays on that host. If Windows Claude Code or Codex already uses the Cairn plugin, Antigravity can reuse the same SSH alias.

The plugin ships the shared `cairn` skill and exposes memory tools over SSH.

From a local checkout of the Cairn repository, install in PowerShell:

With Antigravity CLI (`agy`):

```powershell
agy plugin install .\plugins\cairn-antigravity-windows
```

With Antigravity Desktop (user plugins directory):

```powershell
$dst = Join-Path $env:USERPROFILE ".gemini\config\plugins\cairn-windows"
if (Test-Path $dst) { Remove-Item -Recurse -Force $dst }
New-Item -ItemType Directory -Force -Path (Split-Path $dst) | Out-Null
Copy-Item -Recurse .\plugins\cairn-antigravity-windows $dst
```

To update an existing installation, pull the latest checkout and repeat the installation steps for your client.

Open a fresh Antigravity conversation (or restart Antigravity Desktop if the plugin does not appear immediately under **Plugins > Installed**). Ask Antigravity to call `cairn_client_info` and check that `api.state` is `available`. Search for a known shareable note, then pull the matching result and check its body.

To disable or uninstall this plugin, use **Plugins > Installed > Cairn for Windows** in Antigravity Desktop, run `agy plugin disable cairn-windows` or `agy plugin uninstall cairn-windows`, or remove `%USERPROFILE%\.gemini\config\plugins\cairn-windows`.
