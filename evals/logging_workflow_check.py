"""Run a service's real launch command and verify its sync/async log-to-span path."""
from __future__ import annotations

import argparse
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
import datetime as dt
import hashlib
import http.client
import importlib.util
import json
import os
from pathlib import Path
import signal
import secrets
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request


if sys.flags.optimize:
    raise RuntimeError("Logging workflow requires Python assertions; rerun without -O or PYTHONOPTIMIZE")


OUTSIDE = "workflow outside completed"
CLEANUP_INCOMPLETE = 2
MARKERS = {slot: [f"workflow sync completed {slot}", f"workflow async completed {slot}"]
           for slot in ("left", "right")}
SKIP_DIRS = {".git", ".observe", ".venv", "node_modules", "target", "__pycache__", ".uv-cache", ".pip-cache", ".pytest_cache", ".mypy_cache", "coverage"}
SOURCE_SUFFIXES = {".py", ".go", ".js", ".mjs", ".cjs", ".ts", ".mts", ".cts", ".java", ".json", ".toml", ".xml", ".sh", ".env", ".lock", ".mod", ".sum", ".properties", ".yaml", ".yml", ".md"}
_interrupt_started = False


def configured_service_name() -> str:
    from opentelemetry.sdk.resources import OTELResourceDetector

    name = OTELResourceDetector().detect().attributes.get("service.name")
    if not isinstance(name, str) or not name:
        raise ValueError("Configure expected service identity through OTEL_SERVICE_NAME or OTEL_RESOURCE_ATTRIBUTES")
    return name


def source_hashes(root: Path) -> dict[str, str]:
    result = {}
    for directory, children, files in os.walk(root):
        children[:] = [name for name in children if name not in SKIP_DIRS]
        for name in files:
            path = Path(directory) / name
            if path.is_symlink() or not (path.suffix in SOURCE_SUFFIXES or name in {"Makefile", ".env"} or name.startswith(".env.")):
                continue
            result[str(path.relative_to(root))] = hashlib.sha256(path.read_bytes()).hexdigest()
    return dict(sorted(result.items()))


def local_url(value: str) -> str:
    parsed = urllib.parse.urlsplit(value)
    if (parsed.scheme != "http" or parsed.hostname not in {"localhost", "127.0.0.1", "::1"}
            or parsed.username or parsed.password or parsed.query or parsed.fragment):
        raise ValueError("A credential-free loopback HTTP URL is required")
    return value.rstrip("/")


def read_http_json(url: str, *, deadline: float, headers: dict[str, str] | None = None) -> object:
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise TimeoutError("HTTP JSON read exceeded its absolute deadline")
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme != "http" or not parsed.hostname:
        raise ValueError("An HTTP URL is required")
    connection = http.client.HTTPConnection(parsed.hostname, parsed.port, timeout=remaining)
    owned_socket = None
    reader = None
    values, errors = [], []

    def read() -> None:
        try:
            path = urllib.parse.urlunsplit(("", "", parsed.path or "/", parsed.query, ""))
            connection.request("GET", path, headers=headers or {})
            with connection.getresponse() as response:
                if response.status != 200:
                    raise OSError(f"HTTP response status {response.status}")
                values.append(json.load(response))
        except BaseException as error:
            errors.append(error)

    try:
        connection.connect()
        owned_socket = connection.sock
        if time.monotonic() >= deadline:
            raise TimeoutError("HTTP JSON read exceeded its absolute deadline")
        reader = threading.Thread(target=read, name="logging-workflow-http-reader", daemon=True)
        reader.start()
        reader.join(timeout=max(0, deadline - time.monotonic()))
        if reader.is_alive() or time.monotonic() >= deadline:
            raise TimeoutError("HTTP JSON read exceeded its absolute deadline")
        if errors:
            raise errors[0]
        return values[0]
    finally:
        if owned_socket is not None:
            try:
                owned_socket.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
            owned_socket.close()
        if reader is not None:
            reader.join(timeout=1)
        # Closing a response while its reader is blocked can wait on its I/O lock.
        if reader is None or not reader.is_alive():
            connection.close()


def get_json(url: str, *, deadline: float | None = None):
    read_deadline = time.monotonic() + 2
    return read_http_json(url, deadline=min(read_deadline, deadline) if deadline is not None else read_deadline)


def belongs_to(span: dict, ancestor_id: str, spans: dict[str, dict]) -> bool:
    visited = set()
    while span["spanId"] not in visited:
        if span["spanId"] == ancestor_id:
            return True
        visited.add(span["spanId"])
        span = spans.get(span.get("parentSpanId"))
        if span is None:
            return False
    return False


def validate_resource(resource: dict, expected: dict[str, str] | None) -> None:
    if expected is None:
        return
    assert resource.get("serviceName") == expected["service.name"], "Unexpected operator service identity"
    attributes = resource.get("attributes", {})
    for key, value in expected.items():
        assert attributes.get(key) == value, f"Operator Resource attribute lost/changed: {key}"


def validate_receipts(requests: list[dict], logs: list[dict], details: dict,
                      service_name: str, native_output: str,
                      expected_resource: dict[str, str] | None = None) -> list[dict]:
    checks = []
    for request in requests:
        trace_id, client_id = request["trace_id"], request["client_span_id"]
        spans = {span["spanId"]: span for span in details[trace_id]["spans"]}
        client = spans[client_id]
        assert client["parentSpanId"] == request["parent_span_id"], "Client lost its real SDK parent"
        assert request["parent_span_id"] in spans, "Real SDK parent was not received"
        servers = [span for span in spans.values()
                   if span.get("kind", "").upper() == "SERVER"
                   and span.get("parentSpanId") == client_id
                   and span["resource"].get("serviceName") == service_name]
        assert len(servers) == 1, "Expected one real application server span per controlled request"
        server = servers[0]
        validate_resource(server["resource"], expected_resource)
        for marker in MARKERS[request["slot"]]:
            records = [record for record in logs if record.get("body") == marker]
            assert len(records) == 1, f"Expected one received record for {marker}: {len(records)}"
            record = records[0]
            assert record.get("traceId") == trace_id, f"Wrong request trace for {marker}"
            owner = spans.get(record.get("spanId"))
            assert owner is not None, f"No exact received SDK span for {marker}"
            assert belongs_to(owner, server["spanId"], spans), f"Wrong request context for {marker}"
            assert record["resource"].get("serviceName") == owner["resource"].get("serviceName") == service_name
            validate_resource(record["resource"], expected_resource)
            validate_resource(owner["resource"], expected_resource)
            assert 13 <= record.get("severityNumber", 0) <= 16, f"Wrong WARN mapping for {marker}"
            assert native_output.count(marker) == 1, f"Original native sink lost or duplicated {marker}"
            checks.append({"body": marker, "trace_id": trace_id, "span_id": owner["spanId"],
                           "server_span_id": server["spanId"], "client_span_id": client_id,
                           "parent_span_id": request["parent_span_id"], "received_records": 1,
                           "native_records": 1})
    outside = [record for record in logs if record.get("body") == OUTSIDE]
    assert outside, "No fresh outside-span startup record"
    for record in outside:
        assert record["resource"].get("serviceName") == service_name, "Wrong startup record service identity"
        validate_resource(record["resource"], expected_resource)
        assert not record.get("traceId", "").strip("0") and not record.get("spanId", "").strip("0"), "Startup record retained request context"
    assert native_output.count(OUTSIDE) == len(outside), "Outside-span native/receiver counts disagree"
    return checks


def traced_requests(app_url: str, trace_endpoint: str,
                    on_cancel: Callable[[], None] | None = None) -> list[dict]:
    from requests import Session

    from opentelemetry import trace
    from opentelemetry.trace.propagation.tracecontext import TraceContextTextMapPropagator
    from opentelemetry.exporter.otlp.proto.http.trace_exporter import OTLPSpanExporter
    from opentelemetry.sdk.resources import Resource
    from opentelemetry.sdk.trace import TracerProvider
    from opentelemetry.sdk.trace.export import SimpleSpanProcessor
    from opentelemetry.sdk.trace.id_generator import RandomIdGenerator
    from opentelemetry.sdk.trace.sampling import ALWAYS_ON

    class SampledOnlyIdGenerator(RandomIdGenerator):
        def is_trace_id_random(self) -> bool:
            return False

    # This shared ingress profile does not assert the random-trace-id extension.
    provider = TracerProvider(resource=Resource.create({"service.name": "logging-workflow-driver"}),
                              id_generator=SampledOnlyIdGenerator(), sampler=ALWAYS_ON)
    session = Session()
    session.trust_env = False
    provider.add_span_processor(SimpleSpanProcessor(
        OTLPSpanExporter(endpoint=trace_endpoint, timeout=2, session=session),
    ))
    tracer = provider.get_tracer("logging-workflow-check")
    parent = tracer.start_span("logging-workflow-parent")
    parent_context = trace.set_span_in_context(parent)
    propagator = TraceContextTextMapPropagator()
    request_deadline = time.monotonic() + 8

    def request(slot: str) -> dict:
        with tracer.start_as_current_span("logging-workflow-request", context=parent_context,
                                         kind=trace.SpanKind.CLIENT) as child:
            headers = {}
            propagator.inject(headers, context=trace.set_span_in_context(child))
            started = time.monotonic()
            wire_request = urllib.request.Request(app_url + "/logging-workflow/" + slot, headers=headers)
            assert read_http_json(wire_request.full_url, deadline=request_deadline,
                                  headers=headers) == {"status": "ok"}
            context = child.get_span_context()
            return {"slot": slot, "method": wire_request.get_method(),
                    "path": urllib.parse.urlsplit(wire_request.full_url).path, "http_status": 200,
                    "trace_id": format(context.trace_id, "032x"),
                    "client_span_id": format(context.span_id, "016x"),
                    "parent_span_id": format(parent.get_span_context().span_id, "016x"),
                    "traceparent": headers.get("traceparent"),
                    "sdk_trace_flags": int(context.trace_flags),
                    "seconds": time.monotonic() - started}

    pool = ThreadPoolExecutor(max_workers=2)
    try:
        try:
            requests = list(pool.map(request, MARKERS))
        except BaseException as error:
            try:
                if on_cancel is not None:
                    on_cancel()
            except Exception as cleanup_error:
                error.add_note("Request cleanup failed: " + type(cleanup_error).__name__ + ": " + str(cleanup_error))
            finally:
                pool.shutdown(wait=False, cancel_futures=True)
            raise
        else:
            pool.shutdown(wait=True)
    finally:
        parent.end()
        provider.force_flush(timeout_millis=5000)
        provider.shutdown()
    return requests


def drain_output(process: subprocess.Popen, output, drained: threading.Event) -> None:
    try:
        for line in process.stdout:
            output.write(line)
            output.flush()
    finally:
        process.stdout.close()
        drained.set()


def live_owned_group(process: subprocess.Popen, timeout: float) -> bool:
    # Numeric -g selects the session on Linux and process group on macOS.
    # These launches create both with the same ID; filter the exact group.
    try:
        result = subprocess.run(
            ["/bin/ps", "-g", str(process.pid), "-o", "pid=,pgid=,stat="],
            capture_output=True, text=True, timeout=min(timeout, 1),
        )
        if result.returncode not in (0, 1) or result.stderr.strip():
            raise OSError("Owned process-group inspection is unavailable")
        members = set()
        for line in result.stdout.splitlines():
            pid, group, state = line.split()
            if int(group) == process.pid and not state.startswith("Z"):
                members.add(int(pid))
    except (OSError, ValueError, subprocess.TimeoutExpired):
        # Actor sandboxes can deny process inspection. EOF still cannot certify
        # cleanup: require kernel-confirmed group absence instead.
        try:
            os.killpg(process.pid, 0)
        except ProcessLookupError:
            return False
        return True
    if process.returncode is not None and process.pid in members:
        raise RuntimeError("Expired application PID is now a live group leader; refusing cleanup")
    return bool(members)


def stop_owned(process: subprocess.Popen, timeout: float = 10,
               drained: threading.Event | None = None) -> bool:
    deadline = time.monotonic() + timeout
    if process.poll() is None:
        try:
            assert os.getpgid(process.pid) == process.pid
        except ProcessLookupError:
            pass
    group_alive = live_owned_group(process, max(.001, deadline - time.monotonic()))
    try:
        if group_alive:
            os.killpg(process.pid, signal.SIGTERM)
    except ProcessLookupError:
        pass
    except PermissionError:
        if process.poll() is None:
            raise
    while time.monotonic() < deadline:
        exited = process.poll() is not None
        group_alive = live_owned_group(process, max(.001, deadline - time.monotonic()))
        if exited and not group_alive and (drained is None or drained.is_set()):
            process.wait(timeout=5)
            return True
        time.sleep(.1)
    deadline = time.monotonic() + 5
    process.poll()
    try:
        if live_owned_group(process, max(.001, deadline - time.monotonic())):
            os.killpg(process.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    except PermissionError:
        if process.poll() is None:
            raise
    process.wait(timeout=max(.001, deadline - time.monotonic()))
    while live_owned_group(process, max(.001, deadline - time.monotonic())):
        if time.monotonic() >= deadline:
            raise RuntimeError("Owned application process group survived forced cleanup")
        time.sleep(.05)
    return False


def interrupt_owned_run(*_args) -> None:
    global _interrupt_started
    # CLI handlers raise once so later signals cannot interrupt owned cleanup.
    if _interrupt_started:
        return
    _interrupt_started = True
    raise KeyboardInterrupt


def capture_live_receipts(process, studio, requests, service_name, started, output,
                          expected_resource: dict[str, str] | None = None):
    controlled_bodies = {OUTSIDE} | {body for pair in MARKERS.values() for body in pair}
    deadline = time.monotonic() + 15
    while True:
        if process.poll() is not None:
            raise RuntimeError("Application exited before live explorer receipt capture")
        logs = get_json(studio + "/api/query/logs?limit=10000", deadline=deadline)
        selected = []
        for record in logs:
            if record.get("body") not in controlled_bodies:
                continue
            timestamp = dt.datetime.fromisoformat(record["timeUnixNano"].replace("Z", "+00:00"))
            if timestamp >= started:
                selected.append(record)
        details = {request["trace_id"]: get_json(studio + "/api/query/traces/" + request["trace_id"], deadline=deadline)
                   for request in requests}
        (output / "receiver-logs.json").write_text(json.dumps(selected, indent=2) + "\n")
        (output / "receiver-traces.json").write_text(json.dumps(details, indent=2) + "\n")
        native = (output / "native-output.log").read_text()
        try:
            joins = validate_receipts(requests, selected, details, service_name, native, expected_resource)
            if process.poll() is not None:
                raise RuntimeError("Application exited during live explorer receipt capture")
            (output / "native-output-at-receipt.log").write_text(native)
            return joins
        except (AssertionError, KeyError):
            if time.monotonic() >= deadline:
                raise
            time.sleep(.25)


CAPTURE_ARTIFACTS = ("requests.json", "receiver-logs.json", "receiver-traces.json", "native-output-at-receipt.log")
BAKE_SCOPE = ("Four sync/async workflow log records received and joined to their own request spans while the "
              "application was alive, with original native counts. No metrics, SDK trace flag equivalence, "
              "shutdown drain, acknowledgement, acceptance, persistence, privacy or unrelated HTTP path proof. "
              "Generic workflow operation IDs require an explicit caller mapping to selected audit contracts.")


def capture_evidence_context(output: Path, service: Path, result: dict) -> None:
    """Freeze capture provenance separately from the result updated during cleanup."""
    context = {
        "run_id": output.name, "phase": "source_alive", "source_root": str(service.resolve()),
        "source_sha256": result["source_before"], "service_name": result["expected_service_name"],
        "expected_resource": result.get("expected_resource"), "started": result["started"],
        "verifier_sha256": result["verifier_sha256"], "scope": BAKE_SCOPE,
        "artifacts": [{"path": name, "sha256": hashlib.sha256((output / name).read_bytes()).hexdigest()}
                      for name in CAPTURE_ARTIFACTS],
    }
    (output / "evidence-bake-context.json").write_text(json.dumps(context, indent=2, sort_keys=True) + "\n")


def bake_capture_evidence(output: Path) -> dict:
    """Adapt immutable host captures to declared own-operation controls, never agent reports."""
    context_path = output / "evidence-bake-context.json"
    context_bytes = context_path.read_bytes()
    context = json.loads(context_bytes)
    assert context["phase"] == "source_alive", "Evidence baking requires a source-alive capture"
    references = {reference["path"]: reference for reference in context["artifacts"]}
    assert set(references) == set(CAPTURE_ARTIFACTS), "Incomplete captured source artifacts"
    captured = {}
    for name in CAPTURE_ARTIFACTS:
        payload = (output / name).read_bytes()
        assert hashlib.sha256(payload).hexdigest() == references[name]["sha256"], "Captured artifact changed: " + name
        captured[name] = payload.decode("utf-8")
    requests = json.loads(captured["requests.json"])
    logs = json.loads(captured["receiver-logs.json"])
    details = json.loads(captured["receiver-traces.json"])
    native = captured["native-output-at-receipt.log"]
    assert len(requests) == 2 and {r["slot"] for r in requests} == set(MARKERS), "Expected both captured workflow operations"
    joins = validate_receipts(requests, logs, details, context["service_name"], native, context["expected_resource"])
    assert len(joins) == 4, "Expected four independently joined workflow source records"
    observations = []
    context_reference = {"path": context_path.name, "sha256": hashlib.sha256(context_bytes).hexdigest()}
    for request in requests:
        assert request["method"] == "GET" and request["path"] == "/logging-workflow/" + request["slot"]
        assert type(request["http_status"]) is int and request["http_status"] == 200
        spans = details[request["trace_id"]]["spans"]
        assert all(span.get("traceId") == request["trace_id"] for span in spans), "Captured span trace ownership mismatch"
        span_map = {span["spanId"]: span for span in spans}
        for kind, body in zip(("sync", "async"), MARKERS[request["slot"]]):
            join = next(j for j in joins if j["body"] == body and j["trace_id"] == request["trace_id"])
            record = next(z for z in logs if z.get("body") == body and z.get("traceId") == request["trace_id"])
            owner = span_map[record["spanId"]]
            operation = "workflow." + request["slot"] + "." + kind
            artifacts = [
                {**references["requests.json"], "locator": "/" + str(requests.index(request))},
                {**references["receiver-logs.json"], "locator": "/" + str(logs.index(record))},
                {**references["receiver-traces.json"], "locator": "/" + request["trace_id"] + "/spans/" + str(spans.index(owner))},
                {**references["native-output-at-receipt.log"], "locator": "body=" + body},
                dict(context_reference),
            ]
            observations.append({
                "id": "observation." + operation, "run_id": context["run_id"], "operation_id": operation,
                "phase": context["phase"], "method": request["method"], "outcome": request["http_status"],
                "provenance": "captured", "trace_context": {
                    "state": "context", "trace_id": record["traceId"], "span_id": record["spanId"]},
                "facts": {"body": record["body"], "received_records": join["received_records"],
                          "native_records": native.count(body), "exact_span_join": owner["spanId"] == record["spanId"],
                          "server_ancestry": belongs_to(owner, join["server_span_id"], span_map),
                          "real_remote_parent": span_map[request["client_span_id"]]["parentSpanId"] == request["parent_span_id"],
                          "warn_mapping": 13 <= record["severityNumber"] <= 16,
                          "service_identity": record["resource"]["serviceName"],
                          "acknowledged_records": "unknown", "accepted_records": "unknown", "acknowledgement": "unknown",
                          "persisted_records": "unknown", "persistence": "unknown", "sdk_trace_flags": "unknown"},
                "artifacts": artifacts,
            })
    manifest = {"schema_version": 1, "kind": "otel-evidence-controls", "scope": BAKE_SCOPE, "controls": []}
    for kind in ("sync", "async"):
        manifest["controls"].append({
            "id": "workflow.logs." + kind, "scenario_id": "workflow.logs.concurrent", "run_id": context["run_id"],
            "operation_ids": ["workflow." + slot + "." + kind for slot in MARKERS], "phase": context["phase"],
            "match": {"method": "GET", "outcome": 200},
            "expected": {"received_records": 1, "native_records": 1, "exact_span_join": True,
                         "server_ancestry": True, "real_remote_parent": True, "warn_mapping": True,
                         "service_identity": context["service_name"]},
        })
    core_path = Path(__file__).resolve().parents[1] / "skills/references/scripts/observe_report_core.py"
    spec = importlib.util.spec_from_file_location("logging_capture_evidence_core", core_path)
    if spec is None or spec.loader is None:
        raise RuntimeError("Canonical evidence-bake helper unavailable")
    core = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(core)
    baked = core.bake_evidence_report(manifest, observations, output)
    assert baked["status"] == "working", "Captured workflow controls were not proven"
    baked["producer"] = {"scope": BAKE_SCOPE, "source_root": context["source_root"], "run_id": context["run_id"],
                         "core_sha256": hashlib.sha256(core_path.read_bytes()).hexdigest()}
    sidecars = {"evidence-bake-manifest.json": manifest, "evidence-bake-observations.json": observations,
                "evidence-bake-report.json": baked}
    for name, value in sidecars.items():
        (output / name).write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")
    (output / "evidence-bake-report.md").write_text(core.render_evidence_report_markdown(baked) + "\nCapture scope: " + BAKE_SCOPE + "\n")
    return {"report": "evidence-bake-report.json", "markdown": "evidence-bake-report.md", "status": baked["status"],
            "scope": BAKE_SCOPE}


def identity_profiles(environment: dict[str, str]) -> list[tuple[str, dict[str, str], dict[str, str]]]:
    token = secrets.token_hex(8)
    profiles = []
    for profile in ("resource-only", "explicit-override", "resource-whitespace"):
        child = dict(environment)
        lower_name = f"operator-resource-{profile}-{token}"
        expected = {
            "service.name": lower_name,
            "service.version": f"operator-version-{token}",
            "obstudio.eval.preserved": f"kept-{token}",
        }
        child.pop("OTEL_SERVICE_NAME", None)
        child["OTEL_RESOURCE_ATTRIBUTES"] = ",".join(f"{key}={value}" for key, value in expected.items())
        if profile == "resource-whitespace":
            child["OTEL_RESOURCE_ATTRIBUTES"] = " " + " , ".join(
                f"{key} = {value}" for key, value in expected.items()
            ) + " "
        if profile == "explicit-override":
            expected["service.name"] = f"operator-explicit-{token}"
            child["OTEL_SERVICE_NAME"] = expected["service.name"]
        profiles.append((profile, child, expected))
    return profiles


def require_supported_host() -> None:
    if (os.name != "posix" or sys.platform not in {"darwin", "linux"}
            or not callable(getattr(os, "killpg", None))
            or not callable(getattr(os, "getpgid", None))
            or not os.access("/bin/ps", os.X_OK)):
        raise RuntimeError(
            "Logging workflow checks require Linux or macOS with POSIX process groups and /bin/ps"
        )


def run_check(command: list[str], service: Path, environment: dict[str, str], *,
              expected_resource: dict[str, str] | None = None,
              profile_id: str | None = None, bake_evidence: bool = False) -> int:
    require_supported_host()
    port = int(environment["PORT"])
    studio = local_url(environment["LOGGING_WORKFLOW_STUDIO_URL"])
    trace_endpoint = local_url(environment["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"])
    app_url = f"http://127.0.0.1:{port}"
    if service.is_symlink():
        raise ValueError("The checker service directory must not be a symlink")
    service = service.resolve(strict=True)
    output_root = service
    for component in (".observe", "logging-workflow-proof"):
        output_root = output_root / component
        try:
            output_root.mkdir()
        except FileExistsError:
            pass
        entry = output_root.lstat()
        if not stat.S_ISDIR(entry.st_mode) or entry.st_uid != os.getuid():
            raise ValueError("The checker proof directory must be an owned directory without symlinks")
    output = Path(tempfile.mkdtemp(prefix="run-", dir=output_root))
    started = dt.datetime.now(dt.timezone.utc)
    result = {"status": "running", "command": command, "cwd": str(service),
              "started": started.isoformat(), "studio": studio, "app_url": app_url,
              "verifier_sha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
              "source_before": source_hashes(service), "proof_directory": str(output),
              "scope": "Real app startup and two concurrent sync/async worker logs joined to SDK spans using sampled-only W3C ingress; random-trace-id extension interoperability is not tested. REST does not expose all trace flag bits. Live explorer capture; bounded cleanup does not prove SDK shutdown drain. Not production/cloud or arbitrary payload proof."}
    if expected_resource is not None:
        result["identity_profile"] = profile_id
        result["expected_resource"] = dict(expected_resource)
        result["launch_resource_inputs"] = {
            key: environment[key] for key in ("OTEL_SERVICE_NAME", "OTEL_RESOURCE_ATTRIBUTES")
            if key in environment
        }
        if profile_id == "resource-whitespace":
            result["scope"] += " Selected space-padded Resource entry/key/value inputs are asserted on these logs/spans; no absent/default identity, metrics Resource, percent-encoding or header proof."
        else:
            result["scope"] += " Selected plain operator Resource attributes are asserted on these logs/spans; no absent/default identity, metrics Resource, encoding or header proof."
    process = None
    drained = threading.Event()
    pump = None

    def stop_process() -> bool:
        try:
            return stop_owned(process, drained=drained)
        except Exception as error:
            result.setdefault("cleanup_error", type(error).__name__ + ": " + str(error))
            raise

    try:
        expected_service_name = expected_resource["service.name"] if expected_resource else configured_service_name()
        result["expected_service_name"] = expected_service_name
        with socket.socket() as probe:
            if probe.connect_ex(("127.0.0.1", port)) == 0:
                raise RuntimeError("Application port already occupied; no existing process was stopped")
        with (output / "native-output.log").open("w") as native:
            primary_error = None
            try:
                process = subprocess.Popen(command, cwd=service, stdin=subprocess.DEVNULL,
                                           stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                           text=True, start_new_session=True, env=environment)
                pump = threading.Thread(target=drain_output, args=(process, native, drained), daemon=True)
                pump.start()
                result["pid"] = process.pid
                (output / "result.json").write_text(json.dumps(result, indent=2) + "\n")
                deadline = time.monotonic() + 90
                while True:
                    if process.poll() is not None:
                        raise RuntimeError(f"Foreground application exited during startup: {process.returncode}")
                    try:
                        assert get_json(app_url + "/health", deadline=deadline) == {"status": "ok"}
                        break
                    except (OSError, AssertionError):
                        if time.monotonic() >= deadline:
                            raise TimeoutError("Application startup exceeded90seconds")
                        time.sleep(.2)
                def cancel_requests():
                    result["cancel_cleanup_graceful"] = stop_process()

                requests = traced_requests(app_url, trace_endpoint, cancel_requests)
                (output / "requests.json").write_text(json.dumps(requests, indent=2) + "\n")
                time.sleep(1)
                result["joins"] = capture_live_receipts(
                    process, studio, requests, expected_service_name, started, output, expected_resource,
                )
                result["capture_phase"] = "source_alive"
                result["shutdown_drain_proven"] = False
                if bake_evidence:
                    capture_evidence_context(output, service, result)
                result["graceful_stop"] = stop_process()
                pump.join(timeout=1)
                result["application_exit_code"] = process.returncode
            except BaseException as error:
                primary_error = error
                raise
            finally:
                try:
                    if process is not None and (process.poll() is None or not drained.is_set()
                                                or live_owned_group(process, 1)):
                        result["cleanup_graceful"] = stop_process()
                    if pump is not None:
                        pump.join(timeout=1)
                except Exception as error:
                    result.setdefault("cleanup_error", type(error).__name__ + ": " + str(error))
                    if primary_error is None:
                        raise
        assert result["graceful_stop"], "Owned application shutdown exceeded10seconds"
        result["source_after"] = source_hashes(service)
        assert result["source_before"] == result["source_after"], "Runtime source changed during verification"
        if bake_evidence:
            result["evidence_bake"] = bake_capture_evidence(output)
        result["status"] = "passed"
    except Exception as error:
        result["status"] = "failed"
        result["error"] = type(error).__name__ + ": " + str(error)
    finally:
        if result["status"] == "running":
            result["status"] = "cancelled"
        result["cleanup_complete"] = False
        try:
            if process is not None and (process.poll() is None or not drained.is_set()
                                        or live_owned_group(process, 1)):
                result["cleanup_graceful"] = stop_process()
            if pump is not None:
                pump.join(timeout=1)
            result["cleanup_complete"] = process is None or (
                process.poll() is not None and drained.is_set() and not live_owned_group(process, 1)
            )
        except Exception as error:
            result.setdefault("cleanup_error", type(error).__name__ + ": " + str(error))
            if result["status"] != "cancelled":
                result["status"] = "failed"
        if not result["cleanup_complete"]:
            result.setdefault("cleanup_error", "Owned application cleanup could not be confirmed")
            if result["status"] != "cancelled":
                result["status"] = "failed"
                result.setdefault("error", result["cleanup_error"])
        result["source_after"] = source_hashes(service)
        result["completed"] = dt.datetime.now(dt.timezone.utc).isoformat()
        (output / "result.json").write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps({"status": result["status"], "proof": str(output / "result.json"), "error": result.get("error")}))
    if not result["cleanup_complete"]:
        return CLEANUP_INCOMPLETE
    return 0 if result["status"] == "passed" else 1



def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--start-command-json", required=True)
    parser.add_argument("--operator-identity-profiles", action="store_true",
                        help="Also check three host-owned operator identity profiles through normal startup")
    parser.add_argument("--bake-evidence", action="store_true",
                        help="Bake own-operation sidecars from immutable live host captures")
    args = parser.parse_args()
    command = json.loads(args.start_command_json)
    if not isinstance(command, list) or not command or not all(isinstance(v, str) and v for v in command):
        raise ValueError("The foreground start command must be a nonempty JSON string array")
    service = Path.cwd()
    environment = dict(os.environ)
    options = {"bake_evidence": True} if args.bake_evidence else {}
    status = run_check(command, service, environment, **options)
    if args.operator_identity_profiles:
        for profile, child, expected in identity_profiles(environment):
            if status == CLEANUP_INCOMPLETE:
                break
            status = max(status, run_check(command, service, child,
                                          expected_resource=expected, profile_id=profile, **options))
    return int(status != 0)


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupt_owned_run)
    signal.signal(signal.SIGINT, interrupt_owned_run)
    raise SystemExit(main())
