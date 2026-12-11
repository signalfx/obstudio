import React from "react";
import type { Conversion } from "./api";

export function ConversionGaps({ conversion }: { conversion: Conversion }) {
  if (conversion.coverage?.completeness !== "partial") return null;
  const units = new Map((conversion.units ?? []).map(unit => [unit.id, unit]));
  const original = new TextEncoder().encode(conversion.original);
  const gaps: { key: string; line?: number; text?: string; reason: string; missing: string[]; failed: boolean; related?: { unit: string; line: number; text: string }[] }[] = [];
  const referenced = new Set<string>();
  for (const outcome of conversion.requirements ?? []) {
    const missing = [...new Set([...(outcome.missing ?? []), ...(outcome.unreadable ?? []), ...(outcome.missingSources ?? [])])];
    const failed = outcome.outcome === "not_processed";
    const unfinishedInstruction = outcome.outcome === "untrusted_instruction" && ((outcome.uncovered?.length ?? 0) > 0 || (!outcome.guidance?.length && !outcome.rules?.length));
    if (!failed && !unfinishedInstruction && !missing.length && !["needs_input", "ambiguous", "unsupported"].includes(outcome.outcome)) continue;
    referenced.add(outcome.unit);
    for (const name of missing) referenced.add(name);
    const unit = units.get(outcome.unit);
    const text = unit?.text ?? (unit && unit.start >= 0 && unit.end <= original.length ? new TextDecoder().decode(original.subarray(unit.start, unit.end)) : undefined);
    gaps.push({key:outcome.unit,line:unit?.line,text,missing,failed,related:outcome.relatedSources,reason:failed
      ? outcome.reason.startsWith("Studio could not finish") ? outcome.reason : "Studio could not produce a valid conversion result for this section. Upload the document again to retry."
      : outcome.reason});
  }
  for (const issue of conversion.issues ?? []) {
    if (!["unreadable", "ambiguous", "unsupported"].includes(issue.kind) || [...referenced].some(name => issue.source === name || issue.source.startsWith(`${name} line `) || issue.source.endsWith(`: ${name}`))) continue;
    const source = issue.source.replace(/^Confluence ri:page:\s*/, "Linked page: ").replace(/^Confluence ri:attachment:\s*/, "Attachment: ").replace(/^Confluence ac:image$/, "Embedded image");
    if (!gaps.some(gap => gap.key === source && gap.reason === issue.reason)) gaps.push({key:source,missing:issue.kind === "unreadable" ? [source] : [],reason:issue.reason,failed:false});
  }
  const hasSections = gaps.length > 0 && gaps.every(gap => gap.line !== undefined);
  const title = !gaps.length ? "Conversion details unavailable"
    : hasSections && gaps.every(gap => !gap.failed && gap.missing.length > 0)
      ? `${gaps.length} ${gaps.length === 1 ? "section needs" : "sections need"} information`
      : `${gaps.length} ${hasSections ? "section" : "item"}${gaps.length === 1 ? " needs" : "s need"} attention`;
  return <section className="rules-notice rules-conversion-gaps" aria-label="Unresolved conversion items">
    <details open>
    <summary>{title}</summary>
    {conversion.coverage && <p>{conversion.coverage.accounted} of {conversion.coverage.units} {conversion.coverage.units === 1 ? "section" : "sections"} processed.</p>}
    {!gaps.length && <p>This older draft has no saved details about its unfinished sections. Upload the original document again to see them.</p>}
    {gaps.length > 0 && <ol>{gaps.map(gap => <li key={gap.key}>
      {gap.line !== undefined && <p className="rules-gap-location">Line {gap.line}{gap.failed ? " · Conversion failed" : ""}</p>}
      {gap.text && !gap.related?.length && <blockquote>{gap.text.length > 480 ? `${gap.text.slice(0,480)}…` : gap.text}</blockquote>}
      <p>{gap.reason}</p>
      {gap.related?.map((source, index) => <div key={`${source.unit}-${index}`}>
        <p className="rules-gap-location">Related text · Line {source.line}</p>
        <blockquote>{source.text}</blockquote>
      </div>)}
      {gap.missing.length > 0 && <div>Missing:<ul>{gap.missing.map(name => <li key={name}>{name}</li>)}</ul></div>}
      {gap.text && !gap.related?.length && gap.text.length > 480 && <details><summary>Show full section</summary><pre>{gap.text}</pre></details>}
    </li>)}</ol>}
    </details>
  </section>;
}
