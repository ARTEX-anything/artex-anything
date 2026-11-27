import { mergeActivities } from "./activity-merge.ts";
import assert from "node:assert/strict";
import test from "node:test";

const event = (id, kind = "tool_use", extra = {}) => ({
  id,
  task_id: 1,
  kind,
  worker: "worker-1",
  ts: "2026-11-26T07:00:00Z",
  summary: String(id),
  ...extra,
});

test("overlapping backlog + SSE replay render row 198 only once", () => {
  const backlog = [event(197), event(198)];
  const replay = [event(198), event(199, "tool_result")];
  const merged = mergeActivities(mergeActivities([], backlog), replay);
  assert.deepEqual(
    merged.map((item) => item.id),
    [197, 198, 199],
  );
  assert.deepEqual(mergeActivities(merged, replay), merged);
});

test("a late frame and overlapping older page preserve newer messages", () => {
  let rows = mergeActivities([event(198)], [event(199), event(200)]);
  rows = mergeActivities(rows, [event(198), event(199)]);
  rows = mergeActivities([event(196), event(197), event(198)], rows);
  assert.deepEqual(
    rows.map((item) => item.id),
    [196, 197, 198, 199, 200],
  );
});

test("merging does not mutate either response and keeps distinct IDs", () => {
  const first = Object.freeze([Object.freeze(event(199))]);
  const second = Object.freeze([Object.freeze(event(198)), Object.freeze(event(200))]);
  assert.deepEqual(
    mergeActivities(first, second).map((item) => item.id),
    [198, 199, 200],
  );
  assert.equal(first.length, 1);
  assert.equal(second.length, 2);
});

test("__overflow__ sentinel frames are ordinary rows to the merge (transport concern)", () => {
  const overflow = event(201, "__overflow__");
  const rows = mergeActivities([event(200)], [overflow]);
  assert.deepEqual(
    rows.map((item) => item.id),
    [200, 201],
  );
});
