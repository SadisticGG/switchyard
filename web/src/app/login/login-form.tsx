"use client";

import { useActionState } from "react";
import { login, type LoginState } from "./actions";

export function LoginForm({ next, expired }: { next?: string; expired: boolean }) {
  const [state, action, pending] = useActionState<LoginState, FormData>(login, {});
  const error = state.error ?? (expired ? "Your session ended. Sign in again." : undefined);
  return (
    <form action={action} className="space-y-4">
      <input type="hidden" name="next" value={next ?? "/"} />
      <div className="space-y-1.5">
        <label htmlFor="token" className="block font-medium">
          Admin token
        </label>
        <input
          id="token"
          name="token"
          type="password"
          autoComplete="current-password"
          required
          autoFocus
          aria-invalid={Boolean(state.error)}
          aria-describedby={error ? "login-error" : "token-hint"}
          className="w-full rounded-md border border-line bg-surface px-3 py-2 font-mono outline-none focus:border-accent"
        />
        <p id="token-hint" className="text-ink-2">
          The value of <code className="font-mono">SWITCHYARD_ADMIN_TOKEN</code> on the gateway.
        </p>
      </div>
      {error && (
        <p id="login-error" role="alert" className="flex gap-2 text-critical-ink">
          <span aria-hidden>⚠</span>
          {error}
        </p>
      )}
      <button
        type="submit"
        disabled={pending}
        className="w-full rounded-md bg-accent px-3 py-2 font-medium text-accent-ink disabled:opacity-60"
      >
        {pending ? "Checking…" : "Sign in"}
      </button>
    </form>
  );
}
