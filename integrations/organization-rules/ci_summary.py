"""Publish the organization standards result from a protected CI job."""

import argparse
import html
from itertools import islice
import json
import os
from pathlib import Path
import re
import sys
from urllib.error import URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

START = "<!-- obstudio-organization-standards:start -->"
END = "<!-- obstudio-organization-standards:end -->"
SUCCESS = {"PASS", "REVIEWED"}
STALE_INPUTS = {"inputs_changed", "rules_changed", "runtime_inputs_mismatch", "source_changed"}
SUMMARY_LIMIT = 6
DETAIL_LIMIT = 30
RESULT_LABELS = {"FAIL": "Failed", "BLOCKED": "Blocked", "PASS": "Passed", "NOT_APPLICABLE": "Not applicable"}
INSTRUMENTATION_LABELS = {**RESULT_LABELS, "FAIL": "🔴 Failed", "BLOCKED": "🟡 Blocked", "PASS": "🟢 Passed"}


def markdown(value, limit=250):
    # Keep report text on one line and prevent Markdown, mentions and GitLab
    # quick actions from being interpreted as part of the description.
    text = " ".join(str(value or "").split())
    if len(text) > limit:
        text = text[:limit - 1] + "…"
    text = re.sub(r"([\\`*_{}\[\]()#+!|~$])", r"\\\1", html.escape(text, quote=False))
    return text.replace("@", "@\u200b").replace("://", ":\u200b//").replace("www.", "www.\u200b")


def read_report(path, revision):
    if not path.exists():
        return {"status": "BLOCKED", "issues": [{"message": "Studio could not finish verification. See the verifier job for details."}]}
    with path.open("rb") as report:
        data = report.read((8 << 20) + 1)
    if len(data) > 8 << 20:
        raise ValueError("organization standards report is too large")
    value = json.loads(data)
    if value["revision"] != revision:
        raise ValueError("organization standards report describes a different revision")
    return value


def check_table(checks, labels):
    yield "| Check | Result | Reason |"
    yield "| --- | --- | --- |"
    for status, title, reason in checks:
        yield f"| {markdown(title, 120) or '—'} | {labels[status]} | {markdown(reason)} |"


def append_check_tables(lines, rows, detail_label, labels=RESULT_LABELS):
    visible_checks = [
        (status, title, reason)
        for status in ("FAIL", "BLOCKED", "NOT_APPLICABLE")
        for title, reason in islice(rows[status], SUMMARY_LIMIT)
    ]
    if visible_checks:
        lines.extend(("", *check_table(visible_checks, labels)))
    additional_count = sum(len(checks) for checks in rows.values()) - len(visible_checks)
    if additional_count:
        additional_checks = (
            (status, title, reason)
            for status, checks in rows.items()
            for title, reason in islice(checks, 0 if status == "PASS" else SUMMARY_LIMIT, None)
        )
        lines.extend(("", "<details>", f"<summary>{detail_label}</summary>", "",
                      *check_table(islice(additional_checks, DETAIL_LIMIT), labels)))
        remaining = additional_count - DETAIL_LIMIT
        if remaining > 0:
            lines.extend(("", f"{remaining} more checks in the full report."))
        lines.extend(("", "</details>"))


def check_title(check):
    target = (check.get("target") or {}).get("id")
    return " · ".join(value for value in (check.get("ruleId"), target, check.get("case")) if value)


def render_instrumentation_gate(report, revision, report_url, report_available):
    issues = report.get("issues") or []
    stale = any(issue.get("code") in STALE_INPUTS for issue in issues)
    lines = ["## Organization standards", "", f"Commit `{revision[:12]}`"]
    for key, heading in (("instrumentation", "Instrumentation gate"), ("runtime", "Runtime verification")):
        section = report.get(key) or {}
        status = section.get("status", "NOT_RUN")
        if stale:
            status = "BLOCKED"
        labels = INSTRUMENTATION_LABELS if key == "instrumentation" else RESULT_LABELS
        lines.extend(("", f"### {heading}", "", labels.get(status, "Not run")))
        if key == "runtime":
            lines.append("Informational")
        if section.get("reason") and not stale:
            lines.extend(("", "| Reason |", "| --- |", f"| {markdown(section['reason'])} |"))
        rows = {outcome: {} for outcome in RESULT_LABELS}
        for check in [] if stale else section.get("checks") or []:
            if check["status"] in rows:
                rows[check["status"]][check_title(check), check.get("reason") or ""] = None
        if any(rows.values()):
            outcomes = ("PASS", "FAIL", "BLOCKED") + (("NOT_APPLICABLE",) if rows["NOT_APPLICABLE"] else ())
            counts = (f"{len(rows[outcome])} {RESULT_LABELS[outcome].lower()}" for outcome in outcomes)
            lines.extend(("", " · ".join(counts)))
        if key == "instrumentation":
            for issue in issues:
                rows["BLOCKED"]["", issue["message"]] = None
        append_check_tables(lines, rows, f"More {key} checks", labels)
    label = "View full organization standards report" if report_available else "View organization standards job"
    lines.extend(("", f"[{label}]({report_url})"))
    return "\n".join(lines)


def render_summary(report, revision, report_url, report_available=True):
    if report.get("instrumentation") is not None:
        return render_instrumentation_gate(report, revision, report_url, report_available)
    issues = report.get("issues") or []
    if any(issue.get("code") in STALE_INPUTS for issue in issues):
        issues = [issue for issue in issues if issue.get("code") in STALE_INPUTS]
        report = {}
    runtime = (report.get("runtime") or {}).get("checks") or []
    checks = runtime + (report.get("submittedChecks") or [])
    if report.get("status") in SUCCESS and not any(check["status"] == "NOT_APPLICABLE" for check in checks):
        return ""
    rows = {status: {} for status in RESULT_LABELS}

    def add(status, title, reason):
        rows[status][title, reason] = None

    for check in checks:
        if check["status"] in rows:
            label = check_title(check)
            default_reason = "Check passed." if check["status"] == "PASS" else "Verification did not finish this check."
            add(check["status"], label, check.get("reason") or default_reason)

    for review in report.get("reviews") or []:
        status = {"concern": "FAIL", "not_assessed": "BLOCKED"}.get(review.get("status"))
        if status and not any(title.split(" · ")[0] == review.get("id") for title, _ in rows[status]):
            add(status, review.get("id") or "Written rule", review.get("reason") or "Review is unfinished.")

    for issue in issues:
        code = issue.get("code")
        status = "FAIL" if code in {"runtime_fail", "rule_concern"} else "BLOCKED"
        message = issue.get("message") or "Verification could not finish."
        if code in {"runtime_fail", "runtime_blocked"} and any(c["status"] == status for c in runtime):
            continue
        if code in {"rule_concern", "rule_not_assessed"}:
            rule = message.split(":", 1)[0]
            if any(title.split(" · ")[0] == rule for title, _ in rows[status]):
                continue
        if (code == "report_invalid" and report.get("submittedChecks")
                and message == "instrumentation results are missing or unfinished"):
            continue
        add(status, "", message)

    lines = ["## Organization standards", "", f"Commit `{revision[:12]}`"]
    if runtime:
        outcomes = ("PASS", "FAIL", "BLOCKED")
        counts = {status: 0 for status in outcomes}
        for check in runtime:
            if check["status"] in counts:
                counts[check["status"]] += 1
        totals = (f"{counts[status]} {label}" for status, label in zip(outcomes, ("passed", "failed", "blocked")))
        lines.extend(("", "Runtime checks · " + " · ".join(totals)))
    append_check_tables(lines, rows, "More organization checks")
    label = "View full organization standards report" if report_available else "View organization standards job"
    lines.extend(("", f"[{label}]({report_url})"))
    return "\n".join(lines)


def update_description(body, summary):
    body = body or ""
    section = f"{START}\n\n{summary}\n\n{END}" if summary else ""
    if START not in body and END not in body:
        return section + ("\n\n" if section and body else "") + body
    before, opening, rest = body.partition(START)
    _, closing, after = rest.partition(END)
    if not opening or not closing or END in before or START in rest or END in after:
        raise ValueError("organization standards section markers are malformed")
    if section:
        return before + section + after
    return before + (after[2:] if after.startswith("\n\n") else after)


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def validate_url(value):
    parsed = urlsplit(value)
    secure = parsed.scheme == "https" or (
        parsed.scheme == "http" and parsed.hostname in {"127.0.0.1", "localhost", "gitlab.localhost"}
    )
    if (not secure or not parsed.hostname or parsed.username or parsed.password
            or parsed.query or parsed.fragment or any(c.isspace() or c in '<>()' for c in value)):
        raise ValueError("invalid CI URL")
    return value.rstrip("/")


def publish(args, call):
    if args.provider == "gitlab":
        if not args.project.isdecimal() or args.pipeline is None:
            raise ValueError("GitLab needs the approved project and pipeline IDs")
        path = f"/projects/{args.project}/merge_requests/{args.number}"
        body_field, state, method = "description", "opened", "PUT"
    else:
        if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", args.project):
            raise ValueError("invalid GitHub repository")
        path = f"/repos/{args.project}/pulls/{args.number}"
        body_field, state, method = "body", "open", "PATCH"

    report = read_report(args.report, args.revision)
    link = validate_url(args.report_url)
    report_available = args.report.with_suffix(".md").is_file()
    summary = render_summary(report, args.revision, link, report_available)

    change = call("GET", path)
    if args.provider == "gitlab":
        head_pipeline = change.get("head_pipeline") or {}
        current = (change.get("sha") == (args.source_revision or args.revision)
                   and head_pipeline.get("id") == args.pipeline
                   and head_pipeline.get("sha") == args.revision)
    else:
        current = (change.get("head") or {}).get("sha") == args.revision
    if change.get("state") != state or not current:
        print("Organization standards summary skipped for an older run.")
        return
    body = change.get(body_field) or ""
    updated = update_description(body, summary)
    if updated != body:
        payload = {body_field: updated}
        if args.provider == "gitlab" and change.get("lock_version") is not None:
            payload["lock_version"] = change["lock_version"]
        call(method, path, payload)
        print("Updated the organization standards section.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("provider", choices=["gitlab", "github"])
    parser.add_argument("--api", required=True)
    parser.add_argument("--project", required=True)
    parser.add_argument("--number", type=int, required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--pipeline", type=int)
    parser.add_argument("--source-revision")
    parser.add_argument("--report", type=Path, required=True)
    parser.add_argument("--report-url", required=True)
    args = parser.parse_args()

    try:
        revisions = [args.revision] if args.source_revision is None else [args.revision, args.source_revision]
        if args.number <= 0 or any(not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", sha) for sha in revisions):
            raise ValueError("invalid CI change number or revision")
        base = validate_url(args.api)
        token = os.environ.get("ORG_RULES_SUMMARY_TOKEN")
        if not token:
            raise ValueError("organization standards summary credential is missing")
        opener = build_opener(NoRedirect())

        def call(method, path, data=None):
            headers = {"Content-Type": "application/json", "Accept": "application/json", "Authorization": f"Bearer {token}"}
            payload = json.dumps(data).encode() if data is not None else None
            req = Request(base + path, data=payload, headers=headers, method=method)
            with opener.open(req, timeout=15) as response:
                return json.load(response)

        publish(args, call)
    except URLError as exc:
        status = getattr(exc, "code", "connection error")
        print(f"Could not publish the organization standards summary ({status}).", file=sys.stderr)
        return 1
    except (OSError, KeyError, TypeError, ValueError) as exc:
        print(f"Could not publish the organization standards summary ({type(exc).__name__}).", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
