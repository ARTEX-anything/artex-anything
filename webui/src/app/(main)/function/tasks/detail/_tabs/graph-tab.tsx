"use client";

import { ExplorationGraph } from "@/components/exploration-graph";
import { Card, CardContent } from "@/components/ui/card";

import { useGraphData } from "./graph-data";

// Graph tab — the exploration graph canvas fed by GET /tasks/:id/graph.
// Polls every 5s while the task is running, 20s once settled (ARTEX cadence).
// Node clicks open the canvas's built-in detail sheet.
export function GraphTab({ taskId, running }: { taskId: number; running: boolean }) {
  const graph = useGraphData(taskId, running ? 5000 : 20000);
  return (
    <Card>
      <CardContent className="p-0">
        <ExplorationGraph nodes={graph.nodes} edges={graph.edges} className="h-[72vh]" />
      </CardContent>
    </Card>
  );
}
