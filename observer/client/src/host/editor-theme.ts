import { useSyncExternalStore } from "react";

function isDarkEditor(): boolean {
  return !document.body.matches(".vscode-light, .vscode-high-contrast-light");
}

function subscribe(listener: () => void): () => void {
  const observer = new MutationObserver(listener);
  observer.observe(document.body, { attributes: true, attributeFilter: ["class"] });
  return () => observer.disconnect();
}

export function useDarkEditor(): boolean {
  return useSyncExternalStore(subscribe, isDarkEditor);
}
