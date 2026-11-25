// Post-build step: Next.js static export always writes to `out/`; this repo's
// contract is that the server-embeddable UI lives at `webui/dist/` (the Go
// build embeds that directory). Copy the export there, preserving .gitkeep.
import { cpSync, rmSync, existsSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.dirname(path.dirname(fileURLToPath(import.meta.url)));
const out = path.join(root, "out");
const dist = path.join(root, "dist");

if (!existsSync(out)) {
  console.error("copy-export: `out/` not found — did `next build` run with output:'export'?");
  process.exit(1);
}

rmSync(dist, { recursive: true, force: true });
cpSync(out, dist, { recursive: true });
// dist/ is tracked via .gitkeep before the first build lands — keep it present.
writeFileSync(path.join(dist, ".gitkeep"), "");
console.log("copy-export: static export copied to webui/dist/");
