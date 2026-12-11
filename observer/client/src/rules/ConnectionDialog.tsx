import React, { useEffect, useId, useRef } from "react";
import { createPortal } from "react-dom";

export function ConnectionDialog({ provider, server, onCancel, children, busy = false }: {
  busy?: boolean;
  provider: string;
  server: string;
  onCancel(): void;
  children: React.ReactNode;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const title = useRef<HTMLHeadingElement>(null);
  const cancel = useRef(onCancel);
  cancel.current = onCancel;
  const id = useId();
  useEffect(() => {
    const element = dialog.current!;
    element.showModal();
    title.current?.focus();
    return () => element.close();
  }, []);
  useEffect(() => { if (busy) title.current?.focus(); }, [busy]);
  return createPortal(<dialog ref={dialog} className="rules-workspace rules-connection-dialog" aria-labelledby={id} aria-modal="true"
    onCancel={event => { event.preventDefault(); cancel.current(); }}
    onKeyDown={event => {
      if (event.altKey || event.ctrlKey || event.metaKey) return;
      if (event.key === "Escape") { event.preventDefault(); event.stopPropagation(); cancel.current(); return; }
      if (event.key !== "Tab") return;
      const controls = Array.from(dialog.current!.querySelectorAll<HTMLElement>('button:enabled, a[href], input:enabled:not([type="hidden"]), select:enabled, textarea:enabled, [tabindex="0"]:not(:disabled)'));
      const first = controls[0], last = controls.at(-1);
      if (!first) { event.preventDefault(); title.current?.focus(); }
      else if (event.shiftKey && (globalThis.document.activeElement === first || globalThis.document.activeElement === title.current)) { event.preventDefault(); last?.focus(); }
      else if (!event.shiftKey && globalThis.document.activeElement === last) { event.preventDefault(); first.focus(); }
    }}>
    <h2 ref={title} tabIndex={-1} id={id}>Connect to {provider}</h2>
    <p className="rules-token-destination">{server}</p>
    {children}
  </dialog>, globalThis.document.body);
}
