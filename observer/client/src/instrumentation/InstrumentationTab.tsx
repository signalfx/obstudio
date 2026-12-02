import React, { useEffect, useState } from "react";
import { fetchArtifacts, type SkillArtifact } from "../api/client";
import { formatUtcTimestamp } from "../format";
import { CopyTextButton } from "../layout";

interface InstrumentationTabProps {
  /** Registered repo chosen in the repo switcher; null reads the active one. */
  workspace: string | null;
}

const ARTIFACT_TITLES: Record<string, string> = {
  "otel-audit.json": "Audit",
  "otel-instrumentation.json": "Instrumentation",
  "otel-verify.json": "Verification",
};

const STATUS_LABELS: Record<SkillArtifact["status"], string> = {
  ok: "Available",
  missing: "Not generated",
  invalid: "Invalid JSON",
  too_large: "Too large",
  error: "Unreadable",
};

type SummaryRow = [label: string, value: string];

function asRecord(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : null;
}

function asText(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

/** "3 (2 working, 1 not proven)": the findings count, split by status. */
function findingsSummary(findings: unknown[]): string {
  const byStatus = new Map<string, number>();
  for (const finding of findings) {
    const status = asText(asRecord(finding)?.status).replaceAll("_", " ");
    if (status) byStatus.set(status, (byStatus.get(status) ?? 0) + 1);
  }
  const parts = [...byStatus].map(([status, count]) => `${count} ${status}`);
  return parts.length > 0 ? `${findings.length} (${parts.join(", ")})` : String(findings.length);
}

/**
 * Picks a few headline fields from a skill file. The skills share a loose
 * meta/findings shape. Anything missing is skipped, so a format change only
 * shortens the summary.
 */
export function summarizeArtifact(artifact: SkillArtifact): SummaryRow[] {
  const content = asRecord(artifact.content);
  if (!content) return [];
  const rows: SummaryRow[] = [];
  const meta = asRecord(content.meta);
  const service = asText(meta?.service_name);
  if (service) rows.push(["Service", service]);
  const result = asText(meta?.result) || asText(meta?.status);
  if (result) rows.push(["Result", result]);
  const date = asText(meta?.date);
  if (date) rows.push(["Generated", date]);
  if (Array.isArray(content.findings)) rows.push(["Findings", findingsSummary(content.findings)]);
  return rows;
}

function formatBytes(size: number): string {
  if (size < 1024) return `${size} B`;
  return `${(size / 1024).toFixed(size < 10 * 1024 ? 1 : 0)} KB`;
}

function ArtifactCard({ artifact }: { artifact: SkillArtifact }): React.ReactElement {
  const [rawOpen, setRawOpen] = useState(false);
  const title = ARTIFACT_TITLES[artifact.name] ?? artifact.name;
  const command = `$${artifact.skill}`;
  const summary = summarizeArtifact(artifact);
  const modified = artifact.modifiedAt ? new Date(artifact.modifiedAt) : null;

  return (
    <article className={`artifact-card artifact-card--${artifact.status}`} aria-label={`${title} artifact`}>
      <header className="artifact-card__header">
        <h3 className="artifact-card__title">{title}</h3>
        <span className="artifact-card__status">{STATUS_LABELS[artifact.status]}</span>
      </header>
      <p className="artifact-card__meta">
        <code>{artifact.name}</code>
        {modified && !Number.isNaN(modified.getTime()) ? ` · Updated ${formatUtcTimestamp(modified)} UTC` : ""}
        {artifact.size ? <> · <span className="artifact-card__size">{formatBytes(artifact.size)}</span></> : null}
      </p>

      {summary.length > 0 ? (
        <dl className="artifact-card__summary">
          {summary.map(([label, value]) => (
            <div key={label} className="artifact-card__row">
              <dt>{label}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
      ) : null}

      {artifact.status === "ok" ? (
        <details className="artifact-card__raw" open={rawOpen} onToggle={(event) => setRawOpen(event.currentTarget.open)}>
          <summary>Raw JSON</summary>
          {/* Rendered only while open: a file can be up to 1 MiB. */}
          {rawOpen ? <pre className="artifact-card__json">{JSON.stringify(artifact.content, null, 2)}</pre> : null}
        </details>
      ) : (
        <div className="artifact-card__empty">
          {artifact.message ? <p className="artifact-card__message">{artifact.message}</p> : null}
          {artifact.status !== "too_large" ? (
            <span className="command-chip">
              <code className="overview-checklist__command">{command}</code>
              <CopyTextButton text={command} label={`${command} command`} />
            </span>
          ) : null}
        </div>
      )}
    </article>
  );
}

/**
 * Read-only view of the latest file each instrumentation skill wrote to the
 * repo's .observe directory, so the reader stays in the Explorer.
 */
export function InstrumentationTab({ workspace }: InstrumentationTabProps): React.ReactElement {
  const [artifacts, setArtifacts] = useState<SkillArtifact[]>([]);
  const [state, setState] = useState<"loading" | "loaded" | "error">("loading");
  const [reloads, setReloads] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    setState("loading");
    fetchArtifacts(controller.signal, workspace)
      .then((files) => {
        if (controller.signal.aborted) return;
        setArtifacts(files);
        setState("loaded");
      })
      .catch(() => {
        if (controller.signal.aborted) return;
        setArtifacts([]);
        setState("error");
      });
    return () => controller.abort();
  }, [reloads, workspace]);

  return (
    <section id="panel-instrumentation" className="tab-panel" role="tabpanel" aria-label="Instrumentation">
      <div className="instrumentation-tab__scroll">
        <div className="artifacts-view__header">
          <h2 className="artifacts-view__title">
            Instrumentation output{workspace ? ` for ${workspace}` : ""}
          </h2>
          <button type="button" className="overview-checklist__nav" onClick={() => setReloads((n) => n + 1)}>
            <span aria-hidden="true">↻</span> Refresh
          </button>
        </div>
        <p className="artifacts-view__hint">The latest file each skill wrote to this repo's .observe folder.</p>

        {state === "loading" && artifacts.length === 0 ? (
          <p className="artifacts-view__status" role="status">Loading…</p>
        ) : null}
        {state === "error" ? (
          <p className="overview-checklist__error" role="alert">
            Could not reach Splunk Observability Studio to load the instrumentation output.
          </p>
        ) : null}
        {artifacts.length > 0 ? (
          <div className="artifacts-view__list">
            {artifacts.map((artifact) => <ArtifactCard key={artifact.name} artifact={artifact} />)}
          </div>
        ) : null}
      </div>
    </section>
  );
}
