import { workerColor, workerColors } from "./worker-color.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("special lanes keep their fixed colors", () => {
  assert.equal(workerColor("planner"), "bg-amber-600");
  assert.equal(workerColor("main"), "bg-primary");
  assert.equal(workerColor("engine"), "bg-slate-500");
});

test("worker lanes 0-4 get distinct colors", () => {
  const colors = new Set([0, 1, 2, 3, 4].map((n) => workerColor(`worker-${n}`)));
  assert.equal(colors.size, 5);
});

test("color is stable across calls", () => {
  for (const name of ["worker-0", "worker-1", "worker-17", "conv-main"]) {
    assert.equal(workerColor(name), workerColor(name));
  }
});

test("arbitrary engine ids get a deterministic palette color", () => {
  // Regression: the old worker-lane matcher only accepted `work-<n>`, so ids
  // like these all collapsed onto palette index 0.
  for (const name of ["worker-0", "worker-17", "conv-main", "conv-12"]) {
    assert.match(workerColor(name), /^bg-/);
  }
});

test("a spread of ids reaches the whole palette, not one collapsed color", () => {
  // The old matcher collapsed every id it could not parse onto palette index
  // 0; a hash spreads lanes across the palette (individual collisions are
  // fine and expected, total collapse is the regression).
  const colors = new Set(Array.from({ length: 20 }, (_, n) => workerColor(`worker-${n}`)));
  assert.equal(colors.size, workerColors.length);
  assert.equal(colors.size, 5);
});
