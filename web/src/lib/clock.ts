import "server-only";
import { io } from "next/cache";

/**
 * The time of this request. With Cache Components a bare Date.now() would be
 * frozen into the prerendered shell; io() keeps it per request.
 */
export async function requestTime(): Promise<number> {
  await io();
  return Date.now();
}
