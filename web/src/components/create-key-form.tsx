"use client";

import { useActionState, useState } from "react";
import { createKey, type CreateKeyState } from "@/app/(console)/keys/actions";

const input = "w-full rounded-md border border-line bg-surface px-3 py-2 outline-none focus:border-accent";

/** Creates a key and shows its secret once, with a copy button. */
export function CreateKeyForm({ models }: { models: string[] }) {
  const [open, setOpen] = useState(false);
  const [state, action, pending] = useActionState<CreateKeyState, FormData>(createKey, {});

  if (state.created?.secret) return <NewSecret name={state.created.name} secret={state.created.secret} />;
  if (!open) {
    return (
      <button type="button" onClick={() => setOpen(true)} className="rounded-md bg-accent px-3 py-2 font-medium text-accent-ink">
        New key
      </button>
    );
  }
  return (
    <form action={action} className="w-full space-y-4 rounded-xl border border-line bg-surface p-4">
      <h2 className="font-medium">New API key</h2>
      <div className="grid gap-4 md:grid-cols-3">
        <label className="space-y-1.5">
          <span className="block">Name</span>
          <input name="name" required maxLength={100} placeholder="search-team" className={input} autoFocus />
        </label>
        <label className="space-y-1.5">
          <span className="block">Monthly budget, USD</span>
          <input name="budget" inputMode="decimal" placeholder="No limit" className={`${input} tnum`} />
        </label>
        <label className="space-y-1.5">
          <span className="block">Requests per minute</span>
          <input name="rpm" inputMode="numeric" placeholder="No limit" className={`${input} tnum`} />
        </label>
      </div>
      <fieldset className="space-y-1.5">
        <legend className="mb-1.5">Allowed models</legend>
        <div className="flex flex-wrap gap-2">
          {models.map((m) => (
            <label key={m} className="flex items-center gap-1.5 rounded-md border border-line px-2.5 py-1">
              <input type="checkbox" name="models" value={m} className="accent-[var(--accent)]" />
              <span className="font-mono text-xs">{m}</span>
            </label>
          ))}
        </div>
        <p className="text-xs text-ink-2">Leave all unchecked to allow every model.</p>
      </fieldset>
      {state.error && (
        <p role="alert" className="flex gap-2 text-critical-ink">
          <span aria-hidden>⚠</span>
          {state.error}
        </p>
      )}
      <div className="flex gap-2">
        <button type="submit" disabled={pending} className="rounded-md bg-accent px-3 py-2 font-medium text-accent-ink disabled:opacity-60">
          {pending ? "Creating…" : "Create key"}
        </button>
        <button type="button" onClick={() => setOpen(false)} className="rounded-md px-3 py-2 text-ink-2 hover:text-ink">
          Cancel
        </button>
      </div>
    </form>
  );
}

function NewSecret({ name, secret }: { name: string; secret: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div role="status" className="w-full space-y-3 rounded-xl border border-good bg-surface p-4">
      <p className="font-medium">
        Key <span className="font-mono">{name}</span> created
      </p>
      <p className="text-ink-2">Copy the secret now. The gateway keeps only its hash, so it cannot be shown again.</p>
      <div className="flex gap-2">
        <code className="min-w-0 flex-1 truncate rounded-md border border-line bg-surface-2 px-3 py-2 font-mono">{secret}</code>
        <button
          type="button"
          onClick={() => navigator.clipboard.writeText(secret).then(() => setCopied(true))}
          className="rounded-md border border-line px-3 py-2 hover:bg-surface-2"
        >
          {copied ? "Copied" : "Copy"}
        </button>
      </div>
      <button type="button" onClick={() => location.reload()} className="text-ink-2 hover:text-ink">
        Done
      </button>
    </div>
  );
}
