import { Logo } from "@/components/logo";
import { Nav } from "@/components/nav";
import { GATEWAY_URL } from "@/lib/gateway";
import { logout } from "../login/actions";

export default function ConsoleLayout({ children }: LayoutProps<"/">) {
  return (
    <div className="min-h-screen md:grid md:grid-cols-[13rem_1fr]">
      <aside className="flex flex-col gap-6 border-b border-line bg-surface px-3 py-4 md:sticky md:top-0 md:h-screen md:border-r md:border-b-0">
        <div className="px-3">
          <Logo />
        </div>
        <Nav />
        <div className="mt-auto hidden space-y-2 px-3 text-ink-2 md:block">
          <p className="truncate font-mono text-xs" title="Gateway">
            {GATEWAY_URL.replace(/^https?:\/\//, "")}
          </p>
          <form action={logout}>
            <button type="submit" className="hover:text-ink">
              Sign out
            </button>
          </form>
        </div>
      </aside>
      <main className="min-w-0 px-4 py-6 md:px-8">{children}</main>
    </div>
  );
}
