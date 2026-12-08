import React, { useEffect, useState } from "react";
import { rulesRequest, type ConversionModelCatalog } from "./api";

export function ModelSelector({ agent, value, onChange, onBlockedChange, effort = "", onEffortChange, disabled = false }: {
  agent: string;
  value: string;
  onChange(value: string): void;
  onBlockedChange(blocked: boolean): void;
  effort?: string;
  onEffortChange?(value: string): void;
  disabled?: boolean;
}) {
  const [catalogs, setCatalogs] = useState<Record<string, ConversionModelCatalog>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [retry, setRetry] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setLoading(true);
    setError("");
    const timer = window.setTimeout(() => {
      if (!active) return;
      setLoading(false);
      setError("Models could not be loaded.");
      controller.abort();
    }, 25_000);
    void rulesRequest<ConversionModelCatalog>("models", { agent }, controller.signal).then(result => {
      if (!active || controller.signal.aborted) return;
      if (result.agent !== agent || !Array.isArray(result.models) || result.models.some(option => typeof option.id !== "string" || typeof option.name !== "string" || (option.efforts !== undefined && (!Array.isArray(option.efforts) || option.efforts.some(level => typeof level.id !== "string" || typeof level.name !== "string"))))) throw new Error("Invalid coding-agent model list");
      setCatalogs(current => ({ ...current, [agent]: result }));
    }).catch(() => {
      if (active && !controller.signal.aborted) setError("Models could not be loaded.");
    }).finally(() => {
      if (active && !controller.signal.aborted) {
        window.clearTimeout(timer);
        setLoading(false);
      }
    });
    return () => { active = false; window.clearTimeout(timer); controller.abort(); };
  }, [agent, retry]);
  const current = catalogs[agent];
  const missing = Boolean(value && current && !current.models.some(option => option.id === value));
  const model = current?.models.find(option => option.id === value);
  const efforts = model?.efforts ?? [];
  const defaultEffort = efforts.some(option => option.id === "medium") ? "medium"
    : efforts.find(option => option.id === model?.defaultEffort)?.id ?? "";
  useEffect(() => {
    if (!disabled && value && !missing && !effort && defaultEffort && onEffortChange) onEffortChange(defaultEffort);
  }, [disabled, value, missing, effort, defaultEffort, onEffortChange]);
  const effortMissing = Boolean(value && effort && current && !missing && !efforts.some(option => option.id === effort));
  const blocked = !value || missing || effortMissing || Boolean(onEffortChange && efforts.length > 0 && !effort);
  useEffect(() => { onBlockedChange(blocked); }, [blocked, onBlockedChange]);
  return <div className="rules-model-selector">
    <label className="rules-field">Model
      <select value={value} disabled={disabled} aria-busy={loading} onFocus={() => { if (!disabled && !loading) setRetry(value => value + 1); }} onChange={event => onChange(event.target.value)}>
        <option value="" disabled>{loading && !current ? "Loading models…" : "Select model"}</option>
        {value && !current?.models.some(option => option.id === value) && <option value={value}>{value}</option>}
        {current?.models.map(option => <option key={option.id} value={option.id}>{option.name}</option>)}
      </select>
    </label>
    {onEffortChange && value && !missing && (efforts.length > 0 || effort) && <label className="rules-field rules-effort-field">Effort
      <select value={effort || defaultEffort} disabled={disabled} onChange={event => onEffortChange(event.target.value)}>
        {!effort && !defaultEffort && <option value="" disabled>Select effort</option>}
        {effort && current && efforts.length === 0 && <option value="">Clear effort</option>}
        {effort && !efforts.some(option => option.id === effort) && <option value={effort}>{effort}</option>}
        {efforts.map(option => <option key={option.id} value={option.id}>{option.name}</option>)}
      </select>
    </label>}
    {missing && <p role="alert" className="rules-error">This model is no longer listed. Choose another model.</p>}
    {effortMissing && <p role="alert" className="rules-error">Choose an effort supported by this model.</p>}
    {error && <div className="rules-model-error"><span className="rules-file-help">{error}</span><button type="button" disabled={disabled} onClick={() => setRetry(value => value + 1)}>Retry models</button></div>}
  </div>;
}
