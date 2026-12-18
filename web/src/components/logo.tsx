/** The wordmark: two tracks meeting at a switch. */
export function Logo() {
  return (
    <span className="flex items-center gap-2 font-semibold tracking-tight">
      <svg width="22" height="22" viewBox="0 0 24 24" fill="none" aria-hidden>
        <path d="M3 18h7l8-12h3" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
        <path d="M3 18h18" stroke="var(--accent)" strokeWidth="2" strokeLinecap="round" />
        <circle cx="10" cy="18" r="2.5" fill="var(--accent)" />
      </svg>
      Switchyard
    </span>
  );
}
