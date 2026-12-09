from __future__ import annotations

import json
from pathlib import Path
from typing import Any

import pytest
from jsonschema.exceptions import ValidationError as JSONSchemaValidationError

from .ab import is_bare_skill_task
from .backends import AgentBackend, create_backend
from .config import CodexEvalSettings, load_settings
from .eval_files import eval_file_layout, is_eval_file, iter_eval_files, resolve_rubric_definition
from .definitions import (
    CaseResult,
    EvalCase,
    PromptVariant,
    RubricEvalCase,
    RubricEvalDefinition,
    RuntimeEvalCase,
    RuntimeEvalDefinition,
    resolve_skill_source,
    SanityEvalCase,
    SanityEvalDefinition,
    ValidationResult,
)
from .report import source_input_digests, write_session_results
from .runner import new_run_id, new_run_root, run_case
from .schema_resources import schema_validator


RUNS_ATTR = "_codex_eval_runs"
SETTINGS_ATTR = "_codex_eval_settings"
RUN_ID_ATTR = "_codex_eval_run_id"
BACKEND_ATTR = "_codex_eval_backend"
PROGRESS_ENABLED = False
PROGRESS_MODE = "validation"
PROGRESS_IS_WORKER = False


def pytest_addoption(parser: pytest.Parser) -> None:
    group = parser.getgroup("codex-evals")
    group.addoption("--codex-eval-config", default="codex-evals.toml", help="Path to codex eval TOML config")
    group.addoption(
        "--codex-eval-kind",
        default="",
        choices=("validation", "standard", "sanity", "rubric", "runtime"),
        help="Eval kind to run: validation, sanity, rubric, runtime, or standard",
    )
    group.addoption("--ab", action="store_true", default=False, help="Run loaded-skill and baseline sides")
    group.addoption("--skill", default="", help="Path to the skill directory to load and evaluate")
    group.addoption("--model", default="", help="Optional Codex model override")
    group.addoption("--no-rubric", action="store_true", default=False, help="Skip schema-constrained rubric grading")
    group.addoption("--codex-runtime", action="store_true", default=False, help="Run Docker-backed runtime checks")
    group.addoption("--codex-eval-progress", action="store_true", default=False, help="Print per-item eval progress")
    group.addoption("--agent-backend", default="", help="Agent backend: codex, cursor, or claude (default: from config or codex)")
    group.addoption("--agent-command", default="", help="Override the agent CLI binary path")
    group.addoption("--agent-timeout", type=int, default=0, help="Agent execution timeout in seconds (0 = use config default)")


def pytest_configure(config: pytest.Config) -> None:
    global PROGRESS_ENABLED, PROGRESS_MODE, PROGRESS_IS_WORKER
    config.addinivalue_line("markers", "codex_live: runs Codex subprocess evals")
    setattr(config, RUNS_ATTR, {})
    setattr(config, SETTINGS_ATTR, load_settings(config_path(config)))
    setattr(config, BACKEND_ATTR, _create_backend(config))
    PROGRESS_ENABLED = bool(config.getoption("--codex-eval-progress"))
    PROGRESS_MODE = progress_label(config)
    PROGRESS_IS_WORKER = is_xdist_worker(config)
    if is_xdist_worker(config):
        run_id = config.workerinput.get("codex_eval_run_id") or new_run_id()
    else:
        run_id = new_run_id()
    setattr(config, RUN_ID_ATTR, run_id)


def pytest_configure_node(node) -> None:
    node.workerinput["codex_eval_run_id"] = getattr(node.config, RUN_ID_ATTR, new_run_id())


def pytest_collect_file(file_path: Path, parent: pytest.Collector):
    if is_eval_file(file_path):
        return CodexEvalFile.from_parent(parent, path=file_path)
    return None


def pytest_runtest_logstart(nodeid: str, location) -> None:
    if PROGRESS_ENABLED and not PROGRESS_IS_WORKER:
        print(f"[codex-eval] START {PROGRESS_MODE} {nodeid}", flush=True)


def pytest_runtest_logreport(report: pytest.TestReport) -> None:
    if PROGRESS_ENABLED and not PROGRESS_IS_WORKER and report.when == "call":
        print(f"[codex-eval] {report.outcome.upper():5} {PROGRESS_MODE} {report.nodeid} ({report.duration:.1f}s)", flush=True)


def pytest_sessionfinish(session: pytest.Session, exitstatus: int) -> None:
    if exitstatus == pytest.ExitCode.NO_TESTS_COLLECTED and eval_kind(session.config) != "validation":
        session.exitstatus = pytest.ExitCode.OK
        return

    runs: dict[tuple[str, str, str, str], dict[str, Any]] = getattr(session.config, RUNS_ATTR, {})
    if is_xdist_worker(session.config):
        write_worker_results(session.config, runs)
        return

    worker_runs = collect_worker_results(session.config)
    if worker_runs:
        write_grouped_results(worker_runs)
        return

    write_grouped_results(list(runs.values()))


def write_grouped_results(runs: list[dict[str, Any]]) -> None:
    for run in runs:
        if run.get("mode") != "validation" or not run.get("results"):
            continue
        run.setdefault("metadata", {})["validation_scope"] = validation_selection_scope(
            Path(run["repo_root"]),
            str(run["skill"]),
            run["results"],
        )
    write_session_results(runs)


def is_xdist_worker(config: pytest.Config) -> bool:
    return hasattr(config, "workerinput")


def worker_results_root(repo_root: Path, config: pytest.Config) -> Path:
    return repo_root / ".workspace" / "codex-evals" / "_worker-results" / getattr(config, RUN_ID_ATTR)


def write_worker_results(config: pytest.Config, runs: dict[tuple[str, str, str, str], dict[str, Any]]) -> None:
    worker_id = config.workerinput.get("workerid", "worker")
    for index, run in enumerate(runs.values()):
        results = run["results"]
        if not results:
            continue
        root = worker_results_root(run["repo_root"], config)
        root.mkdir(parents=True, exist_ok=True)
        path = root / f"{worker_id}-{index}-{safe_name(run['skill'])}-{run['eval_kind']}-{run['mode']}.json"
        payload = {
            "mode": run["mode"],
            "eval_kind": run["eval_kind"],
            "repo_root": str(run["repo_root"]),
            "run_root": str(run["run_root"]),
            "skill": run["skill"],
            "metadata": run.get("metadata", {}),
            "results": [result.model_dump(mode="json") for result in results],
        }
        path.write_text(json.dumps(payload, indent=2), encoding="utf-8")


def collect_worker_results(config: pytest.Config) -> list[dict[str, Any]]:
    try:
        repo_root = infer_repo_root(config.rootpath)
    except AssertionError:
        return []
    root = worker_results_root(repo_root, config)
    if not root.is_dir():
        return []

    grouped: dict[tuple[str, str, str, str], dict[str, Any]] = {}
    for path in sorted(root.glob("*.json")):
        payload = json.loads(path.read_text(encoding="utf-8"))
        mode = payload["mode"]
        eval_kind_value = payload.get("eval_kind", "validation" if mode == "validation" else "standard")
        key = (payload["repo_root"], payload["run_root"], payload["skill"], eval_kind_value, mode)
        if key not in grouped:
            grouped[key] = {
                "mode": mode,
                "eval_kind": eval_kind_value,
                "repo_root": Path(payload["repo_root"]),
                "run_root": Path(payload["run_root"]),
                "skill": payload["skill"],
                "metadata": payload.get("metadata", {}),
                "results": [],
            }
        result_model = ValidationResult if mode == "validation" else CaseResult
        grouped[key]["results"].extend(result_model.model_validate(result) for result in payload["results"])

    for run in grouped.values():
        run["results"].sort(key=lambda result: (result.language, result.service, result.prompt_id, result.id))
    return list(grouped.values())


def safe_name(value: str) -> str:
    return "".join(ch if ch.isalnum() or ch in {"-", "_"} else "-" for ch in value)


@pytest.fixture
def codex_run_requested(pytestconfig: pytest.Config) -> bool:
    return run_mode(pytestconfig) != "validation"


@pytest.fixture
def codex_skill(pytestconfig: pytest.Config) -> Path | None:
    return selected_skill_dir(pytestconfig)


@pytest.fixture
def codex_model(pytestconfig: pytest.Config) -> str | None:
    return agent_model(pytestconfig)


@pytest.fixture
def codex_rubric(pytestconfig: pytest.Config) -> bool:
    return rubric_enabled(pytestconfig)


class CodexEvalFile(pytest.File):
    def collect(self):
        definition = load_eval_definition(self.path)
        selected_skill = selected_skill_dir(self.config)
        if selected_skill and definition.skill != selected_skill.name:
            return
        if not definition_matches_eval_kind(definition, eval_kind(self.config), self.path):
            return
        for prompt in definition.prompts:
            case = case_from_definition(definition, prompt, self.path)
            name = f"{case.skill}::{case.case_key}::{case.prompt_id}"
            yield CodexEvalItem.from_parent(self, name=name, case=case)


class CodexEvalItem(pytest.Item):
    def __init__(self, *, case: EvalCase, **kwargs):
        super().__init__(**kwargs)
        self.case = case
        self.add_marker("codex_live")

    def runtest(self) -> None:
        repo_root = infer_repo_root(self.case.definition_path or self.path)
        skill_dir = selected_skill_dir(self.config)
        mode = run_mode(self.config)
        kind = eval_kind(self.config)
        validate_case(self.case, repo_root, skill_dir)
        if mode not in {"validation", "with_skill"} and is_bare_skill_task(self.case.task, self.case.skill):
            pytest.skip("Bare skill invocation checks run only in with_skill mode, separately from A/B comparisons")

        validation_run = session_run(self.config, repo_root, self.case.skill, "validation", "validation")
        if mode == "ab":
            validation_run["metadata"]["comparison_prompt"] = "shared_task"
        validation_run["results"].append(
            validation_result(
                self.case,
                repo_root,
                skill_dir,
                config_path(self.config),
                comparison=mode == "ab",
            )
        )

        if mode == "validation":
            return

        sides = sides_for_mode(mode)
        run = session_run(self.config, repo_root, self.case.skill, mode, kind)
        grading_requested = rubric_enabled(self.config)
        result = run_case(
            repo_root=repo_root,
            run_root=run["run_root"],
            case=self.case,
            skill_dir=skill_dir,
            model=agent_model(self.config),
            judge_model=judge_model(self.config),
            rubric=grading_requested,
            runtime=runtime_enabled(self.config),
            eval_kind=kind,
            sides=sides,
            backend=get_backend(self.config),
            agent_timeout=agent_timeout(self.config),
            judge_timeout=judge_timeout(self.config),
        )
        run["results"].append(result)
        validate_live_result(
            result,
            require_valid_rubric=(grading_requested and isinstance(self.case, RubricEvalCase)
                                  and self.case.strict_rubric_output),
        )

    def reportinfo(self):
        return self.path, 0, self.name


def load_eval_definition(path: Path) -> EvalDefinition:
    data = json.loads(path.read_text(encoding="utf-8"))
    data = with_path_defaults(path, data)
    role = eval_role(path)
    schema_validator(schema_name_for_role(role)).validate(data)
    if role == "rubric":
        data = resolve_rubric_definition(path, data)
    definition = definition_model_for_role(role).model_validate(data)
    definition.definition_path = path
    definition.fixture_dir = eval_fixture_dir(path)
    return definition


def case_from_definition(definition: EvalDefinition, prompt: PromptVariant, path: Path) -> EvalCase:
    common = {
        "id": f"{definition.id}/{prompt.id}",
        "base_id": definition.id,
        "prompt_id": prompt.id,
        "skill": definition.skill,
        "skill_source": definition.skill_source,
        "language": definition.language,
        "service": definition.service,
        "task": prompt.task,
        "eval_inputs": prompt.eval_inputs,
        "definition_path": path,
        "fixture_dir": eval_fixture_dir(path),
    }
    if isinstance(definition, SanityEvalDefinition):
        return SanityEvalCase(**common, checks=definition.checks)
    if isinstance(definition, RubricEvalDefinition):
        return RubricEvalCase(
            **common, rubric=definition.rubric, judge_prompt=definition.judge_prompt,
            judge_inputs=definition.judge_inputs, strict_rubric_output=definition.strict_rubric_output,
            rubric_dimensions=definition.rubric_dimensions,
        )
    if isinstance(definition, RuntimeEvalDefinition):
        return RuntimeEvalCase(**common, checks=definition.checks)
    raise TypeError(f"unsupported eval definition: {type(definition).__name__}")


def with_path_defaults(path: Path, data: dict[str, Any]) -> dict[str, Any]:
    layout = eval_file_layout(path)
    if layout is None:
        return dict(data)
    normalized = dict(data)
    normalized.setdefault("language", layout.language)
    normalized.setdefault("service", layout.service)
    normalized.setdefault("id", layout.default_id)
    return normalized


def eval_fixture_dir(path: Path) -> Path:
    layout = eval_file_layout(path)
    if layout is None:
        return path.parent
    return layout.fixture_dir


def definition_matches_eval_kind(definition: EvalDefinition, kind: str, path: Path) -> bool:
    layout = eval_file_layout(path)
    role = layout.role if layout else definition.kind
    if kind in {"validation", "standard"}:
        return True
    return role == kind


EvalDefinition = SanityEvalDefinition | RubricEvalDefinition | RuntimeEvalDefinition


def eval_role(path: Path) -> str:
    layout = eval_file_layout(path)
    if layout is None or layout.role is None:
        raise pytest.UsageError(f"eval files must live under eval/sanity, eval/qual, or eval/runtime: {path}")
    return layout.role


def schema_name_for_role(role: str) -> str:
    if role == "sanity":
        return "sanity.schema.json"
    if role == "rubric":
        return "rubric.schema.json"
    if role == "runtime":
        return "runtime.schema.json"
    raise pytest.UsageError(f"unknown eval role: {role}")


def definition_model_for_role(role: str):
    if role == "sanity":
        return SanityEvalDefinition
    if role == "rubric":
        return RubricEvalDefinition
    if role == "runtime":
        return RuntimeEvalDefinition
    raise pytest.UsageError(f"unknown eval role: {role}")


def infer_repo_root(start: Path) -> Path:
    current = start if start.is_dir() else start.parent
    for candidate in (current, *current.parents):
        if (candidate / "skills").is_dir():
            return candidate
    raise AssertionError(f"could not find repo root with skills/ above {start}")


def selected_skill_dir(config: pytest.Config) -> Path | None:
    value = config.getoption("--skill") or ""
    if not value:
        return None
    path = Path(value).expanduser()
    if not path.is_absolute():
        path = (Path.cwd() / path).resolve()
    if not (path / "SKILL.md").is_file():
        raise pytest.UsageError(f"--skill must point to a skill directory containing SKILL.md: {path}")
    return path


def live_ab_enabled(config: pytest.Config) -> bool:
    return run_mode(config) == "ab"


def run_mode(config: pytest.Config) -> str:
    kind = eval_kind(config)
    if kind == "validation":
        return "validation"
    if config.getoption("--codex-eval-kind") or config.getoption("--ab"):
        return "ab" if bool(config.getoption("--ab")) else "with_skill"
    return settings(config).run_mode


def eval_kind(config: pytest.Config) -> str:
    value = config.getoption("--codex-eval-kind") or ""
    if value:
        return normalize_eval_kind(str(value))
    configured = settings(config).eval_kind
    if configured == "validation" and bool(config.getoption("--ab")):
        return "standard"
    return normalize_eval_kind(configured)


def normalize_eval_kind(value: str) -> str:
    return value


def sides_for_mode(mode: str) -> tuple[str, ...]:
    if mode == "with_skill":
        return ("with_skill",)
    if mode == "with_baseline":
        return ("baseline",)
    if mode == "ab":
        return ("with_skill", "baseline")
    raise ValueError(f"mode {mode} does not run Codex")


def rubric_enabled(config: pytest.Config) -> bool:
    kind = eval_kind(config)
    if kind == "rubric":
        return not bool(config.getoption("--no-rubric"))
    if kind in {"validation", "sanity", "runtime"}:
        return False
    return settings(config).rubric_enabled and not bool(config.getoption("--no-rubric"))


def runtime_enabled(config: pytest.Config) -> bool:
    return eval_kind(config) == "runtime" or settings(config).runtime_enabled or bool(config.getoption("--codex-runtime"))


def agent_model(config: pytest.Config) -> str | None:
    return config.getoption("--model") or settings(config).agent_model


def judge_model(config: pytest.Config) -> str | None:
    return settings(config).judge_model


def agent_timeout(config: pytest.Config) -> int:
    return int(config.getoption("--agent-timeout") or settings(config).agent_timeout)


def judge_timeout(config: pytest.Config) -> int:
    return settings(config).judge_timeout


def get_backend(config: pytest.Config) -> AgentBackend:
    return getattr(config, BACKEND_ATTR)


def settings(config: pytest.Config) -> CodexEvalSettings:
    return getattr(config, SETTINGS_ATTR)


def config_path(config: pytest.Config) -> Path | None:
    value = config.getoption("--codex-eval-config") or ""
    if not value:
        return None
    path = Path(value).expanduser()
    if not path.is_absolute():
        path = config.rootpath / path
    return path if path.exists() or path.is_symlink() else None


def validate_case(case: EvalCase, repo_root: Path, skill_dir: Path | None = None) -> None:
    if case.fixture_dir is None or not case.fixture_dir.is_dir():
        raise AssertionError(f"{case.id}: eval directory is missing")

    skill_file = resolve_skill_source(repo_root, case.skill, case.skill_source, skill_dir) / "SKILL.md"
    if not skill_file.is_file():
        raise AssertionError(f"{case.id}: missing skill source {skill_file}")


def session_run(config: pytest.Config, repo_root: Path, skill: str, mode: str, kind: str) -> dict[str, Any]:
    runs: dict[tuple[str, str, str, str], dict[str, Any]] = getattr(config, RUNS_ATTR)
    key = (str(repo_root), skill, kind, mode)
    if key not in runs:
        runs[key] = {
            "mode": mode,
            "eval_kind": kind,
            "repo_root": repo_root,
            "run_root": new_run_root(repo_root, skill, getattr(config, RUN_ID_ATTR, None)),
            "skill": skill,
            "metadata": run_metadata(config, repo_root, skill, mode),
            "results": [],
        }
    return runs[key]


def run_metadata(config: pytest.Config, repo_root: Path, skill: str, mode: str) -> dict[str, Any]:
    path = config_path(config)
    workers = (
        config.workerinput["workercount"]
        if is_xdist_worker(config)
        else getattr(config.option, "numprocesses", None) or 1
    )
    backend = get_backend(config)
    grading_enabled = mode != "validation" and rubric_enabled(config)
    metadata = {
        "mode": mode,
        "eval_kind": eval_kind(config) if mode != "validation" else "validation",
        "ab_enabled": mode == "ab",
        "skill": skill,
        "run_id": getattr(config, RUN_ID_ATTR, ""),
        "repo_root": str(repo_root),
        "config_path": display_path(path, repo_root) if path else "",
        "agent_model": agent_model(config) or "",
        "judge_model": (judge_model(config) or agent_model(config) or "") if grading_enabled else "",
        "agent_backend": backend.name,
        "agent_timeout": str(agent_timeout(config)),
        "judge_timeout": str(judge_timeout(config)),
        "rubric_enabled": grading_enabled,
        "runtime_enabled": runtime_enabled(config),
        "workers": str(workers),
    }
    if mode == "ab":
        metadata["comparison_prompt"] = "shared_task"
    return metadata


def validation_selection_scope(
    repo_root: Path,
    skill: str,
    results: list[ValidationResult],
) -> str:
    root = repo_root.resolve()
    eval_root = root / "evals" if (root / "evals").is_dir() else root
    expected = []
    try:
        eval_paths = iter_eval_files(eval_root)
    except (OSError, ValueError):
        return "filtered"
    for path in eval_paths:
        try:
            definition = load_eval_definition(path)
            if definition.skill != skill:
                continue
            for prompt in definition.prompts:
                expected.append(validation_selection_key(
                    path,
                    eval_fixture_dir(path),
                    prompt.id,
                    definition.kind,
                    prompt.eval_inputs,
                ))
        except (
            OSError,
            TypeError,
            ValueError,
            JSONSchemaValidationError,
        ):
            return "filtered"
    try:
        selected = [
            validation_selection_key(
                Path(result.definition_path),
                Path(result.fixture_dir),
                result.prompt_id,
                result.eval_kind,
                result.selected_eval_inputs,
            )
            for result in results
            if result.skill == skill
        ]
    except OSError:
        return "filtered"
    expected_keys = set(expected)
    if len(expected_keys) != len(expected):
        return "filtered"
    return "full" if set(selected) == expected_keys else "filtered"


def validation_selection_key(
    definition_path: Path,
    fixture_dir: Path,
    prompt_id: str,
    eval_kind_value: str,
    eval_inputs: list[str] | None,
) -> tuple[str, str, str, str, tuple[str, ...]]:
    return (
        str(definition_path.resolve()),
        str(fixture_dir.resolve()),
        prompt_id,
        eval_kind_value,
        tuple(eval_inputs or []),
    )


def progress_label(config: pytest.Config) -> str:
    kind = eval_kind(config)
    mode = run_mode(config)
    return kind if mode == "validation" else f"{kind}:{mode}"


def display_path(path: Path, repo_root: Path) -> str:
    try:
        return str(path.resolve().relative_to(repo_root.resolve()))
    except ValueError:
        return str(path)


def validation_result(
    case: EvalCase,
    repo_root: Path,
    skill_dir: Path | None,
    selected_config_path: Path | None,
    *, comparison: bool = False,
) -> ValidationResult:
    resolved_skill_dir = resolve_skill_source(repo_root, case.skill, case.skill_source, skill_dir)
    if case.definition_path is None or case.fixture_dir is None:
        raise ValueError(f"case {case.id} is missing its source location")
    sanity_count = len(case.checks) if isinstance(case, SanityEvalCase) else 0
    rubric_count = len(case.rubric) if isinstance(case, RubricEvalCase) else 0
    runtime_count = len(case.checks) if isinstance(case, RuntimeEvalCase) else 0
    return ValidationResult(
        id=case.id,
        base_id=case.base_id,
        prompt_id=case.prompt_id,
        skill=case.skill,
        language=case.language,
        service=case.service,
        definition_path=str(case.definition_path.resolve()),
        fixture_dir=str(case.fixture_dir.resolve()),
        skill_path=str(resolved_skill_dir.resolve()),
        config_path=str(selected_config_path or ""),
        eval_kind=case.kind,
        selected_eval_inputs=list(case.eval_inputs or []),
        sanity_check_count=sanity_count,
        rubric_check_count=rubric_count,
        runtime_check_count=runtime_count,
        source_files=source_input_digests(
            repo_root,
            case.skill,
            case.kind,
            resolved_skill_dir,
            selected_config_path,
            definition_path=case.definition_path,
            fixture_dir=case.fixture_dir,
            prompt_id=case.prompt_id,
            eval_inputs=case.eval_inputs,
            comparison=comparison,
        ),
    )


def _create_backend(config: pytest.Config) -> AgentBackend:
    s = settings(config)
    cli_backend = config.getoption("--agent-backend") or ""
    cli_command = config.getoption("--agent-command") or ""
    backend_name = cli_backend or s.agent_backend
    command = cli_command or s.agent_command or None
    extra_args = list(s.agent_extra_args) if s.agent_extra_args else None
    return create_backend(name=backend_name, command=command, extra_args=extra_args)


def validate_live_result(result: CaseResult, *, require_valid_rubric: bool = False) -> None:
    failures: list[str] = []
    if require_valid_rubric:
        for label, side in (("with_skill", result.with_skill), ("baseline", result.baseline)):
            if side is None:
                continue
            valid = False
            if side.rubric_result_path:
                try:
                    data = json.loads(Path(side.rubric_result_path).read_text(encoding="utf-8"))
                    valid = data["status"] == "complete"
                except (OSError, ValueError, KeyError, TypeError):
                    pass
            if not valid:
                detail = "; ".join(side.errors) or "no valid rubric output"
                failures.append(f"{label} rubric grading failed: {detail}")
    if result.with_skill is not None and result.with_skill.exit_code != 0:
        failures.append(f"with_skill exited {result.with_skill.exit_code}")
    if result.baseline is not None and result.baseline.exit_code != 0:
        failures.append(f"baseline exited {result.baseline.exit_code}")
    if result.with_skill is not None and result.with_skill.grade.total == 0:
        failures.append("with_skill produced no checks")
    if result.with_skill is not None:
        required_guards = {"final-message-present", "skills-loaded"}
        if result.baseline is None:
            required_guards.add("skill-instructions-read")
        guards = {check.id: check for check in result.with_skill.grade.checks if check.id in required_guards}
        failed_guards = sorted(
            guard_id
            for guard_id in required_guards
            if guard_id not in guards or not guards[guard_id].passed or guards[guard_id].skipped
        )
        if failed_guards:
            failures.append("with_skill guard failed: " + ", ".join(failed_guards))
    if result.baseline is not None and result.baseline.grade.total == 0:
        failures.append("baseline produced no checks")
    if result.baseline is not None:
        required_guards = {"baseline-skill-isolation", "final-message-present", "skills-not-loaded"}
        guards = {check.id: check for check in result.baseline.grade.checks if check.id in required_guards}
        failed_guards = sorted(
            guard_id
            for guard_id in required_guards
            if guard_id not in guards or not guards[guard_id].passed or guards[guard_id].skipped
        )
        if failed_guards:
            failures.append("baseline guard failed: " + ", ".join(failed_guards))
    if result.with_skill is None and result.baseline is None:
        failures.append("no Codex side result was produced")
    if failures:
        raise AssertionError(f"{result.id}: " + "; ".join(failures))
