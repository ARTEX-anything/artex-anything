"use client";

import { useEffect, useState } from "react";

import Link from "next/link";

import { useTranslations } from "next-intl";

import { SystemPageHeader } from "@/components/system-page-header";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { api } from "@/lib/api";
import type { Health, Version } from "@/lib/types";

function InfoRow({ label, value, mono }: { readonly label: string; readonly value: string; readonly mono?: boolean }) {
  return (
    <div className="flex flex-col gap-1 py-2 sm:flex-row sm:items-center sm:gap-4">
      <span className="shrink-0 text-muted-foreground text-sm sm:w-32">{label}</span>
      <span className={mono ? "break-all font-mono text-sm" : "text-sm"}>{value}</span>
    </div>
  );
}

function HealthBadge({
  healthy,
  okLabel,
  downLabel,
}: {
  readonly healthy: boolean;
  readonly okLabel: string;
  readonly downLabel: string;
}) {
  if (healthy) {
    return (
      <Badge variant="outline" className="w-fit border-emerald-500/50 text-emerald-600 dark:text-emerald-400">
        {okLabel}
      </Badge>
    );
  }
  return (
    <Badge variant="outline" className="w-fit border-destructive/50 text-destructive">
      {downLabel}
    </Badge>
  );
}

// System settings, read-only. ARTEX's settings page is a big form over
// /api/settings; the CP3 contract has no settings endpoints — only the public
// meta routes — so this page reports exactly what the server exposes today
// (health + version) and links to the related system pages. Honest placeholder
// over invented features.
export default function SystemSettingsPage() {
  const t = useTranslations("system.settings");
  const tn = useTranslations("nav");
  const [health, setHealth] = useState<Health | null>(null);
  const [version, setVersion] = useState<Version | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    Promise.all([api.health(), api.version()])
      .then(([h, v]) => {
        setHealth(h);
        setVersion(v);
      })
      .catch((e) => setError((e as Error).message));
  }, []);

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <SystemPageHeader title={tn("settings")} subtitle={t("subtitle")} />

      {error && (
        <p className="text-destructive text-sm">
          {t("notLoaded")} ({error})
        </p>
      )}

      <Card>
        <CardHeader>
          <CardTitle className="text-sm">{t("serverSection")}</CardTitle>
        </CardHeader>
        <CardContent className="divide-y">
          <InfoRow label={t("name")} value={version?.name ?? "…"} />
          <InfoRow label={t("version")} value={version?.version ?? health?.version ?? "…"} mono />
          <div className="flex flex-col gap-1 py-2 sm:flex-row sm:items-center sm:gap-4">
            <span className="shrink-0 text-muted-foreground text-sm sm:w-32">{t("status")}</span>
            {health ? (
              <HealthBadge healthy={health.ok} okLabel={t("statusOk")} downLabel={t("statusDown")} />
            ) : (
              <Skeleton className="h-5 w-24" />
            )}
          </div>
          <InfoRow label={t("model")} value={version?.model ?? "…"} mono />
          <InfoRow label={t("baseUrl")} value={version?.base_url ?? "…"} mono />
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-sm">{t("linksSection")}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2 text-sm">
          <Link className="text-primary underline-offset-4 hover:underline" href="/system/llm">
            {tn("llm")}
          </Link>
          <Link className="text-primary underline-offset-4 hover:underline" href="/system/logs">
            {tn("logs")}
          </Link>
        </CardContent>
      </Card>

      <p className="text-muted-foreground text-sm">{t("readOnlyNote")}</p>
    </div>
  );
}
