// @vitest-environment happy-dom
import React, { useState } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { ModelSelector } from "./ModelSelector";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); vi.useRealTimers(); });
function Harness({ agent = "codex", initial = "", initialEffort = "" }: { agent?: string; initial?: string; initialEffort?: string }) {
  const [value, setValue] = useState(initial);
  const [blocked, setBlocked] = useState(true);
  const [efforts, setEfforts] = useState<Record<string, string>>({ [`${agent}:${initial}`]: initialEffort });
  const key = `${agent}:${value}`;
  return <><ModelSelector agent={agent} value={value} effort={efforts[key] ?? ""} onEffortChange={effort => setEfforts(current => ({ ...current, [key]: effort }))} onChange={setValue} onBlockedChange={setBlocked} /><button disabled={blocked}>Convert</button></>;
}
it("shows discovery progress instead of an unexplained empty model list", async () => {
  let finish!: (value: Response) => void;
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(resolve => { finish = resolve; })));
  render(<Harness />);
  expect(screen.getByRole("option", { name: "Loading models…" })).toBeTruthy();
  expect(screen.getByRole("combobox", { name: "Model" }).getAttribute("aria-busy")).toBe("true");
  await act(async () => { finish(json({ agent: "codex", models: [{ id: "chosen", name: "Chosen" }] })); });
  expect(screen.queryByRole("option", { name: "Loading models…" })).toBeNull();
  await userEvent.selectOptions(screen.getByRole("combobox", { name: "Model" }), "chosen");
  expect((screen.getByRole("button", { name: "Convert" }) as HTMLButtonElement).disabled).toBe(false);
});
it.each(["codex", "claude-code"])("shows only concrete model choices for %s and supports the keyboard path", async agent => {
  vi.stubGlobal("fetch", vi.fn().mockImplementation(async () => json({ agent, defaultModel: "available", defaultAvailable: true, models: [{ id: "available", name: "Available" }, { id: "other", name: "Other" }] })));
  render(<Harness agent={agent} />);
  await screen.findByRole("option", {name:"Other"});
  const select = screen.getByRole("combobox", { name: "Model" }) as HTMLSelectElement;
  expect(select.selectedOptions[0].text).toBe("Select model");
  expect(screen.queryByRole("option", {name:/Default/})).toBeNull();
  expect((screen.getByRole("button", {name:"Convert"}) as HTMLButtonElement).disabled).toBe(true);
  await userEvent.tab(); expect(document.activeElement).toBe(select);
  await userEvent.selectOptions(select, "other"); expect(select.value).toBe("other");
  await userEvent.tab(); expect(document.activeElement).toBe(screen.getByRole("button", { name: "Convert" }));
});
it("does not substitute another model for an unavailable configured default", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json({ agent: "codex", defaultModel: "unavailable", defaultAvailable: false, models: [{ id: "available", name: "Available" }] })));
  render(<Harness />);
  await screen.findByRole("option", {name:"Available"});
  expect((screen.getByRole("combobox") as HTMLSelectElement).value).toBe("");
  expect(screen.queryByRole("option", {name:/Default|unavailable/})).toBeNull();
  await userEvent.selectOptions(screen.getByRole("combobox"), "available");
  await waitFor(() => expect((screen.getByRole("button", { name: "Convert" }) as HTMLButtonElement).disabled).toBe(false));
});
it("preserves a saved model and blocks it if the agent no longer lists it", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json({ agent: "claude-code", models: [{ id: "opus", name: "Opus" }] })));
  render(<Harness agent="claude-code" initial="removed" />);
  await screen.findByRole("alert");
  expect((screen.getByRole("combobox") as HTMLSelectElement).value).toBe("removed");
  await userEvent.selectOptions(screen.getByRole("combobox"), "opus");
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
});
it("preserves an explicit choice after discovery failure and supports retry", async () => {
  const fetch = vi.fn().mockResolvedValueOnce(json({ error: "offline" }, 422)).mockResolvedValueOnce(json({ agent: "codex", models: [{ id: "chosen", name: "Chosen" }] }));
  vi.stubGlobal("fetch", fetch); render(<Harness initial="chosen" />);
  await screen.findByRole("button", { name: "Retry models" });
  await waitFor(() => expect((screen.getByRole("button", { name: "Convert" }) as HTMLButtonElement).disabled).toBe(false));
  await userEvent.click(screen.getByRole("button", { name: "Retry models" }));
  await screen.findByRole("option", { name: "Chosen" });
  expect(fetch).toHaveBeenCalledTimes(2);
});
it("ignores late results when switching agents and disables controls while converting", async () => {
  let finish!: (response: Response) => void;
  const fetch = vi.fn().mockReturnValueOnce(new Promise<Response>(resolve => { finish = resolve; })).mockResolvedValueOnce(json({ agent: "claude-code", models: [{ id: "opus", name: "Opus" }] }));
  vi.stubGlobal("fetch", fetch);
  const props = { value: "opus", onChange: vi.fn(), onBlockedChange: vi.fn() };
  const view = render(<ModelSelector {...props} agent="codex" />);
  view.rerender(<ModelSelector {...props} agent="claude-code" />);
  await screen.findByRole("option", { name: "Opus" });
  await act(async () => { finish(json({ agent: "codex", models: [{ id: "stale", name: "Stale" }] })); });
  expect(screen.queryByRole("option", { name: "Stale" })).toBeNull();
  expect((fetch.mock.calls[0][1] as RequestInit).signal?.aborted).toBe(true);
  view.rerender(<ModelSelector {...props} agent="claude-code" disabled />);
  expect((screen.getByRole("combobox") as HTMLSelectElement).disabled).toBe(true);
});
it("bounds slow discovery, keeps an explicit choice usable and retries", async () => {
  vi.useFakeTimers();
  const fetch = vi.fn().mockReturnValueOnce(new Promise<Response>(() => {})).mockResolvedValueOnce(json({agent:"codex",models:[{id:"chosen",name:"Chosen"}]}));
  vi.stubGlobal("fetch",fetch); render(<Harness initial="chosen" />);
  const select = screen.getByRole("combobox",{name:"Model"}) as HTMLSelectElement;
  expect(select.disabled).toBe(false);
  expect((screen.getByRole("button",{name:"Convert"}) as HTMLButtonElement).disabled).toBe(false);
  await act(async () => { await vi.advanceTimersByTimeAsync(10_001); });
  expect((fetch.mock.calls[0][1] as RequestInit).signal?.aborted).toBe(false);
  expect(select.getAttribute("aria-busy")).toBe("true");
  await act(async () => { await vi.advanceTimersByTimeAsync(15_000); });
  expect((fetch.mock.calls[0][1] as RequestInit).signal?.aborted).toBe(true);
  expect(select.getAttribute("aria-busy")).toBe("false");
  fireEvent.click(screen.getByRole("button",{name:"Retry models"}));
  await act(async () => { await Promise.resolve(); });
  expect(screen.getByRole("option",{name:"Chosen"})).toBeTruthy();
});
it("keeps loaded choices usable while refreshing an agent's catalog", async () => {
  vi.stubGlobal("fetch", vi.fn()
    .mockResolvedValueOnce(json({agent:"codex",models:[{id:"first",name:"First"},{id:"second",name:"Second"}]}))
    .mockResolvedValueOnce(json({agent:"claude-code",models:[{id:"opus",name:"Opus"}]}))
    .mockReturnValueOnce(new Promise<Response>(() => {})));
  const view = render(<Harness />);
  await screen.findByRole("option",{name:"Second"});
  view.rerender(<Harness agent="claude-code" />); await screen.findByRole("option",{name:"Opus"});
  view.rerender(<Harness agent="codex" />);
  expect(screen.getByRole("option",{name:"Second"})).toBeTruthy();
  await userEvent.selectOptions(screen.getByRole("combobox",{name:"Model"}),"second");
  expect((screen.getByRole("button",{name:"Convert"}) as HTMLButtonElement).disabled).toBe(false);
});

it.each(["codex", "claude-code"])("refreshes %s models on focus without dropping choices or duplicating a pending request", async agent => {
  let finish!: (response: Response) => void;
  const fetch = vi.fn()
    .mockResolvedValueOnce(json({agent,models:[{id:"chosen",name:"Chosen"}]}))
    .mockReturnValueOnce(new Promise<Response>(resolve => { finish = resolve; }));
  vi.stubGlobal("fetch", fetch);
  render(<Harness agent={agent} initial="chosen" />);
  await screen.findByRole("option", {name:"Chosen"});
  const select = screen.getByRole("combobox", {name:"Model"}) as HTMLSelectElement;
  await userEvent.tab();
  expect(document.activeElement).toBe(select);
  expect(fetch).toHaveBeenCalledTimes(2);
  expect(select.value).toBe("chosen");
  expect(select.getAttribute("aria-busy")).toBe("true");
  expect(screen.getByRole("option", {name:"Chosen"})).toBeTruthy();
  fireEvent.blur(select); fireEvent.focus(select);
  expect(fetch).toHaveBeenCalledTimes(2);
  await act(async () => { finish(json({agent,models:[{id:"chosen",name:"Chosen"},{id:"new",name:"New model"}]})); });
  await userEvent.selectOptions(select, "new");
  expect(select.value).toBe("new");
  expect((screen.getByRole("button", {name:"Convert"}) as HTMLButtonElement).disabled).toBe(false);
});

it("keeps the previous model list and selection if a background refresh fails", async () => {
  vi.stubGlobal("fetch", vi.fn()
    .mockResolvedValueOnce(json({agent:"codex",models:[{id:"chosen",name:"Chosen"}]}))
    .mockRejectedValueOnce(new Error("offline")));
  render(<Harness initial="chosen" />);
  await screen.findByRole("option", {name:"Chosen"});
  await userEvent.tab();
  await screen.findByRole("button", {name:"Retry models"});
  expect((screen.getByRole("combobox", {name:"Model"}) as HTMLSelectElement).value).toBe("chosen");
  expect(screen.getByRole("option", {name:"Chosen"})).toBeTruthy();
  expect((screen.getByRole("button", {name:"Convert"}) as HTMLButtonElement).disabled).toBe(false);
});

it.each(["codex", "claude-code"])("shows only supported efforts for the selected %s model and remembers each model's choice", async agent => {
  vi.stubGlobal("fetch", vi.fn(async () => json({agent, models:[{id:"thinking",name:"Thinking",efforts:[{id:"low",name:"Low"},{id:"medium",name:"Medium"},{id:"high",name:"High"}],defaultEffort:"low"},{id:"basic",name:"Basic"}]})));
  render(<Harness agent={agent} initial="thinking" />);
  const effort = await screen.findByRole("combobox", {name:"Effort"}) as HTMLSelectElement;
  await waitFor(() => expect(effort.value).toBe("medium"));
  expect(screen.queryByRole("option", {name:"Agent setting"})).toBeNull();
  expect(Array.from(effort.options).map(option => option.value)).toEqual(["low", "medium", "high"]);
  await userEvent.selectOptions(effort, "high"); expect(effort.value).toBe("high");
  const model = screen.getByRole("combobox", {name:"Model"});
  await userEvent.selectOptions(model, "basic");
  expect(screen.queryByRole("combobox", {name:"Effort"})).toBeNull();
  expect((screen.getByRole("button", {name:"Convert"}) as HTMLButtonElement).disabled).toBe(false);
  await userEvent.selectOptions(model, "thinking");
  expect((screen.getByRole("combobox", {name:"Effort"}) as HTMLSelectElement).value).toBe("high");
  await userEvent.selectOptions(screen.getByRole("combobox", {name:"Effort"}), "medium");
  expect((screen.getByRole("combobox", {name:"Effort"}) as HTMLSelectElement).value).toBe("medium");
});

it("blocks a saved effort that is no longer supported and lets the user choose a valid level", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({agent:"codex",models:[{id:"thinking",name:"Thinking",efforts:[{id:"low",name:"Low"}]}]})));
  render(<Harness initial="thinking" initialEffort="high" />);
  await screen.findByText("Choose an effort supported by this model.");
  await waitFor(() => expect((screen.getByRole("button", {name:"Convert"}) as HTMLButtonElement).disabled).toBe(true));
  await userEvent.selectOptions(screen.getByRole("combobox", {name:"Effort"}), "low");
  expect(screen.queryByRole("alert")).toBeNull();
  expect((screen.getByRole("button", {name:"Convert"}) as HTMLButtonElement).disabled).toBe(false);
});

it("disables effort along with model selection while a conversion is running", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({agent:"claude-code",models:[{id:"thinking",name:"Thinking",efforts:[{id:"high",name:"High"}]}]})));
  const props = {agent:"claude-code",value:"thinking",effort:"high",onChange:vi.fn(),onEffortChange:vi.fn(),onBlockedChange:vi.fn()};
  const view = render(<ModelSelector {...props} />);
  await screen.findByRole("combobox", {name:"Effort"});
  await userEvent.tab(); expect(document.activeElement).toBe(screen.getByRole("combobox", {name:"Model"}));
  await userEvent.tab(); expect(document.activeElement).toBe(screen.getByRole("combobox", {name:"Effort"}));
  view.rerender(<ModelSelector {...props} disabled />);
  expect((screen.getByRole("combobox", {name:"Model"}) as HTMLSelectElement).disabled).toBe(true);
  expect((screen.getByRole("combobox", {name:"Effort"}) as HTMLSelectElement).disabled).toBe(true);
});

it("uses the advertised model default when Medium is unsupported", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({agent:"codex",models:[{id:"restricted",name:"Restricted",defaultEffort:"high",efforts:[{id:"low",name:"Low"},{id:"high",name:"High"}]}]})));
  render(<Harness initial="restricted" />);
  const select=await screen.findByRole("combobox",{name:"Effort"}) as HTMLSelectElement;
  await waitFor(()=>expect(select.value).toBe("high"));
  expect(screen.queryByRole("option",{name:"Medium"})).toBeNull();
  await waitFor(()=>expect((screen.getByRole("button",{name:"Convert"}) as HTMLButtonElement).disabled).toBe(false));
});

it("requires a supported choice when neither Medium nor an advertised default is available", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({agent:"claude-code",models:[{id:"restricted",name:"Restricted",efforts:[{id:"low",name:"Low"},{id:"high",name:"High"}]}]})));
  render(<Harness agent="claude-code" initial="restricted" />);
  const select=await screen.findByRole("combobox",{name:"Effort"}) as HTMLSelectElement;
  expect(select.value).toBe("");
  expect(screen.queryByRole("option",{name:"Agent setting"})).toBeNull();
  await waitFor(()=>expect((screen.getByRole("button",{name:"Convert"}) as HTMLButtonElement).disabled).toBe(true));
  await userEvent.selectOptions(select,"low");
  expect((screen.getByRole("button",{name:"Convert"}) as HTMLButtonElement).disabled).toBe(false);
});

it("lets an unavailable saved effort be cleared for a model without effort controls", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({agent:"codex",models:[{id:"basic",name:"Basic"}]})));
  render(<Harness initial="basic" initialEffort="high" />);
  await screen.findByText("Choose an effort supported by this model.");
  await userEvent.selectOptions(screen.getByRole("combobox",{name:"Effort"}), "");
  expect(screen.queryByRole("combobox",{name:"Effort"})).toBeNull();
  await waitFor(()=>expect((screen.getByRole("button",{name:"Convert"}) as HTMLButtonElement).disabled).toBe(false));
});

it("waits for the parent to receive Medium before allowing conversion", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({agent:"codex",models:[{id:"thinking",name:"Thinking",efforts:[{id:"medium",name:"Medium"}]}]})));
  const props={agent:"codex",value:"thinking",effort:"",onChange:vi.fn(),onEffortChange:vi.fn(),onBlockedChange:vi.fn()};
  const view=render(<ModelSelector {...props}/>);
  await waitFor(()=>expect(props.onEffortChange).toHaveBeenCalledWith("medium"));
  expect(props.onBlockedChange).toHaveBeenLastCalledWith(true);
  view.rerender(<ModelSelector {...props} effort="medium"/>);
  await waitFor(()=>expect(props.onBlockedChange).toHaveBeenLastCalledWith(false));
});
