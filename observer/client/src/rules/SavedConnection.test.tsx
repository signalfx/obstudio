// @vitest-environment happy-dom
import React from "react";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { SavedConnections } from "./SavedConnection";
import type { SavedConnectionStatus } from "./api";

const saved: SavedConnectionStatus = { id: "a".repeat(32), name: "GitLab · gitlab.example.test", provider: "gitlab", serverUrl: "https://gitlab.example.test", credentialType: "oauth", status: "connected" };
const json = (value: unknown, status=200) => new Response(JSON.stringify(value), {status,headers:{"Content-Type":"application/json"}});
afterEach(()=>{cleanup();vi.unstubAllGlobals();vi.useRealTimers();});

it.each(["github", "gitlab", "confluence-cloud", "confluence-datacenter"])("shows one %s account for duplicate records and disconnects every copy using the keyboard",async provider=>{
  const first={...saved,provider,account:"developer@example.test"};
  const second={...first,id:"b".repeat(32),name:"Older saved connection",serverUrl:first.serverUrl+"/"};
  const removed:string[]=[];
  vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
    if(path.endsWith("/disconnect")){const id=JSON.parse(String(init?.body)).id;removed.push(id);return json({...first,id,status:"disconnected"});}
    return json(path.includes(second.id)?second:first);
  }));
  const disconnected=vi.fn();render(<SavedConnections ids={[second.id,first.id,first.id]} busy={false} onDisconnected={disconnected}/>);
  const button=await screen.findByRole("button",{name:"Disconnect"});
  expect(screen.getAllByRole("status").map(item=>item.textContent)).toEqual(["Connected"]);
  button.focus();await userEvent.keyboard("{Enter}");
  await waitFor(()=>expect(screen.queryByRole("button",{name:"Disconnect"})).toBeNull());
  expect(removed.sort()).toEqual([first.id,second.id].sort());expect(disconnected).toHaveBeenCalledTimes(1);
});

it("keeps different accounts, sites, credential methods and unidentified accounts separate",async()=>{
  const first={...saved,account:"developer@example.test"};
  const entries=[first,{...first,id:"b",account:"other@example.test"},{...first,id:"c",serverUrl:"https://other.example.test"},{...first,id:"d",credentialType:"private-token"},{...first,id:"e",account:undefined},{...first,id:"f",account:undefined},{...first,id:"g",tokenEnv:"ORG_TOKEN"},{...first,id:"h",credentialType:""},{...first,id:"i",credentialType:""}];
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>json(entries.find(item=>new URL(path,"http://localhost").searchParams.get("id")===item.id))));
  render(<SavedConnections ids={entries.map(item=>item.id)} busy={false}/>);
  await waitFor(()=>expect(screen.getAllByRole("status").filter(item=>item.textContent==="Connected")).toHaveLength(entries.length));
  expect(screen.getAllByRole("button",{name:"Disconnect"})).toHaveLength(entries.length-1);
});

it("keeps a partly disconnected account visible and retries remaining credentials without clearing the source",async()=>{
  const first={...saved,account:"developer@example.test"},second={...first,id:"b".repeat(32)};
  let failed=true;
  const fetch=vi.fn(async(path:string,init?:RequestInit)=>{
    const id=path.endsWith("/disconnect")?JSON.parse(String(init?.body)).id:new URL(path,"http://localhost").searchParams.get("id");
    if(path.endsWith("/disconnect")&&id===first.id&&failed)return json({error:"Credential store locked"},422);
    return json({...first,id,status:path.endsWith("/disconnect")?"disconnected":"connected"});
  });vi.stubGlobal("fetch",fetch);
  const disconnected=vi.fn();render(<SavedConnections ids={[first.id,second.id]} busy={false} onDisconnected={disconnected}/>);
  await userEvent.click(await screen.findByRole("button",{name:"Disconnect"}));
  expect((await screen.findByRole("alert")).textContent).toBe("Disconnect incomplete. Credential store locked");
  expect(document.activeElement).toBe(screen.getByRole("button",{name:"Disconnect"}));
  expect(disconnected).not.toHaveBeenCalled();expect(screen.getByRole("status").textContent).toBe("Connected");
  failed=false;await userEvent.click(screen.getByRole("button",{name:"Disconnect"}));
  await waitFor(()=>expect(disconnected).toHaveBeenCalledTimes(1));expect(screen.queryByRole("button",{name:"Disconnect"})).toBeNull();
  expect(fetch.mock.calls.filter(([path,init])=>path.endsWith("/disconnect")&&JSON.parse(String(init?.body)).id===second.id)).toHaveLength(1);
});

it("keeps other accounts usable when one status cannot be read",async()=>{
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>path.includes(saved.id)?json(saved):json({error:"Status unavailable"},503)));
  render(<SavedConnections ids={[saved.id,"unavailable"]} busy={false}/>);
  await screen.findByRole("alert");expect(screen.getByRole("button",{name:"Disconnect"})).toBeTruthy();
  expect(screen.getByRole("button",{name:"Retry connection status"})).toBeTruthy();
});

it("shows the configured credential's status and removes its duplicate before the configured credential",async()=>{
  const first={...saved,account:"developer@example.test"},selected={...first,id:"b".repeat(32),status:"needs_sign_in" as const};
  const removed:string[]=[];
  vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
    if(path.endsWith("/disconnect")){const id=JSON.parse(String(init?.body)).id;removed.push(id);return json({...first,id,status:"disconnected"});}
    return json(path.includes(selected.id)?selected:first);
  }));
  const disconnected=vi.fn();render(<SavedConnections ids={[first.id,selected.id]} selectedId={selected.id} busy={false} onDisconnected={disconnected}/>);
  await screen.findByRole("button",{name:"Disconnect"});expect(screen.getByRole("status").textContent).toBe("Sign-in required");
  await userEvent.click(screen.getByRole("button",{name:"Disconnect"}));
  await waitFor(()=>expect(disconnected).toHaveBeenCalledWith({...selected,status:"disconnected"}));expect(removed).toEqual([first.id,selected.id]);
});

it("stops an interrupted disconnect before removing the displayed credential",async()=>{
  const first={...saved,account:"developer@example.test"},second={...first,id:"b".repeat(32)};
  let finish!: (response:Response)=>void;
  const removed:string[]=[];
  vi.stubGlobal("fetch",vi.fn(async(path:string,init?:RequestInit)=>{
    if(path.endsWith("/disconnect")){removed.push(JSON.parse(String(init?.body)).id);return await new Promise<Response>(resolve=>{finish=resolve;});}
    return json(path.includes(second.id)?second:first);
  }));
  const disconnected=vi.fn(),loading=vi.fn();const view=render(<SavedConnections ids={[first.id,second.id]} busy={false} onDisconnected={disconnected} onLoadingChange={loading}/>);
  await userEvent.click(await screen.findByRole("button",{name:"Disconnect"}));
  view.unmount();await act(async()=>finish(json({...second,status:"disconnected"})));
  expect(removed).toEqual([second.id]);expect(disconnected).not.toHaveBeenCalled();expect(loading).toHaveBeenLastCalledWith(false);
});

it("offers only Disconnect in the compact provider control and hides it after success",async()=>{
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>json(path.endsWith("/disconnect")?{...saved,status:"disconnected"}:saved)));
  const disconnected=vi.fn();render(<SavedConnections ids={[saved.id]} busy={false} onDisconnected={disconnected}/>);
  const button=await screen.findByRole("button",{name:"Disconnect"});
  expect(screen.getAllByRole("button")).toEqual([button]);
  await userEvent.click(button);await waitFor(()=>expect(screen.queryByRole("group")).toBeNull());
  expect(disconnected).toHaveBeenCalledWith({...saved,status:"disconnected"});
});

it("keeps the compact connection visible and does not clear the form callback when disconnect fails",async()=>{
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>path.endsWith("/disconnect")?json({error:"Credential store locked"},422):json(saved)));
  const disconnected=vi.fn();render(<SavedConnections ids={[saved.id]} busy={false} onDisconnected={disconnected}/>);
  await userEvent.click(await screen.findByRole("button",{name:"Disconnect"}));
  await screen.findByRole("alert");expect(screen.getByRole("button",{name:"Disconnect"})).toBeTruthy();expect(disconnected).not.toHaveBeenCalled();
});

it("ends a stalled status check and allows retry without leaving a pending request",async()=>{
  vi.useFakeTimers();let signal:AbortSignal|undefined;
  const fetch=vi.fn(async(_path:string,init?:RequestInit)=>{signal=init?.signal??undefined;return await new Promise<Response>((_resolve,reject)=>signal?.addEventListener("abort",()=>reject(new DOMException("Canceled","AbortError")),{once:true}));});
  vi.stubGlobal("fetch",fetch);render(<SavedConnections ids={[saved.id]} busy={false}/>);
  expect(screen.getByRole("status").textContent).toBe("Checking saved connection…");
  await act(async()=>{await vi.advanceTimersByTimeAsync(8000);});
  expect(signal?.aborted).toBe(true);expect(screen.getByRole("alert").textContent).toBe("Connection status took too long. Try again.");
  expect(screen.getByRole("status").textContent).toBe("Status unavailable");
  vi.useRealTimers();fetch.mockImplementation(async()=>json(saved));
  await userEvent.click(screen.getByRole("button",{name:"Retry connection status"}));
  await screen.findByRole("button",{name:"Disconnect"});expect(screen.queryByRole("alert")).toBeNull();
});

it.each(["github", "gitlab", "confluence-cloud", "confluence-datacenter"])("shows saved %s access, disconnects and reports completion", async provider => {
  let finish!: (response: Response)=>void;
  const current = {...saved,provider,credentialType:provider==="confluence-datacenter"?"":"oauth"};
  const fetch=vi.fn(async (url:string)=>url.endsWith("/disconnect")?await new Promise<Response>(resolve=>{finish=resolve;}):json(current));
  vi.stubGlobal("fetch",fetch);
  const disconnected=vi.fn(),loading=vi.fn(),user=userEvent.setup();
  render(<SavedConnections ids={[current.id]} busy={false} onDisconnected={disconnected} onLoadingChange={loading}/>);
  expect(screen.getByRole("status").textContent).toBe("Checking saved connection…");
  await screen.findByRole("button",{name:"Disconnect"});
  expect(screen.getByRole("status").textContent).toBe("Connected");
  await user.click(screen.getByRole("button",{name:"Disconnect"}));
  expect(screen.getByRole("status").textContent).toBe("Disconnecting…");
  expect((screen.getByRole("button",{name:"Disconnect"}) as HTMLButtonElement).disabled).toBe(true);
  expect(loading).toHaveBeenLastCalledWith(true);
  await act(async()=>finish(json({...current,status:"disconnected"})));
  expect(screen.queryByRole("group")).toBeNull();
  expect(screen.queryByRole("button",{name:"Disconnect"})).toBeNull();
  expect(disconnected).toHaveBeenCalledWith({...current,status:"disconnected"});
  expect(loading).toHaveBeenLastCalledWith(false);
  const call=fetch.mock.calls.find(([url])=>url.endsWith("/disconnect"));expect(call).toBeTruthy();
});
it("keeps the connection available after a failed disconnect and supports retry",async()=>{
  let failed=true;
  vi.stubGlobal("fetch",vi.fn(async(url:string)=>url.endsWith("/disconnect")?failed?json({error:"Credential store is locked"},422):json({...saved,status:"disconnected"}):json(saved)));
  const user=userEvent.setup();render(<SavedConnections ids={[saved.id]} busy={false}/>);
  await user.click(await screen.findByRole("button",{name:"Disconnect"}));
  expect((await screen.findByRole("alert")).textContent).toBe("Credential store is locked");
  expect(screen.getByRole("status").textContent).toBe("Connected");
  failed=false;await user.click(screen.getByRole("button",{name:"Disconnect"}));
  await waitFor(()=>expect(screen.queryByRole("group")).toBeNull());
});
it("recovers an unreadable status and does not offer destructive actions while unknown",async()=>{
  let failed=true;vi.stubGlobal("fetch",vi.fn(async()=>failed?json({error:"Status unavailable"},500):json(saved)));
  render(<SavedConnections ids={[saved.id]} busy={false}/>);
  await screen.findByRole("alert");expect(screen.queryByRole("button",{name:"Disconnect"})).toBeNull();
  failed=false;await userEvent.click(screen.getByRole("button",{name:"Retry connection status"}));
  await screen.findByRole("button",{name:"Disconnect"});expect(screen.queryByRole("alert")).toBeNull();
});
it("shows an expired credential as requiring sign-in while still allowing disconnect",async()=>{
  vi.stubGlobal("fetch",vi.fn(async()=>json({...saved,status:"needs_sign_in"})));
  render(<SavedConnections ids={[saved.id]} busy={false}/>);
  await screen.findByRole("button",{name:"Disconnect"});expect(screen.getByRole("status").textContent).toBe("Sign-in required");
  expect(screen.getByRole("button",{name:"Disconnect"})).toBeTruthy();
});
it("identifies environment-managed access and preserves its owner",async()=>{
  vi.stubGlobal("fetch",vi.fn(async()=>json({...saved,tokenEnv:"ORG_RULES_TOKEN"})));
  render(<SavedConnections ids={[saved.id]} busy={false}/>);
  await screen.findByText(/Managed by Studio’s ORG_RULES_TOKEN/);
  expect(screen.queryByRole("button")).toBeNull();
});


it("releases a stalled disconnect and offers a status recheck", async () => {
  vi.useFakeTimers();
  const loading = vi.fn(), disconnected = vi.fn();
  vi.stubGlobal("fetch",vi.fn(async(path:string, init?:RequestInit) => {
    if (!path.endsWith("/disconnect")) return json(saved);
    return new Promise<Response>((_resolve,reject) => init?.signal?.addEventListener("abort",()=>reject(new DOMException("Canceled","AbortError")),{once:true}));
  }));
  render(<SavedConnections ids={[saved.id]} busy={false} onLoadingChange={loading} onDisconnected={disconnected}/>);
  await act(async()=>{await vi.advanceTimersByTimeAsync(1);});
  fireEvent.click(screen.getByRole("button",{name:"Disconnect"}));
  expect(loading).toHaveBeenLastCalledWith(true);
  await act(async()=>{await vi.advanceTimersByTimeAsync(30_001);});
  expect(loading).toHaveBeenLastCalledWith(false);
  expect(screen.getByRole("alert").textContent).toContain("too long");
  expect((screen.getByRole("button",{name:"Disconnect"}) as HTMLButtonElement).disabled).toBe(false);
  expect(disconnected).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button",{name:"Retry connection status"}));
  await act(async()=>{await vi.advanceTimersByTimeAsync(1);});
  expect(screen.queryByRole("alert")).toBeNull();
});
