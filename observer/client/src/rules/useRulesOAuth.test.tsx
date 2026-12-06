// @vitest-environment happy-dom
import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { connectionMatchesLink, useRulesOAuth } from "./useRulesOAuth";

afterEach(() => { cleanup(); vi.useRealTimers(); vi.unstubAllGlobals(); });
it("bounds discovery and ignores late responses from a different server", async () => {
  vi.useFakeTimers();
  let resolve!: (response: Response) => void;
  let signal: AbortSignal | undefined;
  vi.stubGlobal("fetch", vi.fn((_path, init) => { signal = init.signal; return new Promise<Response>(r => { resolve = r; }); }));
  const { result, rerender } = renderHook(({ url }) => useRulesOAuth("gitlab", url), { initialProps: { url: "https://one.example.test/org/rules" } });
  await act(async () => { await vi.advanceTimersByTimeAsync(350); });
  const first = resolve;
  rerender({ url: "https://two.example.test/org/rules" });
  await act(async () => { first(new Response(JSON.stringify({ available: true }))); await vi.advanceTimersByTimeAsync(350); });
  expect(result.current.oauth).toBeNull();
  expect(result.current.checking).toBe(true);
  await act(async () => { await vi.advanceTimersByTimeAsync(8000); });
  expect(result.current.checking).toBe(false);
  expect(signal?.aborted).toBe(true);
  await act(async () => { resolve(new Response(JSON.stringify({ available: true }))); });
  expect(result.current.oauth).toBeNull();
});
it("matches provider and server paths without sharing credentials across origins", () => {
  const gitlab = { provider: "gitlab", serverUrl: "https://code.example.test/gitlab" };
  expect(connectionMatchesLink(gitlab, "gitlab", "https://code.example.test/gitlab/org/repo/-/blob/main/README.md")).toBe(true);
  for (const url of ["https://code.example.test/gitlab-other/rules", "https://elsewhere.example.test/gitlab/rules", "http://code.example.test/gitlab/rules"]) expect(connectionMatchesLink(gitlab, "gitlab", url)).toBe(false);
  expect(connectionMatchesLink(gitlab, "github", "https://code.example.test/gitlab/rules")).toBe(false);
  expect(connectionMatchesLink({ provider: "github", serverUrl: "https://github.com" }, "github", "https://raw.githubusercontent.com/org/repo/main/README.md")).toBe(true);
  expect(connectionMatchesLink({ provider: "confluence-cloud", serverUrl: "https://org.atlassian.net/wiki" }, "confluence-cloud", "https://other.atlassian.net/wiki/pages/123")).toBe(false);
});
