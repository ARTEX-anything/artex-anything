"use client";

import { useEffect, useState } from "react";

import { Info } from "lucide-react";
import { useTranslations } from "next-intl";

import { SystemPageHeader } from "@/components/system-page-header";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { api } from "@/lib/api";
import type { Version } from "@/lib/types";

function ConfigRow({
  label,
  value,
  mono,
}: {
  readonly label: string;
  readonly value: string;
  readonly mono?: boolean;
}) {
  return (
    <div className="flex flex-col gap-1 py-2 sm:flex-row sm:items-center sm:gap-4">
      <span className="shrink-0 text-muted-foreground text-sm sm:w-32">{label}</span>
      <span className={mono ? "break-all font-mono text-sm" : "text-sm"}>{value}</span>
    </div>
  );
}

// LLM settings page. CP3 exposes the effective LLM config READ-ONLY through
// GET /api/version ({name, version, model, base_url}) — there is no
// GET/PUT /api/llm and no connection-test endpoint in the contract yet, so
// this page renders the current config and says so, instead of inventing
// endpoints. The save form / "Test connection" button land together with the
// LLM-config API:
//   <Button variant="outline" disabled>{t("test")}</Button>
export default function SystemLLMPage() {
  const t = useTranslations("system.llm");
  const tn = useTranslations("nav");
  const [version, setVersion] = useState<Version | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api
      .version()
      .then(setVersion)
      .catch((e) => setError((e as Error).message));
  }, []);

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <SystemPageHeader title={tn("llm")} subtitle={t("subtitle")} />

      {error ? (
        <Card className="border-destructive/40">
          <CardHeader>
            <CardTitle className="text-destructive text-sm">{t("notLoaded")}</CardTitle>
          </CardHeader>
          <CardContent className="text-muted-foreground text-sm">{error}</CardContent>
        </Card>
      ) : (
        <Card>
          <CardHeader>
            <CardTitle className="text-sm">{t("currentConfig")}</CardTitle>
          </CardHeader>
          <CardContent className="divide-y">
            {version ? (
              <>
                <ConfigRow label={t("model")} value={version.model} mono />
                <ConfigRow label={t("baseUrl")} value={version.base_url} mono />
                <ConfigRow label={t("serverName")} value={version.name} />
              </>
            ) : (
              <div className="flex flex-col gap-3 py-2">
                <Skeleton className="h-5 w-64" />
                <Skeleton className="h-5 w-80" />
              </div>
            )}
          </CardContent>
        </Card>
      )}

      <p className="flex items-start gap-2 text-muted-foreground text-sm">
        <Info className="mt-0.5 size-4 shrink-0" />
        {t("readOnlyNote")}
      </p>
    </div>
  );
}
