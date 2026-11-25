"use client";

import type { ReactNode } from "react";
import { useEffect, useState } from "react";

import { SidebarInset, SidebarProvider } from "@/components/ui/sidebar";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

import { AppSidebar } from "./_components/app-sidebar";
import { MainContent } from "./_components/main-content";

// Static export has no middleware/proxy layer, so the auth gate ARTEX did with
// its Next proxy lives here as a client-side guard: no token → /login; token
// but uninitialized instance → /setup. Render nothing until the check settles
// so no protected UI (or its API calls) flashes for a signed-out visitor.
type Gate = "checking" | "ready";

export default function MainLayout({ children }: { children: ReactNode }) {
  const [gate, setGate] = useState<Gate>("checking");

  useEffect(() => {
    if (!auth.getToken()) {
      // Clear both token stores first: a stale mirrored cookie without a
      // localStorage token must not survive into /login (it would make a
      // cookie-only guard bounce the user straight back here).
      auth.clearToken();
      window.location.replace("/login");
      return;
    }
    api
      .authState()
      .then((s) => {
        if (!s.initialized) {
          auth.clearToken();
          window.location.replace("/setup");
          return;
        }
        setGate("ready");
      })
      .catch(() => {
        // 401 was already handled by http() (token cleared + hard bounce to
        // /login). Any other failure (backend down) still renders the shell —
        // individual pages surface the backend error themselves.
        setGate("ready");
      });
  }, []);

  if (gate === "checking") return null;

  return (
    <SidebarProvider>
      <AppSidebar />
      <SidebarInset className="min-w-0 overflow-x-hidden">
        <MainContent>{children}</MainContent>
      </SidebarInset>
    </SidebarProvider>
  );
}
