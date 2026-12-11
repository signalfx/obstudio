// @vitest-environment happy-dom
import React from "react";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as transport from "../host/transport";
import { RulesTab } from "./RulesTab";
import { rulesRequest, type Conversion, type RulesDocument } from "./api";
const conversionOperation = vi.hoisted(() => ({ run: vi.fn() }));

// Exercise editor state and cancellation separately from the polling protocol tests in api.test.ts.
vi.mock("./api", async importOriginal => {
  const actual = await importOriginal<typeof import("./api")>();
  return { ...actual, conversionRequest: async (action: "convert" | "source", input: unknown, signal: AbortSignal, progress: (value: unknown) => void) => {
    progress({ phase: "converting", completed: 2, total: 8 });
    return conversionOperation.run(action, input, signal);
  } };
});

vi.mock("./YamlEditor", () => ({
  YamlEditor: React.forwardRef<
    HTMLTextAreaElement,
    { value: string; disabled: boolean; visible?: boolean; onChange(value: string): void }
  >(function TestEditor({ value, disabled, visible = true, onChange }, ref) {
    return (
      <textarea
        ref={ref}
        aria-label="Rules YAML"
        style={{ display: visible ? undefined : "none" }}
        value={value}
        disabled={disabled}
        onChange={(event) => onChange(event.target.value)}
      />
    );
  }),
}));

const rule = {
  id: "ORG-DURATION",
  description: "Every route records duration.",
  appliesTo: "all_http_routes",
  cases: ["success"],
  check: {
    type: "metric.required",
    name: "organization.request.duration",
    dataType: "histogram",
    unit: "s",
    temporality: "cumulative",
  },
};
const encode = (rules = [rule], guidance: unknown[] = []) =>
  JSON.stringify({
    apiVersion: "obstudio.rules/v1alpha4",
    scope: "organization",
    rules,
    guidance,
  });
let saved: string | null;
let requests: { action: string; body: Record<string, unknown> }[];
let conversion: Conversion;
let agentDraft: Conversion | null;
function inspect(yaml: string): RulesDocument {
  try {
    const file = JSON.parse(
      yaml
        .split("\n")
        .filter((line) => !line.startsWith("#"))
        .join("\n"),
    );
    if (!Array.isArray(file.rules)) throw Error();
    if (!file.rules.length && !file.guidance?.length)
      return {
        yaml,
        hash: `hash:${yaml}`,
        exists: true,
        diagnostics: [
          {
            field: "rules",
            message: "at '/rules': minItems: got 0, want 1",
          },
        ],
      };
    if (file.rules.some((item: typeof rule) => typeof item.check.unit === "number")) throw Error();
    return {
      yaml,
      hash: `hash:${yaml}`,
      exists: true,
      file,
      diagnostics: [],
    };
  } catch {
    return {
      yaml,
      hash: `hash:${yaml}`,
      exists: true,
      diagnostics: [
        {
          rule: "ORG-DURATION",
          field: "check.unit",
          message: "expected a string",
        },
      ],
    };
  }
}
function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status });
}
beforeEach(() => {
  saved = encode();
  requests = [];
  conversionOperation.run.mockReset();
  conversionOperation.run.mockImplementation(async (action, input, signal) => {
    if (action === "convert") {
      requests.push({ action, body: input });
      return conversion;
    }
    return rulesRequest("source", input, signal);
  });
  agentDraft = null;
  conversion = {
    original: "Every route records duration. Keep logs private.",
    yaml: encode(
      [{ ...rule, id: "CONVERTED-RULE" }],
      [{ id: "G-PRIVACY", text: "Keep logs private.", review: "agent" }],
    ),
    status: "needs_review",
    diagnostics: [],
    issues: [
      {
        kind: "needs_input",
        source: "paragraph 2",
        reason: "Review privacy requirements in written guidance.",
      },
    ],
    coverage: {
      units: 2,
      accounted: 2,
      completeness: "accounted",
      byOutcome: { mapped: 1, guidance: 1 },
    },
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string, init?: RequestInit) => {
      const action = path.split("/").at(-1)!;
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      if (action === "models") return json({ agent: body.agent, models: [{ id: "test-model", name: "Test model", efforts: [{id:"low",name:"Low"},{id:"medium",name:"Medium"},{id:"high",name:"High"}] }] });
      if (action === "connections") return json({ connections: [] });
      if (init?.method === "POST")
        expect(new Headers(init.headers).get("X-Obstudio-Browser-Request")).toBe("1");
      requests.push({ action, body });
      if (action === "rules")
        return json(
          saved === null ? { yaml: "", hash: "", exists: false, diagnostics: [] } : inspect(saved),
        );
      if (action === "conversion") return json(agentDraft);
      if (action === "validate") return json(inspect(body.yaml));
      if (action === "save") {
        if (body.expectedHash !== (saved === null ? "" : `hash:${saved}`))
          return json(
            {
              error: "Studio rules changed since this draft was opened",
            },
            409,
          );
        saved = body.yaml;
        return json({ ...inspect(saved!), localHash: `hash:${saved}`, ...(body.selectLocal ? { sourceConfig: { mode: "local" } } : {}) });
      }
      throw Error(`Unexpected action ${action}`);
    }),
  );
  vi.spyOn(transport, "saveObserverFile").mockResolvedValue("saved");
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});
async function ready() {
  render(<RulesTab />);
  await waitFor(() =>
    expect(screen.getByRole("button", { name: "Change source" }).hasAttribute("disabled")).toBe(false),
  );
}
async function upload(name: string, contents: BlobPart, type = "text/plain", chooseModel = true) {
  const user = userEvent.setup();
  if (screen.queryByRole("button", { name: "Change source" })) await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Local file" }));
  await user.click(screen.getByRole("button", { name: "Choose file" }));
  await user.upload(
    screen.getByLabelText("Choose file", { selector: "input" }),
    new File([contents], name, { type }),
  );
  if (chooseModel && screen.queryByRole("combobox", {name: "Model"})) {
    await screen.findByRole("option", {name:"Test model"});
    await userEvent.selectOptions(screen.getByRole("combobox", {name:"Model"}), "test-model");
  }
  return user;
}
const editor = () => screen.getByRole("textbox", { name: "Rules YAML" }) as HTMLTextAreaElement;
const saveButton = () => screen.getByRole("button", { name: /^(Save rules|Saving…|Saved)$/ }) as HTMLButtonElement;

describe("simple organization rules workspace", () => {
  it("updates the source summary immediately after saving the first rules file", async () => {
    saved = null;
    await ready();
    expect(screen.getByText("No rules loaded")).toBeTruthy();
    fireEvent.change(editor(), { target: { value: encode() } });
    await userEvent.click(saveButton());
    await screen.findByRole("button", { name: "Saved" });
    expect(screen.getByText("Local file · rules.yaml")).toBeTruthy();
    expect(screen.queryByText("No rules loaded")).toBeNull();
    expect(requests.filter(request => request.action === "save")).toHaveLength(1);
    expect(requests.filter(request => request.action === "rules")).toHaveLength(1);
  });
  it("shows saving through validation and persistence, blocks duplicate activation, and keeps keyboard focus", async () => {
    await ready();
    expect(screen.queryByRole("button", { name: "Saved" })).toBeNull();
    const next = encode([{ ...rule, description: "Save this edit" }]);
    fireEvent.change(editor(), { target: { value: next } });
    const original = vi.mocked(fetch).getMockImplementation()!;
    let finishValidation!: () => void;
    let finishSave!: () => void;
    const validationGate = new Promise<void>((resolve) => { finishValidation = resolve; });
    const saveGate = new Promise<void>((resolve) => { finishSave = resolve; });
    vi.mocked(fetch).mockImplementation(async (path, init) => {
      if (String(path).endsWith("/validate")) await validationGate;
      if (String(path).endsWith("/save")) await saveGate;
      return original(path, init);
    });
    const button = saveButton();
    button.focus();
    await userEvent.keyboard("{Enter}");
    expect(screen.getByRole("button", { name: "Saving…" })).toBe(button);
    expect(button.getAttribute("aria-disabled")).toBe("true");
    expect(button.getAttribute("aria-busy")).toBe("true");
    expect(button.disabled).toBe(false);
    expect(document.activeElement).toBe(button);
    expect(editor().disabled).toBe(true);
    expect(screen.getAllByRole("status").map(item => item.textContent)).toContain("Saving rules…");
    expect(screen.getByText("Saving rules…", {selector:'[role="status"]'}).closest('[aria-busy="true"]')).toBeNull();
    fireEvent.click(button);
    fireEvent.click(button);
    await userEvent.keyboard(" ");
    expect(vi.mocked(fetch).mock.calls.filter(([path]) => String(path).endsWith("/validate"))).toHaveLength(1);
    expect(saved).not.toBe(next);
    await act(async () => finishValidation());
    await waitFor(() => expect(vi.mocked(fetch).mock.calls.filter(([path]) => String(path).endsWith("/save"))).toHaveLength(1));
    expect(screen.getByRole("button", { name: "Saving…" })).toBe(button);
    expect(screen.queryByText("Rules saved.")).toBeNull();
    await act(async () => finishSave());
    await screen.findByText("Rules saved.");
    expect(screen.getByRole("button", { name: "Saved" })).toBe(button);
    expect(button.getAttribute("aria-disabled")).toBe("true");
    expect(document.activeElement).toBe(button);
    expect(saved).toBe(next);
    fireEvent.click(button);
    expect(requests.filter((r) => r.action === "save")).toHaveLength(1);
    fireEvent.change(editor(), { target: { value: encode([{ ...rule, description: "Next edit" }]) } });
    expect(saveButton().textContent).toBe("Save rules");
    expect(saveButton().getAttribute("aria-disabled")).toBe("false");
    expect(screen.queryByText("Rules saved.")).toBeNull();
  });
  it("saves a rule with route filters without adding the legacy scope field", async () => {
    await ready();
    const routeFilter = { whenPresent: true, methods: ["POST"], include: ["/orders/{id}"], exclude: ["/ready"] };
    const yaml = JSON.stringify({
      apiVersion: "obstudio.rules/v1alpha5",
      rules: [{ ...rule, routeFilter }],
    });
    fireEvent.change(editor(), { target: { value: yaml } });
    await userEvent.click(saveButton());
    await screen.findByRole("button", { name: "Saved" });
    expect(saved).toBe(yaml);
    expect(requests.find(request => request.action === "save")?.body.yaml).toBe(yaml);
  });
  it("keeps failed saves editable and retries with the same button without showing success", async () => {
    await ready();
    const next = encode([{ ...rule, description: "Keep after failure" }]);
    fireEvent.change(editor(), { target: { value: next } });
    const original = vi.mocked(fetch).getMockImplementation()!;
    let fail = true;
    vi.mocked(fetch).mockImplementation(async (path, init) => {
      if (String(path).endsWith("/save") && fail) throw Error("Connection lost. Select Save rules to retry.");
      return original(path, init);
    });
    const button = saveButton();
    await userEvent.click(button);
    expect((await screen.findByRole("alert")).textContent).toContain("Studio could not confirm the save. Your edits are still here. Connection lost.");
    expect(editor().value).toBe(next);
    expect(editor().disabled).toBe(false);
    expect(saveButton().getAttribute("aria-disabled")).toBe("false");
    expect(screen.queryByText("Rules saved.")).toBeNull();
    expect(document.activeElement).toBe(button);
    fail = false;
    await userEvent.keyboard("{Enter}");
    await screen.findByText("Rules saved.");
    expect(saved).toBe(next);
    expect(screen.queryByRole("alert")).toBeNull();
  });
  it("accepts only one save when activated twice before the next render", async () => {
    await ready();
    fireEvent.change(editor(), {
      target: { value: encode([{ ...rule, description: "Save once" }]) },
    });
    const button = saveButton();
    act(() => {
      button.click();
      button.click();
    });
    await screen.findByText("Rules saved.");
    expect(requests.filter((r) => r.action === "validate")).toHaveLength(1);
    expect(requests.filter((r) => r.action === "save")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();
  });
  it("does not show success if save returns validation errors after the initial validation", async () => {
    await ready();
    const next = encode([{ ...rule, description: "Invalid at save" }]);
    fireEvent.change(editor(), { target: { value: next } });
    const original = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (path, init) =>
      String(path).endsWith("/save")
        ? json({ ...inspect(next), diagnostics: [{ field: "rules", message: "Save validation failed" }] }, 422)
        : original(path, init),
    );
    await userEvent.click(saveButton());
    await screen.findByText("Rules were not saved. Fix the validation errors below.");
    expect(screen.getByRole("alert").textContent).toContain("Save validation failed");
    expect(editor().value).toBe(next);
    expect(saveButton().textContent).toBe("Save rules");
    expect(saveButton().getAttribute("aria-disabled")).toBe("false");
    expect(screen.queryByText("Rules saved.")).toBeNull();
  });
  it("starts empty without invalid seeded YAML, fake saved state, or duplicate upload controls", async () => {
    saved = null;
    await ready();
    expect(editor().value).toBe("");
    expect(screen.queryByText("Saved")).toBeNull();
    expect(screen.getAllByRole("button").map(button => button.textContent)).toEqual(["Change source"]);
    expect(document.querySelectorAll('input[type="file"]')).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();
    fireEvent.change(editor(), { target: { value: encode() } });
    await userEvent.click(saveButton());
    await screen.findByText("Rules saved.");
    expect(requests.find((r) => r.action === "save")?.body.expectedHash).toBe("");
  });
  it("validates automatically on Save, preserves bad edits, and clears obsolete errors on editing", async () => {
    await ready();
    fireEvent.change(editor(), { target: { value: "broken YAML" } });
    await userEvent.click(saveButton());
    expect((await screen.findByRole("list", { name: "Validation errors" })).textContent).toContain(
      "ORG-DURATION → check.unit",
    );
    expect(requests.some((r) => r.action === "save")).toBe(false);
    expect(editor().value).toBe("broken YAML");
    expect(screen.getAllByRole("status").map(item => item.textContent)).toContain("Rules were not saved. Fix the validation errors below.");
    expect(saveButton().textContent).toBe("Save rules");
    const next = encode([], [{ id: "G-PRIVACY", text: "Never log secrets", review: "agent" }]);
    fireEvent.change(editor(), { target: { value: next } });
    expect(screen.queryByRole("list", { name: "Validation errors" })).toBeNull();
    await userEvent.click(saveButton());
    await screen.findByText("Rules saved.");
    expect(saved).toBe(next);
    expect(saveButton().getAttribute("aria-disabled")).toBe("true");
  });
  it.each(["organization.YAML", "organization.yml", "organization.JSON"])(
    "opens %s through the single upload without invoking an LLM",
    async (name) => {
      await ready();
      const next = encode([{ ...rule, id: "UPLOADED-RULE" }]);
      await upload(name, next, "application/json");
      await screen.findByText(`${name} opened. Save to use these rules.`);
      expect(editor().value).toBe(next);
      expect(saved).not.toContain("UPLOADED-RULE");
      expect(requests.some((r) => r.action === "convert")).toBe(false);
      await userEvent.click(saveButton());
      await screen.findByText("Rules saved.");
      expect(saved).toBe(next);
    },
  );
  it("recognizes an uploaded copy of the saved rules without asking for a redundant save", async () => {
    await ready();
    const current = saved!;
    await upload("rules.yaml", current);
    await screen.findByText("These rules are already saved.");
    expect(editor().value).toBe(current);
    expect(saveButton().getAttribute("aria-disabled")).toBe("true");
    await userEvent.click(saveButton());
    expect(requests.some(request => request.action === "save" || request.action === "convert")).toBe(false);
  });
  it("keeps malformed reordered rules editable without conversion and saves the repaired content", async () => {
    await ready();
    const previous = saved;
    const broken = "scope: organization\napiVersion: obstudio.rules/v1alpha5\nrules: [";
    await upload("policy.txt", broken, "text/plain", false);
    await waitFor(() => expect(editor().value).toBe(broken));
    expect(editor().disabled).toBe(false);
    await userEvent.click(saveButton());
    expect(await screen.findByRole("list", { name: "Validation errors" })).toBeTruthy();
    expect(saved).toBe(previous);
    expect(requests.some(request => request.action === "convert" || request.action === "save")).toBe(false);
    const repaired = encode([{ ...rule, id: "REPAIRED" }]);
    fireEvent.change(editor(), { target: { value: repaired } });
    await userEvent.click(saveButton());
    await screen.findByText("Rules saved.");
    expect(saved).toBe(repaired);
    expect(requests.some(request => request.action === "convert")).toBe(false);
  });
  it.each([
    ["policy.MD", "md", "# Telemetry requirements"],
    ["policy.HTM", "html", "<h1>Telemetry requirements</h1>"],
    ["policy.txt", "text", "Telemetry requirements"],
    [
      "policy.json",
      "adf",
      JSON.stringify({
        type: "doc",
        version: 1,
        content: [
          {
            type: "paragraph",
            content: [{ type: "text", text: "Telemetry requirements" }],
          },
        ],
      }),
    ],
  ])(
    "converts %s through the same upload and applies the selected agent",
    async (name, format, text) => {
      await ready();
      await upload(name, text);
      const select = screen.getByRole("combobox", {
        name: "Coding agent",
      });
      expect(
        within(select)
          .getAllByRole("option")
          .map((x) => x.textContent),
      ).toEqual(["Codex", "Claude Code"]);
      await userEvent.selectOptions(select, "claude-code");
      await screen.findByRole("option", {name:"Test model"});
      await userEvent.selectOptions(screen.getByRole("combobox", {name:"Model"}), "test-model");
      await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
      await screen.findByText("Draft ready. Review rules before saving.");
      const request = requests.find((r) => r.action === "convert")!.body;
      expect(request.agent).toBe("claude-code");
      expect(request.model).toBe("test-model");
      expect(request).not.toHaveProperty("url");
      expect(request.source).toMatchObject({
        name,
        format,
        content: text,
      });
      expect(editor().value).toBe(conversion.yaml);
      expect(saveButton().getAttribute("aria-disabled")).toBe("false");
      await userEvent.click(saveButton());
      await screen.findByText("Rules saved.");
      expect(saved).toBe(conversion.yaml);
      fireEvent.change(editor(), { target: { value: encode() } });
      expect(saveButton().getAttribute("aria-disabled")).toBe("false");
    },
  );
  it.each([
    ["policy.PDF", "pdf"],
    ["policy.docx", "docx"],
  ])("converts %s through the existing file picker and previews extracted text", async (name, format) => {
    await ready();
    await upload(name, new Uint8Array([255, 254, 0, 42]));
    await screen.findByRole("heading", { name });
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText("Draft ready. Review rules before saving.");
    expect(requests.find(request => request.action === "convert")?.body.source).toEqual({
      name, format, content: "", data: "//4AKg==", issues: [],
    });
    expect(editor().value).toBe(conversion.yaml);
    await userEvent.click(screen.getByRole("tab", { name: "Original document" }));
    expect(screen.getByText(conversion.original)).toBeTruthy();
    expect(screen.queryByText("//4AKg==")).toBeNull();
  });
  it("keeps an unfinished PDF upload available for retry after reopening", async () => {
    let state: unknown = null;
    vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => state);
    vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => { state = value; return true; });
    const previousRules = saved;
    conversion = {
      ...conversion,
      yaml: "",
      status: "needs_review",
      issues: [{ kind: "unreadable", source: "PDF page 1", reason: "Part of the page is scanned." }],
      coverage: { units: 1, accounted: 1, completeness: "partial", byOutcome: {} },
    };
    await ready();
    await upload("policy.pdf", new Uint8Array([255, 254, 0, 42]));
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText("Conversion is unfinished. Try converting the document again.");
    await waitFor(() => expect(state).toMatchObject({
      source: { format: "pdf", data: "//4AKg==" },
      conversion: { original: conversion.original },
    }));
    cleanup();
    await ready();
    await userEvent.click(screen.getByRole("tab", { name: "Original document" }));
    expect(screen.getByText(conversion.original)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText("Conversion is unfinished. Try converting the document again.");
    const attempts = requests.filter(request => request.action === "convert");
    expect(attempts).toHaveLength(2);
    expect(attempts[1].body.source).toEqual(attempts[0].body.source);
    expect(saved).toBe(previousRules);
  });
  it("reports a complete non-policy document without a fabricated rules file or validation error", async () => {
    conversion = {
      ...conversion,
      status: "no_requirements",
      yaml: "",
      issues: [
        {
          kind: "informational",
          source: "Document",
          reason: "This is a product design, not telemetry requirements.",
        },
      ],
    };
    await ready();
    await upload("design.md", "A product design with telemetry examples.");
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText(/No telemetry requirements were found/);
    expect(screen.queryByRole("textbox", { name: "Rules YAML" })).toBeNull();
    expect(saveButton().getAttribute("aria-disabled")).toBe("true");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(requests.some((r) => r.action === "save")).toBe(false);
    await userEvent.click(screen.getByRole("tab", { name: "Rules YAML" }));
    expect(editor().value).toBe(saved);
    await userEvent.click(screen.getByRole("tab", { name: "Original document" }));
    await upload("policy.txt", "New requirements");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(await screen.findByRole("button", { name: "Convert to rules" })).toBeTruthy();
  });
  it("cancels a running conversion and keeps the document and saved rules usable", async () => {
    await ready();
    await upload("policy.md", "Required telemetry.");
    let signal: AbortSignal | undefined;
    conversionOperation.run.mockImplementationOnce((_action, _input, current: AbortSignal) =>
      new Promise((_resolve, reject) => {
        signal = current;
        current.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true });
      }),
    );
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText(/2 of 8 sections converted/);
    expect(screen.getByText(/2 of 8 sections converted/)).toBeTruthy();
    expect(screen.getAllByRole("button", { name: "Cancel conversion" })).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Cancel import" })).toBeNull();
    const cancel = within(screen.getByRole("group", { name: "Conversion controls" })).getByRole("button", { name: "Cancel conversion" });
    expect(cancel.hasAttribute("disabled")).toBe(false);
    await waitFor(() => expect(document.activeElement).toBe(cancel));
    await userEvent.keyboard("{Enter}");
    await screen.findByText("Conversion stopped. Your document is ready to retry.");
    expect(signal?.aborted).toBe(true);
    expect(screen.queryByRole("group", { name: "Conversion controls" })).toBeNull();
    expect(screen.getByText("Required telemetry.")).toBeTruthy();
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("heading", { name: "policy.md" })));
    expect(screen.getByRole("button", { name: "Convert to rules" }).hasAttribute("disabled")).toBe(
      false,
    );
    expect(screen.queryByRole("alert")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Cancel import" }));
    expect(editor().value).toBe(saved);
  });
  it("uses the document tab for an uploaded source while keeping saved YAML available", async () => {
    await ready();
    await upload("policy.md", "Keep Authorization header values out of exported logs.");
    expect(editor().value).toBe(saved);
    await userEvent.click(screen.getByRole("tab", { name: "Original document" }));
    expect(screen.getByText("Keep Authorization header values out of exported logs.")).toBeTruthy();
    await userEvent.keyboard("{ArrowLeft}");
    expect(document.activeElement).toBe(screen.getByRole("tab", { name: "Rules YAML" }));
    expect(editor().value).toBe(saved);
  });
  it("keeps YAML read-only until a pending document import is converted or canceled", async () => {
    await ready();
    const original = saved;
    await upload("policy.md", "Every HTTP server span includes deployment.id.");
    await userEvent.click(screen.getByRole("tab", { name: "Rules YAML" }));
    expect(editor().disabled).toBe(true);
    await userEvent.type(editor(), "discarded edit");
    expect(editor().value).toBe(original);
    expect(screen.queryByRole("button", { name: "Save rules" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Cancel import" }));
    expect(editor().disabled).toBe(false);
    await waitFor(() => expect(document.activeElement).toBe(editor()));
    const updated = encode([{ ...rule, id: "EDITED-RULE" }]);
    fireEvent.change(editor(), { target: { value: updated } });
    await userEvent.click(saveButton());
    await screen.findByRole("button", { name: "Saved" });
    expect(saved).toBe(updated);
  });
  it("opens a PDF draft that Studio completed before cancellation", async () => {
    await ready();
    const originalRules = saved;
    await upload("policy.pdf", new Uint8Array([255, 254, 0, 42]));
    let finish!: (result: Conversion) => void;
    let signal: AbortSignal | undefined;
    conversionOperation.run.mockImplementationOnce((_action, _input, current: AbortSignal) => {
      signal = current;
      return new Promise<Conversion>(resolve => { finish = resolve; });
    });
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await userEvent.click(screen.getByRole("button", { name: "Cancel conversion" }));
    expect(signal?.aborted).toBe(true);
    expect(screen.getByRole("progressbar").getAttribute("aria-valuetext")).toBe("Stopping conversion…");
    expect(screen.getByRole("button", { name: "Cancel conversion" }).getAttribute("aria-disabled")).toBe("true");
    await act(async () => finish(conversion));
    await screen.findByText("Draft ready. Review rules before saving.");
    expect(screen.queryByText("Conversion stopped. Your document is ready to retry.")).toBeNull();
    expect(editor().value).toBe(conversion.yaml);
    expect(saved).toBe(originalRules);
  });
  it("keeps an empty failed conversion distinct from a non-policy document", async () => {
    conversion = {
      ...conversion,
      yaml: "",
      status: "needs_review",
      issues: [
        {
          kind: "not_processed",
          source: "paragraph 1",
          reason: "Processing timed out",
        },
      ],
      coverage: {
        units: 2,
        accounted: 0,
        completeness: "partial",
        byOutcome: { not_processed: 2 },
      },
    };
    await ready();
    await upload("policy.txt", "Required telemetry.");
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText(/Conversion is unfinished/);
    expect(screen.queryByText(/No telemetry requirements were found/)).toBeNull();
    expect(screen.getByText("Required telemetry.")).toBeTruthy();
    expect(screen.queryByText("Saved")).toBeNull();
    expect(screen.getByRole("button", { name: "Convert to rules" })).toBeTruthy();
    conversion = {
      ...conversion,
      yaml: encode(),
      coverage: { ...conversion.coverage!, completeness: "accounted" },
    };
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText("Draft ready. Review rules before saving.");
    expect(screen.getByRole("button", { name: "Save rules" })).toBeTruthy();
  });
  it("keeps the conversion editor mounted after all YAML is deleted", async () => {
    await ready();
    await upload("policy.md", "Required telemetry.");
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText("Draft ready. Review rules before saving.");
    const originalEditor = editor();
    fireEvent.change(originalEditor, { target: { value: "" } });
    expect(editor()).toBe(originalEditor);
    expect(screen.getByText("Original document")).toBeTruthy();
  });
  it("switches between neighboring YAML and document tabs without losing edits or keyboard focus", async () => {
    await ready();
    await upload("policy.md", "Required telemetry.");
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText("Draft ready. Review rules before saving.");
    const node = editor();
    fireEvent.change(node, { target: { value: conversion.yaml + "\n# keep this edit" } });
    const docTab = screen.getByRole("tab", { name: "Original document" });
    await userEvent.click(docTab);
    expect(screen.getByRole("tabpanel", { name: "Original document" }).textContent).toBe(
      conversion.original,
    );
    expect(screen.queryByRole("textbox", { name: "Rules YAML" })).toBeNull();
    expect(document.activeElement).toBe(docTab);
    await userEvent.tab();
    expect(document.activeElement).toBe(
      screen.getByRole("tabpanel", { name: "Original document" }).querySelector("pre"),
    );
    await userEvent.tab({ shift: true });
    await userEvent.keyboard("{ArrowLeft}");
    expect(document.activeElement).toBe(screen.getByRole("tab", { name: "Rules YAML" }));
    expect(editor()).toBe(node);
    expect(editor().value).toContain("keep this edit");
    expect(screen.queryByText("Saved")).toBeNull();
  });
  it("returns to YAML when a new document import is cancelled from the document tab", async () => {
    await ready();
    await upload("policy.md", "Required telemetry.");
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText("Draft ready. Review rules before saving.");
    await userEvent.click(screen.getByRole("tab", { name: "Original document" }));
    await upload("other.md", "Other document.");
    await userEvent.click(screen.getByRole("button", { name: "Discard changes" }));
    await userEvent.click(screen.getByRole("button", { name: "Cancel import" }));
    expect(editor().value).toBe(saved);
    expect(screen.getByRole("tab", { name: "Rules YAML" }).getAttribute("aria-selected")).toBe(
      "true",
    );
  });
  it("keeps partial conversion feedback through edits, saves, and downloads", async () => {
    conversion.coverage = { ...conversion.coverage!, completeness: "partial" };
    await ready();
    await upload("policy.md", "Required telemetry.");
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByRole("region", { name: "Unresolved conversion items" });
    fireEvent.change(editor(), { target: { value: conversion.yaml + "\n" } });
    expect(screen.getByRole("region", { name: "Unresolved conversion items" })).toBeTruthy();
    await userEvent.click(saveButton());
    await screen.findByText("Rules saved.");
    expect(screen.getByRole("region", { name: "Unresolved conversion items" })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Download" }));
    await screen.findByText("Rules file downloaded.");
    expect(screen.getByRole("region", { name: "Unresolved conversion items" })).toBeTruthy();
  });
  it("opens rules supplied as text directly without offering or calling conversion", async () => {
    await ready();
    const uploaded=encode([{...rule,id:"UPLOADED-RULE"}]);
    await upload("organization-policy.txt",uploaded);
    expect(editor().value).toBe(uploaded);
    expect(screen.queryByRole("button",{name:"Convert to rules"})).toBeNull();
    expect(screen.queryByRole("combobox",{name:"Model"})).toBeNull();
    expect(requests.some(request=>["convert","jobs"].includes(request.action))).toBe(false);
    await userEvent.click(saveButton());
    await screen.findByText("Rules saved.");
    expect(saved).toBe(uploaded);
  });
  it("keeps the exact unresolved text and missing references after reopening the editor", async () => {
    let state:unknown=null;
    vi.spyOn(transport,"readObserverViewState").mockImplementation(async()=>state);
    vi.spyOn(transport,"writeObserverViewState").mockImplementation(async(_key,value)=>{state=value;return true;});
    const text="Follow the approved service contract.";
    conversion={...conversion,original:text,units:[{id:"source-1",line:9,start:0,end:new TextEncoder().encode(text).length,text}],
      requirements:[{unit:"source-1",outcome:"needs_input",rules:[],guidance:["R1"],uncovered:[],missing:["Approved service contract"],reason:"The required contract was not provided."}],
      coverage:{units:1,accounted:1,completeness:"partial",byOutcome:{needs_input:1}}};
    await ready();await upload("policy.md",text);
    await userEvent.click(screen.getByRole("button",{name:"Convert to rules"}));
    await screen.findByRole("region",{name:"Unresolved conversion items"});
    await waitFor(()=>expect((state as {conversion?:Conversion})?.conversion?.requirements).toHaveLength(1));
    expect((state as {conversion:Conversion}).conversion.units?.[0].text).toBeUndefined();
    cleanup();render(<RulesTab/>);
    const notice=await screen.findByRole("region",{name:"Unresolved conversion items"});
    expect(within(notice).getByText(text)).toBeTruthy();
    expect(within(notice).getByText("Approved service contract")).toBeTruthy();
    expect(within(notice).queryByText("source-1")).toBeNull();
  });
  it.each([true,false])("restores older draft details only for the same document (%s), preserving edits", async sameDocument => {
    const text="Follow the approved service contract.";
    const coverage:Conversion["coverage"]={units:1,accounted:1,completeness:"partial",byOutcome:{needs_input:1}};
    agentDraft={...conversion,original:sameDocument?text:"A different document",coverage,
      units:[{id:"source-1",line:9,start:0,end:new TextEncoder().encode(text).length,text}],
      requirements:[{unit:"source-1",outcome:"needs_input",rules:[],guidance:["R1"],uncovered:[],missing:["Approved service contract"],reason:"The required contract was not provided."}]};
    const edited=conversion.yaml+"\n# keep my edit";
    vi.spyOn(transport,"readObserverViewState").mockResolvedValue({version:1,yaml:edited,saved,savedHash:`hash:${saved}`,source:null,
      conversion:{original:text,yaml:"",status:"needs_review",coverage,issues:[],diagnostics:[]}});
    await ready();
    if(sameDocument) await screen.findByText("Approved service contract");
    else await screen.findByText("Conversion details unavailable");
    expect(editor().value).toBe(edited);
  });
  it("restores an IDE draft and preserves stale-write protection after the panel reopens", async () => {
    const baseline = saved!;
    let state: unknown = null;
    vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => state);
    vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => {
      state = value;
      return true;
    });
    const first = render(<RulesTab />);
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Change source" }).hasAttribute("disabled")).toBe(false),
    );
    const edited = encode([{ ...rule, description: "Recover this edit" }]);
    fireEvent.change(editor(), { target: { value: edited } });
    await waitFor(() =>
      expect(state).toMatchObject({ yaml: edited, savedHash: `hash:${baseline}` }),
    );
    first.unmount();
    saved = encode([{ ...rule, description: "Changed by another process" }]);
    render(<RulesTab />);
    await screen.findByText(/Draft restored. Saved rules changed/);
    expect(editor().value).toBe(edited);
    await userEvent.click(saveButton());
    expect((await screen.findByRole("alert")).textContent).toContain("Studio rules changed since this draft was opened");
    expect(saved).toContain("Changed by another process");
    expect(editor().value).toContain("Recover this edit");
  });
  it.each([null, encode()])("keeps a recovered draft bound to its Studio when baselines match (%s)", async baseline => {
    saved = baseline;
    let studioId = "studio-a";
    let studioFolder = "/studio-a";
    let state: unknown = null;
    vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => state);
    vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => { state = value; return true; });
    const originalFetch = window.fetch;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const response = await originalFetch(url, init);
      if (url === "/api/organization/rules") {
        return json({ ...await response.json(), setup: { status: "ready", studioId, studioFolder } });
      }
      return response;
    }));
    await ready();
    const edited = encode([{ ...rule, description: "Keep this draft in Studio A" }]);
    fireEvent.change(editor(), { target: { value: edited } });
    await waitFor(() => expect(state).toMatchObject({ yaml: edited }));
    cleanup();
    studioId = "studio-b";
    studioFolder = "/studio-b";
    await ready();
    expect(editor().value).toBe(edited);
    expect(screen.getByText("Draft belongs to another Studio. Download your edits or reload this Studio's saved rules.")).toBeTruthy();
    expect(saveButton().getAttribute("aria-disabled")).toBe("true");
    await userEvent.click(saveButton());
    expect(requests.filter(request => request.action === "save")).toHaveLength(0);
    await userEvent.click(screen.getByRole("button", { name: "Download" }));
    expect(transport.saveObserverFile).toHaveBeenCalledWith("rules.yaml", edited);
    cleanup();
    await ready();
    expect(saveButton().getAttribute("aria-disabled")).toBe("true");
    cleanup();
    studioId = "studio-a-restarted";
    studioFolder = "/studio-a";
    await ready();
    expect(editor().value).toBe(edited);
    expect(saveButton().getAttribute("aria-disabled")).toBe("false");
    await userEvent.click(saveButton());
    await screen.findByText("Rules saved.");
    expect(saved).toBe(edited);
  });
  it.each(["local", "remote"].flatMap(mode => ["rules", "document"].flatMap(kind => [false, true].map(changed => ({ mode, kind, changed })))))
  ("uses the current Studio baseline after replacing another Studio's draft ($mode, $kind, changed=$changed)", async ({ mode, kind, changed }) => {
    const previous = encode([{ ...rule, description: "Studio A saved rules" }]);
    const draft = encode([{ ...rule, description: "Studio A unsaved draft" }]);
    const baseline = encode([{ ...rule, description: "Studio B saved rules" }]);
    const remote = encode([{ ...rule, description: "Studio B remote rules" }]);
    const replacement = encode([{ ...rule, description: "New rules for Studio B" }]);
    let state: unknown = { version: 1, studioFolder: "/studio-a", yaml: draft, saved: previous, savedHash: `hash:${previous}`, source: null, conversion: null };
    saved = baseline;
    vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => state);
    vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => { state = value; return true; });
    const originalFetch = window.fetch;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (url === "/api/organization/rules") return json({ ...inspect(mode === "remote" ? remote : saved!), localHash: `hash:${saved}`, sourceConfig: mode === "remote" ? { mode: "remote", provider: "url", url: "https://policy.example.test/rules.yaml" } : { mode: "local" }, setup: { status: "ready", studioId: "studio-b", studioFolder: "/studio-b" } });
      return originalFetch(url, init);
    }));
    await ready();
    expect(editor().value).toBe(draft);
    expect(screen.getByRole("button", { name: /^Save (rules|local copy)$/ }).getAttribute("aria-disabled")).toBe("true");
    await upload(kind === "rules" ? "rules.yaml" : "policy.md", kind === "rules" ? replacement : "All requests must emit a server span.", "text/plain", false);
    await userEvent.click(await screen.findByRole("button", { name: "Discard changes" }));
    if (kind === "document") {
      await screen.findByRole("option", { name: "Test model" });
      await userEvent.selectOptions(screen.getByRole("combobox", { name: "Model" }), "test-model");
      await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
      await screen.findByText("Draft ready. Review rules before saving.");
    } else await waitFor(() => expect(editor().value).toBe(replacement));
    const expected = editor().value;
    const concurrent = encode([{ ...rule, description: "Changed after opening the replacement" }]);
    if (changed) saved = concurrent;
    await userEvent.click(saveButton());
    await waitFor(() => expect(requests.filter(request => request.action === "save")).toHaveLength(1));
    expect(requests.find(request => request.action === "save")?.body).toEqual({ yaml: expected, expectedHash: `hash:${baseline}`, ...(mode === "remote" ? { selectLocal: true } : {}) });
    if (changed) {
      await screen.findByRole("alert");
      expect(saved).toBe(concurrent);
      expect(editor().value).toBe(expected);
    } else {
      await screen.findByRole("button", { name: "Saved" });
      expect(saved).toBe(expected);
    }
  });
  it.each(["rules", "unfinished", "no_requirements"])("adopts the current Studio baseline when reviewing its agent draft: %s", async outcome => {
    const previous = encode([{ ...rule, description: "Studio A saved rules" }]);
    const draft = encode([{ ...rule, description: "Studio A recovered edits" }]);
    const baseline = encode([{ ...rule, description: "Studio B saved rules" }]);
    saved = baseline;
    agentDraft = { ...conversion, original: "Studio B agent document", ...(outcome === "rules" ? {} : { yaml: "# No rules were produced.", requirements: [], status: outcome === "no_requirements" ? outcome : "needs_review" }) };
    vi.spyOn(transport, "readObserverViewState").mockResolvedValue({ version: 1, studioFolder: "/studio-a", yaml: draft, saved: previous, savedHash: `hash:${previous}`, source: null, conversion: null });
    const original = globalThis.fetch;
    vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => path.endsWith("/rules")
      ? json({ ...inspect(saved!), localHash: `hash:${saved}`, setup: { status: "ready", studioId: "studio-b", studioFolder: "/studio-b" } })
      : original(path, init)));
    await ready();
    await userEvent.click(await screen.findByRole("button", { name: "Review draft" }));
    await userEvent.click(await screen.findByRole("button", { name: "Discard changes" }));
    if (outcome === "rules") {
      await screen.findByText("Draft ready. Review rules before saving.");
      await userEvent.click(saveButton());
      await waitFor(() => expect(requests.filter(request => request.action === "save")).toHaveLength(1));
      expect(requests.find(request => request.action === "save")?.body.expectedHash).toBe(`hash:${baseline}`);
      await screen.findByRole("button", { name: "Saved" });
    } else {
      if (outcome === "no_requirements") {
        await screen.findByText("No telemetry requirements were found. Your saved rules are unchanged.");
        await userEvent.click(screen.getByRole("tab", { name: "Rules YAML" }));
      } else await screen.findByText("Conversion is unfinished. Try converting the document again.");
      expect(editor().value).toBe(baseline);
      expect(saved).toBe(baseline);
      expect(requests.filter(request => request.action === "save")).toHaveLength(0);
    }
  });
  it("keeps a restored document bound to its folder during conversion", async () => {
    let studioFolder = "/studio-a";
    let state: unknown = null;
    vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => state);
    vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => { state = value; return true; });
    const originalFetch = window.fetch;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const response = await originalFetch(url, init);
      return url === "/api/organization/rules"
        ? json({ ...await response.json(), setup: { status: "ready", studioId: studioFolder, studioFolder } })
        : response;
    }));
    await ready();
    await upload("policy.md", "Every HTTP route records request duration.");
    await waitFor(() => expect(state).toMatchObject({ source: { name: "policy.md" } }));
    cleanup();
    studioFolder = "/studio-b";
    await ready();
    await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
    await screen.findByText("Draft ready. Review rules before saving.");
    expect(saveButton().getAttribute("aria-disabled")).toBe("true");
    await userEvent.click(saveButton());
    expect(requests.filter(request => request.action === "save")).toHaveLength(0);
  });
  it("restores a stored draft after the initial backend read fails and Retry succeeds", async () => {
    const draft = {
      version: 1,
      yaml: encode([{ ...rule, description: "Preserve after retry" }]),
      saved: saved!,
      savedHash: `hash:${saved}`,
      source: null,
      conversion: null,
    };
    vi.spyOn(transport, "readObserverViewState").mockResolvedValue(draft);
    const store = vi.spyOn(transport, "writeObserverViewState").mockResolvedValue(true);
    const originalFetch = window.fetch;
    let fail = true;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        if (url === "/api/organization/rules" && fail) {
          fail = false;
          return json({ error: "Studio is starting" }, 503);
        }
        return originalFetch(url, init);
      }),
    );
    render(<RulesTab />);
    await screen.findByText("Studio is starting");
    expect(store).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole("button", { name: "Retry loading rules" }));
    await screen.findByText("Draft restored.");
    expect(editor().value).toContain("Preserve after retry");
    expect(store).not.toHaveBeenCalledWith("organization-rules-draft", null);
  });
  it("focuses the uploaded document and returns focus after cancellation", async () => {
    await ready();
    await upload("policy.md", "Required telemetry.", "text/plain", false);
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole("heading", { name: "policy.md" })),
    );
    await userEvent.click(screen.getByRole("button", { name: "Cancel import" }));
    await waitFor(() =>
      expect(document.activeElement).toBe(editor()),
    );
    expect(editor().value).toBe(saved);
  });
  it("protects unsaved rules with two actions, safe focus, Escape and discard", async () => {
    await ready();
    fireEvent.change(editor(), {
      target: {
        value: encode([{ ...rule, description: "Keep my edit" }]),
      },
    });
    await upload("replacement.yaml", encode([{ ...rule, id: "REPLACEMENT" }]));
    const dialog = await screen.findByRole("dialog", {
      name: "Replace unsaved changes?",
    });
    expect(within(dialog).getAllByRole("button")).toHaveLength(2);
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(dialog).getByRole("button", { name: "Keep editing" }),
      ),
    );
    await userEvent.keyboard("{Shift>}{Tab}{/Shift}");
    expect(document.activeElement).toBe(
      within(dialog).getByRole("button", { name: "Discard changes" }),
    );
    await userEvent.keyboard("{Escape}");
    expect(editor().value).toContain("Keep my edit");
    await upload("replacement.yaml", encode([{ ...rule, id: "REPLACEMENT" }]));
    await userEvent.click(screen.getByRole("button", { name: "Discard changes" }));
    await screen.findByText(/replacement.yaml opened/);
    expect(editor().value).toContain("REPLACEMENT");
  });
  it("keeps stale edits and offers reload only for a real conflict", async () => {
    await ready();
    expect(screen.queryByRole("button", { name: "Reload saved rules" })).toBeNull();
    fireEvent.change(editor(), {
      target: { value: encode([{ ...rule, description: "Local edit" }]) },
    });
    saved = encode([{ ...rule, description: "Other writer" }]);
    await userEvent.click(saveButton());
    expect((await screen.findByRole("alert")).textContent).toContain("Studio rules changed");
    expect(editor().value).toContain("Local edit");
    await userEvent.click(screen.getByRole("button", { name: "Reload saved rules" }));
    await userEvent.click(screen.getByRole("button", { name: "Discard changes" }));
    await screen.findByText("Saved rules loaded.");
    expect(editor().value).toContain("Other writer");
  });
  it("disables saving until a failed initial load is recovered", async () => {
    vi.mocked(fetch).mockRejectedValueOnce(Error("Studio is unavailable"));
    await ready();
    expect((await screen.findByRole("alert")).textContent).toContain("Studio is unavailable");
    expect(screen.queryByRole("button", { name: "Save rules" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Retry loading rules" }));
    await screen.findByText("Saved rules loaded.");
    expect(editor().value).toBe(saved);
  });
  it("reports downloads accurately and clears previous success when another action fails", async () => {
    await ready();
    await userEvent.click(screen.getByRole("button", { name: "Download" }));
    await screen.findByText("Rules file downloaded.");
    expect(transport.saveObserverFile).toHaveBeenCalledWith("rules.yaml", saved);
    vi.mocked(transport.saveObserverFile).mockResolvedValueOnce("cancelled");
    await userEvent.click(screen.getByRole("button", { name: "Download" }));
    await screen.findByText("Download cancelled.");
    vi.mocked(transport.saveObserverFile).mockRejectedValueOnce(
      Error("The editor could not save the file"),
    );
    await userEvent.click(screen.getByRole("button", { name: "Download" }));
    await screen.findByRole("alert");
    expect(screen.queryByText("Rules file downloaded.")).toBeNull();
    fireEvent.change(editor(), {
      target: { value: encode([{ ...rule, id: "CHANGED" }]) },
    });
    expect(screen.queryByRole("alert")).toBeNull();
  });
  it("shows a contextual agent draft only when one actually exists", async () => {
    agentDraft = conversion;
    await ready();
    await userEvent.click(await screen.findByRole("button", { name: "Review draft" }));
    await screen.findByText("Draft ready. Review rules before saving.");
    expect(editor().value).toContain("organization.request.duration");
    expect(screen.queryByRole("button", { name: "Review draft" })).toBeNull();
  });
  it("offers a new agent draft while preserving edits to the open conversion", async () => {
    agentDraft = conversion;
    await ready();
    await userEvent.click(await screen.findByRole("button", { name: "Review draft" }));
    await screen.findByText("Draft ready. Review rules before saving.");
    const probes = requests.filter(request => request.action === "conversion").length;
    fireEvent.focus(window);
    await waitFor(() => expect(requests.filter(request => request.action === "conversion").length).toBeGreaterThan(probes));
    expect(screen.queryByRole("button", { name: "Review draft" })).toBeNull();

    const edited = encode([{ ...rule, id: "USER-EDIT" }]);
    fireEvent.change(editor(), { target: { value: edited } });
    const nextYAML = encode([{ ...rule, id: "NEXT-DRAFT" }]);
    agentDraft = { ...conversion, original: "A different requirements document", yaml: nextYAML };
    fireEvent.focus(window);
    await userEvent.click(await screen.findByRole("button", { name: "Review draft" }));
    await userEvent.click(await screen.findByRole("button", { name: "Keep editing" }));
    expect(editor().value).toBe(edited);
    await userEvent.click(screen.getByRole("button", { name: "Review draft" }));
    await userEvent.click(await screen.findByRole("button", { name: "Discard changes" }));
    await waitFor(() => expect(editor().value).toBe(nextYAML));
    expect(saved).not.toBe(nextYAML);
  });
  it("uses a plain explanation for an empty older rules file", async () => {
    await ready();
    await upload("empty.yaml", encode([]));
    expect((await screen.findByRole("list", { name: "Validation errors" })).textContent).toBe(
      "This rules file is empty. Add at least one rule.",
    );
  });
  it("keeps previous work on an invalid upload", async () => {
    await ready();
    const before = editor().value;
    await upload("broken.json", "{");
    expect((await screen.findByRole("alert")).textContent).toContain("JSON file is incomplete");
    expect(editor().value).toBe(before);
  });
});

it("keeps the YAML editor and draft mounted while connection setup opens and closes", async () => {
  await ready();
  const user = userEvent.setup();
  const node = editor();
  const draft = encode([{ ...rule, id: "UNSAVED-DRAFT" }]);
  fireEvent.change(node, { target: { value: draft } });

  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.type(screen.getByRole("textbox", { name: "File URL" }), "https://github.com/organization/policy/blob/main/rules.yaml");
  expect(screen.queryByRole("combobox", { name: "Connection" })).toBeNull();
  expect(screen.queryByRole("dialog", { name: "Connect to GitHub" })).toBeNull();
  expect(editor()).toBe(node);
  expect(node.value).toBe(draft);
  expect(node.disabled).toBe(false);
  expect(screen.queryByRole("button", { name: "Choose file" })).toBeNull();
  expect(screen.getByRole("tabpanel", { name: "Rules YAML" }).hidden).toBe(false);

  await user.click(screen.getByRole("button", { name: "Cancel" }));
  expect(screen.queryByRole("form", { name: "Change rules source" })).toBeNull();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" }));
  expect(editor()).toBe(node);
  expect(node.value).toBe(draft);
  expect(requests.some(request => ["source", "save"].includes(request.action))).toBe(false);
});

it("loads repository rules before closing setup and saves edits as a local copy", async () => {
  const originalFetch = globalThis.fetch;
  const selected = { mode: "remote" as const, url: "https://git.example.test/org/rules.yaml" };
  const remote = encode([{ ...rule, id: "REMOTE-DURATION" }]);
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/source")) {
      expect(JSON.parse(String(init?.body))).toEqual(selected);
      return json({ ...inspect(remote), localHash: `hash:${saved}`, sourceConfig: selected, rulesSource: { ...selected, rulesCommit: "abc123", fetchedAt: "2026-11-24T12:00:00Z" } });
    }
    return originalFetch(path, init);
  }));
  await ready();
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.type(screen.getByRole("textbox", { name: "File URL" }), selected.url);
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await waitFor(() => expect(editor().value).toBe(remote));
  expect(screen.queryByRole("form", { name: "Change rules source" })).toBeNull();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" }));
  expect(screen.getByText("Runs use repository rules · Edits stay local")).toBeTruthy();
  await user.click(screen.getByText("Details")); expect(screen.getByText("abc123")).toBeTruthy();
  const edited = encode([{ ...rule, id: "DRAFT-DURATION" }]);
  fireEvent.change(editor(), { target: { value: edited } });
  await user.click(screen.getByRole("button", { name: "Save local copy" }));
  await screen.findByText(/Local copy saved/); expect(saved).toBe(edited);
  expect(requests.filter(r => r.action === "save")).toHaveLength(1);
});

it("protects unsaved edits before loading and keeps the editor intact after failed access", async () => {
  const originalFetch = globalThis.fetch;
  const sourceCalls: unknown[] = [];
  let fail = true;
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/source")) {
      const cfg = JSON.parse(String(init?.body)); sourceCalls.push(cfg);
      if (fail) return json({ ...inspect(saved!), sourceConfig: { mode: "local" }, sourceError: "Rules file could not be read" });
      return json({ ...inspect(saved!), sourceConfig: cfg });
    }
    return originalFetch(path, init);
  }));
  await ready(); const user = userEvent.setup();
  const draft = encode([{ ...rule, id: "UNSAVED" }]); fireEvent.change(editor(), { target: { value: draft } });
  await user.click(screen.getByRole("button", { name: "Change source" })); await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.type(screen.getByRole("textbox", { name: "File URL" }), "https://git.example.test/org/rules.yaml");
  await user.click(screen.getByRole("button", { name: "Load rules" })); await screen.findByRole("dialog");
  expect(sourceCalls).toHaveLength(0); await user.click(screen.getByRole("button", { name: "Keep editing" }));
  await waitFor(() => expect((screen.getByRole("button", { name: "Load rules" }) as HTMLButtonElement).disabled).toBe(false));
  expect(editor().value).toBe(draft); expect(sourceCalls).toHaveLength(0);
  await user.click(screen.getByRole("button", { name: "Load rules" })); await screen.findByRole("dialog"); await user.click(screen.getByRole("button", { name: "Discard changes" }));
  expect((await screen.findByRole("alert")).textContent).toBe("Rules file could not be read");
  expect(editor().value).toBe(draft); expect(sourceCalls).toHaveLength(1);
  expect(screen.getByRole("form", { name: "Change rules source" })).toBeTruthy();
  fail = false; await user.click(screen.getByRole("button", { name: "Load rules" }));
  await screen.findByRole("dialog"); await user.click(screen.getByRole("button", { name: "Discard changes" }));
  await waitFor(() => expect(screen.queryByRole("form", { name: "Change rules source" })).toBeNull());
  expect(editor().value).toBe(saved); expect(screen.queryByRole("alert")).toBeNull();
});

it("locks editor actions throughout connection saving and file loading", async () => {
  const originalFetch = globalThis.fetch; let finish!: () => void;
  const gate = new Promise<void>(resolve => { finish = resolve; });
  const selected = { mode: "remote", url: "https://gitlab.example.test/org/policy/-/blob/main/rules.yaml", connection: "a".repeat(32) };
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/connections/save")) { await gate; return json({ id: selected.connection, name: "GitLab", provider: "gitlab", serverUrl: "https://gitlab.example.test", credentialType: "private-token" }); }
    if (path.endsWith("/source")) return json(JSON.parse(String(init?.body)).connection ? { ...inspect(saved!), sourceConfig: selected } : { ...inspect(saved!), sourceConfig:{mode:"local"}, sourceError:"This file needs sign-in.", setup:{status:"needs_connection",studioId:"test",studioFolder:"/test"} });
    return originalFetch(path, init);
  }));
  await ready(); const user = userEvent.setup(); await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" })); await user.type(screen.getByRole("textbox", { name: "File URL" }), selected.url);
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await user.type(await screen.findByLabelText("Personal access token"), "test-token");
  await user.click(screen.getByRole("button", { name: "Connect and load" }));
  expect(editor().disabled).toBe(true); expect(screen.queryByRole("button", { name: "Choose file" })).toBeNull();
  await act(async () => { finish(); });
  await waitFor(() => expect(screen.queryByRole("form", { name: "Change rules source" })).toBeNull()); expect(editor().disabled).toBe(false);
});

it("opens Confluence import beside the same YAML editor and preserves unsaved edits on cancel", async () => {
  await ready();
  const node = editor();
  const draft = encode([{ ...rule, description: "Unsaved draft" }]);
  fireEvent.change(node, { target: { value: draft } });
  await userEvent.click(screen.getByRole("button", { name: "Change source" }));
  await userEvent.click(screen.getByRole("radio", { name: "Remote" }));
  await userEvent.selectOptions(screen.getByRole("combobox", { name: "Provider" }), "confluence");
  const form = await screen.findByRole("form", { name: "Confluence rules source" });
  expect(editor()).toBe(node); expect(editor().value).toBe(draft);
  await waitFor(() => expect(document.activeElement).toBe(within(form).getByRole("textbox", { name: "Page URL" })));
  await userEvent.click(within(form).getByRole("button", { name: "Cancel" }));
  expect(screen.queryByRole("form", { name: "Confluence rules source" })).toBeNull();
  expect(editor()).toBe(node); expect(editor().value).toBe(draft);
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" })));
});

it.each(["datacenter", "cloud"].flatMap(edition => ["access_denied", "not_found_or_denied"].map(code => ({edition,code}))))("loads Confluence $edition rules after $code without a model or replacing the local file", async ({edition,code}) => {
  const originalFetch = globalThis.fetch;
  const serverUrl = edition === "cloud" ? "https://org.atlassian.net/wiki" : "https://docs.example.test";
  const connection = { id: "a".repeat(32), name: "Confluence", provider: `confluence-${edition}`, serverUrl };
  const source = { name: "Telemetry standards", format: "html", content: `<pre>${conversion.yaml}</pre>`, url: `${serverUrl}/pages/123`, version: 2, issues: [] };
  let selected: unknown;
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/documents/connect")) return json({ source, connection });
    if (path.endsWith("/source")) {
      selected = JSON.parse(String(init?.body));
      if (!(selected as {connection?:string}).connection) return json({...inspect(saved!), sourceConfig:{mode:"local"}, sourceError:code === "access_denied" ? "Confluence denied access (HTTP 401)" : "Confluence page not found or access denied (HTTP 404)",setup:{status:code}});
      return json({ ...inspect(conversion.yaml), sourceConfig: selected, localHash: `hash:${saved}` });
    }
    return originalFetch(path, init);
  }));
  await ready(); const previous = saved; const node = editor();
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.selectOptions(screen.getByRole("combobox", { name: "Provider" }), "confluence");
  await user.type(screen.getByRole("textbox", { name: "Page URL" }), source.url);
  expect(screen.queryByRole("combobox", {name:"Model"})).toBeNull();
  await user.click(screen.getByRole("button", {name:"Load rules"}));
  if (edition === "cloud") await user.type(await screen.findByLabelText("Atlassian email"), "reader@example.com");
  await user.type(await screen.findByLabelText(edition === "cloud" ? "API token" : "Personal access token"), "test-token");
  await user.click(screen.getByRole("button", { name: "Connect and load" }));
  await waitFor(() => expect(editor().value).toBe(conversion.yaml));
  expect(selected).toEqual({ mode: "remote", provider: "confluence", url: source.url, connection: connection.id });
  expect(editor()).toBe(node); expect(saved).toBe(previous);
  expect(screen.queryByRole("button", { name: "Convert to rules" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Choose file" })).toBeNull();
  expect(screen.getByRole("button", { name: "Save local copy" })).toBeTruthy();
});


it("defaults document conversion to Medium without changing agent settings", async () => {
  await ready();
  await upload("policy.md", "Never log passwords.");
  const model = screen.getByRole("combobox", {name:"Model"}) as HTMLSelectElement;
  await waitFor(() => expect(model.disabled).toBe(false));
  expect(screen.queryByRole("option", {name:/Default/})).toBeNull();
  await userEvent.selectOptions(model, "test-model");
  await waitFor(()=>expect((screen.getByRole("combobox", {name:"Effort"}) as HTMLSelectElement).value).toBe("medium"));
  await userEvent.click(screen.getByRole("button", {name:"Convert to rules"}));
  await screen.findByText("Draft ready. Review rules before saving.");
  expect(requests.find(request => request.action === "convert")?.body).toMatchObject({agent:"codex",model:"test-model",effort:"medium"});
});

it("opens a partial Confluence draft without replacing saved rules or hiding source gaps", async () => {
 const originalFetch=globalThis.fetch;
 const connection={id:"a".repeat(32),name:"Confluence",provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki"};
 const source={name:"Policy",format:"html",content:"<p>Require telemetry. Refer to an image.</p>",issues:[]};
 vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
  if(path.endsWith("/documents/connect"))return json({source,connection});
  if(path.endsWith("/source")){
   if(!JSON.parse(String(init?.body)).connection)return json({...inspect(saved!),sourceConfig:{mode:"local"},sourceError:"Confluence denied access (HTTP 403)",setup:{status:"access_denied"}});
   if(!JSON.parse(String(init?.body)).agent)return json({...inspect(saved!),sourceConfig:{mode:"local"},sourceError:"This page needs conversion",setup:{status:"needs_conversion"}});
   return json({...inspect(saved!),sourceConfig:{mode:"local"},sourceError:"Confluence includes unread document content",conversion:{...conversion,coverage:{...conversion.coverage,completeness:"partial"}}});
  }
  return originalFetch(path,init);
 }));
 await ready();const previous=saved;const node=editor();
 await userEvent.click(screen.getByRole("button",{name:"Change source"}));
 await userEvent.click(screen.getByRole("radio",{name:"Remote"}));
 await userEvent.selectOptions(screen.getByRole("combobox",{name:"Provider"}),"confluence");
 await userEvent.type(screen.getByRole("textbox",{name:"Page URL"}),"https://org.atlassian.net/wiki/pages/123");
 await userEvent.click(screen.getByRole("button",{name:"Load rules"}));
 await userEvent.type(await screen.findByLabelText("Atlassian email"),"reader@example.com");
 await userEvent.type(screen.getByLabelText("API token"),"test-token");
 await userEvent.click(screen.getByRole("button",{name:"Connect and load"}));
 await screen.findByRole("option",{name:"Test model"});
 expect(saved).toBe(previous);expect(editor().value).toBe(previous);
 await userEvent.selectOptions(screen.getByRole("combobox",{name:"Model"}),"test-model");
 await userEvent.click(screen.getByRole("button",{name:"Convert and load"}));
 await screen.findByText("Draft opened. Confluence includes unread document content");
 expect(editor()).toBe(node);expect(node.value).toBe(conversion.yaml);expect(saved).toBe(previous);
 expect(screen.getByRole("form",{name:"Confluence rules source"})).toBeTruthy();
 expect(screen.getByRole("tab",{name:"Original document"})).toBeTruthy();
 expect(requests.some(request=>request.action==="save")).toBe(false);
});

it("uses Change source as the only entry to file import and preserves keyboard navigation", async () => {
  await ready();
  const user = userEvent.setup();
  const node = editor();
  expect(screen.queryByRole("button", { name: "Choose file" })).toBeNull();
  expect(screen.getAllByRole("button").map(button => button.textContent?.trim())).toEqual(["Change source", "Download", "Save rules"]);
  const change = screen.getByRole("button", { name: "Change source" });
  change.focus();
  await user.keyboard("{Enter}");
  expect(await screen.findByRole("radio", { name: "Local file" })).toBe(document.activeElement);
  expect(screen.getAllByRole("button", { name: "Choose file" })).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "Use local rules" })).toBeNull();
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  expect(screen.queryByRole("button", { name: "Choose file" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Cancel" }));
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" }));
  expect(editor()).toBe(node);
  await upload("organization.yaml", encode([{ ...rule, id: "R1" }]));
  expect(editor().value).toContain('"id":"R1"');
  expect(screen.queryByRole("form", { name: "Change rules source" })).toBeNull();
  expect(requests.some(request => request.action === "convert")).toBe(false);
});

it("shows only source actions during setup and restores the unchanged draft on Cancel", async () => {
  await ready();
  const user = userEvent.setup();
  const node = editor();
  const draft = encode([{ ...rule, description: "Unsaved organization requirement" }]);
  fireEvent.change(node, { target: { value: draft } });
  expect(screen.getByRole("button", { name: "Download" })).toBeTruthy();
  expect(saveButton().getAttribute("aria-disabled")).toBe("false");
  screen.getByRole("button", { name: "Change source" }).focus();
  await user.keyboard("{Enter}");
  expect(document.activeElement).toBe(screen.getByRole("radio", { name: "Local file" }));
  expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Save rules" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Use local rules" })).toBeNull();
  expect(editor()).toBe(node);
  expect(node.value).toBe(draft);
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  for (const provider of ["github", "gitlab", "confluence", "url"]) {
    await user.selectOptions(screen.getByRole("combobox", { name: "Provider" }), provider);
    expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Save rules" })).toBeNull();
    expect(editor()).toBe(node);
    expect(node.value).toBe(draft);
  }
  await user.click(screen.getByRole("button", { name: "Cancel" }));
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" }));
  expect(node.value).toBe(draft);
  expect(requests.some(request => ["source", "save"].includes(request.action))).toBe(false);
  await user.click(saveButton());
  await screen.findByText("Rules saved.");
  expect(saved).toBe(draft);
  await user.click(screen.getByRole("button", { name: "Download" }));
  expect(transport.saveObserverFile).toHaveBeenCalledWith("rules.yaml", draft);
});

it("keeps file actions hidden through a source error and retry, then restores them for the loaded rules", async () => {
  const baseFetch = globalThis.fetch;
  const url = "https://organization.example/standards.yaml";
  const sourceConfig = { mode: "remote" as const, provider: "url", url };
  const incoming = encode([{ ...rule, id: "R1", description: "Requirement from the new source" }]);
  let finish!: (response: Response) => void;
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/source")) {
      expect(JSON.parse(String(init?.body))).toEqual(sourceConfig);
      return new Promise<Response>(resolve => { finish = resolve; });
    }
    return baseFetch(path, init);
  }));
  await ready();
  const user = userEvent.setup();
  const node = editor();
  const original = node.value;
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.selectOptions(screen.getByRole("combobox", { name: "Provider" }), "url");
  await user.type(screen.getByRole("textbox", { name: "File URL" }), url);
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  expect(screen.getByRole("button", { name: "Loading rules…" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Save rules" })).toBeNull();
  await act(async () => finish(json({ error: "Rules could not be loaded" }, 503)));
  expect((await screen.findByRole("alert")).textContent).toContain("Rules could not be loaded");
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Load rules" }));
  expect(node.value).toBe(original);
  expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Save rules" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await act(async () => finish(json({ ...inspect(incoming), sourceConfig, localHash: `hash:${saved}` })));
  await screen.findByRole("button", { name: "Change source" });
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" }));
  expect(editor()).toBe(node);
  expect(node.value).toBe(incoming);
  expect(screen.getByRole("button", { name: "Save local copy" })).toBeTruthy();
  expect(screen.queryByRole("form", { name: "Change rules source" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Download" }));
  expect(transport.saveObserverFile).toHaveBeenCalledWith("rules.yaml", incoming);
});

it("keeps YAML mounted when switching between repository and Confluence setup", async () => {
  await ready();
  const user = userEvent.setup();
  const node = editor();
  const original = node.value;
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.selectOptions(screen.getByRole("combobox", { name: "Provider" }), "confluence");
  await screen.findByRole("textbox", { name: "Page URL" });
  expect(screen.queryByLabelText("Atlassian email")).toBeNull();
  expect(screen.queryByLabelText("API token")).toBeNull();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(editor()).toBe(node);
  expect(node.value).toBe(original);
  await user.click(screen.getByRole("button", { name: "Cancel" }));
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" }));
  expect(node.value).toBe(original);
});

it.each([false, true])("saves an imported local file and selects it atomically, retaining the draft on failure (%s)", async fail => {
  const baseFetch = globalThis.fetch;
  const remoteConfig = { mode: "remote" as const, provider: "github", url: "https://github.com/organization/policy/blob/main/rules.yaml" };
  const sourceCalls: unknown[] = [];
  const saveCalls: Record<string, unknown>[] = [];
  let failSave = fail;
  let state: unknown = null;
  vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => state);
  vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => { state = value; return true; });
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/rules")) return json({ ...inspect(saved!), sourceConfig: remoteConfig, localHash: `hash:${saved}` });
    if (path.endsWith("/source")) {
      sourceCalls.push(JSON.parse(String(init?.body)));
      return json({ error: "Source selection must be part of the save" }, 503);
    }
    if (path.endsWith("/save")) {
      saveCalls.push(JSON.parse(String(init?.body)));
      if (failSave) return json({ error: "Local source settings could not be saved" }, 503);
    }
    return baseFetch(path, init);
  }));
  await ready();
  const original = saved;
  const incoming = encode([{ ...rule, id: "R1", description: "New local file" }]);
  await upload("rules.yaml", incoming);
  await waitFor(() => expect(editor().value).toBe(incoming));
  expect(sourceCalls).toEqual([]);
  expect(saved).toBe(original);
  await waitFor(() => expect((state as { localImport?: boolean })?.localImport).toBe(true));
  cleanup();
  await ready();
  expect(editor().value).toBe(incoming);
  await userEvent.click(saveButton());
  await waitFor(() => expect(saveCalls).toEqual([{ yaml: incoming, expectedHash: `hash:${original}`, selectLocal: true }]));
  if (fail) {
    expect((await screen.findByRole("alert")).textContent).toContain("Local source settings could not be saved");
    expect(saved).toBe(original);
    expect(editor().value).toBe(incoming);
    expect(screen.getByText("Runs use repository rules · Edits stay local")).toBeTruthy();
    failSave = false;
    await userEvent.click(saveButton());
  }
  await screen.findByRole("button", { name: "Saved" });
  expect(sourceCalls).toEqual([]);
  expect(saved).toBe(incoming);
  expect(screen.queryByRole("button", { name: "Save local copy" })).toBeNull();
  expect(screen.getByText("Local file · rules.yaml")).toBeTruthy();
});

it.each([false, true])("binds another edit to the imported local rules with a previous local file: %s", async hasLocalFile => {
  if (!hasLocalFile) saved = null;
  const previous = saved;
  const baseFetch = globalThis.fetch;
  const remote = encode([{ ...rule, id: "REMOTE-RULE" }]);
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/rules")) return json({ ...inspect(remote), localHash: saved === null ? "" : `hash:${saved}`, sourceConfig: { mode: "remote", provider: "url", url: "https://policy.example.test/rules.yaml" } });
    return baseFetch(path, init);
  }));
  await ready();
  const incoming = encode([{ ...rule, id: "IMPORTED-RULE" }]);
  await upload("rules.yaml", incoming);
  await userEvent.click(screen.getByRole("button", { name: "Save rules" }));
  await screen.findByRole("button", { name: "Saved" });
  const edited = encode([{ ...rule, id: "EDITED-RULE" }]);
  fireEvent.change(editor(), { target: { value: edited } });
  await userEvent.click(screen.getByRole("button", { name: "Save rules" }));
  await screen.findByRole("button", { name: "Saved" });
  expect(requests.filter(request => request.action === "save").map(request => request.body)).toEqual([
    { yaml: incoming, expectedHash: previous === null ? "" : `hash:${previous}`, selectLocal: true },
    { yaml: edited, expectedHash: `hash:${incoming}` },
  ]);
  expect(saved).toBe(edited);
  expect(screen.getByText("Local file · rules.yaml")).toBeTruthy();
});

it("converts a repository document without replacing current rules before setup completes", async () => {
  const baseFetch = globalThis.fetch;
  const url = "https://git.example.test/org/app/-/blob/main/README.md?ref_type=heads";
  const calls: Record<string, unknown>[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/source")) {
      const config = JSON.parse(String(init?.body)); calls.push(config);
      if (!config.agent) return json({ ...inspect(saved!), sourceConfig: { mode: "local" }, sourceError: "This file is a document. Choose a coding agent and model to convert it to rules.", setup: {status:"needs_conversion",studioId:"studio",studioFolder:"/studio"} });
      return json({ ...inspect(conversion.yaml), sourceConfig: config, conversion, localHash: `hash:${saved}` });
    }
    return baseFetch(path, init);
  }));
  await ready();
  const user = userEvent.setup();
  const node = editor(), original = node.value;
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.type(screen.getByRole("textbox", { name: "File URL" }), url);
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  expect(await screen.findByRole("combobox", { name: "Coding agent" })).toBeTruthy();
  expect(editor()).toBe(node);
  expect(node.value).toBe(original);
  expect(screen.queryByRole("button", { name: "Save rules" })).toBeNull();
  await screen.findByRole("option", { name: "Test model" });
  await user.selectOptions(screen.getByRole("combobox", { name: "Model" }), "test-model");
  await user.click(screen.getByRole("button", { name: "Convert and load" }));
  await screen.findByText("Rules loaded.");
  expect(calls).toEqual([{ mode: "remote", url }, { mode: "remote", url, agent: "codex", model: "test-model", effort: "medium" }]);
  expect(node.value).toBe(conversion.yaml);
  expect(screen.getByRole("button", { name: "Save local copy" })).toBeTruthy();
  expect(saved).toBe(original);
});

it.each(["", "# No rules were produced."])("shows parser warnings without a usable local draft and preserves saved rules (%s)", async yaml => {
 conversion={...conversion,yaml,status:"needs_review",original:"The image defines required resource attributes.",units:[{id:"u1",line:3,start:0,end:46,text:"The image defines required resource attributes."}],requirements:[{unit:"u1",outcome:"not_processed",rules:[],uncovered:[],missing:[],reason:"Document purpose could not be assessed"}],issues:[{kind:"unreadable",source:"policy.html <img>",reason:"Embedded media was not read; provide its requirements as text."}],coverage:{units:1,accounted:0,completeness:"partial",byOutcome:{not_processed:1}}};
 await ready();const original=saved;
 await upload("policy.html",'<p>The image defines required resource attributes.</p><img src="fields.png">');
 await userEvent.click(screen.getByRole("button",{name:"Convert to rules"}));
 const notice=await screen.findByRole("region",{name:"Unresolved conversion items"});
 expect(within(notice).getByText("Embedded media was not read; provide its requirements as text.")).toBeTruthy();
 expect(within(notice).getByText("policy.html <img>")).toBeTruthy();
 expect(within(notice).getByText("Line 3 · Conversion failed")).toBeTruthy();
 expect(screen.getByRole("button",{name:"Convert to rules"})).toBeTruthy();
 expect(saved).toBe(original);expect(requests.some(request=>request.action==="save")).toBe(false);
 expect(screen.queryByRole("button",{name:"Save rules"})).toBeNull();
});

it.each(["rules", "unfinished", "no_requirements"])("uses the current Studio baseline for a partial replacement from a remote document: %s", async outcome => {
  const old = encode([{ ...rule, description: "Studio A saved rules" }]);
  const baseline = encode([{ ...rule, description: "Studio B saved rules" }]);
  const draft = encode([{ ...rule, description: "Studio A recovered edit" }]);
  const state = { version: 1, studioFolder: "/studio-a", yaml: draft, saved: old, savedHash: `hash:${old}`, source: null, conversion: null };
  saved = baseline;
  vi.spyOn(transport, "readObserverViewState").mockResolvedValue(state);
  const original = globalThis.fetch;
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    const current = { ...inspect(saved!), sourceConfig: { mode: "local" }, setup: { status: "needs_conversion", studioId: "studio-b", studioFolder: "/studio-b" } };
    if (path.endsWith("/rules")) return json(current);
    if (path.endsWith("/source")) {
      const input = JSON.parse(String(init?.body));
      const result = { ...conversion, original: "New Studio B document", ...(outcome === "rules" ? {} : { yaml: "# No rules were produced.", requirements: [], status: outcome === "no_requirements" ? outcome : "needs_review" }), coverage: { ...conversion.coverage, completeness: "partial" } };
      return json({ ...current, ...(input.agent ? { conversion: result } : {}), sourceError: input.agent ? "Some requirements need clarification." : "Choose a coding agent and model." });
    }
    return original(path, init);
  }));
  await ready();
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.selectOptions(screen.getByRole("combobox", { name: "Provider" }), "url");
  await user.type(screen.getByRole("textbox", { name: "File URL" }), "https://standards.example.test/policy.md");
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await user.click(await screen.findByRole("button", { name: "Discard changes" }));
  await screen.findByRole("option", { name: "Test model" });
  await user.selectOptions(screen.getByRole("combobox", { name: "Model" }), "test-model");
  await user.click(screen.getByRole("button", { name: "Convert and load" }));
  await user.click(await screen.findByRole("button", { name: "Discard changes" }));
  await screen.findByText("Draft opened. Some requirements need clarification.");
  await user.click(screen.getByRole("button", { name: "Cancel" }));
  if (outcome === "no_requirements") await user.click(screen.getByRole("tab", { name: "Rules YAML" }));
  expect(editor().value).toBe(outcome === "rules" ? conversion.yaml : baseline);
  if (outcome === "rules") {
    await user.click(saveButton());
    await waitFor(() => expect(requests.filter(request => request.action === "save")).toHaveLength(1));
    expect(requests.find(request => request.action === "save")?.body.expectedHash).toBe(`hash:${baseline}`);
    await screen.findByRole("button", { name: "Saved" });
  } else {
    expect(saved).toBe(baseline);
    expect(requests.filter(request => request.action === "save")).toHaveLength(0);
    if (outcome === "unfinished") expect(screen.getByText("New Studio B document")).toBeTruthy();
  }
});

it("shows parser warnings from a remote conversion without a draft or changing saved rules", async () => {
 const baseFetch=globalThis.fetch;const url="https://standards.example/policy.html";
 const result={...conversion,yaml:"",original:"Required telemetry fields appear in an image.",status:"needs_review",requirements:[],issues:[{kind:"unreadable",source:"policy.html <img>",reason:"Embedded media was not read; provide its requirements as text."}],coverage:{units:1,accounted:0,completeness:"partial",byOutcome:{not_processed:1}}};
 vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
  if(path.endsWith("/source")) {
   const config=JSON.parse(String(init?.body));
   return json({...inspect(saved!),sourceConfig:{mode:"local"},...(config.agent?{conversion:result}:{}),sourceError:config.agent?"Conversion is incomplete; required image content was not read.":"Choose a coding agent and model.",setup:{status:"needs_conversion",studioId:"studio",studioFolder:"/studio"}});
  }
  return baseFetch(path,init);
 }));
 await ready();const original=saved;const user=userEvent.setup();
 await user.click(screen.getByRole("button",{name:"Change source"}));
 await user.click(screen.getByRole("radio",{name:"Remote"}));
 await user.selectOptions(screen.getByRole("combobox",{name:"Provider"}),"url");
 await user.type(screen.getByRole("textbox",{name:"File URL"}),url);
 await user.click(screen.getByRole("button",{name:"Load rules"}));
 await screen.findByRole("option",{name:"Test model"});
 await user.selectOptions(screen.getByRole("combobox",{name:"Model"}),"test-model");
 await user.click(screen.getByRole("button",{name:"Convert and load"}));
 const notice=await screen.findByRole("region",{name:"Unresolved conversion items"});
 expect(within(notice).getByText("Embedded media was not read; provide its requirements as text.")).toBeTruthy();
 expect(screen.getAllByRole("combobox",{name:"Coding agent"})).toHaveLength(1);
 expect(saved).toBe(original);expect(requests.some(request=>request.action==="save")).toBe(false);
});

it("shows unreadable issues for an image-only document with no text units", async () => {
 conversion={...conversion,yaml:"",status:"needs_review",original:"",units:[],requirements:[],issues:[{kind:"unreadable",source:"image-only-requirements.html <img>",reason:"embedded media was not read; provide its requirements as text or through the configured document reader"},{kind:"unreadable",source:"image-only-requirements.html",reason:"document contains no readable text"}],coverage:{units:0,accounted:0,completeness:"partial",byOutcome:{},unreadableSources:0}};
 await ready();const original=saved;
 await upload("image-only-requirements.html",'<img src="required-resource-attributes.png" alt="Required resource attributes">');
 await userEvent.click(screen.getByRole("button",{name:"Convert to rules"}));
 const notice=await screen.findByRole("region",{name:"Unresolved conversion items"});
 expect(within(notice).getByText("document contains no readable text")).toBeTruthy();
 expect(within(notice).getByText("image-only-requirements.html <img>")).toBeTruthy();
 expect(editor().value).toBe(original);
 expect(screen.queryByRole("button",{name:"Save rules"})).toBeNull();
});

it.each(["cancel document", "invalid rules", "save rules", "convert document"])(
  "keeps remote rules active until an imported file is saved: %s",
  async scenario => {
    const originalFetch = globalThis.fetch;
    const remoteConfig = { mode: "remote" as const, provider: "url" as const, url: "https://standards.example.test/rules.yaml" };
    const remote = encode([{ ...rule, id: "REMOTE-RULE" }]);
    const selected: unknown[] = [];
    vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
      if (path.endsWith("/rules")) return json({ ...inspect(remote), localHash: `hash:${saved}`, sourceConfig: remoteConfig });
      if (path.endsWith("/source")) {
        const config = JSON.parse(String(init?.body));
        selected.push(config);
        return json({ ...inspect(saved!), sourceConfig: config });
      }
      return originalFetch(path, init);
    }));
    await ready();
    const previous = saved;
    if (scenario === "cancel document" || scenario === "convert document") {
      await upload("policy.md", "Never log passwords.");
      if (scenario === "cancel document") await userEvent.click(screen.getByRole("button", { name: "Cancel import" }));
      else {
        await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
        await screen.findByText("Draft ready. Review rules before saving.");
      }
    } else {
      const incoming = scenario === "invalid rules" ? encode([{ ...rule, check: { ...rule.check, unit: 42 as unknown as string } }]) : encode([{ ...rule, id: "IMPORTED-RULE" }]);
      await upload("rules.yaml", incoming);
      await waitFor(() => expect(editor().value).toBe(incoming));
      if (scenario === "invalid rules") {
        await userEvent.click(screen.getByRole("button", { name: /Save (rules|local copy)/ }));
        await screen.findByText("Rules were not saved. Fix the validation errors below.");
      }
    }
    expect(selected).toEqual([]);
    expect(saved).toBe(previous);
    expect(screen.getByText("Runs use repository rules · Edits stay local")).toBeTruthy();
    if (scenario === "save rules") {
      await userEvent.click(screen.getByRole("button", { name: "Save rules" }));
      await screen.findByRole("button", { name: "Saved" });
      expect(selected).toEqual([]);
      expect(requests.find(request => request.action === "save")?.body.selectLocal).toBe(true);
      expect(saved).toContain("IMPORTED-RULE");
      expect(screen.getByText("Local file · rules.yaml")).toBeTruthy();
    }
  },
);

it.each(["validation unavailable", "no requirements", "identical rules", "agent draft"])(
  "keeps import intent consistent after %s",
  async scenario => {
    const baseFetch = globalThis.fetch;
    const remoteConfig = { mode: "remote" as const, provider: "url" as const, url: "https://standards.example.test/rules.yaml" };
    const remote = encode([{ ...rule, id: "REMOTE-RULE" }]);
    const sourceCalls: unknown[] = [];
    let draft: unknown = null;
    vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => draft);
    vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => { draft = value; return true; });
    vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
      if (path.endsWith("/rules")) return json({ ...inspect(remote), localHash: `hash:${saved}`, sourceConfig: remoteConfig });
      if (path.endsWith("/validate") && scenario === "validation unavailable") return json({ error: "Studio is restarting" }, 503);
      if (path.endsWith("/source")) { sourceCalls.push(JSON.parse(String(init?.body))); return json({ ...inspect(saved!), sourceConfig: { mode: "local" } }); }
      return baseFetch(path, init);
    }));
    if (scenario === "agent draft") agentDraft = conversion;
    await ready();
    const previous = saved;
    if (scenario === "no requirements") {
      conversion = { ...conversion, status: "no_requirements", yaml: "", issues: [] };
      await upload("overview.md", "This document explains the product architecture.");
      await userEvent.click(screen.getByRole("button", { name: "Convert to rules" }));
      await screen.findByText("No telemetry requirements were found. Your saved rules are unchanged.");
      await userEvent.click(screen.getByRole("tab", { name: "Rules YAML" }));
    } else {
      await upload("rules.yaml", remote);
      if (scenario === "validation unavailable") await screen.findByText("Studio is restarting");
      else {
        await screen.findByText("rules.yaml opened. Save to use these rules.");
        expect(screen.getByRole("button", { name: "Save rules" }).getAttribute("aria-disabled")).toBe("false");
      }
    }
    if (scenario === "agent draft") {
      await userEvent.click(screen.getByRole("button", { name: "Review draft" }));
      await userEvent.click(await screen.findByRole("button", { name: "Discard changes" }));
      await screen.findByText("Draft ready. Review rules before saving.");
    }
    expect(sourceCalls).toEqual([]);
    expect(saved).toBe(previous);
    expect(editor().value).toBe(scenario === "agent draft" ? conversion.yaml : remote);
    if (scenario !== "identical rules") {
      expect(screen.getByRole("button", { name: "Save local copy" }).getAttribute("aria-disabled")).toBe(scenario === "agent draft" ? "false" : "true");
      await waitFor(() => expect((draft as { localImport?: boolean } | null)?.localImport).not.toBe(true));
    }
  },
);


it.each(["unchanged", "no local file", "remote changed", "local changed"])("restores a remote rules draft against both saved files: %s", async scenario => {
  const local = scenario === "no local file" ? null : saved;
  saved = scenario === "local changed" ? encode([{ ...rule, id: "NEW-LOCAL" }]) : local;
  const originalRemote = encode([{ ...rule, id: "REMOTE" }]);
  const remote = scenario === "remote changed" ? encode([{ ...rule, id: "NEW-REMOTE" }]) : originalRemote;
  const edited = encode([{ ...rule, id: "MY-EDIT" }]);
  const draft = { version: 1, yaml: edited, saved: originalRemote, savedHash: local === null ? "" : `hash:${local}`, source: null, conversion: null };
  vi.spyOn(transport, "readObserverViewState").mockResolvedValue(draft);
  vi.spyOn(transport, "writeObserverViewState").mockResolvedValue(true);
  const baseFetch = globalThis.fetch;
  const remoteConfig = { mode: "remote", provider: "url", url: "https://standards.example.test/policy.yaml" };
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/rules")) return json({ ...inspect(remote), localHash: saved === null ? "" : `hash:${saved}`, sourceConfig: remoteConfig });
    return baseFetch(path, init);
  }));
  await ready();
  expect(editor().value).toBe(edited);
  if (scenario.endsWith("changed") && scenario !== "unchanged") {
    await screen.findByText(/Draft restored. Saved rules changed/);
  } else {
    await screen.findByText("Draft restored.");
    expect(screen.queryByRole("button", { name: "Reload saved rules" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Save local copy" }));
    await screen.findByRole("button", { name: "Saved" });
    expect(saved).toBe(edited);
    expect(requests.find(request => request.action === "save")?.body.expectedHash).toBe(local === null ? "" : `hash:${local}`);
  }
});

it("restores edits after saving a remote-mode local copy without a false conflict", async () => {
  let draft: unknown = null;
  vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => draft);
  vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => { draft = value; return true; });
  const remote = encode([{ ...rule, id: "REMOTE" }]);
  const config = { mode: "remote", provider: "url", url: "https://standards.example.test/rules.yaml" };
  const original = globalThis.fetch;
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => path.endsWith("/rules")
    ? json({ ...inspect(remote), sourceConfig: config, localHash: `hash:${saved}` }) : original(path, init)));
  await ready();
  const local = encode([{ ...rule, id: "LOCAL-COPY" }]);
  fireEvent.change(editor(), { target: { value: local } });
  await userEvent.click(screen.getByRole("button", { name: "Save local copy" }));
  await screen.findByRole("button", { name: "Saved" });
  const edited = local + "\n# More edits";
  fireEvent.change(editor(), { target: { value: edited } });
  await waitFor(() => expect(draft).toMatchObject({ yaml: edited, savedHash: `hash:${local}` }));
  cleanup();
  await ready();
  await screen.findByText("Draft restored.");
  expect(editor().value).toBe(edited);
  expect(screen.queryByRole("button", { name: "Reload saved rules" })).toBeNull();
  expect(screen.getByRole("button", { name: "Save local copy" }).getAttribute("aria-disabled")).toBe("false");
});

it.each([["url", "cancel"], ["url", "leave open"], ["url", "choose file"], ["confluence", "cancel"], ["confluence", "leave open"], ["confluence", "choose file"]] as const)("keeps an unaccepted %s conversion out of saved drafts (%s)", async (provider, exit) => {
  let draft: unknown = null;
  vi.spyOn(transport, "readObserverViewState").mockImplementation(async () => draft);
  vi.spyOn(transport, "writeObserverViewState").mockImplementation(async (_key, value) => { draft = value; return true; });
  const url = provider === "confluence" ? "https://standards.atlassian.net/wiki/pages/123" : "https://standards.example.test/policy.html";
  const connection = { id: "documents", name: "Confluence", provider: "confluence-cloud", serverUrl: "https://standards.atlassian.net/wiki" };
  const incomplete = { ...conversion, yaml: "", status: "needs_review", issues: [{ kind: "unreadable", source: "policy.html <img>", reason: "Required image content was not read." }], coverage: { units: 0, accounted: 0, completeness: "partial", byOutcome: {} } };
  const original = globalThis.fetch;
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/documents/connections")) return json({ connections: [connection] });
    if (path.includes("/connections/status?")) return json({ ...connection, status: "connected" });
    if (path.endsWith("/source")) {
      const input = JSON.parse(String(init?.body));
      return json({ ...inspect(saved!), sourceConfig: { mode: "local" }, ...(input.agent ? { conversion: incomplete } : {}), sourceError: "This document needs conversion.", setup: { status: "needs_conversion" } });
    }
    return original(path, init);
  }));
  await ready();
  const previous = saved;
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.selectOptions(screen.getByRole("combobox", { name: "Provider" }), provider);
  await user.type(screen.getByRole("textbox", { name: provider === "confluence" ? "Page URL" : "File URL" }), url);
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await screen.findByRole("option", { name: "Test model" });
  await user.selectOptions(screen.getByRole("combobox", { name: "Model" }), "test-model");
  await user.click(screen.getByRole("button", { name: "Convert and load" }));
  await screen.findByRole("region", { name: "Unresolved conversion items" });
  if (exit !== "leave open") {
    if (exit === "choose file") {
      await user.click(screen.getByRole("radio", { name: "Local file" }));
      await user.click(screen.getByRole("button", { name: "Choose file" }));
    } else await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("region", { name: "Unresolved conversion items" })).toBeNull();
    expect(screen.queryByRole("tab", { name: "Original document" })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" }));
  }
  expect(editor().value).toBe(previous);
  await waitFor(() => expect(draft).toBeNull());
  cleanup();
  await ready();
  expect(screen.queryByRole("region", { name: "Unresolved conversion items" })).toBeNull();
  expect(editor().value).toBe(previous);
});

it("cancels a Confluence rules read without conversion and retries through the same job workflow", async () => {
  const previous = saved!;
  const original = vi.mocked(fetch).getMockImplementation()!;
  const page = "https://standards.atlassian.net/wiki/pages/123";
  const connection = { id: "documents", name: "Confluence", provider: "confluence-cloud", serverUrl: "https://standards.atlassian.net/wiki", credentialType: "api-token" };
  vi.stubGlobal("fetch", vi.fn((path: string, init?: RequestInit) => {
    if (path.endsWith("/documents/connections")) return Promise.resolve(json({ connections: [connection] }));
    if (path.includes("/connections/status?")) return Promise.resolve(json({ ...connection, status: "connected" }));
    return original(path, init);
  }));
  let signal: AbortSignal | undefined;
  let retry = false;
  const remote = encode([{ ...rule, id: "REMOTE-RULE" }]);
  conversionOperation.run.mockImplementation(async (action, input, requestSignal) => {
    expect(action).toBe("source");
    expect(input).toEqual({ mode: "remote", provider: "confluence", url: page, connection: connection.id });
    signal = requestSignal;
    if (retry) return { ...inspect(remote), sourceConfig: input, localHash: `hash:${previous}` };
    await new Promise((_resolve, reject) => requestSignal.addEventListener("abort", () => reject(new DOMException("Canceled", "AbortError")), { once: true }));
  });
  await ready();
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.selectOptions(screen.getByRole("combobox", { name: "Provider" }), "confluence");
  await user.type(screen.getByRole("textbox", { name: "Page URL" }), page);
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await waitFor(() => expect(conversionOperation.run).toHaveBeenCalledOnce());
  expect(screen.queryByRole("combobox", { name: "Model" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Cancel" }));
  await screen.findByText("Loading stopped. You can retry.");
  expect(signal?.aborted).toBe(true);
  expect(editor().value).toBe(previous);
  expect(saved).toBe(previous);
  retry = true;
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await waitFor(() => expect(editor().value).toBe(remote));
  expect(conversionOperation.run).toHaveBeenCalledTimes(2);
});
