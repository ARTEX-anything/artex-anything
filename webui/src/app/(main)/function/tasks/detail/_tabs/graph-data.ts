"use client";

import * as React from "react";

import { api } from "@/lib/api";
import type { GraphData } from "@/lib/types";

// Shared polling loader for the graph-derived tabs (graph / findings). Ported
// from ARTEX's graph-tab pattern: a signature over the fields that affect
// rendering skips setState when a poll returns identical data, so a canvas the
// user is dragging does not get rebuilt under them; failures keep the last
// good data. The caller picks the interval (fast while the task runs).
export function useGraphData(taskId: number, intervalMs = 5000): GraphData {
  const [graph, setGraph] = React.useState<GraphData>({ nodes: [], edges: [] });
  const sigRef = React.useRef("");

  React.useEffect(() => {
    let alive = true;
    sigRef.current = ""; // switching tasks forces the next refresh

    const load = () => {
      api
        .taskGraph(taskId)
        .then((g) => {
          if (!alive) return;
          const sig = JSON.stringify([
            g.nodes.map((n) => [n.id, n.kind, n.state, n.priority, n.payload]),
            g.edges.map((e) => [e.from, e.rel, e.to]),
          ]);
          if (sig === sigRef.current) return;
          sigRef.current = sig;
          setGraph(g);
        })
        .catch(() => {
          /* keep last good data */
        });
    };

    load();
    const timer = setInterval(load, intervalMs);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [taskId, intervalMs]);

  return graph;
}
