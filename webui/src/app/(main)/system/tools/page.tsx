"use client";

import { useTranslations } from "next-intl";

import { SystemComingSoon } from "@/components/system-coming-soon";
import { SystemPageHeader } from "@/components/system-page-header";

// Registry shell: built-in and pack-provided tools. Not in the CP3 API
// contract — the stub keeps the IA stable until the registry stage lands.
export default function SystemToolsPage() {
  const tn = useTranslations("nav");
  const t = useTranslations("system.tools");
  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <SystemPageHeader title={tn("tools")} subtitle={t("subtitle")} />
      <SystemComingSoon />
    </div>
  );
}
