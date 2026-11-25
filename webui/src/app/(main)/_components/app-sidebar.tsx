"use client";

import Link from "next/link";

import { useTranslations } from "next-intl";

import {
  Sidebar,
  SidebarContent,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar";

import { NAV_GROUPS } from "./nav-items";
import { NavMain } from "./nav-main";

// Adapted from ARTEX's app-sidebar: brand header linking to the dashboard plus
// the grouped nav. No preferences store / variant switching here (our shell is
// the default sidebar), and no footer user block — account control lives in
// the MainContent header.
export function AppSidebar({ ...props }: React.ComponentProps<typeof Sidebar>) {
  const tc = useTranslations("common");

  return (
    <Sidebar {...props}>
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton asChild tooltip={tc("appName")}>
              <Link prefetch={false} href="/dashboard">
                <span className="flex size-7 shrink-0 items-center justify-center rounded-md bg-primary font-bold text-primary-foreground text-xs">
                  AX
                </span>
                <span className="font-semibold text-base">{tc("appName")}</span>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        <NavMain groups={NAV_GROUPS} />
      </SidebarContent>
    </Sidebar>
  );
}
