// @vitest-environment happy-dom
import React from "react";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it } from "vitest";
import type { Conversion } from "./api";
import { ConversionGaps } from "./ConversionGaps";

afterEach(cleanup);
function result(): Conversion {
  return {original:"Follow the approved service contract.",yaml:"",status:"needs_review",diagnostics:[],
    coverage:{units:1,accounted:1,completeness:"partial",byOutcome:{needs_input:1}},
    units:[{id:"source-1",line:9,start:0,end:37,text:"Follow the approved service contract."}],
    requirements:[{unit:"source-1",outcome:"needs_input",rules:[],guidance:["R1"],uncovered:[],missing:["Approved service contract"],reason:"The required contract was not provided."}],
    issues:[{kind:"unreadable",source:"Approved service contract",reason:"Required content was not supplied"}]};
}

it.each([false,true])("shows unfinished excluded-instruction details with uncovered text (%s)", uncovered=>{
 const data=result();data.issues=[];
 data.requirements![0]={unit:"source-1",outcome:"untrusted_instruction",rules:[],guidance:uncovered?["R1"]:[],uncovered:uncovered?["Telemetry obligation remains unread"]:[],missing:[],reason:"The section mixes a converter command with an unresolved telemetry requirement."};
 render(<ConversionGaps conversion={data}/>);
 expect(screen.getByText("Line 9")).toBeTruthy();
 expect(screen.getByText("Follow the approved service contract.")).toBeTruthy();
 expect(screen.getByText(data.requirements![0].reason)).toBeTruthy();
});

it("shows the exact clause, its location and missing reference without duplicating it",()=>{
  render(<ConversionGaps conversion={result()}/>);
  expect(screen.getByText("1 section needs information")).toBeTruthy();
  expect(screen.getByText("1 of 1 section processed.")).toBeTruthy();
  expect(screen.getByText("Line 9")).toBeTruthy();
  expect(screen.getByText("Follow the approved service contract.")).toBeTruthy();
  expect(screen.getAllByText("Approved service contract")).toHaveLength(1);
});

it("distinguishes internal conversion failure from a source ambiguity",()=>{
  const data=result();data.requirements![0]={...data.requirements![0],outcome:"not_processed",missing:[],reason:"invalid_json"};data.issues=[];
  render(<ConversionGaps conversion={data}/>);
  expect(screen.getByText("Line 9 · Conversion failed")).toBeTruthy();
  expect(screen.getByText(/Studio could not produce a valid conversion result/)).toBeTruthy();
  expect(screen.queryByText("invalid_json")).toBeNull();
});

it("recovers exact Unicode text from saved byte offsets and lets long sections expand",async()=>{
  const data=result();const text="日本語の条件 "+"keep this requirement ".repeat(40);
  data.original="前置き\n"+text;data.units=[{id:"source-1",line:2,start:new TextEncoder().encode("前置き\n").length,end:new TextEncoder().encode(data.original).length}];
  render(<ConversionGaps conversion={data}/>);
  expect(screen.getByText(/日本語の条件/,{selector:"blockquote"})).toBeTruthy();
  await userEvent.click(screen.getByText("Show full section"));
  expect(screen.getByText(/日本語の条件/,{selector:"pre"}).textContent).toBe(text);
});

it("identifies unread embedded content and handles older drafts without saved detail",()=>{
  const data=result();data.requirements=[];data.issues=[{kind:"unreadable",source:"Confluence ac:image",reason:"Image content was not read"}];
  const {rerender}=render(<ConversionGaps conversion={data}/>);
  expect(screen.getByText("Embedded image")).toBeTruthy();
  rerender(<ConversionGaps conversion={{...data,issues:[]}}/>);
  expect(screen.getByText("Conversion details unavailable")).toBeTruthy();
  expect(screen.getByText(/This older draft has no saved details/)).toBeTruthy();
});

it("shows both conflicting source passages and the specific question",async()=>{
  const data=result();data.issues=[];
  data.requirements![0]={...data.requirements![0],outcome:"ambiguous",missing:[],reason:"Which configuration source takes precedence?",relatedSources:[
    {unit:"source-1",line:9,text:"The table lists shared defaults as the final override."},
    {unit:"source-2",line:18,text:"Service values override shared defaults."},
  ]};
  render(<ConversionGaps conversion={data}/>);
  expect(screen.getByText("Which configuration source takes precedence?")).toBeTruthy();
  expect(screen.getByText("Related text · Line 18")).toBeTruthy();
  expect(screen.getAllByRole("blockquote")).toHaveLength(2);
  expect(screen.getByText("Service values override shared defaults.")).toBeTruthy();
  expect(screen.queryByText("Follow the approved service contract.")).toBeNull();
  await userEvent.click(screen.getByText("1 section needs attention"));
  expect(screen.getByText("1 section needs attention").parentElement?.hasAttribute("open")).toBe(false);
});

it.each(["omitted", "null"])("keeps legacy unfinished instructions visible with %s empty collections", shape => {
  const data = result();
  data.issues = [];
  const outcome = { unit: "source-1", outcome: "untrusted_instruction", reason: "The requirement is unresolved.", ...(shape === "null" ? { rules: null, uncovered: null, missing: null } : {}) };
  data.requirements = JSON.parse(JSON.stringify([outcome]));
  render(<ConversionGaps conversion={data} />);
  expect(screen.getByText("1 section needs attention")).toBeTruthy();
  expect(screen.getByText("The requirement is unresolved.")).toBeTruthy();
  expect(screen.getByText("Follow the approved service contract.")).toBeTruthy();
});
