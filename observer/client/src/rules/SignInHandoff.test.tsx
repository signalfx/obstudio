// @vitest-environment happy-dom
import React, { useState } from "react";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { SignInHandoff } from "./SignInHandoff";

afterEach(cleanup);

it("makes the browser step the only primary action and focuses it", () => {
  render(<SignInHandoff url="https://auth.atlassian.com/authorize" provider="Atlassian" stopping={false} onCancel={vi.fn()} />);
  const link = screen.getByRole("link", { name: "Open browser" });
  expect(link.getAttribute("href")).toBe("https://auth.atlassian.com/authorize");
  expect(link.getAttribute("rel")).toBe("noopener noreferrer");
  expect(document.activeElement).toBe(link);
  expect(screen.getAllByRole("status")).toHaveLength(1);
  expect(screen.getByRole("status").textContent).toContain("Finish signing in to Atlassian in your browser.");
});

it("keeps cancel focus while stopping and prevents a second cancellation", async () => {
  const cancel = vi.fn();
  function Harness() {
    const [stopping, setStopping] = useState(false);
    return <SignInHandoff url="https://gitlab.example.test/oauth/authorize" provider="GitLab" stopping={stopping} onCancel={() => { cancel(); setStopping(true); }} />;
  }
  render(<Harness />);
  const button = screen.getByRole("button", { name: "Cancel sign-in" });
  await userEvent.click(button);
  expect(document.activeElement).toBe(button);
  expect(button.getAttribute("aria-disabled")).toBe("true");
  expect(screen.queryByRole("link")).toBeNull();
  expect(screen.getByRole("status").textContent).toBe("Cancelling sign-in…");
  await userEvent.click(button);
  expect(cancel).toHaveBeenCalledOnce();
});
