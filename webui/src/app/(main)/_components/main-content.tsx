"use client";

import { type ReactNode, useEffect, useState } from "react";

import { useTranslations } from "next-intl";

import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

import { NavUser } from "./nav-user";
import { ThemeSwitcher } from "./theme-switcher";

// Ported from ARTEX's main-content: slim sticky-ish header with the sidebar
// trigger on the left and, on the right, the server version (GET /api/version),
// the theme cycle and the account control (logout + change password). ARTEX's
// search dialog / layout controls / update badge are not ported — no CP3
// endpoints back them.
export function MainContent({ children }: { children: ReactNode }) {
  const t = useTranslations("common");
  const ta = useTranslations("auth");
  const [version, setVersion] = useState("");
  const [userName, setUserName] = useState("");

  useEffect(() => {
    api
      .version()
      .then((v) => setVersion(v.version))
      .catch(() => setVersion(""));
    const user = auth.getCurrentUser();
    if (user) setUserName(user.name);
  }, []);

  const displayName = userName || ta("operator");

  return (
    <>
      <header className="flex h-12 shrink-0 items-center gap-2 border-b transition-[width,height] ease-linear group-has-data-[collapsible=icon]/sidebar-wrapper:h-12">
        <div className="flex w-full items-center justify-between px-4 lg:px-6">
          <div className="flex items-center gap-1 lg:gap-2">
            <SidebarTrigger className="-ml-1" />
            <Separator
              orientation="vertical"
              className="mx-2 data-[orientation=vertical]:h-4 data-[orientation=vertical]:self-center"
            />
          </div>
          <div className="flex items-center gap-2">
            {version !== "" && (
              <span className="font-medium text-muted-foreground text-xs tabular-nums">
                {t("versionBadge", { version })}
              </span>
            )}
            <ThemeSwitcher />
            <NavUser name={displayName} />
          </div>
        </div>
      </header>
      <div className="min-h-0 min-w-0 flex-1 overflow-x-hidden p-4 md:p-6">{children}</div>
    </>
  );
}
