"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";

import { useTranslations } from "next-intl";

import {
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar";
import { cn } from "@/lib/utils";

import type { NavGroup, NavItem } from "./nav-items";

// Flat-link nav groups, adapted from ARTEX's nav-main: group labels + active
// highlight + collapse tooltip + optional "soon" badge. ARTEX's dropdown/
// collapsible submenu variants are not needed — our items are all plain links.
export function NavMain({ groups }: { readonly groups: readonly NavGroup[] }) {
  const t = useTranslations("nav");

  return (
    <>
      {groups.map((group) => (
        <SidebarGroup key={group.id}>
          <SidebarGroupLabel className="group-data-[collapsible=icon]:pointer-events-none">
            {t(group.labelKey)}
          </SidebarGroupLabel>
          <SidebarGroupContent>
            <SidebarMenu>
              {group.items.map((item) => (
                <NavItemRow key={item.id} item={item} label={t(item.id)} />
              ))}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      ))}
    </>
  );
}

function NavItemRow({ item, label }: { readonly item: NavItem; readonly label: string }) {
  const pathname = usePathname();
  // Static export builds with trailingSlash — normalize before comparing so
  // "/system/llm/" still highlights "/system/llm". Pathname can also arrive
  // percent-encoded when routes contain non-ASCII segments.
  const normalized = (() => {
    try {
      return decodeURIComponent(pathname).replace(/\/+$/, "");
    } catch {
      return pathname.replace(/\/+$/, "");
    }
  })();
  const isActive = normalized === item.url;

  return (
    <SidebarMenuItem>
      <SidebarMenuButton asChild tooltip={label} isActive={isActive}>
        <Link prefetch={false} href={item.url} aria-current={isActive ? "page" : undefined}>
          <item.icon />
          <span>{label}</span>
        </Link>
      </SidebarMenuButton>
      {item.badge && (
        <SidebarMenuBadge
          className={cn(
            "rounded-sm border capitalize",
            item.badge === "soon" && "border-muted-foreground text-muted-foreground",
          )}
        >
          {item.badge}
        </SidebarMenuBadge>
      )}
    </SidebarMenuItem>
  );
}
