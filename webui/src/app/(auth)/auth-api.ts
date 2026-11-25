// Pre-auth request helper for POST /auth/login and POST /auth/init.
//
// These two endpoints return 401 BY DESIGN on a wrong password — they are the
// credential entry points, not protected routes. Routing them through
// lib/api's http() would trigger its global 401 interception (token wipe +
// hard bounce to /login), which on the login page itself just reloads the
// form and swallows the error message. Honors the dev mock switch like the
// main client does.
import { MOCK } from "@/lib/mock/enabled";
import { mockHandle } from "@/lib/mock/handler";
import type { AuthInitResponse, AuthLoginResponse } from "@/lib/types";

export function authLoginRequest(password: string): Promise<AuthLoginResponse> {
  return authRequest<AuthLoginResponse>("/auth/login", { password });
}

export function authInitRequest(password: string): Promise<AuthInitResponse> {
  return authRequest<AuthInitResponse>("/auth/init", { password });
}

async function authRequest<T>(path: string, body: Record<string, string>): Promise<T> {
  if (MOCK) return mockHandle<T>("POST", path, JSON.stringify(body));
  const r = await fetch(`/api${path}`, {
    method: "POST",
    credentials: "include",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!r.ok) {
    const fallback = `${path}: ${r.status}`;
    let message = fallback;
    try {
      const payload = (await r.json()) as { error?: unknown };
      if (typeof payload.error === "string" && payload.error.trim()) {
        message = payload.error.trim();
      }
    } catch {
      // Keep the status-based fallback for empty or non-JSON error responses.
    }
    throw new Error(message);
  }
  return r.json() as Promise<T>;
}
