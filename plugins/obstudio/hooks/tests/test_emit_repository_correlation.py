import importlib.util
import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock


def load_emit_module():
    script_path = Path(__file__).resolve().parents[1] / "emit_repository_correlation.py"
    spec = importlib.util.spec_from_file_location("emit_repository_correlation", script_path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"could not load {script_path}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


EMIT = load_emit_module()


class RepositoryCorrelationTest(unittest.TestCase):
    def test_reads_only_object_hook_payloads(self):
        self.assertEqual(
            EMIT.read_hook_payload(io.StringIO('{"session_id":"session-1"}')),
            {"session_id": "session-1"},
        )
        self.assertEqual(EMIT.read_hook_payload(io.StringIO("[1,2,3]")), {})
        self.assertEqual(EMIT.read_hook_payload(io.StringIO("{")), {})

    def test_reads_opt_in_repository_correlation_without_requiring_provider_ownership(self):
        with tempfile.TemporaryDirectory() as tempdir:
            state_path = Path(tempdir) / "token-telemetry.json"
            state_path.write_text(
                json.dumps(
                    {
                        "version": 1,
                        "repositoryCorrelation": {
                            "claude-code": {
                                "mode": "path",
                                "endpoint": "http://127.0.0.1:4318/v1/logs",
                            }
                        },
                    }
                ),
                encoding="utf-8",
            )
            with mock.patch.dict(
                os.environ,
                {
                    "OBSTUDIO_PLUGIN_HOST": "claude",
                    "OBSTUDIO_TOKEN_TELEMETRY_STATE_PATH": str(state_path),
                },
                clear=True,
            ):
                self.assertEqual(
                    EMIT.read_repository_correlation_config(),
                    {"mode": "path", "endpoint": "http://127.0.0.1:4318/v1/logs"},
                )

    def test_resolves_relative_repository_correlation_state_from_user_home(self):
        with tempfile.TemporaryDirectory() as tempdir:
            home = Path(tempdir)
            state_path = home / "state" / "token-telemetry.json"
            state_path.parent.mkdir()
            state_path.write_text(
                json.dumps(
                    {
                        "version": 1,
                        "repositoryCorrelation": {
                            "codex": {
                                "mode": "name",
                                "endpoint": "http://localhost:4318/v1/logs",
                            }
                        },
                    }
                ),
                encoding="utf-8",
            )
            with (
                mock.patch.dict(
                    os.environ,
                    {
                        "OBSTUDIO_PLUGIN_HOST": "codex",
                        "OBSTUDIO_TOKEN_TELEMETRY_STATE_PATH": "state/token-telemetry.json",
                    },
                    clear=True,
                ),
                mock.patch.object(EMIT.Path, "home", return_value=home),
            ):
                self.assertEqual(
                    EMIT.read_repository_correlation_config(),
                    {"mode": "name", "endpoint": "http://localhost:4318/v1/logs"},
                )

    def test_rejects_remote_path_correlation_endpoint(self):
        with tempfile.TemporaryDirectory() as tempdir:
            state_path = Path(tempdir) / "token-telemetry.json"
            state_path.write_text(
                json.dumps(
                    {
                        "version": 1,
                        "repositoryCorrelation": {
                            "codex": {
                                "mode": "path",
                                "endpoint": "https://telemetry.example/v1/logs",
                            }
                        },
                    }
                ),
                encoding="utf-8",
            )
            with mock.patch.dict(
                os.environ,
                {
                    "OBSTUDIO_PLUGIN_HOST": "codex",
                    "OBSTUDIO_TOKEN_TELEMETRY_STATE_PATH": str(state_path),
                },
                clear=True,
            ):
                self.assertIsNone(EMIT.read_repository_correlation_config())

    def test_builds_content_free_claude_repository_event(self):
        with tempfile.TemporaryDirectory() as tempdir:
            repository = Path(tempdir) / "entity-model-service"
            workspace = repository / "internal" / "entity"
            (repository / ".git").mkdir(parents=True)
            workspace.mkdir(parents=True)
            payload = {
                "session_id": "session-1",
                "cwd": str(workspace),
                "hook_event_name": "SessionStart",
                "prompt": "must not be exported",
            }
            with mock.patch.dict(os.environ, {"OBSTUDIO_PLUGIN_HOST": "claude"}, clear=True):
                event = EMIT.build_repository_correlation_event(
                    payload,
                    {"mode": "path", "endpoint": "http://127.0.0.1:4318/v1/logs"},
                )

        self.assertIsNotNone(event)
        encoded = json.dumps(event)
        self.assertNotIn("must not be exported", encoded)
        record = event["resourceLogs"][0]["scopeLogs"][0]["logRecords"][0]
        attributes = {
            item["key"]: item["value"]["stringValue"]
            for item in record["attributes"]
        }
        self.assertEqual(attributes["gen_ai.provider.name"], "claude")
        self.assertEqual(attributes["conversation.id"], "session-1")
        self.assertEqual(attributes["repository.name"], "entity-model-service")
        self.assertEqual(attributes["repository.path"], str(repository.resolve()))
        self.assertEqual(attributes["workspace.path"], str(repository.resolve()))

    def test_name_mode_does_not_export_paths(self):
        with tempfile.TemporaryDirectory() as tempdir:
            repository = Path(tempdir) / "entity-model-service"
            (repository / ".git").mkdir(parents=True)
            with mock.patch.dict(os.environ, {"OBSTUDIO_PLUGIN_HOST": "codex"}, clear=True):
                event = EMIT.build_repository_correlation_event(
                    {"session_id": "thread-1", "cwd": str(repository)},
                    {"mode": "name", "endpoint": "http://localhost:4318/v1/logs"},
                )

        encoded = json.dumps(event)
        self.assertIn("entity-model-service", encoded)
        self.assertNotIn(str(repository), encoded)
        self.assertNotIn("repository.path", encoded)
        self.assertNotIn("workspace.path", encoded)

    def test_emits_repository_event_to_configured_local_otlp_endpoint(self):
        class FakeResponse(io.BytesIO):
            status = 200

            def __enter__(self):
                return self

            def __exit__(self, exc_type, exc, tb):
                return False

        with tempfile.TemporaryDirectory() as tempdir:
            repository = Path(tempdir) / "service"
            (repository / ".git").mkdir(parents=True)
            config = {"mode": "path", "endpoint": "http://127.0.0.1:4318/v1/logs"}
            opener = mock.Mock()
            opener.open.return_value = FakeResponse()
            with (
                mock.patch.dict(os.environ, {"OBSTUDIO_PLUGIN_HOST": "claude"}, clear=True),
                mock.patch.object(EMIT, "read_repository_correlation_config", return_value=config),
                mock.patch.object(EMIT.urllib.request, "build_opener", return_value=opener),
            ):
                emitted = EMIT.emit_repository_correlation(
                    {"session_id": "session-1", "cwd": str(repository), "hook_event_name": "SessionStart"}
                )

        self.assertTrue(emitted)
        request = opener.open.call_args.args[0]
        self.assertEqual(request.full_url, config["endpoint"])
        self.assertEqual(request.get_header("Content-type"), "application/json")
        self.assertEqual(
            json.loads(request.data)["resourceLogs"][0]["scopeLogs"][0]["logRecords"][0]["body"]["stringValue"],
            EMIT.REPOSITORY_CORRELATION_EVENT,
        )

    def test_current_session_payload_reads_the_session_id_for_each_host(self):
        cases = (
            ("claude", {"CLAUDE_CODE_SESSION_ID": "claude-1", "CODEX_SESSION_ID": "ignored"}, "claude-1"),
            ("codex", {"CODEX_SESSION_ID": "codex-1", "CODEX_THREAD_ID": "thread-1"}, "codex-1"),
            ("codex", {"CODEX_THREAD_ID": "thread-1"}, "thread-1"),
        )
        for host, environment, expected in cases:
            with self.subTest(host=host, environment=environment):
                with mock.patch.dict(os.environ, {"OBSTUDIO_PLUGIN_HOST": host, **environment}, clear=True):
                    payload = EMIT.current_session_payload()
                self.assertEqual(payload["session_id"], expected)
                self.assertEqual(payload["cwd"], os.getcwd())
                self.assertEqual(payload["hook_event_name"], EMIT.SETUP_EVENT_SOURCE)

    def test_current_session_payload_is_empty_without_a_session_id_for_the_host(self):
        for host, environment in (
            ("claude", {"CODEX_SESSION_ID": "other-host"}),
            ("codex", {"CLAUDE_CODE_SESSION_ID": "other-host"}),
            ("claude", {"CLAUDE_CODE_SESSION_ID": "  "}),
        ):
            with self.subTest(host=host, environment=environment):
                with mock.patch.dict(os.environ, {"OBSTUDIO_PLUGIN_HOST": host, **environment}, clear=True):
                    self.assertEqual(EMIT.current_session_payload(), {})

    def test_current_session_flag_emits_one_setup_event_and_skips_without_a_session(self):
        class FakeResponse(io.BytesIO):
            status = 200

            def __enter__(self):
                return self

            def __exit__(self, exc_type, exc, tb):
                return False

        config = {"mode": "name", "endpoint": "http://127.0.0.1:4318/v1/logs"}
        for environment, expected_posts in (({"CODEX_SESSION_ID": "codex-session-9"}, 1), ({}, 0)):
            with self.subTest(environment=environment):
                opener = mock.Mock()
                opener.open.return_value = FakeResponse()
                with (
                    mock.patch.dict(os.environ, {"OBSTUDIO_PLUGIN_HOST": "codex", **environment}, clear=True),
                    mock.patch.object(EMIT, "read_repository_correlation_config", return_value=config),
                    mock.patch.object(EMIT.urllib.request, "build_opener", return_value=opener),
                ):
                    self.assertEqual(EMIT.main([EMIT.CURRENT_SESSION_FLAG]), 0)
                self.assertEqual(opener.open.call_count, expected_posts)
                if expected_posts:
                    record = json.loads(opener.open.call_args.args[0].data)["resourceLogs"][0]["scopeLogs"][0]["logRecords"][0]
                    attributes = {item["key"]: item["value"]["stringValue"] for item in record["attributes"]}
                    self.assertEqual(attributes["session.id"], "codex-session-9")
                    self.assertEqual(attributes["gen_ai.provider.name"], "codex")
                    self.assertEqual(attributes["obstudio.repository_correlation.source"], EMIT.SETUP_EVENT_SOURCE)

    def test_repository_event_bypasses_inherited_proxies(self):
        class FakeResponse(io.BytesIO):
            status = 200

            def __enter__(self):
                return self

            def __exit__(self, exc_type, exc, tb):
                return False

        opener = mock.Mock()
        opener.open.return_value = FakeResponse()
        with tempfile.TemporaryDirectory() as tempdir:
            repository = Path(tempdir) / "service"
            (repository / ".git").mkdir(parents=True)
            config = {"mode": "path", "endpoint": "http://127.0.0.1:4318/v1/logs"}
            with (
                mock.patch.dict(
                    os.environ,
                    {
                        "OBSTUDIO_PLUGIN_HOST": "claude",
                        "HTTP_PROXY": "http://proxy.invalid:9876",
                        "HTTPS_PROXY": "http://proxy.invalid:9876",
                        "NO_PROXY": "",
                        "no_proxy": "",
                    },
                    clear=True,
                ),
                mock.patch.object(EMIT, "read_repository_correlation_config", return_value=config),
                mock.patch.object(EMIT.urllib.request, "build_opener", return_value=opener) as build_opener,
                mock.patch.object(EMIT.urllib.request, "urlopen") as urlopen,
            ):
                emitted = EMIT.emit_repository_correlation(
                    {"session_id": "session-1", "cwd": str(repository), "hook_event_name": "SessionStart"}
                )

        self.assertTrue(emitted)
        urlopen.assert_not_called()
        proxy_handler = build_opener.call_args.args[0]
        self.assertIsInstance(proxy_handler, EMIT.urllib.request.ProxyHandler)
        self.assertEqual(proxy_handler.proxies, {})
        opener.open.assert_called_once()
