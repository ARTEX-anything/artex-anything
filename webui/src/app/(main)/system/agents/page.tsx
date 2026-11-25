"use client";

import { useTranslations } from "next-intl";

import { SystemComingSoon } from "@/components/system-coming-soon";
import { SystemPageHeader } from "@/components/system-page-header";

// Registry shell: agents/roles viewer. Not in the CP3 API contract — the stub
// keeps the IA stable until the registry stage lands.
export default function SystemAgentsPage() {
  const tn = useTranslations("nav");
  const t = useTranslations("system.agents");
  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <SystemPageHeader title={tn("agents")} subtitle={t("subtitle")} />
      <SystemComingSoon />
    </div>
  );
}
