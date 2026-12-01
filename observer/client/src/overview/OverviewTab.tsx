import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  auditReportPath,
  fetchInstrumentationScore,
  fetchServiceStats,
  fetchSplunkExportStatus,
  type InstrumentationScore,
  type ServiceStats,
} from "../api/client";
import type { LogRecord, Stats, TraceSummary } from "../api/types";
import { useCloudBridge, type SkillDocsId } from "../cloud/bridge";
import { CLOUD_CONNECT_DESCRIPTION } from "../cloud/copy";
import { TelemetryEmptyState } from "../components/EmptyState";
import { formatUtcTimestamp } from "../format";
import { CopyTextButton } from "../layout";
import { displayMessage, isErrorLog, logKey } from "../logs/LogsTab";
import { ArtifactsView } from "./ArtifactsView";

/** Agent skill a checklist step hands off to. */
export interface OverviewSkillRef {
  /** Trigger the user types in their coding agent, e.g. "$otel-instrument". */
  command: string;
  docsUrl: string;
  /** Identifier the IDE bridge maps to a docs URL on its own side. */
  id: SkillDocsId;
}

/** In-app tab a checklist step hands off to, when no skill covers it. */
export type OverviewChecklistTarget = "cloud";

export interface OverviewChecklistItem {
  label: string;
  skill?: OverviewSkillRef;
  target?: OverviewChecklistTarget;
}

const skillDocsUrl = (name: string): string =>
  `https://github.com/signalfx/obstudio/blob/main/skills/${name}/SKILL.md`;

export const OTEL_AUDIT_SKILL: OverviewSkillRef = {
  command: "$otel-audit",
  docsUrl: skillDocsUrl("otel-audit"),
  id: "otel-audit",
};

export const OTEL_INSTRUMENT_SKILL: OverviewSkillRef = {
  command: "$otel-instrument",
  docsUrl: skillDocsUrl("otel-instrument"),
  id: "otel-instrument",
};

export const OTEL_VERIFY_SKILL: OverviewSkillRef = {
  command: "$otel-verify",
  docsUrl: skillDocsUrl("otel-verify"),
  id: "otel-verify",
};

interface OverviewTabProps {
  /** Invoked by checklist steps that hand off to the Cloud tab. */
  onOpenCloud?: () => void;
  /** Whether any telemetry has arrived, or undefined while loading. */
  hasTelemetry?: boolean;
  stats?: Stats | null;
  logs?: LogRecord[];
  traces?: TraceSummary[];
  onOpenServices?: () => void;
  onOpenLogs?: () => void;
  /** Registered repo chosen in the repo switcher; null reads the active one. */
  workspace?: string | null;
}

// --- Stub data -------------------------------------------------------------
// The instrumentation score is real (see /api/audit/score). The skill list is
// still fixed: there is no source for per-step completion yet.

const INSTRUMENTATION_SKILLS: OverviewChecklistItem[] = [
  { label: "Audit instrumentation", skill: OTEL_AUDIT_SKILL },
  { label: "Add auto-instrumentation", skill: OTEL_INSTRUMENT_SKILL },
  { label: "Confirm data flowing", skill: OTEL_VERIFY_SKILL },
];

export const SPLUNK_CONFIGURE_SKILL: OverviewSkillRef = {
  command: "$splunk-configure",
  docsUrl: skillDocsUrl("splunk-configure"),
  id: "splunk-configure",
};

export const SPLUNK_DETECTOR_PUBLISH_SKILL: OverviewSkillRef = {
  command: "$splunk-detector-publish",
  docsUrl: skillDocsUrl("splunk-detector-publish"),
  id: "splunk-detector-publish",
};

export const SPLUNK_DASHBOARD_PUBLISH_SKILL: OverviewSkillRef = {
  command: "$splunk-dashboard-publish",
  docsUrl: skillDocsUrl("splunk-dashboard-publish"),
  id: "splunk-dashboard-publish",
};

const CLOUD_SKILLS: OverviewChecklistItem[] = [
  { label: "Generate detector Terraform", skill: SPLUNK_CONFIGURE_SKILL },
  { label: "Publish detectors", skill: SPLUNK_DETECTOR_PUBLISH_SKILL },
  { label: "Publish dashboards", skill: SPLUNK_DASHBOARD_PUBLISH_SKILL },
];

/** Path the collector serves the active repo's human-readable report from. */
export const AUDIT_REPORT_URL = auditReportPath();

/**
 * Renders a score component to at most one decimal place.
 *
 * Partial credit divides, so a readiness average can arrive as
 * 16.666666666666668. The server rounds too; this keeps the UI readable
 * regardless of which build is serving it, and drops a trailing ".0" so whole
 * numbers stay whole.
 */
export function formatScoreValue(value: number): string {
  if (!Number.isFinite(value)) return "—";

  return String(Math.round(value * 10) / 10);
}

/**
 * One line of the score derivation: what it is worth, what it earned, and why.
 * A row that earned nothing is dimmed so the shortfalls stand out.
 */
const QUALITY_COMPONENT_LABELS = new Set(["Findings", "Anti-patterns"]);
const COVERAGE_COMPONENT_ORDER = ["Metrics", "Spans", "Logs"];

function ScoreRow({ label, earned, max, detail, onDetailClick, isTotal }: {
  label: string;
  earned: number;
  max: number;
  detail?: string;
  onDetailClick?: () => void;
  isTotal?: boolean;
}): React.ReactElement {
  const state = max > 0 && earned >= max ? "full" : earned > 0 ? "partial" : "empty";

  return (
    <div className={`overview-score__row overview-score__row--${state}${isTotal ? " overview-score__row--total" : ""}`}>
      <dt className="overview-score__row-label">{label}</dt>
      <dd className={detail ? "overview-score__row-detail-cell" : "overview-score__row-value"}>
        {detail ? (
          onDetailClick ? (
            <button
              type="button"
              className="overview-score__row-detail overview-score__row-detail--link"
              onClick={onDetailClick}
            >
              {detail}
            </button>
          ) : (
            <span className="overview-score__row-detail">{detail}</span>
          )
        ) : (
          `${formatScoreValue(earned)}/${formatScoreValue(max)}`
        )}
      </dd>
    </div>
  );
}

/** One titled group of report bullets inside the disclosure section. */
function ReportList({ title, items, emptyLabel, id }: {
  title: string;
  items: string[] | null | undefined;
  emptyLabel: string;
  id?: string;
}): React.ReactElement {
  // Tolerate a null field from an older server build that marshalled empty
  // slices as null.
  const entries = items ?? [];

  return (
    <div className="overview-report__group" id={id}>
      <h3 className="overview-report__group-title">
        {title}
        {entries.length > 0 ? <span className="overview-report__count">{entries.length}</span> : null}
      </h3>
      {entries.length === 0 ? (
        <p className="overview-report__empty">{emptyLabel}</p>
      ) : (
        <ul className="overview-report__list">
          {entries.map((item, index) => (
            <li key={`${title}-${index}`} className="overview-report__item">{item}</li>
          ))}
        </ul>
      )}
    </div>
  );
}

/**
 * A titled card listing skills, each with its trigger command and docs link.
 * When `empty` is supplied the skills are withheld and that node is rendered
 * instead — used to gate the cloud skills behind a live connection.
 */
function SkillCard({ id, title, items, onOpenSkillDocs, empty, badge }: {
  id: string;
  title: string;
  items: OverviewChecklistItem[];
  onOpenSkillDocs: (event: React.MouseEvent<HTMLAnchorElement>, skill: SkillDocsId) => void;
  empty?: React.ReactNode;
  badge?: React.ReactNode;
}): React.ReactElement {
  return (
    <article className="overview-checklist" id={id} aria-labelledby={`${id}-title`}>
      <div className="overview-checklist__header">
        <h2 className="overview-checklist__title" id={`${id}-title`}>{title}</h2>
        {badge}
      </div>
      {empty ?? (
        <ul className="overview-checklist__list">
          {items.map((item) => {
            const { skill } = item;
            return (
              <li key={item.label} className="overview-checklist__item">
                <span className="overview-checklist__label">{item.label}</span>
                {skill ? (
                  <span className="overview-checklist__actions">
                    <span className="command-chip">
                      <code className="overview-checklist__command">{skill.command}</code>
                      <CopyTextButton text={skill.command} label={`${skill.command} command`} />
                    </span>
                    <a
                      className="overview-checklist__docs-link"
                      href={skill.docsUrl}
                      onClick={(event) => onOpenSkillDocs(event, skill.id)}
                      rel="noopener noreferrer"
                      target="_blank"
                    >
                      Skill docs
                      <span aria-hidden="true"> ↗</span>
                    </a>
                  </span>
                ) : null}
              </li>
            );
          })}
        </ul>
      )}
    </article>
  );
}

const SUMMARY_LIMIT = 5;
/** Wait between service stats refetches while spans stream in, and after a failed fetch. */
const SERVICES_REFRESH_MS = 1000;
const SERVICES_RETRY_MS = 5000;

/** Parses a log time, which the API sends as nanoseconds or RFC 3339; 0 when unset. */
function nanosToMs(ts: string | undefined): number {
  if (!ts) return 0;
  if (/^\d+$/.test(ts)) return Number(BigInt(ts) / BigInt(1_000_000));
  const ms = Date.parse(ts);
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

/** Event time, or the observed time when the producer left the event time unset. */
function logTimeMs(log: LogRecord): number {
  return nanosToMs(log.timeUnixNano) || nanosToMs(log.observedTimeUnixNano);
}

/** Newest log or trace timestamp in the client's buffer, or null when none parse. */
export function latestRecordMs(logs: LogRecord[], traces: TraceSummary[]): number | null {
  let latest = 0;
  for (const log of logs) latest = Math.max(latest, logTimeMs(log));
  for (const trace of traces) {
    const ms = trace.startTime ? Date.parse(trace.startTime) : NaN;
    if (Number.isFinite(ms)) latest = Math.max(latest, ms);
  }
  return latest > 0 ? latest : null;
}

/** What has arrived so far: counts, services with errors, and recent error logs. */
function TelemetrySummary({ stats, logs, traces, onOpenServices, onOpenLogs }: {
  stats: Stats;
  logs: LogRecord[];
  traces: TraceSummary[];
  onOpenServices?: () => void;
  onOpenLogs?: () => void;
}): React.ReactElement {
  const [services, setServices] = useState<ServiceStats[] | "error" | null>(null);
  const [servicesRetries, setServicesRetries] = useState(0);
  const servicesLoaded = useRef(false);

  // The first fetch is immediate. Later ones wait so a busy stream is one
  // request a second, and a failed one retries instead of waiting for new spans.
  useEffect(() => {
    const controller = new AbortController();
    let retry: ReturnType<typeof setTimeout> | undefined;
    const refetch = setTimeout(() => {
      fetchServiceStats(controller.signal)
        .then((rows) => {
          if (controller.signal.aborted) return;
          servicesLoaded.current = true;
          setServices(rows);
        })
        .catch(() => {
          if (controller.signal.aborted) return;
          setServices("error");
          retry = setTimeout(() => setServicesRetries((n) => n + 1), SERVICES_RETRY_MS);
        });
    }, servicesLoaded.current ? SERVICES_REFRESH_MS : 0);
    return () => {
      controller.abort();
      clearTimeout(refetch);
      clearTimeout(retry);
    };
  }, [stats.spanCount, servicesRetries]);

  const erroringServices = Array.isArray(services)
    ? services.filter((s) => s.errorCount > 0).sort((a, b) => b.errorCount - a.errorCount).slice(0, SUMMARY_LIMIT)
    : [];
  const errorLogs = logs
    .filter(isErrorLog)
    .sort((a, b) => logTimeMs(b) - logTimeMs(a))
    .slice(0, SUMMARY_LIMIT);
  const latest = latestRecordMs(logs, traces);
  // The server returns the latest 100 logs by default, so the error list covers
  // only those. Say so rather than read as a total next to the Logs count.
  const logsCapped = logs.length < stats.logCount;
  const counts: [string, number][] = [
    ["Traces", stats.traceCount],
    ["Spans", stats.spanCount],
    ["Metrics", stats.metricNameCount],
    ["Logs", stats.logCount],
  ];

  return (
    <article className="overview-checklist" aria-labelledby="overview-summary-title">
      <div className="overview-checklist__header">
        <h2 className="overview-checklist__title" id="overview-summary-title">Telemetry Received</h2>
        {latest !== null ? (
          <span className="overview-summary__meta">Latest log or trace {formatUtcTimestamp(new Date(latest))}</span>
        ) : null}
      </div>
      <dl className="overview-summary__counts">
        {counts.map(([label, value]) => (
          <div key={label} className="overview-summary__count">
            <dt className="overview-summary__meta">{label}</dt>
            <dd className="overview-summary__count-value">{value.toLocaleString()}</dd>
          </div>
        ))}
      </dl>
      <div className="overview-summary__columns">
        <section aria-labelledby="overview-summary-services">
          <div className="overview-checklist__header">
            <h3 className="overview-checklist__title" id="overview-summary-services">Services with errors</h3>
            {onOpenServices ? (
              <button type="button" className="overview-checklist__nav" onClick={onOpenServices}>
                View services <span aria-hidden="true">→</span>
              </button>
            ) : null}
          </div>
          {services === null ? (
            <p className="overview-skills__empty-hint">Loading…</p>
          ) : services === "error" ? (
            <p className="overview-skills__empty-hint">Could not load service errors.</p>
          ) : erroringServices.length === 0 ? (
            <p className="overview-skills__empty-hint">No service errors.</p>
          ) : (
            <ul className="overview-checklist__list">
              {erroringServices.map((s) => (
                <li key={s.name} className="overview-checklist__item">
                  <span className="overview-summary__text">{s.name}</span>
                  <span className="overview-summary__meta">
                    {s.errorCount} {s.errorCount === 1 ? "error" : "errors"}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </section>
        <section aria-labelledby="overview-summary-logs">
          <div className="overview-checklist__header">
            <h3 className="overview-checklist__title" id="overview-summary-logs">Recent error logs</h3>
            {onOpenLogs ? (
              <button type="button" className="overview-checklist__nav" onClick={onOpenLogs}>
                View logs <span aria-hidden="true">→</span>
              </button>
            ) : null}
          </div>
          {errorLogs.length === 0 ? (
            <p className="overview-skills__empty-hint">No error logs.</p>
          ) : (
            <ul className="overview-checklist__list">
              {errorLogs.map((log) => (
                <li key={logKey(log)} className="overview-checklist__item overview-summary__log">
                  {logTimeMs(log) > 0 ? (
                    <span className="overview-summary__meta">{formatUtcTimestamp(new Date(logTimeMs(log)))}</span>
                  ) : null}
                  {log.resource?.serviceName ? (
                    <span className="overview-summary__meta">{log.resource.serviceName}</span>
                  ) : null}
                  <span className="overview-summary__text">{displayMessage(log)}</span>
                </li>
              ))}
            </ul>
          )}
          {logsCapped ? (
            <p className="overview-summary__meta">From the latest {logs.length.toLocaleString()} logs.</p>
          ) : null}
        </section>
      </div>
    </article>
  );
}

/** Abbreviates a commit id for display, tolerating an unknown value. */
export function shortCommit(commit: string | undefined): string {
  const value = (commit ?? "").trim();
  if (value === "") return "unknown";

  return value.length > 7 ? value.slice(0, 7) : value;
}

/**
 * Maps a 0–100 instrumentation score to a qualitative tone: green at 80 and
 * above, orange from 65 to 79, red below 65.
 */
export function scoreTone(score: number): "good" | "warn" | "bad" {
  if (score >= 80) return "good";
  if (score >= 65) return "warn";
  return "bad";
}

/**
 * Landing tab summarizing instrumentation quality, coverage, and setup
 * progress. The score is derived from the latest `$otel-audit` report; the
 * instrumentation skill list is fixed.
 */
export function OverviewTab({
  onOpenCloud,
  hasTelemetry,
  stats,
  logs = [],
  traces = [],
  onOpenServices,
  onOpenLogs,
  workspace = null,
}: OverviewTabProps): React.ReactElement {
  const { bridge, callBridge } = useCloudBridge();
  const [docsError, setDocsError] = useState<string | null>(null);
  const [scoreReport, setScoreReport] = useState<InstrumentationScore | null>(null);
  // A failed request is not the same as "no audit yet" and must not tell the
  // user to run a command they may already have run.
  const [scoreState, setScoreState] = useState<"loading" | "loaded" | "error">("loading");
  const [scoreReloads, setScoreReloads] = useState(0);
  const [reportOpen, setReportOpen] = useState(true);
  const [scrollTarget, setScrollTarget] = useState<string | null>(null);
  const [showArtifacts, setShowArtifacts] = useState(false);
  const artifactsButtonRef = useRef<HTMLButtonElement>(null);
  // Set when leaving the artifacts view, so focus returns to the button that
  // opened it rather than falling back to the document.
  const returnFocusRef = useRef(false);

  useEffect(() => {
    if (!showArtifacts && returnFocusRef.current) {
      returnFocusRef.current = false;
      artifactsButtonRef.current?.focus();
    }
  }, [showArtifacts]);

  const closeArtifacts = useCallback(() => {
    returnFocusRef.current = true;
    setShowArtifacts(false);
  }, []);

  const artifactsButton = (
    <button
      type="button"
      ref={artifactsButtonRef}
      className="overview-checklist__nav"
      onClick={() => setShowArtifacts(true)}
    >
      View artifacts <span aria-hidden="true">→</span>
    </button>
  );

  const scrollAndFlash = useCallback((id: string) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.scrollIntoView({ behavior: "smooth", block: "start" });
    const heading = el.querySelector<HTMLElement>(".overview-report__group-title");
    if (heading) {
      heading.classList.remove("overview-report__group-title--flash");
      void heading.offsetWidth; // force reflow so re-clicks retrigger the animation
      heading.classList.add("overview-report__group-title--flash");
    }
  }, []);

  useEffect(() => {
    if (reportOpen && scrollTarget) {
      scrollAndFlash(scrollTarget);
      setScrollTarget(null);
    }
  }, [reportOpen, scrollTarget, scrollAndFlash]);

  const openReportAt = useCallback((target: string) => {
    if (reportOpen) {
      scrollAndFlash(target);
    } else {
      setReportOpen(true);
      setScrollTarget(target);
    }
  }, [reportOpen, scrollAndFlash]);

  // Tri-state: a failed status request is not the same as a confirmed
  // disconnection, and must not be shown as one.
  const [cloudStatus, setCloudStatus] = useState<"loading" | "connected" | "disconnected" | "error">("loading");
  const [cloudReloads, setCloudReloads] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    setScoreState("loading");
    fetchInstrumentationScore(controller.signal, workspace)
      .then((report) => {
        if (controller.signal.aborted) return;
        setScoreReport(report);
        setScoreState("loaded");
      })
      .catch(() => {
        if (controller.signal.aborted) return;
        setScoreReport(null);
        setScoreState("error");
      });
    return () => controller.abort();
  }, [scoreReloads, workspace]);

  const refreshAll = () => {
    setScoreReloads((n) => n + 1);
    setCloudReloads((n) => n + 1);
  };

  useEffect(() => {
    const controller = new AbortController();
    setCloudStatus("loading");
    fetchSplunkExportStatus(controller.signal)
      .then((status) => {
        if (controller.signal.aborted) return;
        setCloudStatus(status?.connected === true ? "connected" : "disconnected");
      })
      .catch(() => {
        if (controller.signal.aborted) return;
        setCloudStatus("error");
      });
    return () => controller.abort();
  }, [cloudReloads]);

  const scored = scoreReport?.available === true ? scoreReport : null;
  const gapLabel = scored ? `${scored.gapCount} ${scored.gapCount === 1 ? "gap" : "gaps"}` : "";
  const recLabel = scored
    ? `${scored.recommendationCount} ${scored.recommendationCount === 1 ? "recommendation" : "recommendations"}`
    : "";
  // Anti-patterns cost quality score and are listed in the disclosure just like
  // gaps, so they are outstanding work too: a report with none of one but some
  // of the other has not earned a clear check.
  const antiPatternLabel = scored && scored.antiPatternCount > 0
    ? `${scored.antiPatternCount} anti-pattern${scored.antiPatternCount === 1 ? "" : "s"}`
    : "";
  const outstandingCount = scored ? scored.gapCount + scored.antiPatternCount : 0;
  const summaryLabel = [gapLabel, antiPatternLabel, recLabel].filter(Boolean).join(" · ");

  // In a normal browser the anchor's target="_blank" opens the page. In an IDE
  // webview the host owns external navigation so the app never navigates away.
  const openSkillDocs = (event: React.MouseEvent<HTMLAnchorElement>, skill: SkillDocsId) => {
    if (!bridge) return;
    event.preventDefault();
    setDocsError(null);
    void callBridge("open-skill-docs", { skill }).catch((openError: unknown) => {
      setDocsError(openError instanceof Error && openError.message.trim() !== ""
        ? openError.message
        : "Could not open the skill documentation.");
    });
  };

  // Same reason as the skill docs, and the same shape: the host owns the URL,
  // the webview only names what it wants opened. Outside the IDE the anchor's
  // href is used unchanged.
  const openAuditReport = (event: React.MouseEvent<HTMLAnchorElement>) => {
    if (!bridge) return;
    event.preventDefault();
    setDocsError(null);
    void callBridge("open-audit-report", workspace ? { workspace } : undefined).catch((openError: unknown) => {
      setDocsError(openError instanceof Error && openError.message.trim() !== ""
        ? openError.message
        : "Could not open the audit report.");
    });
  };

  if (showArtifacts) {
    return (
      <section id="panel-overview" className="tab-panel overview-tab" role="tabpanel" aria-label="Overview">
        <div className="overview-tab__scroll">
          <ArtifactsView workspace={workspace} onBack={closeArtifacts} />
        </div>
      </section>
    );
  }

  return (
    <section id="panel-overview" className="tab-panel overview-tab" role="tabpanel" aria-label="Overview">
      <div className="overview-tab__scroll">
        {hasTelemetry === false ? (
          <TelemetryEmptyState title="No telemetry received yet." variant="card" includeSkill={false} />
        ) : null}
        <div className="overview-tab__top">
          {scored ? (
            <article
              className={`overview-score overview-score--${scoreTone(scored.score)}${scored.stale ? " is-stale" : ""}`}
              aria-label={`Audit score ${scored.score} out of 100, ${summaryLabel}`}
            >
              <p className="overview-score__label" aria-hidden="true">Audit Score</p>
              <p className="overview-score__value" aria-hidden="true">
                {scored.score}<span className="overview-score__max">%</span>
              </p>

              <dl className="overview-score__breakdown">
                <div className="overview-score__section">
                  <ScoreRow isTotal label="Coverage" earned={scored.breakdown.coverage} max={scored.breakdown.coverageMax} />
                  {scored.breakdown.components.filter((c) => !QUALITY_COMPONENT_LABELS.has(c.label)).sort((a, b) => {
                    const ai = COVERAGE_COMPONENT_ORDER.indexOf(a.label);
                    const bi = COVERAGE_COMPONENT_ORDER.indexOf(b.label);
                    return (ai === -1 ? 999 : ai) - (bi === -1 ? 999 : bi);
                  }).map((component) => (
                    <ScoreRow
                      key={component.label}
                      label={component.label}
                      earned={component.earned}
                      max={component.max}
                      detail={component.detail}
                    />
                  ))}
                </div>
                <div className="overview-score__section">
                  <ScoreRow isTotal label="Quality" earned={scored.breakdown.quality} max={scored.breakdown.qualityMax} />
                  {scored.breakdown.components.filter((c) => QUALITY_COMPONENT_LABELS.has(c.label)).map((component) => (
                    <ScoreRow
                      key={component.label}
                      label={component.label}
                      earned={component.earned}
                      max={component.max}
                      detail={component.detail}
                      onDetailClick={
                        component.label === "Findings" ? () => openReportAt("overview-report-gaps") :
                        component.label === "Anti-patterns" ? () => openReportAt("overview-report-anti-patterns") :
                        undefined
                      }
                    />
                  ))}
                </div>
              </dl>

              {scored.stale ? (
                <div className="overview-score__stale" role="status">
                  <p className="overview-score__stale-title">
                    <span aria-hidden="true">⚠ </span>Audit is out of date
                  </p>
                  {/* The two causes have different explanations: a moved
                      checkout names the commits, while an uncommitted edit —
                      what $otel-instrument produces — has no second commit to
                      name. */}
                  {scored.staleReason === "changes" ? (
                    <p className="overview-score__stale-hint">
                      Files have changed since this audit ran
                      {scored.generatedAt ? ` on ${scored.generatedAt}` : ""}, so the score describes
                      the earlier code. Re-run the audit to score the current code.
                    </p>
                  ) : (
                    <p className="overview-score__stale-hint">
                      This score describes commit <code>{shortCommit(scored.auditCommit)}</code>
                      {scored.generatedAt ? ` from ${scored.generatedAt}` : ""}; the workspace is now on{" "}
                      <code>{shortCommit(scored.workspaceCommit)}</code>. Re-run the audit to score the
                      current code.
                    </p>
                  )}
                  <span className="command-chip">
                    <code className="overview-checklist__command">{OTEL_AUDIT_SKILL.command}</code>
                    <CopyTextButton
                      text={OTEL_AUDIT_SKILL.command}
                      label={`${OTEL_AUDIT_SKILL.command} command`}
                    />
                  </span>
                </div>
              ) : null}

              {/* The commit is shown even when current, so the reader always
                  has the reference point the score describes. */}
              <div className="overview-score__footer">
                <p className="overview-score__source">
                  From {scored.source}
                  {scored.generatedAt ? ` · ${scored.generatedAt}` : ""}
                  {scored.auditCommit ? ` · ${shortCommit(scored.auditCommit)}` : ""}
                </p>
                <div className="overview-score__actions">
                  {scored.stale ? (
                    <button type="button" className="overview-checklist__nav" onClick={() => setScoreReloads((n) => n + 1)}>
                      <span aria-hidden="true">↻</span> Refresh
                    </button>
                  ) : null}
                  {artifactsButton}
                </div>
              </div>
            </article>
          ) : (
            <article className="overview-score overview-score--empty" aria-label="Audit score unavailable">
              <p className="overview-score__label" aria-hidden="true">Audit Score</p>
              <p className="overview-score__value overview-score__value--empty" aria-hidden="true">—</p>
              {scoreState === "error" ? (
                <>
                  <p className="overview-score__meta">
                    Could not reach Splunk Observability Studio to load the audit. An audit may already exist.
                  </p>
                  <button type="button" className="overview-checklist__nav" onClick={refreshAll}>
                    <span aria-hidden="true">↻</span> Retry
                  </button>
                </>
              ) : (
                <p className="overview-score__meta">
                  {scoreState === "loaded"
                    ? scoreReport?.message ?? "No instrumentation report yet. Run $otel-audit to generate one."
                    : "Loading…"}
                </p>
              )}
              {artifactsButton}
            </article>
          )}

          <div className="overview-tab__skills">
            <SkillCard
              id="overview-instrumentation-skills"
              title="Instrumentation Skills"
              items={INSTRUMENTATION_SKILLS}
              onOpenSkillDocs={openSkillDocs}
            />

            <SkillCard
              id="overview-cloud-skills"
              title="Observability Cloud Skills"
              items={CLOUD_SKILLS}
              onOpenSkillDocs={openSkillDocs}
              badge={
                <span
                  role="status"
                  className={`stream-toggle stream-toggle--status ${
                    cloudStatus === "connected" ? "stream-toggle--live"
                    : cloudStatus === "loading" ? "stream-toggle--muted"
                    : "stream-toggle--muted"
                  }`}
                >
                  <span className="stream-toggle__dot" aria-hidden="true" />
                  {cloudStatus === "connected" ? "Connected"
                    : cloudStatus === "loading" ? "Checking…"
                    : cloudStatus === "error" ? "Unavailable"
                    : "Not connected"}
                </span>
              }
              empty={cloudStatus === "connected" ? null : (
                <div className="overview-skills__empty">
                  {cloudStatus === "loading" ? (
                    <p className="overview-skills__empty-hint">Checking connection…</p>
                  ) : cloudStatus === "error" ? (
                    <>
                      <p className="overview-skills__empty-title">Connection status unavailable</p>
                      <p className="overview-skills__empty-hint">
                        Could not reach Splunk Observability Studio to check your Splunk connection, so these
                        skills are hidden. You may still be connected.
                      </p>
                      <button
                        type="button"
                        className="overview-checklist__nav"
                        onClick={() => setCloudReloads((n) => n + 1)}
                      >
                        <span aria-hidden="true">↻</span> Retry
                      </button>
                    </>
                  ) : (
                    <>
                      <p className="overview-skills__empty-title">Connect Splunk Observability Cloud</p>
                      <p className="overview-skills__empty-hint">{CLOUD_CONNECT_DESCRIPTION}</p>
                      {onOpenCloud ? (
                        <button type="button" className="overview-checklist__nav" onClick={onOpenCloud}>
                          Connect <span aria-hidden="true">→</span>
                        </button>
                      ) : null}
                    </>
                  )}
                </div>
              )}
            />

            {docsError ? (
              <p className="overview-checklist__error" role="alert">{docsError}</p>
            ) : null}
          </div>
        </div>

        {hasTelemetry && stats ? (
          <TelemetrySummary
            stats={stats}
            logs={logs}
            traces={traces}
            onOpenServices={onOpenServices}
            onOpenLogs={onOpenLogs}
          />
        ) : null}

        {scored ? (
          <div className={reportOpen ? "overview-disclosure is-open" : "overview-disclosure"}>
            <button
              type="button"
              className={`overview-callout ${outstandingCount > 0 ? "" : "overview-callout--clear"}`}
              aria-expanded={reportOpen}
              aria-controls="overview-report-details"
              onClick={() => setReportOpen((open) => !open)}
            >
              <span className="overview-callout__icon" aria-hidden="true">
                {outstandingCount > 0 ? "!" : "✓"}
              </span>
              <span className="overview-callout__text">
                <span className="overview-callout__lead">Improve Instrumentation:</span>{" "}
                {summaryLabel}
              </span>
              <span className="overview-callout__action">
                {reportOpen ? "Hide details" : "Show details"}
              </span>
            </button>

            {reportOpen ? (
              <section
                id="overview-report-details"
                className="overview-report"
                aria-label={`Instrumentation report for ${scored.serviceName || "this workspace"}`}
              >
                <header className="overview-report__header">
                  <h2 className="overview-report__title">
                    {scored.serviceName || "Instrumentation report"}
                  </h2>
                  <div className="overview-report__header-actions">
                    {scored.generatedAt ? (
                      <span className="overview-report__timestamp">Generated {scored.generatedAt}</span>
                    ) : null}
                    {/* An anchor, not a button element: it opens a URL, so
                        middle-click and open-in-new-tab keep working in a
                        browser. In the IDE webview the click is intercepted and
                        the host opens it. Only offered when $otel-audit
                        generated the HTML report. */}
                    {scored.hasHtmlReport ? (
                      <a
                        className="overview-report__view"
                        href={auditReportPath(workspace)}
                        rel="noopener noreferrer"
                        target="_blank"
                        title="Open the $otel-audit report"
                        onClick={openAuditReport}
                      >
                        View full report
                        <span aria-hidden="true"> ↗</span>
                      </a>
                    ) : null}
                  </div>
                </header>

                {scored.language || scored.framework ? (
                  <p className="overview-report__meta">
                    {[scored.language, scored.framework].filter(Boolean).join(" · ")}
                  </p>
                ) : null}

                <ReportList id="overview-report-gaps" title="Gaps" items={scored.gaps} emptyLabel="No gaps reported." />
                <ReportList id="overview-report-anti-patterns" title="Anti-patterns" items={scored.antiPatterns} emptyLabel="None detected." />
                <ReportList title="Recommendations" items={scored.recommendations} emptyLabel="No recommendations." />
              </section>
            ) : null}
          </div>
        ) : null}
      </div>
    </section>
  );
}
