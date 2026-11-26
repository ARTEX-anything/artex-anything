"use client";

import { useEffect, useState } from "react";

import { Loader2, Save } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { SystemPageHeader } from "@/components/system-page-header";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { api } from "@/lib/api";
import type { LlmConfig } from "@/lib/types";

// LLM settings page — GET /api/llm on load, PUT /api/llm on save. The shape is
// {"model","base_url"} in both directions (the server persists it into the
// resolved config; a restarted server picks it up).
export default function SystemLLMPage() {
  const t = useTranslations("system.llm");
  const tn = useTranslations("nav");
  const tc = useTranslations("common");
  const [config, setConfig] = useState<LlmConfig | null>(null);
  const [model, setModel] = useState("");
  const [baseUrl, setBaseUrl] = useState("");
  const [loadError, setLoadError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    api
      .llmGet()
      .then((c) => {
        setConfig(c);
        setModel(c.model);
        setBaseUrl(c.base_url);
      })
      .catch((e: unknown) => setLoadError((e as Error).message));
  }, []);

  async function save() {
    if (saving) return;
    setSaving(true);
    try {
      const saved = await api.llmPut({ model: model.trim(), base_url: baseUrl.trim() });
      setConfig(saved);
      setModel(saved.model);
      setBaseUrl(saved.base_url);
      toast.success(t("savedToast"));
    } catch (e) {
      toast.error(`${t("saveFailed")}: ${(e as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  const dirty = config != null && (model.trim() !== config.model || baseUrl.trim() !== config.base_url);
  const invalid = model.trim() === "";

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <SystemPageHeader title={tn("llm")} subtitle={t("subtitle")} />

      {loadError ? (
        <Card className="border-destructive/40">
          <CardHeader>
            <CardTitle className="text-destructive text-sm">{t("notLoaded")}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3 text-muted-foreground text-sm">
            <span>{loadError}</span>
            <Button variant="outline" size="sm" className="w-fit" onClick={() => window.location.reload()}>
              {tc("retry")}
            </Button>
          </CardContent>
        </Card>
      ) : (
        <Card>
          <CardHeader>
            <CardTitle className="text-sm">{t("currentConfig")}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {config ? (
              <form
                className="flex flex-col gap-4"
                onSubmit={(e) => {
                  e.preventDefault();
                  void save();
                }}
              >
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="llm-model">{t("model")}</Label>
                  <Input
                    id="llm-model"
                    value={model}
                    onChange={(e) => setModel(e.target.value)}
                    placeholder={t("modelPlaceholder")}
                    autoComplete="off"
                    spellCheck={false}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="llm-base-url">{t("baseUrl")}</Label>
                  <Input
                    id="llm-base-url"
                    value={baseUrl}
                    onChange={(e) => setBaseUrl(e.target.value)}
                    placeholder={t("baseUrlPlaceholder")}
                    autoComplete="off"
                    spellCheck={false}
                    className="font-mono text-sm"
                  />
                </div>
                <div className="flex items-center gap-2">
                  <Button type="submit" size="sm" disabled={saving || !dirty || invalid}>
                    {saving ? <Loader2 className="size-3.5 animate-spin" /> : <Save />}
                    {saving ? t("saving") : t("save")}
                  </Button>
                  {dirty && !invalid && <span className="text-muted-foreground text-xs">{t("unsaved")}</span>}
                  {invalid && <span className="text-destructive text-xs">{t("modelRequired")}</span>}
                </div>
              </form>
            ) : (
              <div className="flex flex-col gap-3 py-2">
                <Skeleton className="h-5 w-64" />
                <Skeleton className="h-5 w-80" />
                <Skeleton className="h-8 w-24" />
              </div>
            )}
          </CardContent>
        </Card>
      )}
    </div>
  );
}
