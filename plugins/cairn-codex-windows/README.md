# Cairn for Windows Codex

Use shared Cairn memory in native Windows Codex. The plugin connects using your Windows OpenSSH host alias `cairn-mcp`. Configure this alias for a verified host key and a dedicated identity whose public key runs a fixed `cairn mcp` command on the Cairn host. If Windows Claude Code already uses the Cairn plugin, Codex can use the same SSH alias.

The plugin ships the shared `cairn` skill and exposes memory tools over SSH.

For a new installation from GitHub, run the following in PowerShell.

```powershell
codex plugin marketplace add halbritt/cairn
codex plugin add cairn-windows@cairn
```

To update, run `codex plugin marketplace upgrade cairn` for the GitHub marketplace or pull the local checkout for a local marketplace. Then run `codex plugin add cairn-windows@cairn` again.

Open a fresh Codex session. Ask Codex to call `cairn_client_info` and check that `api.state` is `available`. Search for a known shareable note, then pull the matching result and check its body. To uninstall this plugin, run `codex plugin remove cairn-windows@cairn`.
