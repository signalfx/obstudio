// @vitest-environment happy-dom
// @vitest-environment-options {"url":"http://localhost:17900"}

import React from "react";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CLOUD_CONNECT_DESCRIPTION } from "../cloud/copy";
import type { LogRecord, TraceSummary } from "../api/types";
import { OverviewTab, formatScoreValue, latestRecordMs, scoreTone, shortCommit } from "./OverviewTab";

interface BridgeRequest {
  action: string;
  payload?: { skill?: string };
  requestId: string;
}

/** Builds an available InstrumentationScore payload with a full breakdown. */
function makeScore(overrides: Record<string, unknown>) {
  return {
    available: true,
    source: "otel-audit.json",
    serviceName: "checkout",
    generatedAt: "2026-08-27",
    status: "Partial",
    hasHtmlReport: true,
    stale: false,
    score: 91,
    breakdown: {
      coverage: 70,
      coverageMax: 70,
      quality: 21,
      qualityMax: 30,
      components: [
        { label: "Rate", earned: 15, max: 15, detail: "covered" },
        { label: "Errors", earned: 15, max: 15, detail: "covered" },
        { label: "Duration", earned: 15, max: 15, detail: "covered" },
      ],
    },
    hasSpans: true,
    hasMetrics: true,
    hasLogs: true,
    gapCount: 3,
    antiPatternCount: 0,
    recommendationCount: 2,
    gaps: [
      "No OTLP log pipeline.",
      "httpx still has no instrumentation package.",
      "No business-outcome spans beyond HTTP status.",
    ],
    antiPatterns: [],
    recommendations: [
      "Instrumentation is complete for RED.",
      "Consider adding an OTLP log pipeline.",
    ],
    ...overrides,
  };
}

function statusBody(connected: boolean) {
  return {
    connected,
    enabled: false,
    metrics: { configured: false, enabled: false, exportedBatches: 0, exportedItems: 0, failedBatches: 0 },
    traces: { configured: false, enabled: false, exportedBatches: 0, exportedItems: 0, failedBatches: 0 },
  };
}

function ok(body: unknown) {
  return { ok: true, status: 200, statusText: "OK", json: async () => body };
}

/**
 * Stubs the Splunk export status the cloud skills card gates on. The tab also
 * requests its score, so the stub routes by URL rather than by call order.
 */
function stubStatusFetch(status: { connected: boolean }) {
  vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
    if (String(input).includes("/api/splunk/export")) return ok(statusBody(status.connected));
    return ok(makeScore({}));
  }));
}

function stubScoreFetch(payload: unknown) {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue({
    ok: true,
    status: 200,
    statusText: "OK",
    json: async () => payload,
  }));
}

/**
 * Simulates the top-level IDE webview host. HTTP reads and host-owned actions
 * use the same typed message channel as the packaged extension.
 */
function installBridge(score?: unknown) {
  const requests: BridgeRequest[] = [];
  const api = {
    postMessage(message: unknown) {
      if (typeof message !== "object" || message === null) return;
      const envelope = message as {
        request?: {
          action?: string;
          kind?: string;
          path?: string;
          payload?: { skill?: string };
        };
        requestId?: string;
        type?: string;
      };
      if (envelope.type !== "obstudio.host.request" || !envelope.requestId || !envelope.request) return;
      if (envelope.request.kind === "cloud" && envelope.request.action) {
        requests.push({
          action: envelope.request.action,
          payload: envelope.request.payload,
          requestId: envelope.requestId,
        });
        respond(envelope.requestId, {});
        return;
      }
      if (envelope.request.kind === "http" && envelope.request.path) {
        const body = envelope.request.path.startsWith("/api/audit/score")
          ? score ?? makeScore({})
          : statusBody(false);
        respond(envelope.requestId, {
          body: JSON.stringify(body),
          headers: { "content-type": "application/json" },
          status: 200,
          statusText: "OK",
        });
      }
    },
  };
  vi.stubGlobal("acquireVsCodeApi", vi.fn(() => api));

  function respond(requestId: string, result: unknown) {
    void Promise.resolve().then(() => {
      window.dispatchEvent(new MessageEvent("message", {
        data: {
          ok: true,
          requestId,
          result,
          type: "obstudio.host.response",
        },
      }));
    });
  }

  return { requests };
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("scoreTone", () => {
  it("maps scores to tones at the boundaries", () => {
    // Green at 80 and above, orange across 65-79, red below 65.
    expect(scoreTone(100)).toBe("good");
    expect(scoreTone(80)).toBe("good");
    expect(scoreTone(79)).toBe("warn");
    expect(scoreTone(76)).toBe("warn");
    expect(scoreTone(65)).toBe("warn");
    expect(scoreTone(64)).toBe("bad");
    expect(scoreTone(0)).toBe("bad");
  });
});

describe("OverviewTab", () => {
  it("renders the instrumentation score from the audit report", async () => {
    stubScoreFetch(makeScore({ score: 91, gapCount: 3, recommendationCount: 2 }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__value")?.textContent).toBe("91%");
    });
    expect(container.querySelector(".overview-score")?.className).toContain("overview-score--good");
    // Counts live on the callout, not the score card.
    expect(container.querySelector(".overview-score__meta")).toBeNull();
  });

  it("singularizes the gap and recommendation counts", async () => {
    stubScoreFetch(makeScore({ score: 70, gapCount: 1, recommendationCount: 1 }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout__text")?.textContent).toBe("Improve Instrumentation: 1 gap · 1 recommendation");
    });
    expect(container.querySelector(".overview-score")?.className).toContain("overview-score--warn");
  });

  it("shows the score derivation inline in the card", async () => {
    stubScoreFetch(makeScore({
      breakdown: {
        coverage: 62.5,
        coverageMax: 70,
        quality: 21,
        qualityMax: 30,
        components: [
          { label: "Rate", earned: 15, max: 15, detail: "covered" },
          { label: "Errors", earned: 7.5, max: 15, detail: "partial" },
          { label: "Logs", earned: 0, max: 5, detail: "none detected" },
        ],
      },
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__breakdown")).toBeTruthy();
    });

    const rows = Array.from(container.querySelectorAll(".overview-score__row")).map((el) => ({
      label: el.querySelector(".overview-score__row-label")?.textContent,
      value: el.querySelector(".overview-score__row-value")?.textContent,
      detail: el.querySelector(".overview-score__row-detail")?.textContent,
      state: /overview-score__row--(full|partial|empty)/.exec(el.className)?.[1],
      isTotal: el.classList.contains("overview-score__row--total"),
    }));

    // Coverage section first: total row then components sorted by COVERAGE_COMPONENT_ORDER.
    expect(rows[0]).toMatchObject({ label: "Coverage", value: "62.5/70", state: "partial", isTotal: true });
    // Logs is at index 2 in COVERAGE_COMPONENT_ORDER so it sorts before Rate and Errors.
    expect(rows[1]).toMatchObject({ label: "Logs", detail: "none detected", state: "empty", isTotal: false });
    expect(rows[2]).toMatchObject({ label: "Rate", detail: "covered", state: "full", isTotal: false });
    expect(rows[3]).toMatchObject({ label: "Errors", detail: "partial", state: "partial", isTotal: false });
    // Quality section follows, total row only (no quality components in this fixture).
    expect(rows[4]).toMatchObject({ label: "Quality", value: "21/30", state: "partial", isTotal: true });
  });

  it("attributes the score to its source report", async () => {
    stubScoreFetch(makeScore({}));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__source")).toBeTruthy();
    });
    expect(container.querySelector(".overview-score__source")?.textContent)
      .toBe("From otel-audit.json · 2026-08-27");
  });

  // The audited commit is shown even on a current card, so the reader always
  // has the reference point the score describes.
  it("names the audited commit on a current score", async () => {
    stubScoreFetch(makeScore({ stale: false, auditCommit: "a646ba5cafe" }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__source")?.textContent)
        .toBe("From otel-audit.json · 2026-08-27 · a646ba5");
    });
    expect(container.querySelector(".overview-score__stale")).toBeNull();
  });

  it("offers the skill's report when it exists, and cites the JSON source", async () => {
    stubScoreFetch(makeScore({ hasHtmlReport: true }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__source")).toBeTruthy();
    });
    // The score card names the canonical JSON it was derived from.
    expect(container.querySelector(".overview-score__source")?.textContent)
      .toBe("From otel-audit.json · 2026-08-27");
  });

  // Staleness only detects a different HEAD, so the audited commit is shown
  // even on a current card: uncommitted edits since the audit are not flagged.
  it("shows the expanded report view link and service title for a current score", async () => {
    stubScoreFetch(makeScore({ stale: false, auditCommit: "a646ba5cafe" }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__source")?.textContent)
        .toBe("From otel-audit.json · 2026-08-27 · a646ba5");
    });
    expect(container.querySelector(".overview-score__stale")).toBeNull();

    const view = container.querySelector<HTMLAnchorElement>(".overview-report__view")!;
    expect(view.textContent).toContain("View full report");
    expect(view.getAttribute("href")).toBe("/api/audit/report");
    expect(view.getAttribute("target")).toBe("_blank");
    expect(view.getAttribute("rel")).toBe("noopener noreferrer");
    expect(container.querySelector(".overview-report__title")?.textContent).toBe("checkout");
  });

  // $otel-audit may not have generated otel.html; do not offer a dead link.
  it("omits the report link when the skill generated no HTML report", async () => {
    stubScoreFetch(makeScore({ hasHtmlReport: false }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });

    expect(container.querySelector("#overview-report-details")).toBeTruthy();
    expect(container.querySelector(".overview-report__view")).toBeNull();
  });

  it("falls back to a generic report title when the service is unknown", async () => {
    stubScoreFetch(makeScore({ serviceName: "" }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });

    expect(container.querySelector(".overview-report__title")?.textContent).toBe("Instrumentation report");
  });

  it("opens the report details by default and hides them when the callout is clicked", async () => {
    stubScoreFetch(makeScore({}));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });

    const toggle = container.querySelector<HTMLButtonElement>(".overview-callout")!;
    // Panel is open by default.
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(container.querySelector("#overview-report-details")).toBeTruthy();

    fireEvent.click(toggle);

    // Clicking collapses the panel.
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelector("#overview-report-details")).toBeNull();
  });

  it("renders the report's own gap and recommendation text when expanded", async () => {
    stubScoreFetch(makeScore({}));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });

    const items = Array.from(container.querySelectorAll(".overview-report__item")).map((el) => el.textContent);
    expect(items).toContain("No OTLP log pipeline.");
    expect(items).toContain("Consider adding an OTLP log pipeline.");
    // Sourced from the report, not from any hardcoded copy in the component.
    expect(container.querySelector(".overview-report__title")?.textContent).toBe("checkout");
    expect(container.querySelector(".overview-report__timestamp")?.textContent).toContain("2026-08-27");
  });

  it("renders the details directly beneath the callout that toggles them", async () => {
    stubScoreFetch(makeScore({}));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });

    const callout = container.querySelector(".overview-callout")!;
    const report = container.querySelector("#overview-report-details")!;
    // eslint-disable-next-line no-bitwise
    const calloutPrecedesReport = Boolean(
      callout.compareDocumentPosition(report) & Node.DOCUMENT_POSITION_FOLLOWING,
    );
    expect(calloutPrecedesReport).toBe(true);
    // Both live in the same disclosure wrapper so they read as one unit.
    expect(callout.parentElement).toBe(report.parentElement);
    expect(callout.parentElement?.className).toContain("overview-disclosure");
  });

  // A Go nil slice marshals to null, so the UI must not assume an array.
  it("tolerates a null findings section from the server", async () => {
    stubScoreFetch(makeScore({ antiPatterns: null, antiPatternCount: 0 }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });

    const empties = Array.from(container.querySelectorAll(".overview-report__empty")).map((el) => el.textContent);
    expect(empties).toContain("None detected.");
  });

  it("shows an empty state when no audit report exists", async () => {
    stubScoreFetch({
      available: false,
      source: "otel-audit.json",
      message: "No instrumentation report found at otel-audit.json. Run $otel-audit to generate it.",
    });
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__value")?.textContent).toBe("—");
    });
    expect(container.querySelector(".overview-score")?.className).toContain("overview-score--empty");
    expect(container.querySelector(".overview-score__meta")?.textContent).toContain("$otel-audit");
  });

  it("explains how to send telemetry when none has arrived", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
      if (String(input).includes("/api/health")) return ok({ endpoints: { otlpHttp: "http://127.0.0.1:14318" } });
      if (String(input).includes("/api/splunk/export")) return ok(statusBody(false));
      return ok(makeScore({}));
    }));
    render(<OverviewTab hasTelemetry={false} />);

    const card = screen.getByRole("region", { name: "No telemetry received yet." });
    await waitFor(() => expect(card.textContent).toContain("OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:14318"));
    expect(screen.getByRole("button", { name: "Copy OTLP endpoint environment variable" })).toBeTruthy();
    // The Instrumentation Skills card already offers $otel-instrument.
    expect(screen.getAllByRole("button", { name: "Copy $otel-instrument command" })).toHaveLength(1);
  });

  it("hides that card once telemetry arrives or while loading", async () => {
    stubStatusFetch({ connected: false });
    const view = render(<OverviewTab hasTelemetry />);
    await waitFor(() => expect(view.container.querySelector(".overview-score__value")).toBeTruthy());
    expect(screen.queryByRole("region", { name: "No telemetry received yet." })).toBeNull();

    view.rerender(<OverviewTab />);
    expect(screen.queryByRole("region", { name: "No telemetry received yet." })).toBeNull();
  });

  it("falls back to the empty state when the score request fails", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("network down")));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score--empty")).toBeTruthy();
    });
    expect(container.querySelector(".overview-score__value")?.textContent).toBe("—");
  });

  it("renders the instrumentation skills as a plain bulleted list", () => {
    const { container } = render(<OverviewTab />);

    const items = Array.from(
      container.querySelectorAll("#overview-instrumentation-skills .overview-checklist__item"),
    );
    expect(items.map((el) => el.querySelector(".overview-checklist__label")?.textContent)).toEqual([
      "Audit instrumentation",
      "Add auto-instrumentation",
      "Confirm data flowing",
    ]);
    // The list carries no completion state — no markers, no done styling.
    expect(container.querySelectorAll(".overview-checklist__marker")).toHaveLength(0);
    expect(items.every((el) => !el.className.includes("is-done"))).toBe(true);
  });

  it.each([
    ["Audit instrumentation", "$otel-audit", "otel-audit"],
    ["Add auto-instrumentation", "$otel-instrument", "otel-instrument"],
    ["Confirm data flowing", "$otel-verify", "otel-verify"],
  ])("links %s to the %s skill", (label, command, skillName) => {
    const { container } = render(<OverviewTab />);

    const step = Array.from(container.querySelectorAll(".overview-checklist__item")).find(
      (el) => el.querySelector(".overview-checklist__label")?.textContent === label,
    );

    expect(step?.querySelector(".overview-checklist__command")?.textContent).toBe(command);

    const link = step?.querySelector<HTMLAnchorElement>(".overview-checklist__docs-link");
    expect(link?.getAttribute("href")).toBe(
      `https://github.com/signalfx/obstudio/blob/main/skills/${skillName}/SKILL.md`,
    );
    expect(link?.getAttribute("target")).toBe("_blank");
    expect(link?.getAttribute("rel")).toBe("noopener noreferrer");
  });

  it("titles both skill sections", async () => {
    stubStatusFetch({ connected: true });
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelectorAll(".overview-checklist__title").length).toBe(2);
    });
    expect(Array.from(container.querySelectorAll(".overview-checklist__title")).map((el) => el.textContent))
      .toEqual(["Instrumentation Skills", "Observability Cloud Skills"]);
  });

  it("shows a connected badge on the cloud skills card when Splunk is connected", async () => {
    stubStatusFetch({ connected: true });
    const { container } = render(<OverviewTab />);

    const cloudCard = container.querySelector("#overview-cloud-skills")!;
    await waitFor(() => {
      expect(cloudCard.querySelector(".stream-toggle")?.textContent).toContain("Connected");
    });

    const badge = cloudCard.querySelector(".stream-toggle")!;
    expect(badge.className).toContain("stream-toggle--live");
  });

  it("shows a not-connected badge on the cloud skills card when Splunk is disconnected", async () => {
    stubStatusFetch({ connected: false });
    const { container } = render(<OverviewTab />);

    const cloudCard = container.querySelector("#overview-cloud-skills")!;
    await waitFor(() => {
      expect(cloudCard.querySelector(".stream-toggle")?.textContent).toContain("Not connected");
    });

    const badge = cloudCard.querySelector(".stream-toggle")!;
    expect(badge.className).toContain("stream-toggle--muted");
  });

  it("shows an unavailable badge on the cloud skills card when the connection check fails", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
      if (String(input).includes("/api/splunk/export")) throw new Error("network down");
      return ok(makeScore({}));
    }));
    const { container } = render(<OverviewTab />);

    const cloudCard = container.querySelector("#overview-cloud-skills")!;
    await waitFor(() => {
      expect(cloudCard.querySelector(".overview-skills__empty-title")?.textContent)
        .toBe("Connection status unavailable");
    });

    const badge = cloudCard.querySelector(".stream-toggle")!;
    expect(badge.textContent).toContain("Unavailable");
    expect(badge.textContent).not.toContain("Not connected");
    expect(badge.className).toContain("stream-toggle--muted");
  });

  it("shows a checking badge on the cloud skills card while the connection check is pending", async () => {
    // Status fetch never resolves; score fetch succeeds so the card renders.
    vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
      if (String(input).includes("/api/splunk/export")) return new Promise(() => {});
      return ok(makeScore({}));
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector("#overview-cloud-skills")).toBeTruthy();
    });

    const cloudCard = container.querySelector("#overview-cloud-skills")!;
    const badge = cloudCard.querySelector(".stream-toggle")!;
    expect(badge.textContent).toContain("Checking");
    expect(badge.className).toContain("stream-toggle--muted");
    expect(cloudCard.querySelector(".overview-skills__empty-hint")?.textContent)
      .toContain("Checking connection");
  });

  it("explains what the cloud skills do in the connect prompt", async () => {
    stubStatusFetch({ connected: false });
    const { container } = render(<OverviewTab onOpenCloud={vi.fn()} />);

    await waitFor(() => {
      expect(container.querySelector(".overview-skills__empty-title")?.textContent)
        .toBe("Connect Splunk Observability Cloud");
    });
    // Same copy as the Cloud tab's connect prompt, so the two never drift apart.
    expect(container.querySelector(".overview-skills__empty-hint")?.textContent)
      .toBe(CLOUD_CONNECT_DESCRIPTION);
    expect(CLOUD_CONNECT_DESCRIPTION).toBe("Connect to export metrics and traces and publish detectors and dashboards.");
  });

  it.each([
    ["Generate detector Terraform", "$splunk-configure", "splunk-configure"],
    ["Publish detectors", "$splunk-detector-publish", "splunk-detector-publish"],
    ["Publish dashboards", "$splunk-dashboard-publish", "splunk-dashboard-publish"],
  ])("links the connected cloud skill %s to %s", async (label, command, skillName) => {
    stubStatusFetch({ connected: true });
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelectorAll("#overview-cloud-skills .overview-checklist__item").length).toBe(3);
    });

    const step = Array.from(
      container.querySelectorAll("#overview-cloud-skills .overview-checklist__item"),
    ).find((el) => el.querySelector(".overview-checklist__label")?.textContent === label);

    expect(step?.querySelector(".overview-checklist__command")?.textContent).toBe(command);
    expect(step?.querySelector<HTMLAnchorElement>(".overview-checklist__docs-link")?.getAttribute("href"))
      .toBe(`https://github.com/signalfx/obstudio/blob/main/skills/${skillName}/SKILL.md`);
  });

  it("copies a cloud skill command to the clipboard", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    stubStatusFetch({ connected: true });
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelectorAll("#overview-cloud-skills .overview-checklist__item").length).toBe(3);
    });
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });

    fireEvent.click(screen.getByRole("button", { name: /copy \$splunk-configure command/i }));

    expect(writeText).toHaveBeenCalledWith("$splunk-configure");
  });

  it("gates the cloud skills behind a connect prompt when disconnected", async () => {
    const onOpenCloud = vi.fn();
    stubScoreFetch(makeScore({}));
    const { container } = render(<OverviewTab onOpenCloud={onOpenCloud} />);

    const card = container.querySelector("#overview-cloud-skills")!;
    expect(card.querySelector(".overview-checklist__title")?.textContent).toBe("Observability Cloud Skills");

    await waitFor(() => {
      expect(card.querySelector(".overview-skills__empty-title")?.textContent)
        .toBe("Connect Splunk Observability Cloud");
    });
    // The skills themselves are withheld until a connection exists.
    expect(card.querySelectorAll(".overview-checklist__item")).toHaveLength(0);
    expect(card.querySelector(".overview-checklist__command")).toBeNull();

    fireEvent.click(card.querySelector<HTMLButtonElement>(".overview-checklist__nav")!);
    expect(onOpenCloud).toHaveBeenCalledTimes(1);
  });

  // A failed status request is not a confirmed disconnection and must not be
  // presented as one.
  it("distinguishes an unreachable status check from being disconnected", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
      if (String(input).includes("/api/splunk/export")) throw new Error("network down");
      return ok(makeScore({}));
    }));
    const { container } = render(<OverviewTab onOpenCloud={vi.fn()} />);

    const card = container.querySelector("#overview-cloud-skills")!;
    await waitFor(() => {
      expect(card.querySelector(".overview-skills__empty-title")?.textContent)
        .toBe("Connection status unavailable");
    });
    expect(card.querySelector(".overview-skills__empty-hint")?.textContent)
      .toContain("You may still be connected");
    // It must not claim the user needs to connect.
    expect(card.textContent).not.toContain("Connect Splunk Observability Cloud");
    expect(card.querySelector<HTMLButtonElement>(".overview-checklist__nav")?.textContent)
      .toContain("Retry");
  });

  it("retries the status check when Retry is pressed", async () => {
    let statusCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
      if (!String(input).includes("/api/splunk/export")) return ok(makeScore({}));
      statusCalls += 1;
      if (statusCalls === 1) throw new Error("network down");
      return ok(statusBody(true));
    }));
    const { container } = render(<OverviewTab />);

    const card = container.querySelector("#overview-cloud-skills")!;
    await waitFor(() => {
      expect(card.querySelector(".overview-checklist__nav")?.textContent).toContain("Retry");
    });

    fireEvent.click(card.querySelector<HTMLButtonElement>(".overview-checklist__nav")!);

    await waitFor(() => {
      expect(card.querySelectorAll(".overview-checklist__item").length).toBe(3);
    });
  });

  it("lists the cloud skills once Splunk is connected", async () => {
    stubStatusFetch({ connected: true });
    const { container } = render(<OverviewTab />);

    const card = container.querySelector("#overview-cloud-skills")!;
    await waitFor(() => {
      expect(card.querySelectorAll(".overview-checklist__item").length).toBe(3);
    });

    expect(Array.from(card.querySelectorAll(".overview-checklist__command")).map((el) => el.textContent))
      .toEqual(["$splunk-configure", "$splunk-detector-publish", "$splunk-dashboard-publish"]);
    expect(card.querySelector(".overview-skills__empty-title")).toBeNull();
  });

  it("renders the cloud skills card below the instrumentation skills card", async () => {
    stubScoreFetch(makeScore({}));
    const { container } = render(<OverviewTab />);

    const instrumentation = container.querySelector("#overview-instrumentation-skills")!;
    const cloud = container.querySelector("#overview-cloud-skills")!;
    // eslint-disable-next-line no-bitwise
    const cloudFollows = Boolean(
      instrumentation.compareDocumentPosition(cloud) & Node.DOCUMENT_POSITION_FOLLOWING,
    );
    expect(cloudFollows).toBe(true);
  });

  it("omits the Cloud hand-off when no handler is supplied", () => {
    const { container } = render(<OverviewTab />);

    expect(container.querySelector(".overview-checklist__nav")).toBeNull();
  });

  it("lets the browser handle docs links when no IDE bridge is present", () => {
    render(<OverviewTab />);

    const link = screen.getAllByRole("link", { name: /skill docs/i })[0];
    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    link.dispatchEvent(event);

    // Not intercepted — the anchor's target="_blank" opens the page itself.
    expect(event.defaultPrevented).toBe(false);
  });

  it("routes docs links through the IDE bridge when hosted in a webview", async () => {
    const harness = installBridge();
    render(<OverviewTab />);

    const link = screen.getAllByRole("link", { name: /skill docs/i })[0];

    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    link.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(true);

    const request = harness.requests.find((r) => r.action === "open-skill-docs");
    expect(request).toBeTruthy();
    // The webview names a skill; the extension owns the URL mapping.
    expect(request?.payload?.skill).toBe("otel-audit");
    expect(JSON.stringify(request)).not.toContain("https://");
  });

  it("copies the skill command to the clipboard", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });

    render(<OverviewTab />);
    fireEvent.click(screen.getByRole("button", { name: /copy \$otel-instrument command/i }));

    expect(writeText).toHaveBeenCalledWith("$otel-instrument");
    vi.unstubAllGlobals();
  });

  it("summarizes the report's counts in the callout", async () => {
    stubScoreFetch(makeScore({ gapCount: 3, recommendationCount: 3 }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout__text")?.textContent).toBe("Improve Instrumentation: 3 gaps · 3 recommendations");
    });
    // Warning tone while gaps remain.
    expect(container.querySelector(".overview-callout")?.className).not.toContain("overview-callout--clear");
    expect(container.querySelector(".overview-callout__icon")?.textContent).toBe("!");
  });

  it("switches the callout to a clear tone when no gaps remain", async () => {
    stubScoreFetch(makeScore({ gapCount: 0, gaps: [], recommendationCount: 1 }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout__text")?.textContent).toBe("Improve Instrumentation: 0 gaps · 1 recommendation");
    });
    expect(container.querySelector(".overview-callout")?.className).toContain("overview-callout--clear");
    expect(container.querySelector(".overview-callout__icon")?.textContent).toBe("✓");
  });

  it("hides the callout entirely when no report exists", async () => {
    stubScoreFetch({ available: false, source: "otel-audit.json", message: "No instrumentation report found." });
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score--empty")).toBeTruthy();
    });
    expect(container.querySelector(".overview-callout")).toBeNull();
  });

  it("exposes the panel with a tabpanel role for the tab bar to control", () => {
    const { container } = render(<OverviewTab />);

    const panel = container.querySelector("#panel-overview");
    expect(panel?.getAttribute("role")).toBe("tabpanel");
    expect(panel?.getAttribute("aria-label")).toBe("Overview");
  });

  it("renders Findings and Anti-patterns quality rows as jump-to-report links", async () => {
    stubScoreFetch(makeScore({
      breakdown: {
        coverage: 70,
        coverageMax: 70,
        quality: 10,
        qualityMax: 30,
        components: [
          { label: "Findings", earned: 5, max: 15, detail: "3 gaps" },
          { label: "Anti-patterns", earned: 5, max: 15, detail: "2 anti-patterns" },
        ],
      },
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__breakdown")).toBeTruthy();
    });

    const findingsLink = Array.from(container.querySelectorAll(".overview-score__row"))
      .find((el) => el.querySelector(".overview-score__row-label")?.textContent === "Findings")
      ?.querySelector(".overview-score__row-detail--link");
    const antiPatternsLink = Array.from(container.querySelectorAll(".overview-score__row"))
      .find((el) => el.querySelector(".overview-score__row-label")?.textContent === "Anti-patterns")
      ?.querySelector(".overview-score__row-detail--link");

    expect(findingsLink).toBeTruthy();
    expect(antiPatternsLink).toBeTruthy();

    // Clicking a jump link keeps the report panel open (it is already open by default).
    fireEvent.click(findingsLink as HTMLElement);
    expect(container.querySelector("#overview-report-details")).toBeTruthy();
  });

  it("reopens the report panel when a quality jump link is clicked while the panel is collapsed", async () => {
    stubScoreFetch(makeScore({
      breakdown: {
        coverage: 70,
        coverageMax: 70,
        quality: 10,
        qualityMax: 30,
        components: [
          { label: "Findings", earned: 5, max: 15, detail: "3 gaps" },
          { label: "Anti-patterns", earned: 5, max: 15, detail: "2 anti-patterns" },
        ],
      },
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__breakdown")).toBeTruthy();
    });

    // Collapse the panel (it starts open by default).
    const callout = container.querySelector(".overview-callout") as HTMLElement;
    fireEvent.click(callout);
    expect(container.querySelector("#overview-report-details")).toBeNull();

    // Click the Findings jump link while the panel is closed.
    const findingsLink = Array.from(container.querySelectorAll(".overview-score__row"))
      .find((el) => el.querySelector(".overview-score__row-label")?.textContent === "Findings")
      ?.querySelector(".overview-score__row-detail--link") as HTMLElement;
    expect(findingsLink).toBeTruthy();
    fireEvent.click(findingsLink);

    // The panel must reopen.
    expect(container.querySelector("#overview-report-details")).toBeTruthy();
  });
});

describe("shortCommit", () => {
  it("abbreviates a commit and names an unknown one", () => {
    expect(shortCommit("abc1234567890")).toBe("abc1234");
    expect(shortCommit("abc1234")).toBe("abc1234");
    expect(shortCommit(undefined)).toBe("unknown");
    expect(shortCommit("   ")).toBe("unknown");
  });
});

describe("OverviewTab staleness and failures", () => {
  // A score describes the tree its audit ran against; when the checkout moves
  // on, the card must say so instead of presenting it as current.
  it("flags a score whose audit predates the current checkout", async () => {
    stubScoreFetch(makeScore({
      stale: true,
      auditCommit: "abc1234",
      workspaceCommit: "def567890abcdef",
      generatedAt: "2026-08-20",
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__stale")).toBeTruthy();
    });
    expect(container.querySelector(".overview-score__stale-title")?.textContent)
      .toContain("Audit is out of date");

    const hint = container.querySelector(".overview-score__stale-hint")?.textContent ?? "";
    expect(hint).toContain("abc1234");
    expect(hint).toContain("def5678".slice(0, 7));
    expect(hint).toContain("2026-08-20");

    // The score is still shown, but marked rather than presented as current.
    expect(container.querySelector(".overview-score")?.className).toContain("is-stale");
    expect(container.querySelector(".overview-score__value")?.textContent).toBe("91%");
    // And the audit command is offered for re-running.
    expect(container.querySelector(".overview-score__stale .overview-checklist__command")?.textContent)
      .toBe("$otel-audit");
  });

  it("does not flag a current score", async () => {
    stubScoreFetch(makeScore({ stale: false }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__value")).toBeTruthy();
    });
    expect(container.querySelector(".overview-score__stale")).toBeNull();
    expect(container.querySelector(".overview-score")?.className).not.toContain("is-stale");
  });

  // A failed request is not "no audit yet" and must not tell the user to run a
  // command they may already have run.
  it("distinguishes an unreachable score request from a missing report", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
      if (String(input).includes("/api/audit/score")) throw new Error("observer stopped");
      return ok(statusBody(false));
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score--empty")).toBeTruthy();
    });
    const meta = container.querySelector(".overview-score__meta")?.textContent ?? "";
    expect(meta).toContain("Could not reach Splunk Observability Studio");
    expect(meta).toContain("audit may already exist");
    // It must not instruct the user to generate a report that may exist.
    expect(meta).not.toContain("Run $otel-audit to generate one");
    expect(container.querySelector(".overview-score .overview-checklist__nav")?.textContent)
      .toContain("Retry");
  });

  it("still reports a genuinely missing audit as missing", async () => {
    stubScoreFetch({ available: false, source: "otel-audit.json", message: "No instrumentation report found at otel-audit.json. Run $otel-audit to generate it." });
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__meta")?.textContent)
        .toContain("Run $otel-audit to generate it");
    });
  });

  it("refetches the score when Refresh is pressed on a stale card", async () => {
    let scoreCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
      if (!String(input).includes("/api/audit/score")) return ok(statusBody(false));
      scoreCalls += 1;
      return ok(makeScore(scoreCalls === 1 ? { stale: true, auditCommit: "abc1234", workspaceCommit: "def5678" } : { stale: false }));
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__stale")).toBeTruthy();
    });

    fireEvent.click(container.querySelector<HTMLButtonElement>(".overview-score__footer .overview-checklist__nav")!);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__stale")).toBeNull();
    });
    expect(scoreCalls).toBe(2);
  });
});

describe("OverviewTab outstanding work and formatting", () => {
  // Anti-patterns lower the quality score and are listed in the disclosure, so
  // they are outstanding work: a clear check with one still open is wrong.
  it("does not show a clear check when only anti-patterns remain", async () => {
    stubScoreFetch(makeScore({
      gapCount: 0,
      gaps: [],
      antiPatternCount: 1,
      antiPatterns: ["Span names carry the raw URL path."],
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });
    const callout = container.querySelector(".overview-callout")!;
    expect(callout.className).not.toContain("overview-callout--clear");
    expect(callout.querySelector(".overview-callout__icon")?.textContent).toBe("!");
    // The count is named, not silently folded into the gap total.
    expect(callout.textContent).toContain("1 anti-pattern");
  });

  it("shows a clear check only when no gaps and no anti-patterns remain", async () => {
    stubScoreFetch(makeScore({ gapCount: 0, gaps: [], antiPatternCount: 0, antiPatterns: [] }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });
    const callout = container.querySelector(".overview-callout")!;
    expect(callout.className).toContain("overview-callout--clear");
    expect(callout.querySelector(".overview-callout__icon")?.textContent).toBe("✓");
    // With none outstanding the summary carries no anti-pattern clause.
    expect(callout.textContent).not.toContain("anti-pattern");
  });

  it("pluralizes the anti-pattern count", async () => {
    stubScoreFetch(makeScore({
      antiPatternCount: 2,
      antiPatterns: ["Raw URL in span name.", "Unbounded metric cardinality."],
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });
    expect(container.querySelector(".overview-callout")?.textContent).toContain("2 anti-patterns");
  });

  // Partial credit divides, so a readiness average arrives with a long
  // fractional tail. Rendering it raw makes the card look broken.
  it("bounds the precision of fractional score components", async () => {
    stubScoreFetch(makeScore({
      breakdown: {
        coverage: 45,
        coverageMax: 45,
        quality: 16.666666666666668,
        qualityMax: 25,
        components: [
          { label: "Readiness", earned: 16.666666666666668, max: 25, detail: "1 of 3 areas" },
        ],
      },
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__row-value")).toBeTruthy();
    });
    const values = Array.from(container.querySelectorAll(".overview-score__row-value"))
      .map((node) => node.textContent?.replace(/\s+/g, "") ?? "");
    expect(values).toContain("16.7/25");
    expect(values.join(" ")).not.toContain("16.666");
  });

  it("formats score values to at most one decimal without trailing zeros", () => {
    expect(formatScoreValue(16.666666666666668)).toBe("16.7");
    expect(formatScoreValue(15)).toBe("15");
    expect(formatScoreValue(7.5)).toBe("7.5");
    expect(formatScoreValue(0)).toBe("0");
    expect(formatScoreValue(Number.NaN)).toBe("—");
  });

  // A commit comparison cannot see uncommitted edits, so the banner must not
  // name a second commit that never changed.
  it("explains an edit-based stale audit without naming a moved commit", async () => {
    stubScoreFetch(makeScore({
      stale: true,
      staleReason: "changes",
      auditCommit: "abc1234",
      workspaceCommit: "abc1234",
      generatedAt: "2026-08-20",
    }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-score__stale")).toBeTruthy();
    });
    const hint = container.querySelector(".overview-score__stale-hint")?.textContent ?? "";
    expect(hint).toContain("Files have changed since this audit ran");
    expect(hint).toContain("2026-08-20");
    expect(hint).not.toContain("the workspace is now on");
    // Re-running the audit is still the remedy offered.
    expect(container.querySelector(".overview-score__stale .overview-checklist__command")?.textContent)
      .toBe("$otel-audit");
  });

  it("routes the report link through the IDE bridge when hosted in a webview", async () => {
    const harness = installBridge(makeScore({ hasHtmlReport: true }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });
    const link = container.querySelector<HTMLAnchorElement>(".overview-report__view")!;

    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    link.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(true);

    const request = harness.requests.find((r) => r.action === "open-audit-report");
    expect(request).toBeTruthy();
    // The webview names the action; the extension owns the URL.
    expect(JSON.stringify(request)).not.toContain("/api/audit/report");
  });

  it("lets the browser open the report when no IDE bridge is present", async () => {
    stubScoreFetch(makeScore({ hasHtmlReport: true }));
    const { container } = render(<OverviewTab />);

    await waitFor(() => {
      expect(container.querySelector(".overview-callout")).toBeTruthy();
    });
    const link = container.querySelector<HTMLAnchorElement>(".overview-report__view")!;

    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    link.dispatchEvent(event);

    // Not intercepted — the anchor's own href and target do the work.
    expect(event.defaultPrevented).toBe(false);
    expect(link.getAttribute("href")).toBe("/api/audit/report");
    expect(link.getAttribute("target")).toBe("_blank");
  });

  it("scores and links the repo picked in the repo switcher", async () => {
    stubScoreFetch(makeScore({ hasHtmlReport: true }));
    const { container } = render(<OverviewTab workspace="api (2)" />);

    await waitFor(() => {
      expect(container.querySelector(".overview-report__view")).toBeTruthy();
    });
    expect(vi.mocked(fetch).mock.calls.map(([path]) => String(path))).toContain("/api/audit/score?workspace=api%20(2)");
    // Its own path, so the report's relative links stay in the same repo.
    expect(container.querySelector(".overview-report__view")?.getAttribute("href"))
      .toBe("/api/workspaces/api%20(2)/audit/report");
  });

  it("names the picked repo, not a URL, when the IDE opens its report", async () => {
    const harness = installBridge(makeScore({ hasHtmlReport: true }));
    const { container } = render(<OverviewTab workspace="payments-api" />);

    await waitFor(() => {
      expect(container.querySelector(".overview-report__view")).toBeTruthy();
    });
    container.querySelector<HTMLAnchorElement>(".overview-report__view")!
      .dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));

    const request = harness.requests.find((r) => r.action === "open-audit-report");
    expect(request?.payload).toEqual({ workspace: "payments-api" });
  });
});

describe("Overview telemetry summary", () => {
  const stats = { spanCount: 42, dataPointCount: 10, metricNameCount: 7, logCount: 3, traceCount: 5, serviceNames: ["checkout", "cart"] };

  function makeLog(overrides: Partial<LogRecord>): LogRecord {
    return {
      id: "log",
      timeUnixNano: "1762300000000000000",
      body: "",
      attributes: {},
      resource: { serviceName: "checkout", attributes: {} },
      scope: { name: "test" },
      ...overrides,
    } as LogRecord;
  }

  function stubSummaryFetch(services: unknown) {
    vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
      const url = String(input);
      if (url.includes("/api/query/stats/services")) {
        if (services instanceof Error) throw services;
        return ok(services);
      }
      if (url.includes("/api/splunk/export")) return ok(statusBody(false));
      return ok(makeScore({}));
    }));
  }

  it("shows counts, services with errors, and recent error logs", async () => {
    stubSummaryFetch([
      { name: "cart", traceCount: 1, spanCount: 10, errorCount: 1 },
      { name: "checkout", traceCount: 2, spanCount: 20, errorCount: 4 },
      { name: "quiet", traceCount: 1, spanCount: 5, errorCount: 0 },
    ]);
    const onOpenServices = vi.fn();
    const onOpenLogs = vi.fn();
    render(
      <OverviewTab
        hasTelemetry
        stats={stats}
        logs={[
          makeLog({ id: "old", severityNumber: 17, body: "older failure", timeUnixNano: "1762300000000000000" }),
          makeLog({ id: "info", severityNumber: 9, body: "all good" }),
          makeLog({ id: "new", severityNumber: 21, body: "fatal crash", timeUnixNano: "1762300005000000000" }),
        ]}
        onOpenServices={onOpenServices}
        onOpenLogs={onOpenLogs}
      />,
    );

    const card = screen.getByRole("article", { name: "Telemetry Received" });
    expect(card.textContent).toContain("Spans42");
    expect(card.textContent).toContain("Metrics7");
    expect(card.textContent).toContain("Latest log or trace");

    const services = await screen.findByRole("region", { name: "Services with errors" });
    await waitFor(() => expect(services.querySelectorAll("li")).toHaveLength(2));
    expect(Array.from(services.querySelectorAll("li")).map((li) => li.textContent)).toEqual(["checkout4 errors", "cart1 error"]);

    const logs = screen.getByRole("region", { name: "Recent error logs" });
    const bodies = Array.from(logs.querySelectorAll(".overview-summary__text")).map((el) => el.textContent);
    expect(bodies).toEqual(["fatal crash", "older failure"]);

    fireEvent.click(screen.getByRole("button", { name: "View services" }));
    fireEvent.click(screen.getByRole("button", { name: "View logs" }));
    expect(onOpenServices).toHaveBeenCalledOnce();
    expect(onOpenLogs).toHaveBeenCalledOnce();
  });

  it("says so when nothing is failing", async () => {
    stubSummaryFetch([{ name: "checkout", traceCount: 1, spanCount: 5, errorCount: 0 }]);
    render(<OverviewTab hasTelemetry stats={stats} logs={[makeLog({ severityNumber: 9 })]} />);

    expect(await screen.findByText("No service errors.")).toBeTruthy();
    expect(screen.getByText("No error logs.")).toBeTruthy();
  });

  it("reports a failed service stats request", async () => {
    stubSummaryFetch(new Error("network down"));
    render(<OverviewTab hasTelemetry stats={stats} />);

    expect(await screen.findByText("Could not load service errors.")).toBeTruthy();
  });

  it("treats a log as an error by severity text like the Logs tab does", async () => {
    stubSummaryFetch([]);
    render(
      <OverviewTab
        hasTelemetry
        stats={stats}
        logs={[
          makeLog({ id: "", severityNumber: undefined, severityText: "ERROR", body: "text only error" }),
          makeLog({ id: "info", severityNumber: 9, severityText: "INFO", body: "all good" }),
        ]}
      />,
    );

    const logs = await screen.findByRole("region", { name: "Recent error logs" });
    expect(Array.from(logs.querySelectorAll(".overview-summary__text")).map((el) => el.textContent)).toEqual(["text only error"]);
  });

  it("shows an error log that has no body under its event name", async () => {
    stubSummaryFetch([]);
    render(
      <OverviewTab
        hasTelemetry
        stats={stats}
        logs={[
          makeLog({
            id: "",
            body: "",
            severityNumber: 17,
            severityText: "ERROR",
            timeUnixNano: "2026-11-09T19:00:00Z",
            observedTimeUnixNano: "2026-11-09T19:00:01Z",
            attributes: { "event.name": "payment.request.failed" },
          }),
        ]}
      />,
    );

    const logs = await screen.findByRole("region", { name: "Recent error logs" });
    expect(Array.from(logs.querySelectorAll(".overview-summary__text")).map((el) => el.textContent)).toEqual(["payment.request.failed"]);
    expect(logs.textContent).toContain("checkout");
  });

  it("says the error list covers only the logs the Explorer holds", async () => {
    stubSummaryFetch([]);
    const { rerender } = render(<OverviewTab hasTelemetry stats={{ ...stats, logCount: 10_000 }} logs={[makeLog({ severityNumber: 9 })]} />);

    const logs = await screen.findByRole("region", { name: "Recent error logs" });
    expect(logs.textContent).toContain("No error logs.");
    expect(logs.textContent).toContain("From the latest 1 logs.");

    rerender(<OverviewTab hasTelemetry stats={{ ...stats, logCount: 1 }} logs={[makeLog({ severityNumber: 9 })]} />);
    expect(logs.textContent).not.toContain("From the latest");
  });

  it("retries a failed service stats request without waiting for new spans", async () => {
    vi.useFakeTimers();
    try {
      let calls = 0;
      vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
        const url = String(input);
        if (url.includes("/api/query/stats/services")) {
          calls += 1;
          if (calls === 1) throw new Error("network down");
          return ok([{ name: "checkout", traceCount: 1, spanCount: 5, errorCount: 2 }]);
        }
        if (url.includes("/api/splunk/export")) return ok(statusBody(false));
        return ok(makeScore({}));
      }));
      render(<OverviewTab hasTelemetry stats={stats} />);

      await act(async () => { await vi.advanceTimersByTimeAsync(0); });
      const services = screen.getByRole("region", { name: "Services with errors" });
      expect(within(services).getByText("Could not load service errors.")).toBeTruthy();
      expect(calls).toBe(1);
      await act(async () => { await vi.advanceTimersByTimeAsync(4999); });
      expect(calls).toBe(1);
      await act(async () => { await vi.advanceTimersByTimeAsync(1); });
      await act(async () => { await vi.advanceTimersByTimeAsync(0); });
      expect(within(services).getByText("checkout")).toBeTruthy();
      expect(within(services).getByText("2 errors")).toBeTruthy();
      expect(within(services).queryByText("Could not load service errors.")).toBeNull();
      expect(calls).toBe(2);
    } finally {
      cleanup();
      vi.useRealTimers();
    }
  });

  it("refetches service stats at most once a second while spans stream in", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      let calls = 0;
      vi.stubGlobal("fetch", vi.fn(async (input: unknown) => {
        const url = String(input);
        if (url.includes("/api/query/stats/services")) {
          calls += 1;
          return ok([]);
        }
        if (url.includes("/api/splunk/export")) return ok(statusBody(false));
        return ok(makeScore({}));
      }));
      const { rerender } = render(<OverviewTab hasTelemetry stats={stats} />);
      await screen.findByText("No service errors.");
      expect(calls).toBe(1);

      for (const spanCount of [43, 44, 45, 46]) {
        rerender(<OverviewTab hasTelemetry stats={{ ...stats, spanCount }} />);
        await vi.advanceTimersByTimeAsync(200);
      }
      expect(calls).toBe(1);
      await vi.advanceTimersByTimeAsync(1000);
      expect(calls).toBe(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("is hidden until telemetry arrives", () => {
    stubSummaryFetch([]);
    render(<OverviewTab hasTelemetry={false} stats={{ ...stats, spanCount: 0, logCount: 0, dataPointCount: 0 }} />);

    expect(screen.queryByRole("article", { name: "Telemetry Received" })).toBeNull();
  });
});

describe("latestRecordMs", () => {
  it("returns the newest log or trace time", () => {
    const log = { timeUnixNano: "1762300000000000000" } as LogRecord;
    const trace = { startTime: "2025-11-04T23:46:45.000Z" } as TraceSummary;
    expect(latestRecordMs([log], [trace])).toBe(Date.parse("2025-11-04T23:46:45.000Z"));
    expect(latestRecordMs([log], [])).toBe(1762300000000);
    expect(latestRecordMs([{ timeUnixNano: "0", observedTimeUnixNano: "1762300001000000000" } as LogRecord], [])).toBe(1762300001000);
    expect(latestRecordMs([{ timeUnixNano: "2025-11-04T23:46:50Z" } as LogRecord], [])).toBe(Date.parse("2025-11-04T23:46:50Z"));
    expect(latestRecordMs([{ timeUnixNano: "" } as LogRecord], [{ startTime: "nope" } as TraceSummary])).toBeNull();
  });
});
