// @vitest-environment happy-dom
import React from "react";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ConfluenceImport } from "./ConfluenceImport";
import { RulesRequestError } from "./api";

const source = { name: "Telemetry standards", content: "<p>Never log passwords.</p>", format: "html", issues: [], url: "https://docs.example.test/confluence/pages/123", version: 4 };
const connection = { id: "saved", name: "Confluence · docs.example.test", provider: "confluence-datacenter", serverUrl: "https://docs.example.test/confluence", credentialType: "" };
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("disconnects Confluence before pasting a new page and reconnects with a replacement API token",async()=>{
  const cloud={...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki",credentialType:"api-token"};
  const page={...source,url:"https://org.atlassian.net/wiki/pages/123"};
  let reject=true,connected=true;const bodies:Record<string,unknown>[]=[];
  vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
    if(path.includes("/status?"))return json({...cloud,status:connected?"connected":"disconnected",account:"first@example.com"});
    if(path.endsWith("/disconnect")){connected=false;return json({...cloud,status:"disconnected"});}
    if(path.endsWith("/connections"))return json({connections:[cloud],cloudConfigured:false});
    if(path.endsWith("/discover"))return json({available:false});
    if(path.endsWith("/load"))return json({error:"HTTP 401: credential unavailable"},422);
    if(path.endsWith("/connect")){bodies.push(JSON.parse(String(init?.body)));return reject?json({error:"Token rejected"},422):json({source:page,connection:cloud});}
    throw new Error(path);
  }));
  const loaded=vi.fn(),user=userEvent.setup();
  render(<ConfluenceImport onLoad={loaded} beforeLoad={()=>true} onClose={vi.fn()} onLoadingChange={vi.fn()}/>);
  await user.click(await screen.findByRole("button",{name:"Disconnect"}));
  const field=screen.getByRole("textbox",{name:"Page URL"}) as HTMLInputElement;expect(field.value).toBe("");
  await waitFor(()=>expect(document.activeElement).toBe(field));await user.type(field,page.url);
  await user.click(screen.getByRole("button",{name:"Load document"}));
  const dialog=await screen.findByRole("dialog",{name:"Connect to Confluence"});
  await user.type(await within(dialog).findByLabelText("Atlassian email"),"second@example.com");
  await user.type(within(dialog).getByLabelText("API token"),"new-token");
  await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));await within(dialog).findByText("Token rejected");expect(loaded).not.toHaveBeenCalled();
  reject=false;await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));await waitFor(()=>expect(loaded).toHaveBeenCalledWith(page));
  expect(bodies).toHaveLength(2);expect(bodies.every(body=>body.connection===cloud.id&&body.email==="second@example.com")).toBe(true);
});

it("opens a saved Confluence OAuth reconnect and allows cancel without changing source or credentials",async()=>{
  const cloud={...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki",credentialType:"oauth-mcp",status:"connected" as const};
  const calls:string[]=[];
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>{calls.push(path);if(path.endsWith("/discover"))return json({available:true,dcr:true});return json({connections:[cloud],cloudConfigured:false});}));
  const close=vi.fn(),loaded=vi.fn(),user=userEvent.setup();
  render(<ConfluenceImport reconnect={cloud} config={{mode:"remote",provider:"confluence",url:"https://org.atlassian.net/wiki/pages/123",connection:cloud.id}} onLoad={loaded} beforeLoad={()=>true} onClose={close} onLoadingChange={vi.fn()}/>);
  const dialog=await screen.findByRole("dialog",{name:"Connect to Confluence"});
  await within(dialog).findByRole("button",{name:"Sign in with Atlassian"});await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog")).toBeNull();expect(loaded).not.toHaveBeenCalled();expect(close).not.toHaveBeenCalled();
  expect(calls.some(path=>path.endsWith("/start")||path.endsWith("/disconnect"))).toBe(false);
});
function setup(handler: (action: string, body: Record<string, unknown>, signal?: AbortSignal | null) => Response | Promise<Response>, entries: unknown[] = [], configured = true) {
  const calls: { action: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal("fetch", vi.fn((path: string, init?: RequestInit) => {
    const action = path.split("/").at(-1)!;
    if (path.includes("/connections/status?")) return Promise.resolve(json({...(entries.find(item=>(item as {id:string}).id===new URL(path,"http://studio.test").searchParams.get("id")) as object),status:"connected"}));
    const body = init?.body ? JSON.parse(String(init.body)) : {};
    if (action === "models") return Promise.resolve(json({ agent: body.agent, models: [{ id: "test-model", name: "Test model" }] }));
    calls.push({ action, body });
    return Promise.resolve(action === "connections" ? json({ connections: entries, cloudConfigured: configured }) : handler(action, body, init?.signal));
  }));
  const props = { onLoad: vi.fn(), beforeLoad: vi.fn().mockResolvedValue(true), onClose: vi.fn(), onLoadingChange: vi.fn() };
  render(<ConfluenceImport {...props} />);
  return { ...props, calls };
}
async function openPage(url: string) {
  const user=userEvent.setup();
  await waitFor(()=>expect((screen.getByRole("button",{name:"Load document"}) as HTMLButtonElement).disabled).toBe(false));
  await user.type(screen.getByRole("textbox",{name:"Page URL"}),url);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.queryByRole("combobox",{name:"Connection"})).toBeNull();
  await user.click(screen.getByRole("button",{name:"Load document"}));
  const dialog=await screen.findByRole("dialog",{name:"Connect to Confluence"});
  return {user,dialog};
}
it("loads a rules page without asking for a model or invoking conversion",async()=>{
 const fetch=vi.fn(async(path:string)=>json(path.includes("/status?")?{...connection,status:"connected"}:{connections:[connection],cloudConfigured:false}));vi.stubGlobal("fetch",fetch);
 const onRemote=vi.fn().mockResolvedValue(undefined),onClose=vi.fn();
 render(<ConfluenceImport onRemote={onRemote} config={{mode:"remote",provider:"confluence",url:source.url,connection:connection.id}} beforeLoad={()=>true} onClose={onClose} onLoadingChange={vi.fn()}/>);
 const load=screen.getByRole("button",{name:"Load rules"});await waitFor(()=>expect((load as HTMLButtonElement).disabled).toBe(false));
 expect(screen.queryByRole("combobox",{name:"Model"})).toBeNull();
 await userEvent.click(load);
 await waitFor(()=>expect(onClose).toHaveBeenCalledWith(true));
 expect(onRemote).toHaveBeenCalledWith({mode:"remote",provider:"confluence",url:source.url,connection:connection.id},expect.any(AbortSignal),expect.any(Function));
 expect(fetch.mock.calls.some(([path])=>path.endsWith("/models"))).toBe(false);
});

it("keeps source application pending until the server confirms it",async()=>{
 let finish!:()=>void;
 const gate=new Promise<void>(resolve=>{finish=resolve});
 vi.stubGlobal("fetch",vi.fn((path: string, init?: RequestInit) => Promise.resolve(json(path.endsWith("/models") ? {agent: JSON.parse(String(init?.body)).agent, models: [{id:"opus",name:"Opus"}]} : {connections:[connection],cloudConfigured:true}))));
 const onRemote=vi.fn(async(..._args: unknown[])=>{await gate}),onClose=vi.fn();
 render(<ConfluenceImport onRemote={onRemote} config={{mode:"remote",provider:"confluence",url:source.url,connection:"saved",agent:"claude-code",model:"opus"}} beforeLoad={()=>true} onClose={onClose} onLoadingChange={vi.fn()}/>);
 await waitFor(()=>expect((screen.getByRole("button",{name:"Convert and load"}) as HTMLButtonElement).disabled).toBe(false));
 await userEvent.click(screen.getByRole("button",{name:"Convert and load"}));
 await waitFor(()=>expect(onRemote).toHaveBeenCalledOnce());
 expect(onRemote.mock.calls[0][1]).toBeInstanceOf(AbortSignal);
 expect(typeof onRemote.mock.calls[0][2]).toBe("function");
 expect((screen.getByRole("button",{name:"Cancel conversion"}) as HTMLButtonElement).disabled).toBe(false);
 expect(onClose).not.toHaveBeenCalled();finish();
 await waitFor(()=>expect(onClose).toHaveBeenCalledWith(true));
});

it("keeps invalid rules separate from document conversion and allows a canceled rules read to retry",async()=>{
 vi.stubGlobal("fetch",vi.fn(async(path:string)=>json(path.includes("/status?")?{...connection,status:"connected"}:{connections:[connection],cloudConfigured:false})));
 let waiting=false;
 const onRemote=vi.fn(async(_config:unknown,signal?:AbortSignal)=>{
  if(!waiting)throw new RulesRequestError("Rules YAML is invalid",422,"invalid_rules");
  await new Promise<void>((_resolve,reject)=>signal?.addEventListener("abort",()=>reject(new DOMException("Canceled","AbortError")),{once:true}));
 });
 const close=vi.fn();render(<ConfluenceImport onRemote={onRemote} config={{mode:"remote",provider:"confluence",url:source.url,connection:connection.id}} beforeLoad={()=>true} onClose={close} onLoadingChange={vi.fn()}/>);
 await waitFor(()=>expect((screen.getByRole("button",{name:"Load rules"}) as HTMLButtonElement).disabled).toBe(false));
 await userEvent.click(screen.getByRole("button",{name:"Load rules"}));
 expect((await screen.findByRole("alert")).textContent).toBe("Rules YAML is invalid");expect(screen.queryByRole("combobox",{name:"Model"})).toBeNull();
 waiting=true;await userEvent.click(screen.getByRole("button",{name:"Load rules"}));
 await userEvent.click(screen.getByRole("button",{name:"Cancel"}));
 await screen.findByText("Loading stopped. You can retry.");expect(close).not.toHaveBeenCalled();expect(screen.queryByRole("combobox",{name:"Model"})).toBeNull();
});


it("asks for a model only when the page needs conversion and remembers the choice per agent", async () => {
  vi.stubGlobal("fetch", vi.fn((path: string, init?: RequestInit) => Promise.resolve(json(path.endsWith("/models") ? { agent: JSON.parse(String(init?.body)).agent, models: [{ id: "chosen", name: "Chosen", efforts: [{id:"low",name:"Low"},{id:"medium",name:"Medium"},{id:"high",name:"High"}] }] } : { connections: [connection], cloudConfigured: false }))));
  const onRemote = vi.fn().mockRejectedValueOnce(new RulesRequestError("This page needs conversion",422,"needs_conversion")).mockResolvedValue(undefined);
  const beforeLoad=vi.fn(()=>true);
  render(<ConfluenceImport onRemote={onRemote} config={{mode:"remote",provider:"confluence",url:source.url,connection:"saved"}} beforeLoad={beforeLoad} onClose={vi.fn()} onLoadingChange={vi.fn()} />);
  expect(screen.queryByRole("combobox",{name:"Model"})).toBeNull();
  await waitFor(()=>expect((screen.getByRole("button",{name:"Load rules"}) as HTMLButtonElement).disabled).toBe(false));
  await userEvent.click(screen.getByRole("button",{name:"Load rules"}));
  const model = await screen.findByRole("combobox", { name: "Model" }) as HTMLSelectElement;
  await waitFor(()=>expect(document.activeElement).toBe(screen.getByRole("combobox",{name:"Coding agent"})));
  await waitFor(() => expect(model.disabled).toBe(false));
  expect(model.value).toBe("");
  await userEvent.selectOptions(model, "chosen");
  await userEvent.selectOptions(screen.getByRole("combobox", {name:"Effort"}), "high");
  await userEvent.selectOptions(screen.getByRole("combobox", {name:"Coding agent"}), "claude-code");
  await waitFor(() => expect(model.disabled).toBe(false));
  expect(model.value).toBe("");
  expect(screen.queryByRole("option",{name:/Default/})).toBeNull();
  await screen.findByRole("option", {name:"Chosen"});
  await userEvent.selectOptions(model,"chosen");
  expect((screen.getByRole("combobox", {name:"Effort"}) as HTMLSelectElement).value).toBe("medium");
  await userEvent.selectOptions(screen.getByRole("combobox", {name:"Effort"}), "low");
  await userEvent.click(screen.getByRole("button", {name:"Convert and load"}));
  await waitFor(() => expect(onRemote).toHaveBeenCalledWith(expect.objectContaining({agent:"claude-code"}), expect.any(AbortSignal), expect.any(Function)));
  expect(onRemote.mock.calls[1][0]).toMatchObject({model:"chosen",effort:"low"});
  expect(beforeLoad).toHaveBeenCalledTimes(1);
  await userEvent.selectOptions(screen.getByRole("combobox", {name:"Coding agent"}), "codex");
  await waitFor(() => expect(model.disabled).toBe(false));
  expect(model.value).toBe("chosen");
  expect((screen.getByRole("combobox", {name:"Effort"}) as HTMLSelectElement).value).toBe("high");
  await userEvent.click(screen.getByRole("button", {name:"Convert and load"}));
  await waitFor(() => expect(onRemote).toHaveBeenLastCalledWith(expect.objectContaining({agent:"codex",model:"chosen",effort:"high"}), expect.any(AbortSignal), expect.any(Function)));
  await userEvent.type(screen.getByRole("textbox",{name:"Page URL"}),"?updated");
  expect(screen.queryByRole("combobox",{name:"Model"})).toBeNull();expect(screen.getByRole("button",{name:"Load rules"})).toBeTruthy();
});

it("shows section progress and cancels conversion while keeping the connection ready to retry", async () => {
  vi.stubGlobal("fetch", vi.fn((path: string) => Promise.resolve(json(path.includes("/connections/status?")?{...connection,status:"connected"}:path.endsWith("/models") ? {agent:"claude-code", models:[{id:"opus",name:"Opus"}]} : {connections:[connection],cloudConfigured:false}))));
  let signal: AbortSignal | undefined;
  const onRemote = vi.fn(async (_config: unknown, next?: AbortSignal, report?: (value: {phase:string; completed:number; total:number}) => void) => {
    signal=next; report?.({phase:"converting",completed:8,total:96});
    await new Promise<void>((_resolve,reject)=>next?.addEventListener("abort",()=>reject(new DOMException("Canceled","AbortError")),{once:true}));
  });
  const close=vi.fn();
  render(<ConfluenceImport onRemote={onRemote} config={{mode:"remote",provider:"confluence",url:source.url,connection:"saved",agent:"claude-code",model:"opus"}} beforeLoad={()=>true} onClose={close} onLoadingChange={vi.fn()}/>);
  await waitFor(()=>expect((screen.getByRole("button",{name:"Convert and load"}) as HTMLButtonElement).disabled).toBe(false));
  await userEvent.click(screen.getByRole("button",{name:"Convert and load"}));
  expect(await screen.findByText(/8 of 96 sections converted/)).toBeTruthy();
  await waitFor(()=>expect(document.activeElement).toBe(screen.getByRole("button",{name:"Cancel conversion"})));
  await userEvent.keyboard("{Enter}");
  await screen.findByText("Conversion stopped. You can retry.");
  expect(screen.queryByRole("alert")).toBeNull();
  expect(signal?.aborted).toBe(true);expect(close).not.toHaveBeenCalled();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect((screen.getByRole("button",{name:"Convert and load"}) as HTMLButtonElement).disabled).toBe(false);
});

it("connects Data Center only after Load, with no browser option", async () => {
 const props=setup((action,body)=>{expect(action).toBe("connect");expect(body).toMatchObject({url:source.url,token:"test-pat"});return json({source,connection});});
 const {user,dialog}=await openPage(source.url);
 expect(props.calls.map(c=>c.action)).toEqual(["connections"]);
 expect(within(dialog).getByText("Connect to read this page.")).toBeTruthy();
 expect(within(dialog).queryByRole("button",{name:/Sign in/})).toBeNull();
 await user.type(await within(dialog).findByLabelText("Personal access token"),"test-pat");
 await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
 await waitFor(()=>expect(props.onLoad).toHaveBeenCalledWith(source));expect(props.onClose).toHaveBeenCalledWith(true);expect(props.beforeLoad).toHaveBeenCalledTimes(1);
});
it("uses ready OAuth and resumes automatically after Atlassian sign-in", async () => {
 const cloud={...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki",credentialType:"oauth-mcp"};
 const page={...source,url:"https://org.atlassian.net/wiki/pages/123"};
 const props=setup(action=>action==="discover"?json({available:true,dcr:true,cimd:false}):action==="start"?json({id:"signin",status:"pending",authorizationUrl:"https://auth.atlassian.com/authorize"}):json({status:"complete",source:page,connection:cloud}),[],false);
 const {user,dialog}=await openPage(page.url);await user.click(await within(dialog).findByRole("button",{name:"Sign in with Atlassian"}));
 await within(dialog).findByRole("link",{name:"Open browser"});
 await waitFor(()=>expect(props.onLoad).toHaveBeenCalledWith(page),{timeout:3000});expect(props.calls.some(c=>c.action==="connect")).toBe(false);
});
it.each([false,true])("uses Cloud API token when OAuth is not ready (administrator setup: %s)", async needsSetup => {
 const page="https://org.atlassian.net/wiki/pages/123";
 const props=setup((action,body)=>{
  if(action==="discover")return json({available:needsSetup,cimd:needsSetup,dcr:false,needsClientMetadataUrl:needsSetup});
  expect(action).toBe("connect");expect(body).toMatchObject({url:page,email:"reader@example.com",token:"api-token",credentialType:"api-token"});
  return json({source,connection:{...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki"}});
 },[],false);
 const {user,dialog}=await openPage(page);await user.type(await within(dialog).findByLabelText("Atlassian email"),"reader@example.com");await user.type(within(dialog).getByLabelText("API token"),"api-token");
 expect(within(dialog).queryByRole("button",{name:/Sign in/})).toBeNull();expect(within(dialog).queryByLabelText("Client metadata URL")).toBeNull();
 await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));await waitFor(()=>expect(props.onLoad).toHaveBeenCalledWith(source));
});
it("keeps token input available after failure and accepts a corrected value", async () => {
 let pass=false;const props=setup(()=>pass?json({source,connection}):json({error:"Token rejected"},422),[],false);
 const {user,dialog}=await openPage(source.url);const token=await within(dialog).findByLabelText("Personal access token");
 await user.type(token,"wrong");await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
 await within(dialog).findByText("Token rejected");expect((token as HTMLInputElement).value).toBe("wrong");
 pass=true;await user.clear(token);await user.type(token,"correct");await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));await waitFor(()=>expect(props.onLoad).toHaveBeenCalledWith(source));
});
it("loads with one matching saved connection and skips another site's account", async () => {
 const props=setup((action,body)=>{expect(action).toBe("load");expect(body.connection).toBe(connection.id);return json(source);},[connection,{...connection,id:"other",serverUrl:"https://other.example.test"}]);
 const user=userEvent.setup();await user.type(screen.getByRole("textbox",{name:"Page URL"}),source.url);await user.click(screen.getByRole("button",{name:"Load document"}));
 await waitFor(()=>expect(props.onLoad).toHaveBeenCalledWith(source));expect(screen.queryByRole("dialog")).toBeNull();
});
it("closes with Escape, preserves the URL and does not save credentials", async () => {
 const props=setup(()=>{throw Error("No remote request expected");},[],false);
 const {user,dialog}=await openPage(source.url);await user.type(await within(dialog).findByLabelText("Personal access token"),"temporary");await user.keyboard("{Escape}");
 expect(screen.queryByRole("dialog")).toBeNull();expect(props.onClose).not.toHaveBeenCalled();expect((screen.getByRole("textbox",{name:"Page URL"}) as HTMLInputElement).value).toBe(source.url);
 expect(document.activeElement).toBe(screen.getByRole("button",{name:"Load document"}));expect(props.calls.map(c=>c.action)).toEqual(["connections"]);
});
it("cancels OAuth before the authorization URL arrives", async () => {
 let finish!:(value:Response)=>void;
 const props=setup(action=>action==="discover"?json({available:true,dcr:true,cimd:false}):action==="start"?new Promise<Response>(resolve=>{finish=resolve}):json({status:"canceled"}),[],false);
 const {user,dialog}=await openPage("https://org.atlassian.net/wiki/pages/123");await user.click(await within(dialog).findByRole("button",{name:"Sign in with Atlassian"}));await user.keyboard("{Escape}");
 finish(json({id:"late",status:"pending",authorizationUrl:"https://auth.atlassian.com/authorize"}));
 await waitFor(()=>expect(screen.queryByRole("dialog")).toBeNull());expect(props.onLoad).not.toHaveBeenCalled();expect(props.calls.some(c=>c.action==="cancel")).toBe(true);
});
it("keeps the existing configured sign-in service usable", async () => {
 const props=setup(action=>action==="signin"?json({id:"legacy",status:"pending",authorizationUrl:"https://auth.example.test/signin"}):action==="poll"?json({status:"complete",source,connection}):json({available:false,dcr:false,cimd:false}));
 const {user,dialog}=await openPage("https://org.atlassian.net/wiki/pages/123");await user.click(await within(dialog).findByRole("button",{name:"Sign in with Atlassian"}));
 await waitFor(()=>expect(props.onLoad).toHaveBeenCalledWith(source),{timeout:3000});expect(props.calls.some(c=>c.action==="signin")).toBe(true);
});
it("keeps unsaved edits without opening connection setup", async () => {
 const props=setup(()=>{throw Error("No remote request expected");});props.beforeLoad.mockResolvedValue(false);
 const user=userEvent.setup();await user.type(screen.getByRole("textbox",{name:"Page URL"}),source.url);await user.click(screen.getByRole("button",{name:"Load document"}));
 expect(props.beforeLoad).toHaveBeenCalledOnce();expect(screen.queryByRole("dialog")).toBeNull();expect(props.onLoadingChange).not.toHaveBeenCalled();
});
it("blocks loading during another rules operation", () => {
 vi.stubGlobal("fetch",vi.fn().mockResolvedValue(json({connections:[],cloudConfigured:false})));const before=vi.fn();
 render(<ConfluenceImport busy beforeLoad={before} onClose={vi.fn()} onLoadingChange={vi.fn()}/>);
 expect((screen.getByRole("button",{name:"Load document"}) as HTMLButtonElement).disabled).toBe(true);fireEvent.submit(screen.getByRole("form"));expect(before).not.toHaveBeenCalled();
});
