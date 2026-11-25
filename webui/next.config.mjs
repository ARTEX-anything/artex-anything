import { fileURLToPath } from "node:url";

import createNextIntlPlugin from "next-intl/plugin";

// Static export is the only production mode: `next build` writes a pure static
// site to `out/`, and `npm run build` copies it to `webui/dist/` where the Go
// server (`artex serve`, -tags embedui) mounts it. No Node runtime is expected.
//
// Dev (`next dev`) keeps the /api reverse proxy to the Go backend on :8787 so
// pages can call the real API with same-origin cookies. Rewrites are gated on
// NODE_ENV because `next build` rejects a rewrites config together with
// output:"export".
const isDev = process.env.NODE_ENV === "development";

const withNextIntl = createNextIntlPlugin("./src/i18n/request.ts");

/** @type {import('next').NextConfig} */
const nextConfig = {
  // Avoid a parent-directory lockfile influencing root inference and asset paths.
  turbopack: { root: fileURLToPath(new URL(".", import.meta.url)) },
  output: "export",
  images: { unoptimized: true },
  // trailingSlash only in the export build: in dev it would 308-redirect
  // /api/health → /api/health/, and the Go router only registers the bare path
  // (404 JSON for the trailing slash). The exported site doesn't need it
  // either — the Go static resolver tries route-dir index.html AND <p>.html —
  // but it keeps exported URLs canonical.
  ...(isDev
    ? {
        // Dev only: proxy /api/* to the Go backend (default :8787, override with WEBUI_API).
        async rewrites() {
          const backend = process.env.WEBUI_API ?? "http://localhost:8787";
          return [{ source: "/api/:path*", destination: `${backend}/api/:path*` }];
        },
      }
    : { trailingSlash: true }),
};

export default withNextIntl(nextConfig);
