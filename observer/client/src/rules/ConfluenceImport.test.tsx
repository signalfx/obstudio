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

it("retries a saved Confluence API-token connection with corrected credentials", async () => {
 const cloud={...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki",credentialType:"api-token"};
 const page={...source,url:"https://org.atlassian.net/wiki/pages/123"};
 let rejected=true;const bodies:Record<string,unknown>[]=[];
 vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
  if(path.endsWith("/connections"))return json({connections:[cloud]});
  if(path.endsWith("/discover"))return json({available:false});
  if(path.endsWith("/connect")){bodies.push(JSON.parse(String(init?.body)));return rejected?json({error:"Token rejected"},422):json({source:page,connection:cloud});}
  throw new Error(path);
 }));
 const onRemote=vi.fn().mockRejectedValueOnce(new RulesRequestError("HTTP 401: credential unavailable",422)).mockResolvedValue(undefined);
 render(<ConfluenceImport onRemote={onRemote} config={{mode:"remote",provider:"confluence",url:page.url,connection:cloud.id}} beforeLoad={()=>true} onClose={vi.fn()} onLoadingChange={vi.fn()}/>);
 await userEvent.click(await screen.findByRole("button",{name:"Load rules"}));
 const dialog=await screen.findByRole("dialog",{name:"Connect to Confluence"});
 await userEvent.type(await within(dialog).findByLabelText("Atlassian email"),"reader@example.test");
 await userEvent.type(within(dialog).getByLabelText("API token"),"new-token");
 await userEvent.click(within(dialog).getByRole("button",{name:"Connect and load"}));await within(dialog).findByText("Token rejected");
 expect(onRemote).toHaveBeenCalledTimes(1);
 rejected=false;await userEvent.click(within(dialog).getByRole("button",{name:"Connect and load"}));
 await waitFor(()=>expect(onRemote).toHaveBeenCalledTimes(2));
 expect(bodies).toHaveLength(2);expect(bodies.every(body=>body.connection===cloud.id&&body.email==="reader@example.test")).toBe(true);
});

it("opens sign-in after saved OAuth access is rejected and allows Escape without changing credentials",async()=>{
 const cloud={...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki",credentialType:"oauth-mcp"};
 const calls:string[]=[];
 vi.stubGlobal("fetch",vi.fn(async(path:string)=>{calls.push(path);return path.endsWith("/discover")?json({available:true,dcr:true}):json({connections:[cloud]});}));
 const close=vi.fn(),onRemote=vi.fn().mockRejectedValue(new RulesRequestError("HTTP 401: token expired",422));
 render(<ConfluenceImport config={{mode:"remote",provider:"confluence",url:"https://org.atlassian.net/wiki/pages/123",connection:cloud.id}} onRemote={onRemote} beforeLoad={()=>true} onClose={close} onLoadingChange={vi.fn()}/>);
 await userEvent.click(await screen.findByRole("button",{name:"Load rules"}));
 const dialog=await screen.findByRole("dialog",{name:"Connect to Confluence"});
 await within(dialog).findByRole("button",{name:"Sign in with Atlassian"});await userEvent.keyboard("{Escape}");
 expect(screen.queryByRole("dialog")).toBeNull();expect(close).not.toHaveBeenCalled();
 expect(calls.some(path=>path.endsWith("/start")||path.endsWith("/disconnect"))).toBe(false);
});
function setup(handler: (action: string, body: Record<string, unknown>, signal?: AbortSignal | null) => Response | Promise<Response>, entries: unknown[] = []) {
  const calls: { action: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal("fetch", vi.fn((path: string, init?: RequestInit) => {
    const action = path.split("/").at(-1)!;
    if (path.includes("/connections/status?")) return Promise.resolve(json({...(entries.find(item=>(item as {id:string}).id===new URL(path,"http://studio.test").searchParams.get("id")) as object),status:"connected"}));
    const body = init?.body ? JSON.parse(String(init.body)) : {};
    if (action === "models") return Promise.resolve(json({ agent: body.agent, models: [{ id: "test-model", name: "Test model" }] }));
    calls.push({ action, body });
    return Promise.resolve(action === "connections" ? json({ connections: entries }) : handler(action, body, init?.signal));
  }));
  const props = { onRemote: vi.fn().mockResolvedValue(undefined), beforeLoad: vi.fn().mockResolvedValue(true), onClose: vi.fn(), onLoadingChange: vi.fn() };
  render(<ConfluenceImport {...props} />);
  return { ...props, calls };
}
async function openPage(url: string) {
  const user=userEvent.setup();
  await waitFor(()=>expect((screen.getByRole("button",{name:"Load rules"}) as HTMLButtonElement).disabled).toBe(false));
  await user.type(screen.getByRole("textbox",{name:"Page URL"}),url);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.queryByRole("combobox",{name:"Connection"})).toBeNull();
  await user.click(screen.getByRole("button",{name:"Load rules"}));
  const dialog=await screen.findByRole("dialog",{name:"Connect to Confluence"});
  return {user,dialog};
}
it("loads a rules page without asking for a model or invoking conversion",async()=>{
 const fetch=vi.fn(async(path:string)=>json(path.includes("/status?")?{...connection,status:"connected"}:{connections:[connection]}));vi.stubGlobal("fetch",fetch);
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
 vi.stubGlobal("fetch",vi.fn((path: string, init?: RequestInit) => Promise.resolve(json(path.endsWith("/models") ? {agent: JSON.parse(String(init?.body)).agent, models: [{id:"opus",name:"Opus"}]} : {connections:[connection]}))));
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
 vi.stubGlobal("fetch",vi.fn(async(path:string)=>json(path.includes("/status?")?{...connection,status:"connected"}:{connections:[connection]})));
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
  vi.stubGlobal("fetch", vi.fn((path: string, init?: RequestInit) => Promise.resolve(json(path.endsWith("/models") ? { agent: JSON.parse(String(init?.body)).agent, models: [{ id: "chosen", name: "Chosen", efforts: [{id:"low",name:"Low"},{id:"medium",name:"Medium"},{id:"high",name:"High"}] }] } : { connections: [connection] }))));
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
  vi.stubGlobal("fetch", vi.fn((path: string) => Promise.resolve(json(path.includes("/connections/status?")?{...connection,status:"connected"}:path.endsWith("/models") ? {agent:"claude-code", models:[{id:"opus",name:"Opus"}]} : {connections:[connection]}))));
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
 expect(within(dialog).getByRole("heading", {name:"Connect to Confluence"})).toBeTruthy();
 expect(within(dialog).queryByText("Connect to read this page.")).toBeNull();
 expect(within(dialog).queryByRole("button",{name:/Sign in/})).toBeNull();
 await user.type(await within(dialog).findByLabelText("Personal access token"),"test-pat");
 await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
 await waitFor(()=>expect(props.onRemote).toHaveBeenCalledWith(expect.objectContaining({mode:"remote",provider:"confluence",url:source.url,connection:connection.id}),expect.any(AbortSignal),expect.any(Function)));expect(props.onClose).toHaveBeenCalledWith(true);expect(props.beforeLoad).toHaveBeenCalledTimes(1);
});
it("uses ready OAuth and resumes automatically after Atlassian sign-in", async () => {
 const cloud={...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki",credentialType:"oauth-mcp"};
 const page={...source,url:"https://org.atlassian.net/wiki/pages/123"};
 const props=setup(action=>action==="discover"?json({available:true,dcr:true,cimd:false}):action==="start"?json({id:"signin",status:"pending",authorizationUrl:"https://auth.atlassian.com/authorize"}):json({status:"complete",source:page,connection:cloud}),[]);
 const {user,dialog}=await openPage(page.url);await user.click(await within(dialog).findByRole("button",{name:"Sign in with Atlassian"}));
 await within(dialog).findByRole("link",{name:"Open browser"});
 await waitFor(()=>expect(props.onRemote).toHaveBeenCalledWith(expect.objectContaining({mode:"remote",provider:"confluence",url:page.url,connection:cloud.id}),expect.any(AbortSignal),expect.any(Function)),{timeout:3000});expect(props.calls.some(c=>c.action==="connect")).toBe(false);
});
it.each([false,true])("uses Cloud API token when OAuth is not ready (administrator setup: %s)", async needsSetup => {
 const page="https://org.atlassian.net/wiki/pages/123";
 const props=setup((action,body)=>{
  if(action==="discover")return json({available:needsSetup,cimd:needsSetup,dcr:false,needsClientMetadataUrl:needsSetup});
  expect(action).toBe("connect");expect(body).toMatchObject({url:page,email:"reader@example.com",token:"api-token",credentialType:"api-token"});
  return json({source,connection:{...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki"}});
 },[]);
 const {user,dialog}=await openPage(page);await user.type(await within(dialog).findByLabelText("Atlassian email"),"reader@example.com");await user.type(within(dialog).getByLabelText("API token"),"api-token");
 expect(within(dialog).queryByRole("button",{name:/Sign in/})).toBeNull();expect(within(dialog).queryByLabelText("Client metadata URL")).toBeNull();
 await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));await waitFor(()=>expect(props.onRemote).toHaveBeenCalledWith(expect.objectContaining({mode:"remote",provider:"confluence",url:page,connection:connection.id}),expect.any(AbortSignal),expect.any(Function)));
});
it("keeps token input available after failure and accepts a corrected value", async () => {
 let pass=false;const props=setup(()=>pass?json({source,connection}):json({error:"Token rejected"},422),[]);
 const {user,dialog}=await openPage(source.url);const token=await within(dialog).findByLabelText("Personal access token");
 await user.type(token,"wrong");await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));
 await within(dialog).findByText("Token rejected");expect((token as HTMLInputElement).value).toBe("wrong");
 pass=true;await user.clear(token);await user.type(token,"correct");await user.click(within(dialog).getByRole("button",{name:"Connect and load"}));await waitFor(()=>expect(props.onRemote).toHaveBeenCalledWith(expect.objectContaining({mode:"remote",provider:"confluence",url:source.url,connection:connection.id}),expect.any(AbortSignal),expect.any(Function)));
});
it("loads with one matching saved connection and skips another site's account", async () => {
 const props=setup(()=>{throw Error("Saved access should load through the source callback");},[connection,{...connection,id:"other",serverUrl:"https://other.example.test"}]);
 const user=userEvent.setup();await user.type(screen.getByRole("textbox",{name:"Page URL"}),source.url);await user.click(screen.getByRole("button",{name:"Load rules"}));
 await waitFor(()=>expect(props.onRemote).toHaveBeenCalledWith(expect.objectContaining({mode:"remote",provider:"confluence",url:source.url,connection:connection.id}),expect.any(AbortSignal),expect.any(Function)));expect(screen.queryByRole("dialog")).toBeNull();
});
it("closes with Escape, preserves the URL and does not save credentials", async () => {
 const props=setup(()=>{throw Error("No remote request expected");},[]);
 const {user,dialog}=await openPage(source.url);await user.type(await within(dialog).findByLabelText("Personal access token"),"temporary");await user.keyboard("{Escape}");
 expect(screen.queryByRole("dialog")).toBeNull();expect(props.onClose).not.toHaveBeenCalled();expect((screen.getByRole("textbox",{name:"Page URL"}) as HTMLInputElement).value).toBe(source.url);
 expect(document.activeElement).toBe(screen.getByRole("button",{name:"Load rules"}));expect(props.calls.map(c=>c.action)).toEqual(["connections"]);
});
it("cancels OAuth before the authorization URL arrives", async () => {
 let finish!:(value:Response)=>void;
 const props=setup(action=>action==="discover"?json({available:true,dcr:true,cimd:false}):action==="start"?new Promise<Response>(resolve=>{finish=resolve}):json({status:"canceled"}),[]);
 const {user,dialog}=await openPage("https://org.atlassian.net/wiki/pages/123");await user.click(await within(dialog).findByRole("button",{name:"Sign in with Atlassian"}));await user.keyboard("{Escape}");
 finish(json({id:"late",status:"pending",authorizationUrl:"https://auth.atlassian.com/authorize"}));
 await waitFor(()=>expect(screen.queryByRole("dialog")).toBeNull());expect(props.onRemote).not.toHaveBeenCalled();expect(props.calls.some(c=>c.action==="cancel")).toBe(true);
});
it("offers only API token when Confluence does not advertise OAuth", async () => {
 const props=setup(action=>action==="discover"?json({available:false,dcr:false,cimd:false}):json({error:"Unexpected sign-in request"},404));
 const {dialog}=await openPage("https://org.atlassian.net/wiki/pages/123");
 expect(await within(dialog).findByLabelText("API token")).toBeTruthy();
 expect(within(dialog).queryByRole("button",{name:/Sign in/})).toBeNull();
 expect(props.calls.some(c=>["start","poll","cancel"].includes(c.action))).toBe(false);
});

it("keeps unsaved edits without opening connection setup", async () => {
 const props=setup(()=>{throw Error("No remote request expected");});props.beforeLoad.mockResolvedValue(false);
 const user=userEvent.setup();await user.type(screen.getByRole("textbox",{name:"Page URL"}),source.url);await user.click(screen.getByRole("button",{name:"Load rules"}));
 expect(props.beforeLoad).toHaveBeenCalledOnce();expect(screen.queryByRole("dialog")).toBeNull();expect(props.onLoadingChange).not.toHaveBeenCalled();
});
it("blocks loading during another rules operation", () => {
 vi.stubGlobal("fetch",vi.fn().mockResolvedValue(json({connections:[]})));const before=vi.fn();
 render(<ConfluenceImport onRemote={vi.fn().mockResolvedValue(undefined)} busy beforeLoad={before} onClose={vi.fn()} onLoadingChange={vi.fn()}/>);
 expect((screen.getByRole("button",{name:"Load rules"}) as HTMLButtonElement).disabled).toBe(true);fireEvent.submit(screen.getByRole("form"));expect(before).not.toHaveBeenCalled();
});

it("repairs the existing OAuth connection after a coded credential failure", async()=>{
 const cloud={...connection,provider:"confluence-cloud",serverUrl:"https://org.atlassian.net/wiki",credentialType:"oauth-mcp"};
 const page={...source,url:"https://org.atlassian.net/wiki/pages/123"};
 const starts:unknown[]=[];
 vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
  if(path.endsWith("/connections"))return json({connections:[cloud]});
  if(path.endsWith("/discover"))return json({available:true,dcr:true});
  if(path.endsWith("/start")){starts.push(JSON.parse(String(init?.body)));return json({id:"sign-in",status:"pending",authorizationUrl:"https://auth.atlassian.com/authorize"});}
  return json({status:"complete",source:page,connection:cloud});
 }));
 const onRemote=vi.fn().mockRejectedValueOnce(new RulesRequestError("Connect to read this page",422,"needs_credential")).mockResolvedValue(undefined),onClose=vi.fn();
 render(<ConfluenceImport onRemote={onRemote} config={{mode:"remote",provider:"confluence",url:page.url,connection:cloud.id}} beforeLoad={()=>true} onClose={onClose} onLoadingChange={vi.fn()}/>);
 await waitFor(()=>expect((screen.getByRole("button",{name:"Load rules"}) as HTMLButtonElement).disabled).toBe(false));
 await userEvent.click(screen.getByRole("button",{name:"Load rules"}));
 const dialog=await screen.findByRole("dialog",{name:"Connect to Confluence"});
 await userEvent.click(await within(dialog).findByRole("button",{name:"Sign in with Atlassian"}));
 await waitFor(()=>expect(onClose).toHaveBeenCalledWith(true),{timeout:3000});
 expect(starts).toEqual([expect.objectContaining({provider:"confluence",url:page.url,connection:cloud.id})]);
 expect(onRemote).toHaveBeenCalledTimes(2);
});
