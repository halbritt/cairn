#!/usr/bin/env python3
"""Start a subscription-backed Claude documentarian in the current tab."""

import argparse
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import uuid


def check_subscription(claude):
    for name in (
        "ANTHROPIC_API_KEY",
        "ANTHROPIC_AUTH_TOKEN",
        "ANTHROPIC_BASE_URL",
        "ANTHROPIC_CUSTOM_HEADERS",
    ):
        if os.environ.get(name):
            raise ValueError(f"{name} overrides native subscription routing")
    for provider in (
        "BEDROCK", "VERTEX", "FOUNDRY", "GATEWAY", "MANTLE",
        "ANTHROPIC_AWS", "ANTHROPIC_GOOGLE_CLOUD",
    ):
        name = f"CLAUDE_CODE_USE_{provider}"
        if os.environ.get(name, "").strip().lower() not in ("", "0", "false", "no", "off"):
            raise ValueError(f"{name} selects an alternate provider")

    try:
        status = subprocess.run(
            [claude, "auth", "status", "--json"],
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=15,
            check=True,
        )
        auth = json.loads(status.stdout)
    except subprocess.CalledProcessError as error:
        raise ValueError(
            f"Claude subscription authentication check exited with {error.returncode}"
        ) from None
    except subprocess.TimeoutExpired:
        raise ValueError("Claude subscription authentication check timed out") from None
    except (json.JSONDecodeError, UnicodeDecodeError):
        raise ValueError("Claude authentication status is not valid JSON") from None

    if not isinstance(auth, dict) or (
        auth.get("loggedIn") is not True
        or auth.get("authMethod") != "claude.ai"
        or auth.get("apiProvider") != "firstParty"
        or auth.get("apiKeySource")
    ):
        raise ValueError("Claude did not report a signed-in first-party subscription")


def editor_settings(cairn, args):
    command = [cairn, "agent", "--socket", os.path.abspath(args.socket),
               "--token-file", os.path.abspath(args.token_file),
               "claude-documentarian-stop-failure", "--repo", args.repo,
               "--campaign", args.campaign]
    if args.coordination_state_root:
        command.extend(["--coordination-state-root", os.path.abspath(args.coordination_state_root)])
    return {"hooks": {"StopFailure": [{
        "matcher": "authentication_failed|oauth_org_not_allowed|verification_required|account_on_hold|billing_error|rate_limit",
        "hooks": [{"type": "command", "command": shlex.join(command), "timeout": 8}],
    }]}}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--campaign", required=True, help="Cairn campaign name")
    parser.add_argument("--socket", required=True, help="provisioned Cairn API socket")
    parser.add_argument("--token-file", required=True, help="existing Cairn profile token file")
    parser.add_argument("--repo", required=True, help="provisioned Cairn collection")
    parser.add_argument("--claude", default="claude", help="existing Claude executable or subscription wrapper")
    parser.add_argument("--cairn", default="cairn", help="released Cairn executable")
    parser.add_argument("--coordination-state-root", help="existing state root if the facade uses a custom binding")
    args = parser.parse_args()
    if not re.fullmatch(r"[A-Za-z0-9_.-]{1,64}", args.campaign):
        parser.error("use a campaign name of 1–64 ASCII letters, digits, dots, hyphens or underscores")
    if not args.repo:
        parser.error("specify the provisioned Cairn collection")
    claude = shutil.which(args.claude)
    cairn = shutil.which(args.cairn)
    if not claude or not cairn:
        parser.error("the selected Claude and Cairn executables must be available")

    facade = f"cairn-doc-{uuid.uuid4().hex[:12]}"
    mcp_args = [
        "mcp",
        "--socket", os.path.abspath(args.socket),
        "--token-file", os.path.abspath(args.token_file),
        "--repo", args.repo,
        "--task", f"campaign/{args.campaign}",
        "--run", facade,
        "--client-harness", "claude",
        "--messaging", "--documentarian",
    ]
    if args.coordination_state_root:
        mcp_args.extend(["--coordination-state-root", os.path.abspath(args.coordination_state_root)])
    cairn = os.path.abspath(cairn)
    if any("${" in value for value in [cairn, *mcp_args]):
        parser.error("Claude MCP command paths and arguments cannot contain environment expansions")
    mcp_config = json.dumps({"mcpServers": {
        facade: {"type": "stdio", "command": cairn, "args": mcp_args},
    }})

    try:
        role = Path(__file__).with_name("role-prompt.md").read_text(encoding="utf-8")
        check_subscription(claude)
        os.execv(claude, [
            claude, "--model", "claude-sonnet-4-6", "--effort", "medium",
            "--append-system-prompt", f"{role}\nAssigned campaign is {args.campaign}.",
            "--dangerously-load-development-channels=server:cairn-events",
            "--mcp-config", mcp_config,
            "--settings", json.dumps(editor_settings(cairn, args)),
        ])
    except (OSError, ValueError) as error:
        parser.exit(1, f"{parser.prog}: {error}\n")


if __name__ == "__main__":
    main()
