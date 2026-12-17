"use client";

import { useState, useTransition } from "react";
import { revokeKey } from "@/app/(console)/keys/actions";

/** Revoking cannot be undone, so it takes a second, explicit click. */
export function RevokeButton({ id, name }: { id: string; name: string }) {
  const [confirming, setConfirming] = useState(false);
  const [error, setError] = useState<string>();
  const [pending, start] = useTransition();

  if (!confirming) {
    return (
      <button type="button" onClick={() => setConfirming(true)} className="rounded-md border border-line px-3 py-2 text-critical-ink hover:bg-surface-2">
        Revoke key
      </button>
    );
  }
  return (
    <div role="alertdialog" aria-label={`Revoke ${name}`} className="flex flex-wrap items-center gap-2 rounded-md border border-critical px-3 py-2">
      <span>
        Revoke <b>{name}</b>? Requests with it fail at once. This cannot be undone.
      </span>
      <button
        type="button"
        disabled={pending}
        onClick={() => start(async () => setError((await revokeKey(id))?.error))}
        className="rounded-md bg-critical px-3 py-1 font-medium text-white disabled:opacity-60"
      >
        {pending ? "Revoking…" : "Revoke"}
      </button>
      <button type="button" onClick={() => setConfirming(false)} className="px-2 py-1 text-ink-2 hover:text-ink">
        Cancel
      </button>
      {error && <span role="alert" className="text-critical-ink">{error}</span>}
    </div>
  );
}
