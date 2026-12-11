import React, { useEffect, useRef, useState } from "react";
import { readObserverViewState, saveObserverFile, writeObserverViewState } from "../host/transport";
import { conversionRequest, type ConversionProgress, rulesRequest, RulesRequestError, type Conversion, type RulesDocument, type RulesSourceConfig } from "./api";
import { diagnosticText, readRulesImport, type SourceDocument } from "./imports";
import { YamlEditor, type YamlEditorHandle } from "./YamlEditor";
import { ModelSelector } from "./ModelSelector";
import { ConversionGaps } from "./ConversionGaps";
import { ConversionProgressView } from "./ConversionProgressView";
import { RulesSourceSettings } from "./RulesSourceSettings";
import "./rules.css";

interface RulesDraft {
  version: 1;
  studioFolder?: string;
  yaml: string;
  saved: string;
  savedHash: string;
  remoteSaved?: string;
  source: SourceDocument | null;
  conversion: Conversion | null;
  agent?: string;
  models?: Record<string, string>;
  efforts?: Record<string, string>;
  localImport?: boolean;
}
function recoverDraft(value: unknown): RulesDraft | null {
  if (!value || typeof value !== "object") return null;
  const draft = value as RulesDraft;
  if (
    draft.version !== 1 ||
    typeof draft.yaml !== "string" ||
    typeof draft.saved !== "string" ||
    typeof draft.savedHash !== "string"
  )
    return null;
  if (
    draft.source &&
    (typeof draft.source.name !== "string" ||
      typeof draft.source.content !== "string" ||
      !["md", "html", "adf", "text", "pdf", "docx"].includes(draft.source.format) ||
      (["pdf", "docx"].includes(draft.source.format) && typeof draft.source.data !== "string"))
  )
    return null;
  if (
    draft.conversion &&
    (typeof draft.conversion.original !== "string" ||
      typeof draft.conversion.yaml !== "string" ||
      typeof draft.conversion.status !== "string")
  )
    return null;
  if (draft.agent !== undefined && !["codex", "claude-code"].includes(draft.agent)) return null;
  if (draft.models !== undefined && (!draft.models || typeof draft.models !== "object" || Object.values(draft.models).some(value => typeof value !== "string"))) return null;
  if (draft.efforts !== undefined && (!draft.efforts || typeof draft.efforts !== "object" || Object.values(draft.efforts).some(value => typeof value !== "string"))) return null;
  if (draft.remoteSaved !== undefined && typeof draft.remoteSaved !== "string") return null;
  if (draft.localImport !== undefined && typeof draft.localImport !== "boolean") return null;
  if (draft.studioFolder !== undefined && typeof draft.studioFolder !== "string") return null;
  return draft;
}

export function RulesTab({ active = true }: { active?: boolean }): React.ReactElement {
  const [rulesDocument, setRulesDocument] = useState<RulesDocument | null>(null);
  const [yaml, setYAML] = useState("");
  const [saved, setSaved] = useState("");
  const [remoteSaved, setRemoteSaved] = useState<string | undefined>();
  const pendingRemoteFeedback = useRef(false);
  const [localImport, setLocalImport] = useState(false);
  const [savedHash, setSavedHash] = useState<string | null>(null);
  const [draftStudioFolder, setDraftStudioFolder] = useState<string | undefined>();
  const [editorView, setEditorView] = useState<"yaml" | "document">("yaml");
  const [diagnostics, setDiagnostics] = useState<RulesDocument["diagnostics"]>([]);
  const [busy, setBusy] = useState("Loading rules…");
  const [error, setError] = useState("");
  const [message, setMessage] = useState("");
  const [saveSucceeded, setSaveSucceeded] = useState(false);
  const [reload, setReload] = useState(false);
  const [pending, setPending] = useState<(() => Promise<void>) | null>(null);
  const [source, setSource] = useState<SourceDocument | null>(null);
  const [agent, setAgent] = useState("codex");
  const [models, setModels] = useState<Record<string, string>>({});
  const [efforts, setEfforts] = useState<Record<string, string>>({});
  const [modelBlocked, setModelBlocked] = useState(true);
  const model = models[agent] ?? "";
  const effortKey = `${agent}:${model}`;
  const effort = efforts[effortKey] ?? efforts[`${agent}:`] ?? "";
  const [conversion, setConversion] = useState<Conversion | null>(null);
  const [agentDraft, setAgentDraft] = useState<Conversion | null>(null);
  const [convertingSince, setConvertingSince] = useState<number | null>(null);
  const [elapsed, setElapsed] = useState(0);
  const conversionAbort = useRef<AbortController | null>(null);
  const operationInFlight = useRef(false);
  const [draftRecoveryError, setDraftRecoveryError] = useState("");
  const pickerRef = useRef<HTMLInputElement>(null);
  const [conversionProgress, setConversionProgress] = useState<ConversionProgress | null>(null);
  const cancelConversionRef = useRef<HTMLButtonElement>(null);
  const keepRef = useRef<HTMLButtonElement>(null);
  const editorRef = useRef<YamlEditorHandle>(null);
  const pendingFocus = useRef<HTMLElement | null>(null);
  const sourceDecision = useRef<((replace: boolean) => void) | null>(null);
  const documentRef = useRef<HTMLHeadingElement>(null);
  const documentTabRef = useRef<HTMLButtonElement>(null);
  const [focusTarget, setFocusTarget] = useState<"editor" | "document" | null>(null);
  const dirty = source === null && (yaml !== saved || localImport);
  const saveLocalCopy = !localImport && rulesDocument?.sourceConfig?.mode === "remote";
  const selectedView = source || conversion ? editorView : "yaml";
  const hasYAML = Boolean(yaml.trim());
  const saving = busy === "Saving rules…";
  const showSaved = saveSucceeded && !dirty;
  const stoppingConversion = busy === "Stopping conversion…";
  const draftStudioMismatch = Boolean(draftStudioFolder && rulesDocument?.setup?.studioFolder && draftStudioFolder !== rulesDocument.setup.studioFolder);

  function clearFeedback() {
    setError("");
    setMessage("");
    setSaveSucceeded(false);
  }
  async function perform(label: string, action: () => Promise<void>) {
    if (operationInFlight.current) return;
    operationInFlight.current = true;
    setBusy(label);
    clearFeedback();
    try {
      await action();
    } catch (cause) {
      setMessage("");
      const detail =
        cause instanceof Error ? cause.message : "This action could not finish. Try again.";
      setError(
        label === "Saving rules…"
          ? `Studio could not confirm the save. Your edits are still here. ${detail}`
          : detail,
      );
      if (cause instanceof RulesRequestError && cause.status === 409) setReload(true);
    } finally {
      setBusy("");
      operationInFlight.current = false;
    }
  }
  function applySaved(next: RulesDocument) {
 setRulesDocument(next);
    const text = next.exists ? next.yaml : "";
    setYAML(text);
    setSaved(text);
    setRemoteSaved(next.sourceConfig?.mode === "remote" ? text : undefined);
    pendingRemoteFeedback.current = false;
    setLocalImport(false);
    setSavedHash(next.localHash ?? (next.exists ? next.hash : ""));
    setDraftStudioFolder(next.setup?.studioFolder);
    setEditorView("yaml");
    setDiagnostics(next.diagnostics);
    setConversion(null);
    setSource(null);

    setReload(false);
    setSaveSucceeded(false);
  }
  function beginDraftReplacement(): { saved: string; source: null } {
    if (rulesDocument) applySaved(rulesDocument);
    return { saved: rulesDocument?.exists ? rulesDocument.yaml : "", source: null };
  }
  function applyLoaded(next: RulesDocument, state: unknown) {
    const recovered = recoverDraft(state);
    applySaved(next);
    if (new URLSearchParams(window.location.search).get("setup") === "editor") setFocusTarget("editor");
    if (recovered) {
      setAgent(recovered.agent ?? "codex");
      setModels(recovered.models ?? {});
      setEfforts(recovered.efforts ?? {});
      setYAML(recovered.yaml as string);
      setLocalImport(recovered.localImport ?? false);
      setSaved(recovered.saved as string);
      setRemoteSaved(recovered.remoteSaved ?? (next.sourceConfig?.mode === "remote" ? recovered.saved : undefined));
      setSavedHash(recovered.savedHash as string);
      setDraftStudioFolder(recovered.studioFolder ?? next.setup?.studioFolder);
      setSource(recovered.source ?? null);
      setConversion(recovered.conversion ?? null);
      setEditorView(recovered.conversion?.status === "no_requirements" ? "document" : "yaml");
      setDiagnostics([]);
      const changed = recovered.savedHash !== (next.localHash ?? (next.exists ? next.hash : "")) ||
        (recovered.remoteSaved ?? recovered.saved) !== (next.exists ? next.yaml : "");
      const differentStudio = Boolean(recovered.studioFolder && next.setup?.studioFolder && recovered.studioFolder !== next.setup.studioFolder);
      setReload(changed || differentStudio);
      let notice = "Draft restored.";
      if (differentStudio) notice = "Draft belongs to another Studio. Download your edits or reload this Studio's saved rules.";
      else if (changed) notice = "Draft restored. Saved rules changed while this editor was closed; download your edits before reloading.";
      setMessage(notice);
    }
  }
  async function loadRules(current: () => boolean = () => true, announce = false) {
    const [next, state] = await Promise.all([
      rulesRequest<RulesDocument>(),
      readObserverViewState("organization-rules-draft"),
    ]);
    if (current()) {
      applyLoaded(next, state);
      if (announce && !recoverDraft(state)) setMessage("Saved rules loaded.");
    }
  }
  useEffect(() => {
    let current = true;
    loadRules(() => current)
      .catch((cause: Error) => {
        if (current) {
          setError(cause.message);
          setReload(true);
        }
      })
      .finally(() => {
        if (current) setBusy("");
      });
    return () => {
      current = false;
    };
  }, []);
  useEffect(() => {
    if (savedHash === null) return;
    let current = true;
    const snapshot =
      dirty || source || (conversion && !pendingRemoteFeedback.current)
        ? {
            version: 1,
            ...(draftStudioFolder ? { studioFolder: draftStudioFolder } : {}),
            yaml,
            saved,
            savedHash,
            ...(remoteSaved !== undefined ? { remoteSaved } : {}),
            agent,
            models,
            efforts,
            ...(localImport ? { localImport: true } : {}),
            source,
            conversion: conversion && !pendingRemoteFeedback.current
              ? {
                  original: conversion.original,
                  yaml: "",
                  status: conversion.status,
                  coverage: conversion.coverage,
                  issues: conversion.issues,
                  diagnostics: conversion.diagnostics,
                  units: conversion.units?.map(({id,line,start,end}) => ({id,line,start,end})),
                  requirements: conversion.requirements,
                }
              : null,
          }
        : null;
    void writeObserverViewState("organization-rules-draft", snapshot).then((stored) => {
      if (current)
        setDraftRecoveryError(
          stored
            ? ""
            : "Draft recovery is unavailable. Save or download your edits before closing Studio.",
        );
    });
    return () => {
      current = false;
    };
  }, [yaml, saved, savedHash, draftStudioFolder, remoteSaved, source, conversion, dirty, agent, models, efforts, localImport]);
  useEffect(() => {
    if (busy || pending || !focusTarget) return;
    const frame = window.requestAnimationFrame(() => {
      (focusTarget === "document"
        ? (documentRef.current ?? documentTabRef.current)
        : editorRef.current
      )?.focus();
      setFocusTarget(null);
    });
    return () => window.cancelAnimationFrame(frame);
  }, [busy, pending, focusTarget]);
  useEffect(() => {
    if (!active) return;
    let current = true;
    const probe = () => {
      void rulesRequest<Conversion | null>("conversion")
        .then((next) => {
          if (current) setAgentDraft(next?.yaml.trim() ? next : null);
        })
        .catch(() => {
          /* An unavailable optional draft leaves file upload usable. */
        });
    };
    probe();
    window.addEventListener("focus", probe);
    return () => {
      current = false;
      window.removeEventListener("focus", probe);
    };
  }, [active]);
  useEffect(() => {
    if (!conversion || conversion.requirements || !agentDraft?.requirements ||
        conversion.original !== agentDraft.original ||
        JSON.stringify(conversion.coverage) !== JSON.stringify(agentDraft.coverage)) return;
    setConversion(current => current ? { ...current, units: agentDraft.units,
      requirements: agentDraft.requirements, issues: agentDraft.issues, diagnostics: agentDraft.diagnostics } : current);
  }, [conversion, agentDraft]);
  useEffect(() => {
    const listener = (event: BeforeUnloadEvent) => {
      if (dirty) {
        event.preventDefault();
        event.returnValue = "";
      }
    };
    window.addEventListener("beforeunload", listener);
    return () => window.removeEventListener("beforeunload", listener);
  }, [dirty]);
  useEffect(() => {
    if (!pending) return;
    const frame = window.requestAnimationFrame(() => keepRef.current?.focus());
    return () => window.cancelAnimationFrame(frame);
  }, [pending]);
  useEffect(() => {
    if (convertingSince === null) {
      setElapsed(0);
      return;
    }
    const timer = window.setInterval(
      () => setElapsed(Math.floor((Date.now() - convertingSince) / 1000)),
      1000,
    );
    return () => window.clearInterval(timer);
  }, [convertingSince]);
  useEffect(() => {
    if (convertingSince !== null) cancelConversionRef.current?.focus();
  }, [convertingSince]);

  function replace(action: () => Promise<void>) {
    if (dirty) {
      pendingFocus.current = window.document.activeElement as HTMLElement;
      setPending(() => action);
    } else void perform("Opening file…", action);
  }
  function restoreFocus() {
    if (
      pendingFocus.current?.isConnected &&
      !pendingFocus.current.hidden &&
      pendingFocus.current.matches("button, input, textarea, select, a[href], [tabindex]") &&
      !pendingFocus.current.hasAttribute("disabled")
    )
      pendingFocus.current.focus();
    else editorRef.current?.focus();
  }
  async function openConversion(next: Conversion, localFile = false, replacement?: { saved: string; source: SourceDocument | null }) {
    const baseline = replacement?.saved ?? saved;
    const original = replacement ? replacement.source : source;
    pendingRemoteFeedback.current = false;
    setLocalImport(localFile && next.status !== "no_requirements");
    const text = next.status === "no_requirements" ? baseline : next.yaml;
    setYAML(text);
    const unfinished = next.status !== "no_requirements" && (!text.trim() ||
      (next.requirements !== undefined && !next.requirements.some(outcome => outcome.rules?.length || outcome.guidance?.length)));
    setSource(
      unfinished
        ? (original ?? { name: "Document", format: "text", content: next.original, issues: [] })
        : null,
    );
    setConversion(next);
    setEditorView(next.status === "no_requirements" ? "document" : "yaml");

    setDiagnostics([]);
    setAgentDraft(null);
    if (next.status === "no_requirements") {
      setFocusTarget("document");
      setMessage("No telemetry requirements were found. Your saved rules are unchanged.");
    } else if (unfinished) {
      setYAML(baseline);
      setMessage("Conversion is unfinished. Try converting the document again.");
      setFocusTarget("document");
    } else {
      const checked = await rulesRequest<RulesDocument>("validate", {
        yaml: text,
      });
      setDiagnostics(checked.diagnostics);
      setMessage(next.coverage?.completeness === "partial" ? "Draft opened." : "Draft ready. Review rules before saving.");
      setFocusTarget("editor");
    }
  }
  function confirmSourceChange(): Promise<boolean> | boolean {
    if (!dirty && !stageDocument) return true;
    pendingFocus.current = window.document.activeElement as HTMLElement;
    return new Promise(resolve => {
      sourceDecision.current = resolve;
      setPending(() => async () => {});
    });
  }
  function cancelPending() {
    setPending(null);
    sourceDecision.current?.(false);
    sourceDecision.current = null;
    restoreFocus();
  }
  async function selectRulesSource(config: RulesSourceConfig, signal?: AbortSignal, report?: (progress: ConversionProgress) => void) {
    const next = signal
      ? await conversionRequest<RulesDocument>("source", config, signal, report ?? (() => {}))
      : await rulesRequest<RulesDocument>("source", config);
    if (next.sourceError) {
      if (next.conversion?.yaml.trim()) {
        const replacement = beginDraftReplacement();
        setDraftStudioFolder(next.setup?.studioFolder ?? rulesDocument?.setup?.studioFolder);
        await openConversion(next.conversion, false, replacement);
        throw new Error(`Draft opened. ${next.sourceError}`);
      }
      if (next.conversion) {
        pendingRemoteFeedback.current = true;
        setConversion(next.conversion);
      }
      throw new RulesRequestError(next.sourceError, 422, next.setup?.status);
    }
    applySaved(next);
    setMessage(config.mode === "local" ? "Local rules selected." : "Rules loaded.");
  }
  async function save() {
    if (draftStudioMismatch) return;
    const next = await rulesRequest<RulesDocument>("validate", { yaml });
    setDiagnostics(next.diagnostics);
    if (next.diagnostics.length) {
      setMessage("Rules were not saved. Fix the validation errors below.");
      return;
    }
    const result = await rulesRequest<RulesDocument>("save", {
      yaml,
      expectedHash: savedHash,
      ...(localImport ? { selectLocal: true } : {}),
    });
    setDiagnostics(result.diagnostics);
    if (!result.diagnostics.length) {
      if (localImport) {
        applySaved(result);
      } else {
        setRulesDocument(current => ({ ...current, ...result, ...(current?.sourceConfig?.mode === "remote" ? { localHash: result.hash } : {}) }));
        setYAML(result.yaml);
        setSaved(result.yaml);
        setSavedHash(result.hash);
        setReload(false);
      }
      setMessage(saveLocalCopy ? "Local copy saved. Update the repository to change shared rules." : "Rules saved.");
      setSaveSucceeded(true);
    } else {
      setMessage("Rules were not saved. Fix the validation errors below.");
    }
  }
  async function convert() {
    if (!source || !model || modelBlocked) return;
    const controller = new AbortController();
    conversionAbort.current = controller;
    setConversionProgress(null);
    setConvertingSince(Date.now());
    let result: Conversion | undefined;
    try {
      result = await conversionRequest<Conversion>("convert", { agent, source, ...(model ? { model } : {}), ...(effort ? { effort } : {}) }, controller.signal, setConversionProgress);
    } catch (cause) {
      if (!(cause instanceof DOMException && cause.name === "AbortError")) throw cause;
    } finally {
      conversionAbort.current = null;
      setConvertingSince(null);
    }
    if (controller.signal.aborted) {
      setMessage("Conversion stopped. Your document is ready to retry.");
      setFocusTarget("document");
    } else if (result) await openConversion(result, localImport);
  }
  function cancelConversion() {
    const controller = conversionAbort.current;
    if (!controller || controller.signal.aborted) return;
    setBusy("Stopping conversion…");
    controller.abort();
  }
  const stageDocument = source !== null;
  const canSave = hasYAML && !stageDocument && savedHash !== null && !draftStudioMismatch;

  const fileActions = (
    <div className="rules-file-actions" hidden={!hasYAML || stageDocument}>
        <div className="rules-toolbar-save">
          {hasYAML && !stageDocument && (
            <button
              disabled={Boolean(busy)}
              onClick={() =>
                void perform("Downloading rules…", async () => {
                  const result = await saveObserverFile("rules.yaml", yaml);
                  setMessage(
                    result === "saved"
                      ? "Rules file downloaded."
                      : result === "cancelled"
                        ? "Download cancelled."
                        : "Download started.",
                  );
                })
              }
            >
              Download
            </button>
          )}
          {hasYAML && !stageDocument && (
            <button
              className="rules-save"
              data-state={saving ? "saving" : showSaved ? "saved" : "idle"}
              aria-disabled={Boolean(busy) || !canSave || !dirty}
              aria-busy={saving}
              onClick={() => {
                if (!busy && canSave && dirty) void perform("Saving rules…", save);
              }}
            >
              {showSaved && !saving && <span aria-hidden="true">✓</span>}
              {saving ? "Saving…" : showSaved ? "Saved" : saveLocalCopy ? "Save local copy" : "Save rules"}
            </button>
          )}
        </div>
    </div>
  );

  return (
    <section
      id="panel-rules"
      role="tabpanel"
      aria-labelledby="tab-rules"
      className="rules-workspace"
    >
      <div className="rules-heading">
        <div>
          <h1>Organization standards</h1>
        </div>
      </div>
        <input
          ref={pickerRef}
          aria-label="Choose file"
          type="file"
          hidden
          accept=".yaml,.yml,.json,.txt,.md,.markdown,.html,.htm,.pdf,.docx"
          onChange={(event) => {
            const file = event.target.files?.[0];
            event.target.value = "";
            if (file)
              replace(async () => {
                const incoming = await readRulesImport(file);
                const useLocalRules = rulesDocument?.sourceConfig?.mode === "remote";
                if (incoming.kind === "rules") {
                  const checked = await rulesRequest<RulesDocument>("validate", {
                    yaml: incoming.yaml,
                  });
                  beginDraftReplacement();
                  setLocalImport(useLocalRules);
                  setConversion(null);
                  setEditorView("yaml");
                  setYAML(incoming.yaml);
                  setSource(null);
                  setDiagnostics(checked.diagnostics);
                  setMessage(incoming.yaml === (rulesDocument?.exists ? rulesDocument.yaml : saved) && !useLocalRules
                    ? "These rules are already saved."
                    : `${incoming.name} opened. Save to use these rules.`);
                  setFocusTarget("editor");
                } else {
                  beginDraftReplacement();
                  setLocalImport(useLocalRules);
                  setConversion(null);

                  setDiagnostics([]);
                  setSource(incoming.source);
                  setEditorView("yaml");
                  setMessage("");
                  setFocusTarget("document");
                }
              });
          }}
        />
      <RulesSourceSettings actions={fileActions} onChooseFile={() => pickerRef.current?.click()} document={rulesDocument} busy={Boolean(busy)} beforeSelect={confirmSourceChange} onSelect={selectRulesSource} onCancel={() => {
        if (pendingRemoteFeedback.current) {
          pendingRemoteFeedback.current = false;
          setConversion(null);
          setEditorView("yaml");
        }
      }} onLoadingChange={loading => {
        operationInFlight.current = loading;
        setBusy(loading ? "Loading rules source…" : "");
        if (loading) clearFeedback();
      }} />
      <div className="rules-editor-workspace">
      <div
        className={`rules-feedback${saving || (showSaved && rulesDocument?.sourceConfig?.mode !== "remote") ? " rules-sr-only" : ""}`}
        data-state={showSaved ? "saved" : undefined}
        role="status"
        aria-live="polite"
        aria-atomic="true"
      >
        {convertingSince !== null || busy === "Loading rules source…" ? "" : busy || message}
      </div>
      {convertingSince !== null && (
        <div className="rules-conversion-controls" role="group" aria-label="Conversion controls">
          <ConversionProgressView progress={conversionProgress} elapsed={elapsed} stopping={stoppingConversion} />
          <button ref={cancelConversionRef} aria-disabled={stoppingConversion} onClick={cancelConversion}>
            Cancel conversion
          </button>
        </div>
      )}
      {conversion && <ConversionGaps conversion={conversion} />}
      {draftRecoveryError && (
        <p className="rules-notice" role="status">
          {draftRecoveryError}
        </p>
      )}
      {error && (
        <div role="alert" className="rules-notice rules-error">
          {error}
        </div>
      )}
      {reload && (
        <button
          disabled={Boolean(busy)}
          onClick={() =>
            replace(async () => {
              if (savedHash === null) await loadRules(() => true, true);
              else {
                applySaved(await rulesRequest<RulesDocument>());
                setMessage("Saved rules loaded.");
              }
              setFocusTarget("editor");
            })
          }
        >
          {savedHash === null ? "Retry loading rules" : "Reload saved rules"}
        </button>
      )}
      {agentDraft && !stageDocument && (!conversion ||
        agentDraft.original !== conversion.original || agentDraft.yaml !== conversion.yaml ||
        agentDraft.status !== conversion.status) && (
        <div className="rules-notice rules-agent-draft">
          <span>Your coding agent has a conversion draft ready.</span>
          <button
            disabled={Boolean(busy)}
            onClick={() => replace(async () => {
              const replacement = beginDraftReplacement();
              await openConversion(agentDraft, false, replacement);
            })}
          >
            Review draft
          </button>
        </div>
      )}
      {stageDocument && (
        <div className="rules-document-import">
          <div>
            <h2 ref={documentRef} tabIndex={-1}>
              {source.name}
            </h2>
          </div>
          <div className="rules-convert-actions">
            <label className="rules-field">
              Coding agent
              <select
                value={agent}
                disabled={Boolean(busy)}
                onChange={(event) => { setAgent(event.target.value); clearFeedback(); }}
              >
                <option value="codex">Codex</option>
                <option value="claude-code">Claude Code</option>
              </select>
            </label>
            <ModelSelector agent={agent} value={model} effort={effort} onEffortChange={value => { setEfforts(current => ({ ...current, [effortKey]: value })); clearFeedback(); }} disabled={Boolean(busy)} onBlockedChange={setModelBlocked} onChange={value => { setModels(current => ({ ...current, [agent]: value })); clearFeedback(); }} />
            {convertingSince === null && (
              <>
              <button
                disabled={Boolean(busy)}
                onClick={() => {
                  setSource(null);
                  setLocalImport(false);
                  setYAML(saved);
                  setConversion(null);
                  clearFeedback();
                  setFocusTarget("editor");
                }}
              >
                Cancel import
              </button>
              <button
                className="rules-save"
                disabled={Boolean(busy) || !model || modelBlocked}
                onClick={() => void perform("Converting document…", convert)}
              >
                Convert to rules
              </button>
              </>
            )}
          </div>
        </div>
      )}
        <>
          {diagnostics.length > 0 && (
            <div role="alert" className="rules-notice rules-error">
              <h2>Check these rules</h2>
              <ul aria-label="Validation errors">
                {diagnostics.map((item, index) => (
                  <li key={index}>{diagnosticText(item)}</li>
                ))}
              </ul>
            </div>
          )}
          <div
            className="rules-view-tabs"
            role="tablist"
            aria-label="Rules views"
            onKeyDown={(event) => {
              if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return;
              const tabs = Array.from(
                event.currentTarget.querySelectorAll<HTMLButtonElement>(
                  '[role="tab"]:not(:disabled)',
                ),
              );
              const index = tabs.indexOf(window.document.activeElement as HTMLButtonElement);
              const next =
                event.key === "Home"
                  ? 0
                  : event.key === "End"
                    ? tabs.length - 1
                    : (index + (event.key === "ArrowLeft" ? -1 : 1) + tabs.length) % tabs.length;
              event.preventDefault();
              tabs[next]?.click();
              tabs[next]?.focus();
            }}
          >
            <button
              role="tab"
              id="rules-yaml-tab"
              aria-controls={
                conversion?.status === "no_requirements" ? undefined : "rules-yaml-view"
              }
              aria-selected={selectedView === "yaml"}
              tabIndex={selectedView === "yaml" ? 0 : -1}
              onClick={() => {
                setFocusTarget(null);
                setEditorView("yaml");
              }}
            >
              Rules YAML
            </button>
            {(source || conversion) && (
              <button
                role="tab"
                id="rules-document-tab"
                ref={documentTabRef}
                aria-controls="rules-document-view"
                aria-selected={selectedView === "document"}
                tabIndex={selectedView === "document" ? 0 : -1}
                onClick={() => {
                  setFocusTarget(null);
                  setEditorView("document");
                }}
              >
                Original document
              </button>
            )}
            {rulesDocument?.sourceConfig?.mode === "remote" && <span className="rules-editor-note">Runs use repository rules · Edits stay local</span>}
          </div>
          <div
            role="tabpanel"
            id="rules-yaml-view"
            aria-labelledby="rules-yaml-tab"
            hidden={selectedView !== "yaml"}
            className="rules-field rules-editor"
            aria-busy={Boolean(busy)}
          >
            <YamlEditor
              ref={editorRef}
              value={yaml}
              disabled={Boolean(busy) || stageDocument}
              visible={selectedView === "yaml"}
              onChange={(value) => {
                setYAML(value);
                setDiagnostics([]);
                clearFeedback();
              }}
            />
            <span id="rules-yaml-help" className="rules-file-help">
              YAML syntax · Two-space indentation · Tab moves to the next control
            </span>
          </div>
          {(source || conversion) && (
            <div
              role="tabpanel"
              id="rules-document-view"
              aria-labelledby="rules-document-tab"
              hidden={selectedView !== "document"}
            >
              <pre className="rules-source" tabIndex={0}>
                {source?.data
                  ? conversion?.original || "Convert this file to preview its extracted text."
                  : source?.content ?? conversion?.original}
              </pre>
            </div>
          )}
        </>
      </div>
      {pending && (
        <div
          className="rules-dialog-backdrop"
          onMouseDown={(event) => {
            if (event.target === event.currentTarget) {
              event.preventDefault();
              keepRef.current?.focus();
            }
          }}
        >
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="rules-unsaved-title"
            className="rules-dialog"
            onKeyDown={(event) => {
              if (event.key === "Escape" && !busy) {
                cancelPending();
              }
              if (event.key === "Tab") {
                const buttons = Array.from(
                  event.currentTarget.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"),
                );
                const index = buttons.indexOf(window.document.activeElement as HTMLButtonElement);
                event.preventDefault();
                buttons[
                  (index + (event.shiftKey ? buttons.length - 1 : 1) + buttons.length) %
                    buttons.length
                ]?.focus();
              }
            }}
          >
            <h2 id="rules-unsaved-title">Replace unsaved changes?</h2>
            <p>Keep editing to save your work, or discard this draft and continue.</p>
            <div className="rules-actions">
              <button
                ref={keepRef}
                disabled={Boolean(busy)}
                onClick={() => {
                  cancelPending();
                }}
              >
                Keep editing
              </button>
              <button
                disabled={Boolean(busy)}
                onClick={() => {
                  const action = pending;
                  setPending(null);
                  const decision = sourceDecision.current;
                  sourceDecision.current = null;
                  if (decision) decision(true);
                  else void perform("Opening file…", action);
                }}
              >
                Discard changes
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
