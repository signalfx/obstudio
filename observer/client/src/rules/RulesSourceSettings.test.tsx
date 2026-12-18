// @vitest-environment jsdom
import React from "react";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { RulesSourceSettings } from "./RulesSourceSettings";
import { RulesRequestError, type RepositoryConnection, type RulesDocument } from "./api";

for (const method of ["showModal", "close"] as const) {
  if (!HTMLDialogElement.prototype[method]) Object.defineProperty(HTMLDialogElement.prototype, method, { configurable: true, value(this: HTMLDialogElement) { this.open = method === "showModal"; } });
}

const connection: RepositoryConnection = { id: "a".repeat(32), name: "Organization GitLab", provider: "gitlab", serverUrl: "https://gitlab.example.test", credentialType: "private-token" };
const local: RulesDocument = { yaml: "rules", hash: "saved", exists: true, diagnostics: [], sourceConfig: { mode: "local" } };
const url = "https://gitlab.example.test/org/policy/-/blob/main/rules.yaml";
const remote: RulesDocument = { ...local, sourceConfig: { mode: "remote", connection: connection.id, url } };
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null, "", "/"); });

it.each(["github", "gitlab"] as const)("shows %s connection below Provider before a URL and clears the form before reconnecting", async provider=>{
  const entry={...connection,provider,credentialType:provider==="github"?"bearer":"private-token"};
  const link=provider==="github"?"https://gitlab.example.test/org/policy/blob/main/rules.yaml":url;
  const calls:Record<string,unknown>[]=[];let rejected=true,connected=true;
  vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
    if(path.includes("/status?"))return json({...entry,status:connected?"connected":"disconnected"});
    if(path.endsWith("/disconnect")){connected=false;return json({...entry,status:"disconnected"});}
    if(path.endsWith("/discover"))return json({available:false});
    if(path.endsWith("/save")){calls.push(JSON.parse(String(init?.body)));if(rejected)return json({error:"Token rejected"},422);connected=true;return json(entry);}
    return json({connections:[entry]});
  }));
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Reconnect required",422,"needs_credential")).mockResolvedValue(undefined),user=userEvent.setup();
  render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect}/>);
  await user.click(screen.getByRole("button",{name:"Change source"}));await user.click(screen.getByRole("radio",{name:"Remote"}));
  const providerControl=screen.getByRole("combobox",{name:"Provider"});await user.selectOptions(providerControl,provider);
  const disconnect=await screen.findByRole("button",{name:"Disconnect"});
  const providerRow=providerControl.closest(".rules-provider-row")!;
  const account=disconnect.closest(".rules-provider-connections")!;
  expect(providerRow.contains(disconnect)).toBe(false);
  expect(providerRow.nextElementSibling).toBe(account);
  const field=screen.getByRole("textbox",{name:"File URL"}) as HTMLInputElement;expect(field.value).toBe("");
  expect(screen.queryByRole("button",{name:"Switch account"})).toBeNull();expect(onSelect).not.toHaveBeenCalled();
  await user.type(field,link);await user.click(disconnect);
  await waitFor(()=>expect(field.value).toBe(""));await waitFor(()=>expect(document.activeElement).toBe(field));
  expect(screen.queryByRole("button",{name:"Disconnect"})).toBeNull();expect(onSelect).not.toHaveBeenCalled();
  await user.type(field,link);await user.click(screen.getByRole("button",{name:"Load rules"}));
  const dialog=await screen.findByRole("dialog",{name:provider==="github"?"Connect to GitHub":"Connect to GitLab"});
  await user.type(within(dialog).getByLabelText("Personal access token"),"replacement-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  expect((await within(dialog).findByRole("alert")).textContent).toBe("Token rejected");expect(onSelect).toHaveBeenCalledTimes(1);
  rejected=false;await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  await waitFor(()=>expect(onSelect).toHaveBeenCalledWith({mode:"remote",url:link,connection:entry.id}));
  expect(calls.every(body=>body.id===entry.id&&body.token==="replacement-token")).toBe(true);
});

it("disconnects OAuth, clears the link and lets a new sign-in be canceled without applying a source",async()=>{
  const entry={...connection,credentialType:"oauth"};
  let canceled=false,connected=true;
  const fetch=vi.fn(async(path:string,init?:RequestInit)=>{
    if(path.includes("/status?"))return json({...entry,status:connected?"connected":"disconnected"});
    if(path.endsWith("/disconnect")){connected=false;return json({...entry,status:"disconnected"});}
    if(path.endsWith("/discover"))return json({available:true,dcr:true});
    if(path.endsWith("/start")){expect(JSON.parse(String(init?.body)).connection).toBe(entry.id);return json({id:"pending",status:"pending",authorizationUrl:"https://gitlab.example.test/oauth/authorize"});}
    if(path.endsWith("/cancel")){canceled=true;return json({status:"canceled"});}
    if(path.endsWith("/poll"))return json({status:"pending"});
    return json({connections:[entry]});
  });vi.stubGlobal("fetch",fetch);
  const user=userEvent.setup(),onSelect=vi.fn().mockRejectedValue(new RulesRequestError("Reconnect required",422,"needs_credential"));render(<RulesSourceSettings document={remote} busy={false} onSelect={onSelect}/>);
  await user.click(await screen.findByRole("button",{name:"Disconnect"}));
  const field=await screen.findByRole("textbox",{name:"File URL"});expect((field as HTMLInputElement).value).toBe("");
  await user.type(field,url);await user.click(screen.getByRole("button",{name:"Load rules"}));
  const dialog=await screen.findByRole("dialog",{name:"Connect to GitLab"});
  await user.click(await within(dialog).findByRole("button",{name:"Sign in with GitLab"}));
  await within(dialog).findByRole("link",{name:"Open browser"});await user.keyboard("{Escape}");
  await waitFor(()=>expect(canceled).toBe(true));await waitFor(()=>expect(screen.queryByRole("dialog")).toBeNull());
  expect(onSelect).toHaveBeenCalledTimes(1);expect(fetch.mock.calls.filter(([path])=>path.endsWith("/disconnect"))).toHaveLength(1);
});

it("shows Confluence connections below Provider without a page URL and clears only the disconnected account",async()=>{
  const first={id:"doc-a",name:"Confluence primary",provider:"confluence-cloud",serverUrl:"https://first.atlassian.net/wiki",credentialType:"api-token"};
  const second={...first,id:"doc-b",name:"Confluence secondary",serverUrl:"https://second.atlassian.net/wiki"};
  let disconnected="";
  vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
    if(path.includes("/status?")){const item=path.includes(first.id)?first:second;return json({...item,status:disconnected===item.id?"disconnected":"connected"});}
    if(path.endsWith("/disconnect")){disconnected=JSON.parse(String(init?.body)).id;return json({...first,status:"disconnected"});}
    if(path.endsWith("/models"))return json({agent:"codex",models:[{id:"test",name:"Test"}]});
    return json({connections:path.endsWith("/documents/connections")?[first,second]:[],cloudConfigured:false});
  }));
  const user=userEvent.setup(),onSelect=vi.fn();render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect}/>);
  await user.click(screen.getByRole("button",{name:"Change source"}));await user.click(screen.getByRole("radio",{name:"Remote"}));
  const provider=screen.getByRole("combobox",{name:"Provider"});await user.selectOptions(provider,"confluence");
  const primary=await screen.findByRole("group",{name:"Saved connection Confluence primary"});
  expect(provider.closest(".rules-provider-row")?.nextElementSibling?.contains(primary)).toBe(true);
  const page=screen.getByRole("textbox",{name:"Page URL"}) as HTMLInputElement;expect(page.value).toBe("");
  await user.type(page,"https://first.atlassian.net/wiki/pages/123");
  await user.click(within(primary).getByRole("button",{name:"Disconnect"}));
  await waitFor(()=>expect(page.value).toBe(""));await waitFor(()=>expect(document.activeElement).toBe(page));
  expect(disconnected).toBe(first.id);expect(screen.queryByRole("group",{name:"Saved connection Confluence primary"})).toBeNull();
  expect(within(screen.getByRole("group",{name:"Saved connection Confluence secondary"})).getByRole("button",{name:"Disconnect"})).toBeTruthy();
  expect(onSelect).not.toHaveBeenCalled();expect(screen.queryByRole("button",{name:"Switch account"})).toBeNull();
});

it("disconnects all copies of the configured Confluence account from the collapsed view and preserves other accounts",async()=>{
  const first={id:"doc-a",name:"Confluence",provider:"confluence-cloud",serverUrl:"https://first.atlassian.net/wiki",credentialType:"api-token",account:"developer@example.test"};
  const duplicate={...first,id:"doc-b"},other={...first,id:"doc-c",account:"other@example.test"};
  const entries=[first,duplicate,other],removed:string[]=[];
  vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
    if(path.includes("/status?")){
      const item=entries.find(item=>new URL(path,"http://localhost").searchParams.get("id")===item.id)!;
      return json({...item,status:removed.includes(item.id)?"disconnected":"connected"});
    }
    if(path.endsWith("/disconnect")){const id=JSON.parse(String(init?.body)).id;removed.push(id);return json({...entries.find(item=>item.id===id),status:"disconnected"});}
    if(path.endsWith("/models"))return json({agent:"codex",models:[{id:"test",name:"Test"}]});
    return json({connections:path.endsWith("/documents/connections")?entries:[],cloudConfigured:false});
  }));
  const onSelect=vi.fn();const sourceConfig={mode:"remote" as const,provider:"confluence" as const,connection:duplicate.id,url:first.serverUrl+"/pages/123"};
  render(<RulesSourceSettings document={{...local,sourceConfig}} busy={false} onSelect={onSelect}/>);
  const disconnect=await screen.findByRole("button",{name:"Disconnect"});
  expect(screen.getAllByRole("button",{name:"Disconnect"})).toHaveLength(1);
  await userEvent.click(disconnect);
  const field=await screen.findByRole("textbox",{name:"Page URL"});
  await waitFor(()=>expect(document.activeElement).toBe(field));expect((field as HTMLInputElement).value).toBe("");
  expect(removed).toEqual([first.id,duplicate.id]);expect(onSelect).not.toHaveBeenCalled();
  expect(sourceConfig.connection).toBe(duplicate.id);
  await waitFor(()=>expect(screen.getAllByRole("button",{name:"Disconnect"})).toHaveLength(1));
  expect(screen.getByText(/other@example.test/)).toBeTruthy();
});

it("retries a failed collapsed Confluence connection list before offering Disconnect",async()=>{
  const item={id:"doc-a",name:"Confluence",provider:"confluence-cloud",serverUrl:"https://first.atlassian.net/wiki",credentialType:"api-token"};
  let failed=true;
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>path.endsWith("/documents/connections")?failed?json({error:"Connection list unavailable"},503):json({connections:[item]}):json({...item,status:"connected"})));
  render(<RulesSourceSettings document={{...local,sourceConfig:{mode:"remote",provider:"confluence",connection:item.id,url:item.serverUrl+"/pages/123"}}} busy={false} onSelect={vi.fn()}/>);
  expect((await screen.findByRole("alert")).textContent).toBe("Connection list unavailable");expect(screen.queryByRole("button",{name:"Disconnect"})).toBeNull();
  failed=false;await userEvent.click(screen.getByRole("button",{name:"Retry connections"}));
  await screen.findByRole("button",{name:"Disconnect"});expect(screen.queryByRole("alert")).toBeNull();
});

it("shows loading feedback while retrying repository connections and skips other providers' statuses",async()=>{
  let finish!: (response:Response)=>void;let attempts=0;
  const other={...connection,id:"other",provider:"github"};
  const fetch=vi.fn(async(path:string)=>{
    if(path.endsWith("/connections")){
      if(++attempts===1)return json({error:"Connection list unavailable"},503);
      return await new Promise<Response>(resolve=>{finish=resolve;});
    }
    return json({...connection,status:"connected"});
  });vi.stubGlobal("fetch",fetch);
  render(<RulesSourceSettings document={remote} busy={false} onSelect={vi.fn()}/>);
  await screen.findByRole("alert");await userEvent.click(screen.getByRole("button",{name:"Retry connections"}));
  expect(screen.queryByRole("alert")).toBeNull();expect(screen.getByRole("status").textContent).toBe("Checking saved connection…");
  await act(async()=>finish(json({connections:[connection,other]})));
  await screen.findByRole("button",{name:"Disconnect"});
  expect(fetch.mock.calls.filter(([path])=>path.includes("/status?")).map(([path])=>path)).toEqual([expect.stringContaining(connection.id)]);
});
async function editRemote() {
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  await user.type(screen.getByRole("textbox", { name: "File URL" }), url);
  return user;
}
const setup = { status: "needs_credential", studioId: "studio-a", studioFolder: "/organization/studio", uiPath: "/?tab=rules" };
function mockServer(oauth = false, entries: RepositoryConnection[] = []) {
  const fetch = vi.fn(async (path: string, _init?: RequestInit) => {
    if (path.includes("/connections/status?")) return json({ ...entries.find(item=>path.includes(item.id)), status:"connected" });
    if (path.endsWith("/discover")) return json({ available: oauth, dcr: oauth, cimd: false });
    if (path.endsWith("/save")) return json(connection);
    return json({ connections: entries });
  });
  vi.stubGlobal("fetch", fetch); return fetch;
}
async function challenge(onSelect: React.ComponentProps<typeof RulesSourceSettings>["onSelect"], oauth = false, entries: RepositoryConnection[] = []) {
  const fetch = mockServer(oauth, entries);
  render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect} />);
  const user = await editRemote();
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  const dialog = await screen.findByRole("dialog", { name: "Connect to GitLab" });
  if (oauth) await within(dialog).findByRole("button", { name: "Sign in with GitLab" });
  else await within(dialog).findByLabelText("Personal access token");
  return { user, dialog, fetch };
}
it("keeps setup out of the editor until Change source is chosen", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({ connections: [] })));
  render(<RulesSourceSettings document={local} busy={false} onSelect={vi.fn()} />);
  expect(screen.queryByRole("form")).toBeNull();
  expect(screen.queryByRole("textbox", { name: "File URL" })).toBeNull();
  expect(screen.getByRole("button", { name: "Change source" }).getAttribute("aria-expanded")).toBe("false");
  expect(screen.getByText("Local file · rules.yaml")).toBeTruthy();
});


it("names Studio's local rules file and selects it without opening another uploader", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({ connections: [connection] })));
  const onSelect = vi.fn();
  render(<RulesSourceSettings document={remote} busy={false} onSelect={onSelect} />);
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("radio", { name: "Local file" }));
  const submit = screen.getByRole("button", { name: "Use local rules" });
  expect(screen.queryByRole("textbox", { name: "File URL" })).toBeNull();
  expect(onSelect).not.toHaveBeenCalled();
  submit.focus();
  await user.keyboard("{Enter}");
  await waitFor(() => expect(onSelect).toHaveBeenCalledWith({ mode: "local" }));
  expect(screen.queryByRole("form")).toBeNull();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Change source" }));
});


it.each([true, false])("keeps Studio's folder out of local source details (rules loaded: %s)", exists => {
  render(<RulesSourceSettings document={{ ...local, exists, setup }} busy={false} onSelect={vi.fn()} />);
  expect(screen.queryByText("Details")).toBeNull();
  expect(screen.queryByText(setup.studioFolder)).toBeNull();
  expect(screen.getByRole("button", { name: "Change source" })).toBeTruthy();
});

it("keeps local rule provenance available without the Studio folder", async () => {
  render(<RulesSourceSettings document={{ ...local, setup, rulesSource: { mode: "local", path: "rules.yaml", fetchedAt: "2026-12-02T12:00:00Z", rulesCommit: "abc123" } }} busy={false} onSelect={vi.fn()} />);
  const details = screen.getByText("Details");
  await userEvent.click(details);
  expect(details.closest("details")?.open).toBe(true);
  expect(screen.getByText("Last loaded")).toBeTruthy();
  expect(screen.getByText("abc123")).toBeTruthy();
  expect(screen.queryByText(setup.studioFolder)).toBeNull();
});

it("opens first-time source setup and cancels without saving", async () => {
  window.history.replaceState(null,"","/?tab=rules&setup=source&studio=studio-a");
  const onSelect=vi.fn();render(<RulesSourceSettings document={{...local,setup:{...setup,status:"not_configured"}}} busy={false} onSelect={onSelect}/>);
  await screen.findByRole("form",{name:"Change rules source"});
  await waitFor(()=>expect(document.activeElement).toBe(screen.getByRole("radio",{name:"Local file"})));
  await userEvent.click(screen.getByRole("button",{name:"Cancel"}));
  expect(onSelect).not.toHaveBeenCalled(); expect(window.location.search).toBe("?tab=rules");
});

it("refuses automatic setup when a link identifies another Studio", async () => {
  window.history.replaceState(null,"","/?tab=rules&setup=source&studio=another-studio");
  render(<RulesSourceSettings document={{...local,setup}} busy={false} onSelect={vi.fn()}/>);
  expect((await screen.findByRole("alert")).textContent).toContain("another Studio");
  expect(screen.queryByRole("form")).toBeNull();
  expect(screen.queryByText("Details")).toBeNull();
  expect(screen.queryByText(setup.studioFolder)).toBeNull();
});

it("offers interactive connection setup when an environment token is unavailable", async () => {
  window.history.replaceState(null,"","/?tab=rules&setup=connection&studio=studio-a");
  vi.stubGlobal("fetch",vi.fn(async (path:string)=>json(path.includes("/connections/status?")?{...connection,tokenEnv:"RULES_TOKEN",status:"connected"}:{connections:[{...connection,tokenEnv:"RULES_TOKEN"}]})));
  render(<RulesSourceSettings document={{...remote,setup:{...setup,credentialEnvironment:"RULES_TOKEN"}}} busy={false} onSelect={vi.fn()}/>);
  const dialog=await screen.findByRole("dialog");
  expect(await within(dialog).findByLabelText("Personal access token")).toBeTruthy();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.queryByText(/Set RULES_TOKEN/)).toBeNull();
});

it("loads an existing environment connection without changing its credential storage", async () => {
  const existing = { ...connection, tokenEnv: "RULES_PAT" };
  const fetch = vi.fn(async (path:string) => json(path.includes("/connections/status?")?{...existing,status:"connected"}:{ connections: [existing] })); vi.stubGlobal("fetch", fetch);
  const onSelect = vi.fn();
  render(<RulesSourceSettings document={remote} busy={false} onSelect={onSelect} />);
  const user = userEvent.setup(); await user.click(screen.getByRole("button", { name: "Change source" }));
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await waitFor(() => expect(onSelect).toHaveBeenCalledWith(remote.sourceConfig));
  expect(fetch.mock.calls.filter(([path])=>path.endsWith("/connections"))).toHaveLength(1);
  expect(fetch.mock.calls.every(([path])=>path.endsWith("/connections")||path.includes("/connections/status?"))).toBe(true);
  expect(screen.queryByRole("form")).toBeNull();
});


it("offers providers only after Remote is selected", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => json({ connections: [], cloudConfigured: true })));
  const onSelect = vi.fn();
  render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect} />);
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" }));
  expect(screen.queryByRole("combobox", { name: "Provider" })).toBeNull();
  await user.click(screen.getByRole("radio", { name: "Remote" }));
  const provider = screen.getByRole("combobox", { name: "Provider" });
  expect(Array.from((provider as HTMLSelectElement).options).map(option => option.textContent)).toEqual(["GitHub", "GitLab", "Confluence", "URL"]);
  await user.selectOptions(provider, "confluence");
  await screen.findByRole("form", { name: "Confluence rules source" });
  expect(screen.getByRole("textbox", { name: "Page URL" })).toBeTruthy();
  expect(screen.queryByRole("textbox", { name: "File URL" })).toBeNull();
  expect(screen.queryByRole("option", { name: "Try without signing in" })).toBeNull();
  expect(document.querySelectorAll("form form")).toHaveLength(0);
  await user.selectOptions(provider, "gitlab");
  expect(screen.queryByRole("form", { name: "Confluence rules source" })).toBeNull();
  expect(screen.getByRole("textbox", { name: "File URL" })).toBeTruthy();
  await user.click(screen.getByRole("radio", { name: "Local file" }));
  expect(screen.queryByRole("combobox", { name: "Provider" })).toBeNull();
  expect(screen.queryByRole("textbox", { name: "File URL" })).toBeNull();
  expect(onSelect).not.toHaveBeenCalled();
});


it("keeps GitHub usable after Confluence connections fail to load", async () => {
  vi.stubGlobal("fetch", vi.fn(async (path: string) => path.includes("/documents/") ? json({ error: "Confluence unavailable" }, 503) : json({ connections: [] })));
  const onSelect = vi.fn();
  render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect} />);
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Change source" })); await user.click(screen.getByRole("radio", { name: "Remote" }));
  const provider = screen.getByRole("combobox", { name: "Provider" }); await user.selectOptions(provider, "confluence");
  expect((await screen.findByRole("alert")).textContent).toBe("Confluence unavailable");
  await user.selectOptions(provider, "github");
  expect(screen.queryByRole("alert")).toBeNull();
  await user.type(screen.getByRole("textbox", { name: "File URL" }), "https://github.com/org/policy/blob/main/rules.yaml");
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  await waitFor(() => expect(onSelect).toHaveBeenCalledWith({ mode: "remote", url: "https://github.com/org/policy/blob/main/rules.yaml" }));
});


it("loads a plain URL with no repository connection controls", async () => {
 vi.stubGlobal("fetch",vi.fn(async()=>json({connections:[]})));
 const onSelect=vi.fn();render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect}/>);
 const user=await editRemote();
 await user.selectOptions(screen.getByRole("combobox",{name:"Provider"}),"url");
 expect(screen.queryByRole("combobox",{name:"Connection"})).toBeNull();
 const input=screen.getByRole("textbox",{name:"File URL"});await user.clear(input);await user.type(input,"https://policy.example.test/rules.yaml");
 await user.click(screen.getByRole("button",{name:"Load rules"}));
 await waitFor(()=>expect(onSelect).toHaveBeenCalledWith({mode:"remote",provider:"url",url:"https://policy.example.test/rules.yaml"}));
});


it.each(["codex", "claude-code"])("converts a remote document with the selected %s model, cancellation, and retry", async agent => {
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/models")) {
      const input = JSON.parse(String(init?.body));
      return json({ agent: input.agent, models: [{ id: `${input.agent}-model`, name: `${input.agent} model`, efforts: [{id:"low",name:"Low"},{id:"medium",name:"Medium"},{id:"high",name:"High"}] }] });
    }
    return json({ connections: [] });
  }));
  let finish!: () => void;
  let cancel = true;
  let signal!: AbortSignal;
  const onSelect = vi.fn(async (_config, current?: AbortSignal, report?: (value: {phase: string; completed: number; total: number}) => void) => {
    if (!current) throw new RulesRequestError("Choose a conversion agent", 422, "needs_conversion");
    signal = current;
    report?.({ phase: "converting", completed: 1, total: 3 });
    await new Promise<void>((resolve, reject) => {
      finish = resolve;
      if (cancel) current.addEventListener("abort", () => reject(new DOMException("Canceled", "AbortError")), { once: true });
    });
  });
  const loading = vi.fn();
  render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect} onLoadingChange={loading} />);
  const user = await editRemote();
  expect(screen.queryByRole("combobox", { name: "Coding agent" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Load rules" }));
  expect(document.activeElement).toBe(await screen.findByRole("combobox", { name: "Coding agent" }));
  await user.selectOptions(screen.getByRole("combobox", { name: "Coding agent" }), agent);
  await screen.findByRole("option", { name: `${agent} model` });
  const submit = screen.getByRole("button", { name: "Convert and load" });
  expect(submit.getAttribute("aria-disabled")).toBe("true");
  await user.click(submit);
  expect(onSelect).toHaveBeenCalledTimes(1);
  await user.selectOptions(screen.getByRole("combobox", { name: "Model" }), `${agent}-model`);
  await user.selectOptions(screen.getByRole("combobox", { name: "Effort" }), "high");
  await user.click(submit);
  expect(onSelect).toHaveBeenLastCalledWith({ mode: "remote", url, agent, model: `${agent}-model`, effort: "high" }, expect.any(AbortSignal), expect.any(Function));
  expect(screen.getByRole("progressbar").getAttribute("value")).toBe("1");
  expect(screen.getByRole("button", { name: "Cancel conversion" }).hasAttribute("disabled")).toBe(false);
  await user.click(screen.getByRole("button", { name: "Cancel conversion" }));
  await screen.findByText("Conversion cancelled.");
  expect(signal.aborted).toBe(true);
  expect(screen.getByRole("button", { name: "Convert and load" })).toBe(document.activeElement);
  expect(loading).toHaveBeenLastCalledWith(false);
  cancel = false;
  await user.click(screen.getByRole("button", { name: "Convert and load" }));
  await act(async () => finish());
  expect(await screen.findByRole("button", { name: "Change source" })).toBe(document.activeElement);
});


it("shows only URL and Load before any access is needed, with no remote discovery on paste", async () => {
  const fetch=mockServer(true); const onSelect=vi.fn();
  render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect}/>);
  const user=await editRemote();
  expect(screen.queryByRole("combobox",{name:/Connection/})).toBeNull();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(fetch.mock.calls.every(([path])=>path.endsWith("/connections"))).toBe(true);
  await user.click(screen.getByRole("button",{name:"Load rules"}));
  await waitFor(()=>expect(onSelect).toHaveBeenCalledWith({mode:"remote",url}));
  expect(screen.queryByRole("dialog")).toBeNull();
});
it.each(["needs_connection","access_denied","not_found_or_denied"])("opens a connection dialog for %s and connects without another Load click", async code => {
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("File not found, or it is private.",422,code)).mockResolvedValueOnce(undefined);
  const {user,dialog,fetch}=await challenge(onSelect,true);
  expect(document.activeElement).toBe(within(dialog).getByRole("heading",{name:"Connect to GitLab"}));
  if (code === "needs_connection") expect(within(dialog).queryByRole("alert")).toBeNull();
  else expect(within(dialog).getByRole("alert").textContent).toContain("or it is private");
  expect(fetch.mock.calls.some(([path])=>path.endsWith("/start"))).toBe(false);
  await user.click(within(dialog).getByRole("button",{name:"Use access token"}));
  const token=within(dialog).getByLabelText("Personal access token"); expect(document.activeElement).toBe(token);
  await user.type(token,"test-only-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  await waitFor(()=>expect(onSelect).toHaveBeenLastCalledWith({mode:"remote",url,connection:connection.id}));
  expect(onSelect).toHaveBeenCalledTimes(2);
  expect(await screen.findByRole("button",{name:"Change source"})).toBe(document.activeElement);
  expect(screen.queryByRole("dialog")).toBeNull();
});
it("opens token entry directly when browser sign-in is unavailable", async () => {
  const onSelect=vi.fn().mockRejectedValue(new RulesRequestError("This file needs sign-in.",422,"needs_connection"));
  const {dialog}=await challenge(onSelect);
  expect(within(dialog).getByLabelText("Personal access token")).toBeTruthy();
  expect(within(dialog).queryByRole("button",{name:/Sign in/})).toBeNull();
  expect(within(dialog).queryByRole("combobox")).toBeNull();
});
it("closes on Escape, preserves the URL and clears secrets before another attempt", async () => {
  const onSelect=vi.fn().mockRejectedValue(new RulesRequestError("Sign in",422,"needs_connection"));
  const {user,dialog,fetch}=await challenge(onSelect);
  await user.type(within(dialog).getByLabelText("Personal access token"),"temporary-secret");
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(document.activeElement).toBe(screen.getByRole("button",{name:"Load rules"}));
  expect((screen.getByRole("textbox",{name:"File URL"}) as HTMLInputElement).value).toBe(url);
  expect(fetch.mock.calls.some(([path])=>path.endsWith("/save"))).toBe(false);
  await user.click(screen.getByRole("button",{name:"Load rules"}));
  expect((await screen.findByLabelText("Personal access token") as HTMLInputElement).value).toBe("");
});
it("retries a denied token in the same dialog without losing the value", async () => {
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Sign in",422,"needs_connection"));
  const {user,dialog,fetch}=await challenge(onSelect);
  fetch.mockImplementation(async(path:string)=>path.endsWith("/save")?json({error:"Token rejected (HTTP 401)"},422):json({connections:[]}));
  const token=within(dialog).getByLabelText("Personal access token"); await user.type(token,"bad-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  await within(dialog).findByText("Token rejected (HTTP 401)"); expect((token as HTMLInputElement).value).toBe("bad-token");
  await user.clear(token);await user.type(token,"corrected-token");
  fetch.mockImplementation(async()=>json(connection));
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  await waitFor(()=>expect(onSelect).toHaveBeenLastCalledWith({mode:"remote",url,connection:connection.id}));
});
it("cancels an in-flight token check without retrying the source", async () => {
  const onSelect=vi.fn().mockRejectedValue(new RulesRequestError("Sign in",422,"needs_connection"));
  const {user,dialog,fetch}=await challenge(onSelect);
  let signal!:AbortSignal;
  fetch.mockImplementation((_path:string,init?:RequestInit)=>new Promise<Response>((_,reject)=>{ signal=init!.signal!; signal.addEventListener("abort",()=>reject(new DOMException("Canceled","AbortError"))); }));
  await user.type(within(dialog).getByLabelText("Personal access token"),"test-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  await user.keyboard("{Escape}");
  await waitFor(()=>expect(screen.queryByRole("dialog")).toBeNull());
  expect(signal.aborted).toBe(true);expect(onSelect).toHaveBeenCalledTimes(1);
});
it("uses a unique matching saved connection without showing access choices", async () => {
  mockServer(false,[connection,{...connection,id:"b".repeat(32),serverUrl:"https://elsewhere.example.test",name:"Other server"}]);
  const onSelect=vi.fn();render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect}/>);
  const user=await editRemote();await user.click(screen.getByRole("button",{name:"Load rules"}));
  await waitFor(()=>expect(onSelect).toHaveBeenCalledWith({mode:"remote",url,connection:connection.id}));
  expect(screen.queryByRole("dialog")).toBeNull();
});
it("offers only matching saved connections inside the dialog", async () => {
  const other={...connection,id:"b".repeat(32),serverUrl:"https://other.example.test",name:"Other server"};
  const second={...connection,id:"c".repeat(32),name:"Second connection"};
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Sign in",422,"needs_connection"));
  const {user,dialog}=await challenge(onSelect,false,[connection,second,other]);
  const selector=within(dialog).getByRole("combobox",{name:"Saved connection"});
  expect(within(selector).queryByRole("option",{name:other.name})).toBeNull();
  await user.selectOptions(selector,second.id);await user.click(within(dialog).getByRole("button",{name:"Use connection"}));
  await waitFor(()=>expect(onSelect).toHaveBeenLastCalledWith({mode:"remote",url,connection:second.id}));
});
it("repairs a rejected saved token instead of creating a duplicate", async () => {
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Credential rejected",422,"access_denied"));
  const {user,dialog,fetch}=await challenge(onSelect,false,[connection]);
  await user.type(within(dialog).getByLabelText("Personal access token"),"replacement-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  const save=fetch.mock.calls.find(([path])=>path.endsWith("/save")) as unknown as [string,RequestInit];
  expect(JSON.parse(String(save[1].body))).toMatchObject({id:connection.id,token:"replacement-token"});
});
it("waits through OAuth, supports cancellation and then a token alternative", async () => {
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Sign in",422,"needs_connection"));
  const {user,dialog,fetch}=await challenge(onSelect,true);
  fetch.mockImplementation(async(path:string)=>path.endsWith("/start")?json({id:"signin",status:"pending",authorizationUrl:"https://gitlab.example.test/oauth/authorize"}):path.endsWith("/cancel")?json({status:"canceled"}):json({status:"pending"}));
  await user.click(within(dialog).getByRole("button",{name:"Sign in with GitLab"}));
  await within(dialog).findByRole("link",{name:"Open browser"});
  await user.click(within(dialog).getByRole("button",{name:"Cancel sign-in"}));
  await within(dialog).findByText("Sign-in cancelled.");
  expect(onSelect).toHaveBeenCalledTimes(1);
  await user.click(within(dialog).getByRole("button",{name:"Use access token"}));
  expect(within(dialog).getByLabelText("Personal access token")).toBeTruthy();
});
it("resumes the load after OAuth succeeds without saving a separate PAT", async () => {
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Sign in",422,"needs_connection"));
  const {user,dialog,fetch}=await challenge(onSelect,true);
  const saved={...connection,credentialType:"oauth"};
  fetch.mockImplementation(async(path:string)=>path.endsWith("/start")?json({id:"signin",status:"pending",authorizationUrl:"https://gitlab.example.test/oauth/authorize"}):json({status:"complete",connection:saved}));
  await user.click(within(dialog).getByRole("button",{name:"Sign in with GitLab"}));
  await waitFor(()=>expect(onSelect).toHaveBeenLastCalledWith({mode:"remote",url,connection:connection.id}),{timeout:3000});
  expect(fetch.mock.calls.some(([path])=>path.endsWith("/save"))).toBe(false);
});
it("asks about unsaved edits once for the pending connection and load", async () => {
  mockServer();const beforeSelect=vi.fn().mockResolvedValue(true);
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Sign in",422,"needs_connection"));
  render(<RulesSourceSettings document={local} busy={false} beforeSelect={beforeSelect} onSelect={onSelect}/>);
  const user=await editRemote();await user.click(screen.getByRole("button",{name:"Load rules"}));
  const token=await screen.findByLabelText("Personal access token");await user.type(token,"test-token");
  await user.click(within(screen.getByRole("dialog")).getByRole("button",{name:"Connect and load"}));
  await waitFor(()=>expect(onSelect).toHaveBeenCalledTimes(2));expect(beforeSelect).toHaveBeenCalledTimes(1);
});
it("offers an enterprise installation prefix only after its file lookup fails", async () => {
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Sign in",422,"needs_connection"));
  const {user,dialog,fetch}=await challenge(onSelect);
  fetch.mockImplementation(async()=>json({error:"File not found (HTTP 404)"},422));
  await user.type(within(dialog).getByLabelText("Personal access token"),"test-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  const server=await within(dialog).findByRole("textbox",{name:"Server URL"});expect(document.activeElement).toBe(server);
  await user.clear(server);await user.type(server,"https://gitlab.example.test/platform");
  fetch.mockImplementation(async()=>json(connection));
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  expect(fetch.mock.calls.some(call=>String((call as unknown as [string,RequestInit])[1]?.body).includes('"serverUrl":"https://gitlab.example.test/platform"'))).toBe(true);
});
it.each(["rate_limited","sso_required","unavailable","invalid_rules"])("keeps %s failures inline without a connection dialog", async code => {
  mockServer(true);const onSelect=vi.fn().mockRejectedValue(new RulesRequestError("Try again later.",422,code));
  render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect}/>);
  const user=await editRemote();await user.click(screen.getByRole("button",{name:"Load rules"}));
  expect((await screen.findByRole("alert")).textContent).toBe("Try again later.");expect(screen.queryByRole("dialog")).toBeNull();
});

it("keeps public loading usable when the saved connection list is unavailable", async () => {
  vi.stubGlobal("fetch",vi.fn(async()=>json({error:"Connections unavailable"},500)));
  const onSelect=vi.fn();render(<RulesSourceSettings document={local} busy={false} onSelect={onSelect}/>);
  const user=await editRemote();await user.click(screen.getByRole("button",{name:"Load rules"}));
  await waitFor(()=>expect(onSelect).toHaveBeenCalledWith({mode:"remote",url}));
  expect(screen.queryByRole("dialog")).toBeNull();
});
it("reuses the just-saved connection if the automatic retry rejects it", async () => {
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("Sign in",422,"needs_connection")).mockRejectedValueOnce(new RulesRequestError("Access denied",422,"access_denied"));
  const {user,dialog,fetch}=await challenge(onSelect);
  await user.type(within(dialog).getByLabelText("Personal access token"),"first-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  const retry=await within(dialog).findByRole("button",{name:"Connect and load"});
  const token=within(dialog).getByLabelText("Personal access token");await user.type(token,"replacement-token");await user.click(retry);
  const saves=fetch.mock.calls.filter(([path])=>path.endsWith("/save"));
  expect(saves).toHaveLength(2);
  expect(JSON.parse(String(saves[1][1]?.body))).toMatchObject({id:connection.id,token:"replacement-token"});
});

it.each(["gitlab", "confluence"] as const)("preserves a command-configured %s effort when no model was saved", async provider => {
  vi.stubGlobal("fetch", vi.fn(async (path: string, init?: RequestInit) => {
    if (path.endsWith("/models")) return json({agent:JSON.parse(String(init?.body)).agent,models:[{id:"chosen",name:"Chosen",efforts:[{id:"high",name:"High"}]}]});
    const connection={id:"saved",name:"Confluence",provider:"confluence-cloud",serverUrl:"https://standards.atlassian.net/wiki",credentialType:"api-token"};
    if(path.includes("/connections/status?"))return json({...connection,status:"connected"});
    return json({connections:path.endsWith("/documents/connections")?[connection]:[],cloudConfigured:false});
  }));
  const onSelect = vi.fn();
  const url = provider === "confluence" ? "https://standards.atlassian.net/wiki/pages/123" : "https://gitlab.example.test/org/policy/-/blob/main/README.md";
  render(<RulesSourceSettings document={{...local,sourceConfig:{mode:"remote",provider,url,agent:"codex",effort:"high",...(provider==="confluence"?{connection:"saved"}:{})}}} busy={false} onSelect={onSelect} />);
  await userEvent.click(screen.getByRole("button",{name:"Change source"}));
  await screen.findByRole("option",{name:"Chosen"});
  const model=screen.getByRole("combobox",{name:"Model"});
  await waitFor(()=>expect((model as HTMLSelectElement).disabled).toBe(false));
  expect(screen.queryByRole("combobox",{name:"Effort"})).toBeNull();
  await userEvent.selectOptions(model,"chosen");
  expect((screen.getByRole("combobox",{name:"Effort"}) as HTMLSelectElement).value).toBe("high");
  await userEvent.click(screen.getByRole("button",{name:"Convert and load"}));
  await waitFor(()=>expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({agent:"codex",model:"chosen",effort:"high"}),expect.any(AbortSignal),expect.any(Function)));
});

it.each(["github", "gitlab"] as const)("replaces unavailable %s credentials with sign-in choices and supports token recovery", async provider => {
  const fetch=mockServer(true),onSelect=vi.fn(),user=userEvent.setup();
  const link=provider==="gitlab" ? url : "https://github.example.test/org/policy/blob/main/rules.yaml";
  const connectionSetup=provider==="gitlab" ? {...setup,status:"configured",lastFailure:{code:"needs_credential",message:"credential missing"}} : setup;
  render(<RulesSourceSettings document={{...local,sourceConfig:{mode:"remote",provider,url:link},sourceError:"rules credential is unavailable; reconnect or configure its environment variable",setup:connectionSetup}} busy={false} onSelect={onSelect}/>);
  const dialog=await screen.findByRole("dialog");
  const signIn=await within(dialog).findByRole("button",{name:provider==="gitlab"?"Sign in with GitLab":"Sign in with GitHub"});
  const tokenChoice=within(dialog).getByRole("button",{name:"Use access token"});
  expect(within(dialog).queryByRole("alert")).toBeNull();
  expect(screen.queryByText(/rules credential is unavailable/)).toBeNull();
  expect(within(dialog).queryByLabelText("Personal access token")).toBeNull();
  expect(fetch.mock.calls.some(([path])=>path.endsWith("/start")||path.endsWith("/save"))).toBe(false);
  expect(Array.from(dialog.querySelectorAll("button"))).toEqual([signIn,tokenChoice,within(dialog).getByRole("button",{name:"Cancel"})]);
  await user.tab(); expect(document.activeElement).toBe(signIn);
  await user.tab(); expect(document.activeElement).toBe(tokenChoice);
  await user.keyboard("{Enter}");
  const input=within(dialog).getByLabelText("Personal access token");
  await waitFor(()=>expect(document.activeElement).toBe(input));
  await user.type(input,"test-only-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
  await waitFor(()=>expect(onSelect).toHaveBeenCalledWith({mode:"remote",url:link,connection:connection.id}));
});

it("does not reopen missing-credential setup after Cancel or expose the internal message", async () => {
  mockServer(true);
  render(<RulesSourceSettings document={{...remote,sourceConfig:{...remote.sourceConfig!,provider:"gitlab"},sourceError:"rules credential is unavailable; reconnect or configure its environment variable",setup}} busy={false} onSelect={vi.fn()}/>);
  const dialog=await screen.findByRole("dialog");
  await within(dialog).findByRole("button",{name:"Sign in with GitLab"});
  await userEvent.keyboard("{Escape}");
  await waitFor(()=>expect(screen.queryByRole("dialog")).toBeNull());
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.getByRole("button",{name:"Load rules"})).toBe(document.activeElement);
});

it("offers fresh sign-in choices when a load reports a missing credential", async () => {
  const onSelect=vi.fn().mockRejectedValueOnce(new RulesRequestError("rules credential is unavailable; reconnect or configure its environment variable",422,"needs_credential"));
  const {dialog}=await challenge(onSelect,true);
  expect(within(dialog).queryByRole("alert")).toBeNull();
  expect(within(dialog).getByRole("button",{name:"Use access token"})).toBeTruthy();
});

it("keeps a real source failure visible instead of treating it as missing credentials", () => {
  mockServer();
  render(<RulesSourceSettings document={{...remote,sourceError:"Rules file contains invalid YAML",setup:{...setup,status:"invalid_rules",lastFailure:{code:"needs_credential",message:"earlier sign-in failure"}}}} busy={false} onSelect={vi.fn()}/>);
  expect(screen.getByRole("alert").textContent).toBe("Rules file contains invalid YAML");
  expect(screen.queryByRole("dialog")).toBeNull();
});

it("opens Confluence sign-in choices for missing credentials without exposing environment setup", async () => {
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>json(path.endsWith("/discover")?{available:true,cimd:true}:{connections:[],cloudConfigured:false})));
  render(<RulesSourceSettings document={{...local,sourceConfig:{mode:"remote",provider:"confluence",url:"https://standards.atlassian.net/wiki/pages/123"},sourceError:"rules credential is unavailable; reconnect or configure its environment variable",setup}} busy={false} onSelect={vi.fn()}/>);
  const dialog=await screen.findByRole("dialog",{name:"Connect to Confluence"});
  await within(dialog).findByRole("button",{name:"Sign in with Atlassian"});
  expect(within(dialog).getByRole("button",{name:"Use API token"})).toBeTruthy();
  expect(screen.queryByRole("alert")).toBeNull();
});
