#!/usr/bin/env python3
"""Use the pinned Serena server via its local MCP stdio transport."""
import argparse
import json
import math
import os
from pathlib import Path
import re
import shutil
import sys
import tempfile

import anyio
from mcp import ClientSession, StdioServerParameters, types
from mcp.client.stdio import stdio_client

SESSION = re.compile(r"Your Serena session id is `([^`]+)`")
RESERVED = {"activate_project", "remove_project", "open_dashboard"}
IGNORED = [
    "**/.local", "**/.local/**", "**/.pilot", "**/.pilot/**",
    "**/.env", "**/.env.*", "**/.envrc", "**/secrets", "**/secrets/**",
    "**/*.pem", "**/*.key", "**/*.p12", "**/*.pfx", "**/id_rsa", "**/id_ed25519",
]


class BridgeError(Exception):
    pass


async def request(label, timeout, operation, *args, **kwargs):
    try:
        with anyio.fail_after(timeout):
            return await operation(*args, **kwargs)
    except TimeoutError as error:
        raise BridgeError(f"{label}: exceeded {timeout:g}s") from error


async def discover(session, timeout):
    tools = {}
    seen = set()
    params = None
    while True:
        page = await request("tools/list", timeout, session.list_tools, params=params)
        tools.update((tool.name, tool) for tool in page.tools)
        cursor = page.next_cursor
        if not cursor:
            return tools
        if cursor in seen:
            raise BridgeError("tools/list: server repeated the pagination cursor")
        seen.add(cursor)
        params = types.PaginatedRequestParams(cursor=cursor)


def lookup(tools, name):
    if name not in tools:
        available = ", ".join(sorted(set(tools) - RESERVED))
        raise BridgeError(f"Tool {name!r} is unavailable. Available tools: {available}")
    return tools[name]


async def invoke(session, tool, arguments, session_id, timeout):
    # Handle tools and REPL interfaces without requiring callers to copy a
    # short-lived Serena session token out of the bootstrap prompt.
    arguments = dict(arguments)
    if "session" in tool.input_schema.get("properties", {}):
        if session_id:
            arguments["session"] = session_id
        elif "session" in tool.input_schema.get("required", []):
            raise BridgeError(f"{tool.name}: Serena did not provide a session ID")
    response = await request(tool.name, timeout, session.call_tool, tool.name, arguments)
    if response.is_error:
        detail = "\n".join(item.text for item in response.content if item.type == "text")
        raise BridgeError(f"{tool.name}: MCP isError: {detail or '(no text returned)'}")
    return response


def result_json(result):
    return result.model_dump(by_alias=True, exclude_none=True, mode="json")


async def connect(options, project, calls, state):
    root = Path(os.environ.get("SERENA_CLOUD_ROOT", "/workspace/work/serena-cloud")).resolve()
    if root.is_relative_to(project):
        raise BridgeError("SERENA_CLOUD_ROOT must be outside the project")
    server = root / "venv/bin/serena"
    if not os.access(server, os.X_OK):
        raise BridgeError(f"Serena executable missing at {server}. Run install.sh.")
    project_data = state / "project-data"
    project_data.mkdir()
    shutil.copyfile(project / ".serena/project.yml", project_data / "project.yml")
    # JSON is a YAML subset. Serena merges this global ignore list with project rules.
    (state / "serena_config.yml").write_text(json.dumps({
        "ignored_paths": IGNORED, "projects": [], "agent_interface": options.interface,
        "web_dashboard": False, "gui_log_window": False,
        "project_serena_folder_location": str(project_data),
    }), encoding="utf-8")
    env = {
        "SERENA_HOME": str(state),
        "PATH": f"{root}/bin:{root}/go/bin:{os.defpath}",
        "NO_COLOR": "1",
        "GOPATH": str(root / "gopath"),
        "GOCACHE": str(root / "gocache"),
        "XDG_CACHE_HOME": str(root / "cache"),
        "GOTOOLCHAIN": "local",
        "GOTELEMETRY": "off",
    }
    # Keep network routing and certificate configuration, without forwarding
    # arbitrary environment variables or application credentials.
    for key in ("HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy",
                "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "GOPROXY", "GOSUMDB"):
        if key in os.environ:
            env[key] = os.environ[key]
    params = StdioServerParameters(
        command=str(server), cwd=str(state), env=env,
        args=["start-mcp-server", "--context", "codex", "--agent-interface", options.interface,
              "--transport", "stdio", "--enable-web-dashboard", "false",
              "--enable-gui-log-window", "false"],
    )
    timeout = options.timeout
    with (state / "stderr.log").open("w") as log:
        async with stdio_client(params, errlog=log) as (reader, writer):
            async with ClientSession(reader, writer) as session:
                initial = await request("initialize", timeout, session.initialize)
                instructions = initial.instructions or ""
                tools = await discover(session, timeout)
                tool = tools.get("initial_instructions")
                if tool:
                    result = await invoke(session, tool, {}, None, timeout)
                    instructions += "\n" + "\n".join(
                        item.text for item in result.content if item.type == "text"
                    )
                ids = SESSION.findall(instructions)
                session_id = ids[-1] if ids else None
                activation = await invoke(session, lookup(tools, "activate_project"),
                                          {"project": str(project)}, session_id, timeout)
                if options.command == "instructions":
                    return {"instructions": instructions.strip(), "activation": result_json(activation)}

                output = []
                tools = await discover(session, timeout)
                if options.command == "list":
                    return [result_json(tools[name]) for name in sorted(set(tools) - RESERVED)]
                if options.command == "schema":
                    return result_json(lookup(tools, options.name))
                for index, (name, arguments) in enumerate(calls):
                    if index:
                        tools = await discover(session, timeout)
                    result = await invoke(session, lookup(tools, name), arguments, session_id, timeout)
                    output.append({"name": name, "result": result_json(result)})
                return output if options.command == "batch" else output[0]["result"]


def parse_calls(options):
    if options.command == "batch":
        source = sys.stdin.read() if options.file == "-" else Path(options.file).read_text(encoding="utf-8")
        batch = json.loads(source)
        if not isinstance(batch, list) or not batch:
            raise BridgeError("Batch must be a nonempty JSON array of {name, arguments} objects")
    elif options.command == "call":
        batch = [{"name": options.name, "arguments": json.loads(options.arguments)}]
    else:
        batch = []
    calls = []
    for index, entry in enumerate(batch, 1):
        if not isinstance(entry, dict) or set(entry) - {"name", "arguments"}:
            raise BridgeError(f"Call {index}: expected {{name, arguments}}")
        name, arguments = entry.get("name"), entry.get("arguments", {})
        if not isinstance(name, str) or not name or not isinstance(arguments, dict):
            raise BridgeError(f"Call {index}: expected a tool name and a JSON object for arguments")
        calls.append((name, arguments))
    names = [name for name, _ in calls]
    if options.command == "schema":
        names.append(options.name)
    if reserved := RESERVED.intersection(names):
        raise BridgeError(f"Reserved by the bridge: {', '.join(sorted(reserved))}")
    return calls


def describe(error):
    # SDK task groups can wrap an error in more than one ExceptionGroup.
    if isinstance(error, BaseExceptionGroup):
        return "; ".join(describe(child) for child in error.exceptions)
    return str(error) or type(error).__name__


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project", required=True, type=Path)
    parser.add_argument("--interface", choices=("tools", "repl"), default="tools")
    parser.add_argument("--timeout", type=float, default=60, help="seconds per MCP request")
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("list")
    commands.add_parser("instructions")
    commands.add_parser("schema").add_argument("name")
    call = commands.add_parser("call")
    call.add_argument("name")
    call.add_argument("arguments", nargs="?", default="{}")
    commands.add_parser("batch").add_argument("file", help="JSON file or - for stdin")
    options = parser.parse_args()
    if not (math.isfinite(options.timeout) and options.timeout > 0):
        parser.error("--timeout must be a finite positive number")
    try:
        calls = parse_calls(options)
        project = options.project.resolve(strict=True)
        if not (project / ".serena/project.yml").is_file():
            raise BridgeError(f"Missing {project}/.serena/project.yml. Use a configured project.")
        with tempfile.TemporaryDirectory(prefix="serena-bridge-") as directory:
            result = anyio.run(connect, options, project, calls, Path(directory))
        print(json.dumps(result, ensure_ascii=False, indent=2))
    except KeyboardInterrupt:
        print("serena-bridge: interrupted", file=sys.stderr)
        return 130
    except Exception as error:
        print(f"serena-bridge: {describe(error)}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
