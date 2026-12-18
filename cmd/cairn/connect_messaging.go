package main

import (
	"os"
	"path/filepath"
)

// connectMessaging says how to add messaging (session registration and
// native inbox delivery) for the client this receipt connected. Connect
// serves memory tools only. The Cairn plugin for the same account and hosted
// profile adds messaging, but it keeps an existing memory-only Cairn entry
// memory-only (it never widens access), so the steps undo this connection
// first. Nothing here runs; the user decides.
func connectMessaging(stateDir string, receipt connectReceipt) map[string]any {
	result := map[string]any{"available": false}
	if receipt.Source.Kind != "profile" {
		result["reason"] = "a practice profile is for a memory trial and cannot be used by the Cairn plugin; connect with a hosted profile (--profile NAME --collection NAME) to set up messaging"
		return result
	}
	if !receipt.Changed {
		result["reason"] = "connect did not write the existing cairn entry, so it cannot undo it; the plugin keeps that entry memory-only. Remove it with the client's own tools before cairn plugin install"
		return result
	}
	home, scope, approve := receipt.Home, "", ""
	switch receipt.Client {
	case "codex":
		scope = "Same scope as this connection: every project opened with CODEX_HOME=" + home + "."
		approve = "start Codex with CODEX_HOME=" + connectShellWord(home) + ", open /hooks and approve the Cairn hooks"
	case "claude":
		// connect takes the directory holding .claude.json; the plugin takes
		// the Claude Code configuration directory.
		if user, err := os.UserHomeDir(); err == nil && filepath.Clean(user) == home {
			home = filepath.Join(home, ".claude")
		}
		scope = "Wider than this connection: the plugin serves every project of the Claude Code account " + home + ", not only " + receipt.Project + "."
		approve = "Claude Code approves the plugin hooks itself; nothing to approve"
	default:
		return result
	}
	harness := receipt.Client
	homeWord := connectShellWord(home)
	result["available"] = true
	result["effect"] = "This connection serves memory tools only. The Cairn plugin for the same profile and collection adds session registration and native inbox delivery. It keeps an existing memory-only Cairn entry memory-only, so undo this connection first. " + scope
	result["steps"] = []string{
		"cairn connect undo --state-dir " + connectShellWord(stateDir) + " --receipt " + receipt.ReceiptID,
		"cairn plugin install " + harness + " --home " + homeWord + " --profile " + connectShellWord(receipt.Source.Profile) + " --collection " + connectShellWord(receipt.Source.Collection),
		approve,
		"cairn plugin status (expect access messaging, inbox true; if the state is pending, run cairn plugin switch " + harness + " --home " + homeWord + ")",
		"restart the client's sessions",
	}
	result["if_refused"] = "plugin install names the setting it cannot carry over and changes nothing; resolve it, or reconnect memory with cairn connect preview and apply as before. To remove the plugin later: cairn plugin undo " + harness + " --home " + homeWord
	return result
}
