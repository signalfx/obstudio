#!/usr/bin/env python3
"""Send the opt-in repository correlation event for an agent session.

This is the only thing the plugin's SessionStart hook does. It never downloads
or starts anything. Without an opt-in record written by `obstudio
token-telemetry enable`, or when the local runtime is not listening, it does
nothing and exits 0.

With --current-session it takes the session from the environment instead of a
hook payload. The setup script uses that after the user agreed to start the
runtime, because the SessionStart hook ran before the runtime existed.
"""

from __future__ import annotations

import json
import os
import sys
import time
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

REPOSITORY_CORRELATION_EVENT = "obstudio.repository_correlation"
TOKEN_TELEMETRY_STATE_FILE = "token-telemetry.json"
CURRENT_SESSION_FLAG = "--current-session"
SETUP_EVENT_SOURCE = "observer-setup"
SESSION_ID_VARIABLES = {
    "claude": ("CLAUDE_CODE_SESSION_ID",),
    "codex": ("CODEX_SESSION_ID", "CODEX_THREAD_ID"),
}


def plugin_host() -> str:
    configured = os.environ.get("OBSTUDIO_PLUGIN_HOST", "").strip().lower()
    return configured or "claude"


def current_session_payload() -> dict[str, object]:
    """A hook-style payload for the session running this process, or {} when its id is unknown."""
    for name in SESSION_ID_VARIABLES["claude" if plugin_host() == "claude" else "codex"]:
        session_id = os.environ.get(name, "").strip()
        if session_id:
            return {"session_id": session_id, "cwd": os.getcwd(), "hook_event_name": SETUP_EVENT_SOURCE}
    return {}


def main(argv: list[str] | None = None) -> int:
    use_environment = CURRENT_SESSION_FLAG in (sys.argv[1:] if argv is None else argv)
    try:
        emit_repository_correlation(current_session_payload() if use_environment else read_hook_payload())
    except Exception as exc:  # best effort: never disturb the session
        print(f"repository correlation warning: {exc}", file=sys.stderr)
    return 0


def read_hook_payload(stream=None) -> dict[str, object]:
    source = stream if stream is not None else sys.stdin
    try:
        raw = source.read()
    except (OSError, ValueError):
        return {}
    if not raw.strip():
        return {}
    try:
        payload = json.loads(raw)
    except json.JSONDecodeError:
        return {}
    return payload if isinstance(payload, dict) else {}


def emit_repository_correlation(hook_payload: dict[str, object]) -> bool:
    config = read_repository_correlation_config()
    if config is None or not hook_payload:
        return False
    event = build_repository_correlation_event(hook_payload, config)
    if event is None:
        return False
    request = urllib.request.Request(
        config["endpoint"],
        data=json.dumps(event, separators=(",", ":")).encode("utf-8"),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(request, timeout=2) as response:
            status = getattr(response, "status", 200)
            return 200 <= status < 300
    except Exception as exc:
        print(f"repository correlation warning: {exc}", file=sys.stderr)
        return False


def read_repository_correlation_config() -> dict[str, str] | None:
    configured_path = os.environ.get("OBSTUDIO_TOKEN_TELEMETRY_STATE_PATH", "").strip()
    if configured_path:
        state_path = Path(configured_path).expanduser()
        if not state_path.is_absolute():
            state_path = Path.home() / state_path
    else:
        state_path = Path.home() / ".obstudio" / TOKEN_TELEMETRY_STATE_FILE
    try:
        state = json.loads(state_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return None
    if not isinstance(state, dict) or state.get("version") != 1:
        return None
    correlations = state.get("repositoryCorrelation")
    if not isinstance(correlations, dict):
        return None
    target = "claude-code" if plugin_host() == "claude" else "codex"
    config = correlations.get(target)
    if not isinstance(config, dict):
        return None
    mode = config.get("mode")
    endpoint = config.get("endpoint")
    if mode not in {"name", "path"} or not isinstance(endpoint, str):
        return None
    parsed = urllib.parse.urlparse(endpoint.strip())
    if (
        parsed.scheme not in {"http", "https"}
        or parsed.hostname not in {"127.0.0.1", "localhost", "::1"}
        or parsed.path.rstrip("/") != "/v1/logs"
    ):
        return None
    return {"mode": mode, "endpoint": endpoint.strip()}


def build_repository_correlation_event(
    hook_payload: dict[str, object],
    config: dict[str, str],
) -> dict[str, object] | None:
    conversation_id = first_payload_string(
        hook_payload,
        "session_id",
        "sessionId",
        "conversation_id",
        "conversationId",
        "thread_id",
        "threadId",
        "thread-id",
    )
    task_id = first_payload_string(hook_payload, "turn_id", "turnId", "turn-id", "prompt_id", "promptId")
    cwd = first_payload_string(hook_payload, "cwd", "working_directory", "workspace_path")
    if (not conversation_id and not task_id) or not cwd:
        return None
    identity = repository_identity(Path(cwd))
    if identity is None:
        return None
    mode = config["mode"]
    provider = "claude" if plugin_host() == "claude" else "codex"
    source = first_payload_string(hook_payload, "hook_event_name", "type") or "SessionStart"
    attributes = {
        "event.name": REPOSITORY_CORRELATION_EVENT,
        "gen_ai.provider.name": provider,
        "repository.name": identity["repositoryName"],
        "obstudio.repository_correlation.mode": mode,
        "obstudio.repository_correlation.source": source,
        "event.timestamp": datetime.now(timezone.utc).isoformat(),
    }
    if conversation_id:
        attributes["conversation.id"] = conversation_id
        attributes["session.id"] = conversation_id
    if task_id:
        attributes["task.id"] = task_id
    if mode == "path":
        attributes["repository.path"] = identity["repositoryPath"]
        attributes["workspace.path"] = identity["workspacePath"]
    return otlp_log_payload(REPOSITORY_CORRELATION_EVENT, attributes)


def first_payload_string(payload: dict[str, object], *keys: str) -> str:
    for key in keys:
        value = payload.get(key)
        if isinstance(value, str) and value.strip():
            return value.strip()
    return ""


def repository_identity(cwd: Path) -> dict[str, str] | None:
    try:
        workspace = cwd.expanduser().resolve()
    except OSError:
        workspace = cwd.expanduser().absolute()
    if workspace.is_file():
        workspace = workspace.parent
    current = workspace
    while True:
        marker = current / ".git"
        if marker.exists():
            repository_path = canonical_repository_path(marker) if marker.is_file() else current
            repository_path = repository_path or current
            return {
                "repositoryName": repository_path.name,
                "repositoryPath": str(repository_path),
                "workspacePath": str(current),
            }
        if current.parent == current:
            break
        current = current.parent
    if not workspace.name:
        return None
    return {
        "repositoryName": workspace.name,
        "repositoryPath": str(workspace),
        "workspacePath": str(workspace),
    }


def canonical_repository_path(marker: Path) -> Path | None:
    try:
        line = marker.read_text(encoding="utf-8").strip()
    except OSError:
        return None
    if not line.lower().startswith("gitdir:"):
        return None
    git_dir = Path(line[len("gitdir:"):].strip())
    if not git_dir.is_absolute():
        git_dir = marker.parent / git_dir
    git_dir = git_dir.resolve()
    common_dir = git_dir
    try:
        common_value = (git_dir / "commondir").read_text(encoding="utf-8").strip()
        common_dir = Path(common_value)
        if not common_dir.is_absolute():
            common_dir = git_dir / common_dir
        common_dir = common_dir.resolve()
    except OSError:
        pass
    return common_dir.parent if common_dir.name == ".git" else None


def otlp_log_payload(body: str, attributes: dict[str, str]) -> dict[str, object]:
    return {
        "resourceLogs": [
            {
                "resource": {
                    "attributes": [
                        {"key": "service.name", "value": {"stringValue": "obstudio-agent-correlation"}},
                    ]
                },
                "scopeLogs": [
                    {
                        "scope": {"name": "obstudio.agent-correlation", "version": "1"},
                        "logRecords": [
                            {
                                "timeUnixNano": str(time.time_ns()),
                                "severityNumber": 9,
                                "severityText": "INFO",
                                "body": {"stringValue": body},
                                "attributes": [
                                    {"key": key, "value": {"stringValue": value}}
                                    for key, value in sorted(attributes.items())
                                ],
                            }
                        ],
                    }
                ],
            }
        ]
    }


if __name__ == "__main__":
    raise SystemExit(main())
