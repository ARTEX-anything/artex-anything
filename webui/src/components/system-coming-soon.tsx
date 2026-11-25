"use client";

import { Hammer } from "lucide-react";
import { useTranslations } from "next-intl";

import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty";

// Shared empty-state for the registry stub pages (agents / MCP / skills /
// tools): same dashed-border Empty pattern as ARTEX's list pages, with an
// honest "not in this release" message. Strings live in the `system.stub`
// namespace.
export function SystemComingSoon() {
  const t = useTranslations("system.stub");
  return (
    <Empty className="border md:py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <Hammer />
        </EmptyMedia>
        <EmptyTitle>{t("title")}</EmptyTitle>
        <EmptyDescription>{t("body")}</EmptyDescription>
      </EmptyHeader>
    </Empty>
  );
}
