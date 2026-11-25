import type { Event } from "./types";

// History and live responses can overlap or arrive out of order (the SSE replay
// batches overlap the REST backlog; Last-Event-ID resume re-delivers the tail).
// A persisted activity row's id is its identity; merging must never duplicate
// rows. Ported from ARTEX's activity-merge.ts (seq → id).
export function mergeActivities(current: Event[], incoming: Event[]): Event[] {
  const byId = new Map<number, Event>();
  for (const event of current) byId.set(event.id, event);
  for (const event of incoming) byId.set(event.id, event);
  return [...byId.values()].sort((left, right) => left.id - right.id);
}
