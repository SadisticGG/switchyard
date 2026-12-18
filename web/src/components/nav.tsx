"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { Suspense } from "react";

const LINKS = [
  { href: "/", label: "Overview" },
  { href: "/keys", label: "API keys" },
  { href: "/requests", label: "Requests" },
  { href: "/routing", label: "Routing" },
] as const;

function Links({ path }: { path?: string }) {
  return (
    <nav aria-label="Console" className="flex gap-1 md:flex-col">
      {LINKS.map(({ href, label }) => {
        const active = path !== undefined && (href === "/" ? path === "/" : path.startsWith(href));
        return (
          <Link
            key={href}
            href={href}
            aria-current={active ? "page" : undefined}
            className={`rounded-md px-3 py-1.5 transition-colors ${
              active ? "bg-surface-2 font-medium text-ink" : "text-ink-2 hover:bg-surface-2/60 hover:text-ink"
            }`}
          >
            {label}
          </Link>
        );
      })}
    </nav>
  );
}

function Current() {
  return <Links path={usePathname()} />;
}

/**
 * The console's navigation. The path is request data, so the prerendered
 * shell carries the links unhighlighted and the current one lights up as
 * soon as the path streams in.
 */
export function Nav() {
  return (
    <Suspense fallback={<Links />}>
      <Current />
    </Suspense>
  );
}
