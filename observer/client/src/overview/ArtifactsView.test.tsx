// @vitest-environment happy-dom
// @vitest-environment-options {"url":"http://localhost:17900"}

import React from "react";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { SkillArtifact } from "../api/client";
import { ArtifactsView, summarizeArtifact } from "./ArtifactsView";
import { OverviewTab } from "./OverviewTab";

const ARTIFACTS: SkillArtifact[] = [
  {
    name: "otel-audit.json",
    skill: "otel-audit",
    status: "ok",
    modifiedAt: "2026-11-30T18:04:05Z",
    size: 2048,
    content: {
      kind: "otel-audit",
      meta: { service_name: "payment-service", date: "2026-11-30", status: "Partial" },
      findings: [{ id: "OTEL-001", status: "open" }, { id: "OTEL-002", status: "open" }],
    },
  },
  {
    name: "otel-instrumentation.json",
    skill: "otel-instrument",
    status: "missing",
    message: "No otel-instrumentation.json yet. Run $otel-instrument to generate it.",
  },
  {
    name: "otel-verify.json",
    skill: "otel-verify",
    status: "invalid",
    modifiedAt: "2026-11-30T18:10:00Z",
    size: 12,
    message: "otel-verify.json is not valid JSON. Re-run $otel-verify to regenerate it.",
  },
  {
    name: "dashboards.preview.json",
    skill: "splunk-dashboard",
    status: "too_large",
    size: 2_000_000,
    message: "dashboards.preview.json is too large to show here.",
  },
];

function ok(body: unknown) {
  return { ok: true, status: 200, statusText: "OK", json: async () => body };
}

/** Routes by URL, since Overview also asks for its score and Cloud status. */
function stubFetch(artifacts: () => Promise<unknown> | unknown = () => ok({ artifacts: ARTIFACTS })) {
  const fetchMock = vi.fn(async (input: unknown) => {
    const url = String(input);
    if (url.includes("/api/artifacts")) return artifacts();
    if (url.includes("/api/splunk/export")) return ok({ connected: false, enabled: false });
    return ok({ available: false, source: "otel-audit.json", message: "No instrumentation report yet." });
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

function artifactCalls(fetchMock: ReturnType<typeof stubFetch>): string[] {
  return fetchMock.mock.calls.map(([input]) => String(input)).filter((url) => url.includes("/api/artifacts"));
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("ArtifactsView from Overview", () => {
  it("opens from Overview with focus on its heading and returns focus to the button", async () => {
    stubFetch();
    render(<OverviewTab />);

    const open = await screen.findByRole("button", { name: /View artifacts/ });
    fireEvent.click(open);

    const heading = await screen.findByRole("heading", { level: 2, name: "Artifacts" });
    expect(document.activeElement).toBe(heading);
    expect(await screen.findByRole("article", { name: "Audit artifact" })).toBeTruthy();
    expect(screen.getByRole("tabpanel", { name: "Overview" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Back to Overview/ }));
    const reopened = await screen.findByRole("button", { name: /View artifacts/ });
    expect(document.activeElement).toBe(reopened);
    expect(screen.queryByRole("heading", { name: "Artifacts" })).toBeNull();
  });
});

describe("ArtifactsView", () => {
  it("summarizes an available artifact and shows its raw JSON on demand", async () => {
    stubFetch();
    render(<ArtifactsView workspace={null} onBack={() => {}} />);

    const audit = await screen.findByRole("article", { name: "Audit artifact" });
    expect(within(audit).getByText("Available")).toBeTruthy();
    expect(within(audit).getByText("payment-service")).toBeTruthy();
    expect(within(audit).getByText("Partial")).toBeTruthy();
    expect(within(audit).getByText("2 (2 open)")).toBeTruthy();
    expect(within(audit).getByText(/otel-audit\.json/).closest("p")?.textContent).toContain("2.0 KB");

    // The JSON is not rendered until the disclosure opens.
    expect(audit.querySelector(".artifact-card__json")).toBeNull();
    const details = audit.querySelector("details") as HTMLDetailsElement;
    details.open = true;
    fireEvent(details, new Event("toggle"));
    await waitFor(() => expect(audit.querySelector(".artifact-card__json")?.textContent).toContain("\"service_name\": \"payment-service\""));
    expect(within(audit).getByText("Raw JSON").tagName).toBe("SUMMARY");
  });

  it("explains each unavailable artifact and offers the skill that writes it", async () => {
    stubFetch();
    render(<ArtifactsView workspace={null} onBack={() => {}} />);

    const instrument = await screen.findByRole("article", { name: "Instrumentation artifact" });
    expect(within(instrument).getByText("Not generated")).toBeTruthy();
    expect(within(instrument).getByText(/Run \$otel-instrument to generate it/)).toBeTruthy();
    expect(within(instrument).getByRole("button", { name: /\$otel-instrument command/ })).toBeTruthy();
    expect(instrument.querySelector("details")).toBeNull();

    const verify = screen.getByRole("article", { name: "Verification artifact" });
    expect(within(verify).getByText("Invalid JSON")).toBeTruthy();
    expect(within(verify).getByText(/not valid JSON/)).toBeTruthy();

    // Rerunning the skill does not shrink an oversized file, so no command is offered.
    const preview = screen.getByRole("article", { name: "Dashboard preview artifact" });
    expect(within(preview).getByText("Too large")).toBeTruthy();
    expect(within(preview).queryByRole("button", { name: /command/ })).toBeNull();
  });

  it("reports a failed request and recovers on Refresh", async () => {
    let fail = true;
    const fetchMock = stubFetch(() => (fail
      ? { ok: false, status: 500, statusText: "Internal Server Error", json: async () => ({}) }
      : ok({ artifacts: ARTIFACTS })));
    render(<ArtifactsView workspace={null} onBack={() => {}} />);

    expect((await screen.findByRole("alert")).textContent).toContain("Could not reach Splunk Observability Studio");
    expect(screen.queryByRole("article")).toBeNull();

    fail = false;
    fireEvent.click(screen.getByRole("button", { name: /Refresh/ }));
    expect(await screen.findByRole("article", { name: "Audit artifact" })).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(artifactCalls(fetchMock)).toHaveLength(2);
  });

  it("reads the repo chosen in the switcher and re-reads when it changes", async () => {
    const fetchMock = stubFetch();
    const { rerender } = render(<ArtifactsView workspace="payments" onBack={() => {}} />);
    expect(await screen.findByRole("heading", { name: "Artifacts for payments" })).toBeTruthy();

    rerender(<ArtifactsView workspace="order service" onBack={() => {}} />);
    expect(await screen.findByRole("heading", { name: "Artifacts for order service" })).toBeTruthy();
    await waitFor(() => expect(artifactCalls(fetchMock)).toEqual([
      "/api/artifacts?workspace=payments",
      "/api/artifacts?workspace=order%20service",
    ]));
  });
});

describe("summarizeArtifact", () => {
  it("counts dashboard groups, dashboards, and charts", () => {
    expect(summarizeArtifact({
      name: "dashboards.preview.json",
      skill: "splunk-dashboard",
      status: "ok",
      content: {
        schemaVersion: 1,
        generatedAt: "2026-11-30",
        groups: [{ dashboards: [{ charts: [{}, {}] }, { charts: [{}] }] }],
      },
    })).toEqual([
      ["Generated", "2026-11-30"],
      ["Dashboards", "1 group, 2 dashboards, 3 charts"],
    ]);
  });

  it("skips fields a skill file does not have instead of failing", () => {
    expect(summarizeArtifact({ name: "otel-verify.json", skill: "otel-verify", status: "ok", content: [1, 2] })).toEqual([]);
    expect(summarizeArtifact({
      name: "otel-verify.json",
      skill: "otel-verify",
      status: "ok",
      content: { meta: { result: 3, service_name: "checkout" }, findings: [{ status: "not_proven" }, "bad"] },
    })).toEqual([
      ["Service", "checkout"],
      ["Findings", "2 (1 not proven)"],
    ]);
  });
});
