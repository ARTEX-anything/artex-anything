// Per-worker transcript lane colors. Engine worker ids are arbitrary
// (`worker-0`, `worker-17`, future dynamic names), so lane colors come from a
// stable string hash rather than positional assumptions — every worker gets a
// deterministic palette color regardless of its id. planner / main / engine
// keep fixed slots so those lanes stay visually anchored across tasks.
// Kept pure (no React/DOM) so node --test can exercise it directly.
// NOTE: palette entries must stay literal strings — Tailwind scans source for
// class names.
export const workerColors = ["bg-sky-600", "bg-violet-600", "bg-teal-600", "bg-pink-600", "bg-orange-600"];

export function workerColor(name: string): string {
  if (name === "planner") return "bg-amber-600"; // the intent generator, distinct
  if (name === "main") return "bg-primary"; // the HITL chat role
  if (name === "engine") return "bg-slate-500"; // system-level (usage / errors / sweeps)
  return workerColors[hashString(name) % workerColors.length];
}

// djb2, 32-bit (imul low word): deterministic across processes and runtimes,
// cheap enough for per-row use. Collisions are possible in principle but rare
// at realistic lane counts, unlike the previous parse-the-index scheme, which
// mis-colored every id it could not parse as a number.
function hashString(name: string): number {
  let h = 5381;
  for (let i = 0; i < name.length; i++) {
    h = (Math.imul(h, 33) + name.charCodeAt(i)) >>> 0;
  }
  return h;
}
