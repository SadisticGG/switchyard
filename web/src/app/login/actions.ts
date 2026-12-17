"use server";

import { redirect } from "next/navigation";
import { callWithToken, GatewayError } from "@/lib/gateway";
import { endSession, startSession } from "@/lib/session";

export type LoginState = { error?: string; token?: string };

/** Only same-site paths, so a crafted link cannot bounce the admin elsewhere. */
function safeNext(next: FormDataEntryValue | null): string {
  const s = typeof next === "string" ? next : "";
  return s.startsWith("/") && !s.startsWith("//") && !s.startsWith("/\\") ? s : "/";
}

export async function login(_: LoginState, form: FormData): Promise<LoginState> {
  const token = String(form.get("token") ?? "").trim();
  if (!token) return { error: "Enter the gateway's admin token." };
  try {
    // Any admin endpoint will do: it answers 401 for a wrong token.
    await callWithToken(token, "/admin/keys");
  } catch (e) {
    if (e instanceof GatewayError && e.status === 401) return { error: "The gateway did not accept this token." };
    if (e instanceof GatewayError && e.status === 404) return { error: "The gateway's admin API is disabled: it has no admin token configured." };
    return { error: e instanceof Error ? e.message : "Could not reach the gateway." };
  }
  await startSession(token);
  redirect(safeNext(form.get("next")));
}

export async function logout(): Promise<void> {
  await endSession();
  redirect("/login");
}
