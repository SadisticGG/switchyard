import { NextResponse, type NextRequest } from "next/server";

// An optimistic check only: without a session cookie there is no point
// rendering a console page. Whether the cookie is valid is decided on the
// server when a page calls the gateway (src/lib/gateway.ts).
export function proxy(request: NextRequest) {
  if (!request.cookies.has("sy_session")) {
    const url = new URL("/login", request.url);
    const next = request.nextUrl.pathname + request.nextUrl.search;
    if (next !== "/") url.searchParams.set("next", next);
    return NextResponse.redirect(url);
  }
  return NextResponse.next();
}

export const config = {
  matcher: ["/((?!login|_next/|favicon.ico|icon.svg).*)"],
};
