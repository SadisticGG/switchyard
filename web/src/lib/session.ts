import "server-only";
import { cookies } from "next/headers";
import { sealData, unsealData } from "iron-session";

// The session cookie holds the gateway's admin token, encrypted and signed
// with SESSION_SECRET. It is httpOnly, so page scripts never see the token,
// and every gateway call is made from the server.

export const SESSION_COOKIE = "sy_session";
const MAX_AGE = 60 * 60 * 8; // a working day

type Session = { token: string; issuedAt: number };

function secret(): string {
  const s = process.env.SESSION_SECRET ?? "";
  if (s.length < 32) {
    throw new Error("SESSION_SECRET must be set to at least 32 characters");
  }
  return s;
}

export async function getToken(): Promise<string | null> {
  const raw = (await cookies()).get(SESSION_COOKIE)?.value;
  if (!raw) return null;
  try {
    const s = await unsealData<Partial<Session>>(raw, { password: secret(), ttl: MAX_AGE });
    return typeof s.token === "string" && s.token ? s.token : null;
  } catch {
    return null; // tampered, expired, or sealed with an old secret
  }
}

export async function startSession(token: string): Promise<void> {
  const sealed = await sealData({ token, issuedAt: Date.now() } satisfies Session, {
    password: secret(),
    ttl: MAX_AGE,
  });
  (await cookies()).set(SESSION_COOKIE, sealed, {
    httpOnly: true,
    secure: process.env.NODE_ENV === "production" && process.env.INSECURE_COOKIES !== "1",
    sameSite: "strict",
    path: "/",
    maxAge: MAX_AGE,
  });
}

export async function endSession(): Promise<void> {
  (await cookies()).delete(SESSION_COOKIE);
}
