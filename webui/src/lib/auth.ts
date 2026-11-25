// Token handling, ported from ARTEX's web/src/lib/auth.ts. The server resolves
// the token in order: artex_token cookie → Authorization Bearer → ?token= (SSE).
// We keep the token in localStorage for the Bearer fallback AND mirror it into
// a cookie so same-origin requests and future server-side reads work.

import { MOCK } from "@/lib/mock/enabled";

export const TOKEN_KEY = "artex_token";
const COOKIE_MAX_AGE = 7 * 24 * 60 * 60; // 7 days (seconds) — server JWTs expire at 24h anyway

export interface CurrentUser {
  name: string;
}

export const auth = {
  getToken(): string | null {
    if (typeof window === "undefined") return null;
    return localStorage.getItem(TOKEN_KEY) ?? (MOCK ? "mock-demo" : null);
  },

  setToken(token: string): void {
    localStorage.setItem(TOKEN_KEY, token);
    // biome-ignore lint/suspicious/noDocumentCookie: mirrored auth cookie for server-side reads, same as ARTEX.
    document.cookie = `${TOKEN_KEY}=${encodeURIComponent(token)}; path=/; max-age=${COOKIE_MAX_AGE}; SameSite=Lax`;
  },

  clearToken(): void {
    localStorage.removeItem(TOKEN_KEY);
    // biome-ignore lint/suspicious/noDocumentCookie: clearing the mirrored auth cookie, same as ARTEX.
    document.cookie = `${TOKEN_KEY}=; path=/; max-age=0`;
  },

  // Parse the username out of the JWT payload's sub claim — display only, no
  // signature verification (the server verifies on every request).
  getCurrentUser(): CurrentUser | null {
    const token = this.getToken();
    if (!token) return null;
    try {
      const parts = token.split(".");
      if (parts.length !== 3) return null;
      const payload = JSON.parse(atob(parts[1].replace(/-/g, "+").replace(/_/g, "/"))) as { sub?: string };
      const name = payload.sub ?? "operator";
      return { name };
    } catch {
      return null;
    }
  },
};
