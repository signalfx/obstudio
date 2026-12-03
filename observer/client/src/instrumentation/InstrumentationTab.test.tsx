// @vitest-environment happy-dom
// @vitest-environment-options {"url":"http://localhost:17900"}

import React from "react";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { SkillArtifact } from "../api/client";
import { InstrumentationTab, summarizeArtifact } from "./InstrumentationTab";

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
];

function ok(body: unknown) {
  return { ok: true, status: 200, statusText: "OK", json: async () => body };
}

function stubFetch(artifacts: () => Promise<unknown> | unknown = () => ok({ artifacts: ARTIFACTS })) {
  const fetchMock = vi.fn(async (_input: unknown) => artifacts());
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

describe("InstrumentationTab", () => {
  it("summarizes an available artifact and shows its raw JSON on demand", async () => {
    stubFetch();
    render(<InstrumentationTab workspace={null} />);

    const audit = await screen.findByRole("article", { name: "Audit artifact" });
    expect(within(audit).getByText("Available")).toBeTruthy();
    expect(within(audit).getByText("payment-service")).toBeTruthy();
    expect(within(audit).getByText("Partial")).toBeTruthy();
    expect(within(audit).getByText("2 (2 open)")).toBeTruthy();
    expect(within(audit).getByText("2.0 KB").className).toBe("artifact-card__size");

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
    render(<InstrumentationTab workspace={null} />);

    const instrument = await screen.findByRole("article", { name: "Instrumentation artifact" });
    expect(within(instrument).getByText("Not generated")).toBeTruthy();
    expect(within(instrument).getByText(/Run \$otel-instrument to generate it/)).toBeTruthy();
    expect(within(instrument).getByRole("button", { name: /\$otel-instrument command/ })).toBeTruthy();
    expect(instrument.querySelector("details")).toBeNull();

    const verify = screen.getByRole("article", { name: "Verification artifact" });
    expect(within(verify).getByText("Invalid JSON")).toBeTruthy();
    expect(within(verify).getByText(/not valid JSON/)).toBeTruthy();

    expect(screen.queryByRole("article", { name: /Dashboard/ })).toBeNull();
  });

  it("offers no command for an oversized file, since rerunning the skill does not shrink it", async () => {
    stubFetch(() => ok({ artifacts: [{
      name: "otel-verify.json",
      skill: "otel-verify",
      status: "too_large",
      size: 2_000_000,
      message: "otel-verify.json is too large to show here.",
    }] }));
    render(<InstrumentationTab workspace={null} />);

    const verify = await screen.findByRole("article", { name: "Verification artifact" });
    expect(within(verify).getByText("Too large")).toBeTruthy();
    expect(within(verify).getByText("1953 KB")).toBeTruthy();
    expect(within(verify).queryByRole("button", { name: /command/ })).toBeNull();
  });

  it("reports a failed request and recovers on Refresh", async () => {
    let fail = true;
    const fetchMock = stubFetch(() => (fail
      ? { ok: false, status: 500, statusText: "Internal Server Error", json: async () => ({}) }
      : ok({ artifacts: ARTIFACTS })));
    render(<InstrumentationTab workspace={null} />);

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
    const { rerender } = render(<InstrumentationTab workspace="payments" />);
    expect(await screen.findByRole("heading", { name: "Instrumentation output for payments" })).toBeTruthy();

    rerender(<InstrumentationTab workspace="order service" />);
    expect(await screen.findByRole("heading", { name: "Instrumentation output for order service" })).toBeTruthy();
    await waitFor(() => expect(artifactCalls(fetchMock)).toEqual([
      "/api/artifacts?workspace=payments",
      "/api/artifacts?workspace=order%20service",
    ]));
  });
});

describe("summarizeArtifact", () => {
  it("reads the service, result, date, and findings by status", () => {
    expect(summarizeArtifact(ARTIFACTS[0])).toEqual([
      ["Service", "payment-service"],
      ["Result", "Partial"],
      ["Generated", "2026-11-30"],
      ["Findings", "2 (2 open)"],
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
