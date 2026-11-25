"use client";

import { useTranslations } from "next-intl";

import { SystemComingSoon } from "@/components/system-coming-soon";
import { SystemPageHeader } from "@/components/system-page-header";

// Registry shell: external MCP tool servers. Not in the CP3 API contract — the
// stub keeps the IA stable until the registry stage lands.
export default function SystemMCPPage() {
  const tn = useTranslations("nav");
  const t = useTranslations("system.mcp");
  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <SystemPageHeader title={tn("mcp")} subtitle={t("subtitle")} />
      <SystemComingSoon />
    </div>
  );
}
