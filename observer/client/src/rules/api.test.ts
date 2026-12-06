// @vitest-environment happy-dom
import { afterEach, expect, it, vi } from "vitest";
import { connectWithOAuth, conversionRequest, rulesRequest } from "./api";

afterEach(() => { vi.unstubAllGlobals(); vi.useRealTimers(); });
const json = (value: unknown) => new Response(JSON.stringify(value), {status: 200, headers: {"Content-Type":"application/json"}});
const job = {id:"run", state:"running", progress:{phase:"converting",completed:0,total:10}};

it("passes cancellation through read-only rules requests", async()=>{
  const controller=new AbortController();
  const fetch=vi.fn(async (_path:string,init?:RequestInit)=>{
    expect(init?.signal).toBe(controller.signal);
    return await new Promise<Response>((_resolve,reject)=>init?.signal?.addEventListener("abort",()=>reject(new DOMException("Canceled","AbortError")),{once:true}));
  });vi.stubGlobal("fetch",fetch);
  const pending=rulesRequest("connections/status?id=saved",undefined,controller.signal);
  const rejected=expect(pending).rejects.toMatchObject({name:"AbortError"});controller.abort();await rejected;
  expect(fetch.mock.calls[0][1]?.method).toBeUndefined();
});

it("finishes OAuth without sending credentials through the UI", async () => {
  vi.useFakeTimers();
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    calls.push(path);
    return json(path.endsWith("/start") ? { id: "oauth", status: "pending", authorizationUrl: "https://provider.example/authorize" } : { status: "complete", connection: { id: "saved", provider: "gitlab" } });
  }));
  const authorization = vi.fn();
  const result = connectWithOAuth({ provider: "gitlab", url: "https://gitlab.example/rules.yaml" }, new AbortController().signal, authorization);
  await vi.advanceTimersByTimeAsync(1501);
  await expect(result).resolves.toMatchObject({ status: "complete", connection: { id: "saved" } });
  expect(authorization.mock.calls).toEqual([["https://provider.example/authorize"], [""]]);
  expect(calls.some(path => path.endsWith("/cancel"))).toBe(false);
});

it("cancels an OAuth session even when Cancel precedes its start response", async () => {
  let start!: (response: Response) => void;
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    calls.push(path);
    return path.endsWith("/start") ? new Promise<Response>(resolve => { start = resolve; }) : json({ status: "canceled" });
  }));
  const controller = new AbortController();
  const authorization = vi.fn();
  const result = connectWithOAuth({ provider: "gitlab", url: "https://gitlab.example/rules.yaml" }, controller.signal, authorization);
  const rejected = expect(result).rejects.toMatchObject({ name: "AbortError" });
  controller.abort();
  start(json({ id: "oauth", status: "pending", authorizationUrl: "https://provider.example/authorize" }));
  await rejected;
  expect(calls).toContain("/api/organization/rules/connections/oauth/cancel");
  expect(authorization.mock.calls).toEqual([[""]]);
});

it("shows OAuth polling failures and releases the session", async () => {
  vi.useFakeTimers();
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    calls.push(path);
    if (path.endsWith("/start")) return json({ id: "oauth", status: "pending", authorizationUrl: "https://provider.example/authorize" });
    if (path.endsWith("/poll")) return new Response(JSON.stringify({ error: "Access was declined" }), { status: 422 });
    return json({ status: "canceled" });
  }));
  const result = connectWithOAuth({ provider: "gitlab", url: "https://gitlab.example/rules.yaml" }, new AbortController().signal, vi.fn());
  const rejected = expect(result).rejects.toThrow("Access was declined");
  await vi.advanceTimersByTimeAsync(1501);
  await rejected;
  expect(calls).toContain("/api/organization/rules/connections/oauth/cancel");
});

it("waits for sign-in cleanup before allowing the caller to retry", async () => {
  let cancel!: (response: Response) => void;
  const controller = new AbortController();
  const authorization = vi.fn();
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    if (path.endsWith("/start")) return json({ id: "oauth", status: "pending", authorizationUrl: "https://provider.example/authorize" });
    if (path.endsWith("/cancel")) return new Promise<Response>(resolve => { cancel = resolve; });
    throw new Error("Unexpected poll");
  }));
  let finished = false;
  const result = connectWithOAuth({ provider: "gitlab", url: "https://gitlab.example/rules.yaml" }, controller.signal, authorization);
  const rejected = expect(result).rejects.toMatchObject({ name: "AbortError" }).then(() => { finished = true; });
  await vi.waitFor(() => expect(authorization).toHaveBeenCalledWith("https://provider.example/authorize"));
  controller.abort();
  await vi.waitFor(() => expect(cancel).toBeTypeOf("function"));
  expect(finished).toBe(false);
  expect(authorization).not.toHaveBeenLastCalledWith("");
  cancel(json({ status: "canceled" }));
  await rejected;
  expect(authorization).toHaveBeenLastCalledWith("");
});

it("polls real section progress beyond the previous eight-minute limit", async () => {
  vi.useFakeTimers();
  let polls=0;
  vi.stubGlobal("fetch",vi.fn(async (path:string) => json(path.endsWith("/jobs") ? job : ++polls < 505 ? {...job,progress:{...job.progress,completed:Math.min(9,Math.floor(polls/50))}} : {...job,state:"completed",status:200,result:{yaml:"draft",diagnostics:[],original:"policy",status:"needs_review",issues:[]}})));
  const progress=vi.fn();
  const result=conversionRequest<{yaml:string}>("convert",{source:{content:"policy"}},new AbortController().signal,progress);
  await vi.advanceTimersByTimeAsync(506_000);
  expect(await result).toMatchObject({yaml:"draft"});
  expect(progress).toHaveBeenCalledWith({...job.progress,completed:9});
});

it("cancels even when clicked before the start response, then waits for worker shutdown",async()=>{
  vi.useFakeTimers();
  let start!:(value:Response)=>void;
  const paths:string[]=[];
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>{
    paths.push(path);
    if(path.endsWith("/jobs"))return new Promise<Response>(resolve=>{start=resolve});
    if(path.includes("/cancel"))return json({...job,state:"stopping"});
    return json({...job,state:"canceled"});
  }));
  const controller=new AbortController();
  const result=conversionRequest("source",{provider:"confluence"},controller.signal,vi.fn());
  const assertion=expect(result).rejects.toMatchObject({name:"AbortError"});
  controller.abort();start(json(job));
  await vi.advanceTimersByTimeAsync(1001);
  await assertion;
  expect(paths).toContain("/api/organization/rules/jobs/cancel?id=run");
});

it("surfaces agent failure and polling failures instead of reporting cancellation success",async()=>{
  vi.stubGlobal("fetch",vi.fn(async()=>json({...job,state:"completed",status:422,result:{error:"Agent is unavailable"}})));
  await expect(conversionRequest("convert",{},new AbortController().signal,vi.fn())).rejects.toThrow("Agent is unavailable");
  const controller=new AbortController();
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>{
    if(path.endsWith("/jobs")){controller.abort();return json(job)}
    throw new Error("Studio connection was lost");
  }));
  await expect(conversionRequest("convert",{},controller.signal,vi.fn())).rejects.toThrow("Studio connection was lost");
});

it("returns an applied source when Cancel arrives after activation",async()=>{
  const controller=new AbortController();
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>{
    if(path.endsWith("/jobs")){controller.abort();return json(job)}
    return json({...job,state:"completed",status:200,result:{yaml:"active",hash:"hash",exists:true,diagnostics:[]}});
  }));
  await expect(conversionRequest("source",{},controller.signal,vi.fn())).resolves.toMatchObject({yaml:"active"});
});

it("recovers from a transient polling failure",async()=>{
  vi.useFakeTimers();let polls=0;
  vi.stubGlobal("fetch",vi.fn(async(path:string)=>{
    if(path.endsWith("/jobs"))return json(job);
    if(++polls===1)throw new Error("temporary disconnect");
    return json({...job,state:"completed",status:200,result:{yaml:"draft",original:"policy",status:"needs_review",issues:[],diagnostics:[]}});
  }));
  const result=conversionRequest("convert",{},new AbortController().signal,vi.fn());
  await vi.advanceTimersByTimeAsync(1500);
  await expect(result).resolves.toMatchObject({yaml:"draft"});
  expect(polls).toBe(2);
});
