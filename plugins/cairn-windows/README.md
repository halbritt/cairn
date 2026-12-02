# Cairn for Windows Claude Code

Search and maintain shared Cairn memory from native Windows Claude Code. The plugin launches Windows OpenSSH and uses Cairn's MCP process on the SSH host. The token stays on that host.

Configure the Windows OpenSSH host alias `cairn-mcp` with the Cairn host, login, and dedicated identity file. Verify and trust the host key under that login's Windows account first. On the Cairn host, bind the matching public key to a fixed `cairn mcp` command with `restrict,command="..."` in `authorized_keys`. The client requests `exit 1` so an unrestricted key closes the connection immediately. A forced command ignores this request and starts MCP.

From a checkout of this repository, run in PowerShell:

```powershell
claude plugin marketplace add .
claude plugin install cairn-windows@cairn --scope user
```

In a fresh Claude Code session, open `/mcp` to check `plugin:cairn-windows:cairn`. Use `/cairn-windows:memory` to find and read a known shareable note. To disable the plugin, run `claude plugin disable cairn-windows@cairn --scope user`.
