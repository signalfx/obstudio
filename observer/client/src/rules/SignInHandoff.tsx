import React, { useEffect, useId, useRef } from "react";

export function SignInHandoff({ url, provider, stopping, onCancel }: {
  url: string;
  provider: string;
  stopping: boolean;
  onCancel(): void;
}) {
  const link = useRef<HTMLAnchorElement>(null);
  const statusID = useId();
  useEffect(() => { link.current?.focus(); }, [url]);
  return <div className="rules-signin-handoff">
    <p id={statusID} role="status">
      {stopping ? "Cancelling sign-in…" : `Finish signing in to ${provider} in your browser.`}
    </p>
    <div className="rules-source-actions">
      <button type="button" aria-disabled={stopping} onClick={() => { if (!stopping) onCancel(); }}>
        Cancel sign-in
      </button>
      {!stopping && <a ref={link} className="rules-save" href={url} target="_blank" rel="noopener noreferrer" aria-describedby={statusID}>
        Open browser
      </a>}
    </div>
  </div>;
}
