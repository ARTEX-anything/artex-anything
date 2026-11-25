"use client";

import type { ReactNode } from "react";

import Link from "next/link";

import { LayoutDashboard, ListTodo, Package, ShieldCheck, Wallet } from "lucide-react";
import { useTranslations } from "next-intl";

import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupContent,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarTrigger,
} from "@/components/ui/sidebar";

// Shell skeleton with a placeholder sidebar — C2 replaces this with the real
// nav (ARTEX's app-sidebar pattern). Kept deliberately simple: one list, no
// collapsible groups, no account switcher.
const NAV = [
  { href: "/dashboard", key: "dashboard", icon: LayoutDashboard },
  { href: "/tasks", key: "tasks", icon: ListTodo },
  { href: "/approvals", key: "approvals", icon: ShieldCheck },
  { href: "/packs", key: "packs", icon: Package },
  { href: "/usage", key: "usage", icon: Wallet },
] as const;

export default function MainLayout({ children }: { children: ReactNode }) {
  const t = useTranslations("nav");
  const appName = useTranslations("common");
  return (
    <SidebarProvider>
      <Sidebar>
        <SidebarHeader>
          <div className="flex items-center gap-2 px-2 py-1.5">
            <span className="flex size-7 items-center justify-center rounded-md bg-primary text-primary-foreground font-bold text-xs">
              AX
            </span>
            <span className="font-semibold truncate">{appName("appName")}</span>
          </div>
        </SidebarHeader>
        <SidebarContent>
          <SidebarGroup>
            <SidebarGroupContent>
              <SidebarMenu>
                {NAV.map((item) => (
                  <SidebarMenuItem key={item.href}>
                    <SidebarMenuButton asChild tooltip={t(item.key)}>
                      <Link href={item.href}>
                        <item.icon />
                        <span>{t(item.key)}</span>
                      </Link>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        </SidebarContent>
      </Sidebar>
      <SidebarInset>
        <header className="flex h-12 items-center gap-2 border-b px-4">
          <SidebarTrigger />
        </header>
        <main className="flex-1 p-4">{children}</main>
      </SidebarInset>
    </SidebarProvider>
  );
}
