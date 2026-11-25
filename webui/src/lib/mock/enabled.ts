// Mock switch. Unlike ARTEX (build-time NEXT_PUBLIC_MOCK=1), the mock here is a
// *runtime dev flag*: appending ?mock=1 to the URL (or setting
// NEXT_PUBLIC_MOCK=1 at build time) short-circuits api.ts's http() into the
// in-memory mock in src/lib/mock/handler.ts — no Go backend needed. Component
// tests import the handler directly.
const QUERY_MOCK = typeof window !== "undefined" && new URLSearchParams(window.location.search).has("mock");

export const MOCK = process.env.NEXT_PUBLIC_MOCK === "1" || QUERY_MOCK;
