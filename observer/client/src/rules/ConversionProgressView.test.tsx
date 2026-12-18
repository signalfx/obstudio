// @vitest-environment happy-dom
import React from "react";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";
import { ConversionProgressView } from "./ConversionProgressView";

afterEach(cleanup);

it("fills the bar with confirmed section progress and keeps elapsed time separate", () => {
  const {rerender} = render(<ConversionProgressView progress={{phase:"converting",completed:0,total:24}} elapsed={133} />);
  const bar=screen.getByRole("progressbar",{name:"Document conversion progress"}) as HTMLProgressElement;
  expect(bar.value).toBe(0);expect(bar.max).toBe(24);
  expect(screen.getByText("0 of 24 sections converted")).toBeTruthy();
  expect(screen.getByText(/2:13 elapsed/).getAttribute("aria-live")).toBe("off");
  rerender(<ConversionProgressView progress={{phase:"converting",completed:12,total:24}} elapsed={140}/>);
  expect(bar.value).toBe(12);expect(bar.position).toBe(0.5);
  expect(bar.getAttribute("aria-valuetext")).toBe("12 of 24 sections converted");
  rerender(<ConversionProgressView progress={{phase:"validating",completed:24,total:24}} elapsed={145}/>);
  expect(bar.hasAttribute("value")).toBe(false);expect(screen.getByText("Checking draft rules…")).toBeTruthy();
});

it.each(["classifying", "rewriting", "reviewing"])("uses activity feedback during %s instead of an unrelated section percentage", phase => {
  render(<ConversionProgressView progress={{phase,completed:phase==="classifying"?0:7,total:7}} elapsed={10}/>);
  expect(screen.getByRole("progressbar").hasAttribute("value")).toBe(false);
});

it("shows indeterminate activity before the section count is known and keeps the last value while stopping", () => {
  const {rerender}=render(<ConversionProgressView progress={null} elapsed={0}/>);
  const bar=screen.getByRole("progressbar") as HTMLProgressElement;
  expect(bar.hasAttribute("value")).toBe(false);
  rerender(<ConversionProgressView progress={{phase:"converting",completed:8,total:24}} elapsed={60} stopping/>);
  expect(bar.value).toBe(8);expect(bar.getAttribute("aria-valuetext")).toBe("Stopping conversion…");
});
