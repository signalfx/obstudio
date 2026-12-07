import React from "react";
import { conversionProgressText, type ConversionProgress } from "./api";

export function ConversionProgressView({ progress, elapsed, stopping = false }: {
  progress: ConversionProgress | null;
  elapsed: number;
  stopping?: boolean;
}) {
  const total = progress?.total ?? 0;
  const completed = Math.min(total, Math.max(0, progress?.completed ?? 0));
  const hasSectionProgress = progress?.phase === "converting" && total > 0;
  const label = stopping ? "Stopping conversion…" : conversionProgressText(progress);
  return <div className="rules-conversion-progress">
    <progress
      aria-label="Document conversion progress"
      aria-valuetext={label}
      max={total > 0 ? total : 1}
      value={hasSectionProgress ? completed : undefined}
    />
    <div className="rules-conversion-caption">
      <span aria-live="polite" aria-atomic="true">{label}</span>
      <span aria-live="off"> · {Math.floor(elapsed / 60)}:{String(elapsed % 60).padStart(2, "0")} elapsed</span>
    </div>
  </div>;
}
