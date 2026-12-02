import React, { useEffect, useRef } from "react";
import { hasHostCommandModifier } from "../hooks/useKeyboardShortcuts";

interface KeyboardHelpProps {
  onClose: () => void;
  /** Whether the Config Manager capability is on; the `9` row shows only then. */
  configManager: boolean;
}

const shortcuts = [
  { key: "?", description: "Toggle keyboard shortcuts" },
  { key: "P", description: "Pause / resume live updates" },
  { key: "Escape", description: "Close help or deselect trace (Traces tab)" },
  { key: "1", description: "Switch to Overview tab" },
  { key: "2", description: "Switch to Metrics tab" },
  { key: "3", description: "Switch to Traces tab" },
  { key: "4", description: "Switch to Logs tab" },
  { key: "5", description: "Switch to Services tab" },
  { key: "6", description: "Switch to Validation tab" },
  { key: "7", description: "Switch to Dashboards tab" },
  { key: "8", description: "Switch to Cloud tab" },
  { key: "0", description: "Switch to Instrumentation tab" },
];

const configShortcut = { key: "9", description: "Switch to Config tab" };

/** Modal overlay listing available keyboard shortcuts. */
export function KeyboardHelp({ onClose, configManager }: KeyboardHelpProps): React.ReactElement {
  const rows = configManager ? [...shortcuts, configShortcut] : shortcuts;
  const closeRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    const previouslyFocused = document.activeElement as HTMLElement | null;
    closeRef.current?.focus();
    return () => { previouslyFocused?.focus(); };
  }, []);

  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (hasHostCommandModifier(event)) {
        return;
      }
      if (event.key === "Tab") {
        event.preventDefault();
        return;
      }
      if (event.key !== "Escape") {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      event.stopImmediatePropagation();
      onClose();
    };

    window.addEventListener("keydown", handleKeyDown, true);
    return () => window.removeEventListener("keydown", handleKeyDown, true);
  }, [onClose]);

  return (
    <div className="keyboard-help__overlay" onClick={onClose}>
      <div
        className="keyboard-help"
        onClick={(e) => e.stopPropagation()}
        role="dialog"
        aria-modal="true"
        aria-labelledby="keyboard-help-title"
      >
        <div className="keyboard-help__header">
          <h2 className="keyboard-help__title" id="keyboard-help-title">Keyboard Shortcuts</h2>
          <button ref={closeRef} className="keyboard-help__close" onClick={onClose} type="button" aria-label="Close">
            &times;
          </button>
        </div>
        <div className="keyboard-help__body">
          {rows.map((s) => (
            <div key={s.key} className="keyboard-help__row">
              <span className="keyboard-help__key">{s.key}</span>
              <span className="keyboard-help__desc">{s.description}</span>
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}
