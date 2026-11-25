"use client";

import { useEffect, useState } from "react";

import { useRouter } from "next/navigation";

import { useTranslations } from "next-intl";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

import { authLoginRequest } from "../auth-api";

// Adapted from ARTEX's (auth)/login: same split-panel layout and check-before-
// render flow, simplified for our single-password auth (CP3 has no username and
// no separate terms-of-use gate). All literals live in the `auth` namespace.
export default function LoginPage() {
  const router = useRouter();
  const t = useTranslations("auth");
  const tc = useTranslations("common");
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [checking, setChecking] = useState(true);

  useEffect(() => {
    // Already signed in? Go straight to the app (static export has no
    // middleware to do this for us).
    const token = auth.getToken();
    if (token) {
      // localStorage may still hold credentials whose mirrored cookie was lost.
      // Re-sync first, then do a full load so no stale router cache bounces us
      // back to this page while it is still checking.
      auth.setToken(token);
      window.location.replace("/dashboard");
      return;
    }
    api
      .authState()
      .then(({ initialized }) => {
        if (!initialized) router.replace("/setup");
      })
      .catch(() => setError(t("backendUnavailable")))
      .finally(() => setChecking(false));
  }, [router, t]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setLoading(true);
    setError("");
    try {
      const { token } = await authLoginRequest(password);
      auth.setToken(token);
      // Hard navigation: the (main) guard re-runs against the fresh cookie.
      window.location.replace("/dashboard");
    } catch {
      setError(t("loginFailed"));
    } finally {
      setLoading(false);
    }
  }

  if (checking) {
    return (
      <div role="status" className="flex min-h-dvh items-center justify-center text-muted-foreground">
        {t("checking")}
      </div>
    );
  }

  return (
    <div className="flex h-dvh">
      {/* Brand panel */}
      <div className="hidden flex-col items-center justify-center gap-6 bg-primary p-12 text-center text-primary-foreground lg:flex lg:w-1/3">
        <div className="relative flex items-center justify-center">
          <div className="absolute size-80 rounded-full border border-primary-foreground/10" />
          <div className="absolute size-60 rounded-full border border-primary-foreground/15" />
          <div className="absolute size-40 rounded-full border border-primary-foreground/20" />
          <span className="relative flex size-32 items-center justify-center rounded-2xl border border-primary-foreground/20 font-bold text-4xl">
            AX
          </span>
        </div>
        <div className="space-y-1">
          <p className="font-semibold text-lg">{tc("appName")}</p>
          <p className="text-primary-foreground/70 text-sm">{t("brandTagline")}</p>
        </div>
      </div>

      {/* Form panel */}
      <div className="flex w-full items-center justify-center bg-background p-8 lg:w-2/3">
        <div className="w-full max-w-md space-y-10 py-24 lg:py-32">
          <div className="space-y-4 text-center">
            <h2 className="font-medium text-2xl tracking-tight">{t("loginTitle")}</h2>
            <p className="mx-auto max-w-xl text-muted-foreground">{t("loginSubtitle")}</p>
          </div>
          <form onSubmit={handleSubmit} className="flex flex-col gap-4">
            <div className="space-y-1.5">
              <Label htmlFor="password">{t("password")}</Label>
              <Input
                id="password"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder={t("passwordPlaceholder")}
                autoFocus
                autoComplete="current-password"
              />
            </div>
            {error && <p className="text-destructive text-sm">{error}</p>}
            <Button type="submit" className="w-full" disabled={loading || !password}>
              {loading ? t("signingIn") : t("signIn")}
            </Button>
          </form>
        </div>
      </div>
    </div>
  );
}
