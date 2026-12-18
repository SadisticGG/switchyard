"use client";

/** A failed gateway call: say what happened and offer a retry. */
export default function ConsoleError({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  return (
    <div role="alert" className="rounded-xl border border-critical bg-surface p-6">
      <p className="font-medium">The console could not load this page</p>
      <p className="mt-1 text-ink-2">{error.digest ? "The gateway call failed. Check that the gateway is running and reachable." : error.message}</p>
      <button type="button" onClick={reset} className="mt-4 rounded-md border border-line px-3 py-1.5 hover:bg-surface-2">
        Try again
      </button>
    </div>
  );
}
