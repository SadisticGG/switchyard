"use server";

import { revalidatePath } from "next/cache";
import { redirect } from "next/navigation";
import { gateway, GatewayError } from "@/lib/gateway";
import type { Key } from "@/lib/types";

export type CreateKeyState = { error?: string; created?: Pick<Key, "id" | "name" | "secret"> };

function optionalNumber(v: FormDataEntryValue | null, name: string, integer: boolean): number | undefined {
  const s = String(v ?? "").trim();
  if (!s) return undefined;
  const n = Number(s);
  if (!Number.isFinite(n) || n <= 0 || (integer && !Number.isInteger(n))) {
    throw new Error(`${name} must be a positive ${integer ? "whole number" : "number"}.`);
  }
  return n;
}

export async function createKey(_: CreateKeyState, form: FormData): Promise<CreateKeyState> {
  const name = String(form.get("name") ?? "").trim();
  if (!name) return { error: "Give the key a name, such as the team or app that will use it." };
  let budget: number | undefined, rpm: number | undefined;
  try {
    budget = optionalNumber(form.get("budget"), "Monthly budget", false);
    rpm = optionalNumber(form.get("rpm"), "Requests per minute", true);
  } catch (e) {
    return { error: (e as Error).message };
  }
  const models = form.getAll("models").map(String).filter(Boolean);
  try {
    const key = await gateway.createKey({ name, allowed_models: models, monthly_budget_usd: budget, rpm_limit: rpm });
    revalidatePath("/keys");
    // The secret goes back to this form once and is never stored by the console.
    return { created: { id: key.id, name: key.name, secret: key.secret } };
  } catch (e) {
    return { error: e instanceof GatewayError ? e.message : "Could not create the key." };
  }
}

export async function revokeKey(id: string): Promise<{ error?: string }> {
  try {
    await gateway.revokeKey(id);
  } catch (e) {
    return { error: e instanceof GatewayError ? e.message : "Could not revoke the key." };
  }
  revalidatePath("/keys");
  revalidatePath(`/keys/${id}`);
  redirect(`/keys/${encodeURIComponent(id)}`);
}
