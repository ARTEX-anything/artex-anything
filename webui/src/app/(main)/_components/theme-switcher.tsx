"use client";

import { useEffect, useState } from "react";

import { Monitor, Moon, Sun } from "lucide-react";
import { useTranslations } from "next-intl";
import { useTheme } from "next-themes";

import { Button } from "@/components/ui/button";

// Ported from ARTEX's theme-switcher (light → dark → system cycle button).
// ARTEX cycled a data-theme-mode attribute via its preferences store; our
// shell uses next-themes (class attribute), so the cycle goes through useTheme.
const THEME_CYCLE = ["light", "dark", "system"] as const;

export function ThemeSwitcher() {
  const { theme, setTheme } = useTheme();
  const [mounted, setMounted] = useState(false);
  const t = useTranslations("common");

  // next-themes resolves the theme on the client only; render a neutral icon
  // until mounted so server and client markup agree (no hydration mismatch).
  useEffect(() => setMounted(true), []);

  const current =
    mounted && THEME_CYCLE.includes(theme as (typeof THEME_CYCLE)[number])
      ? (theme as (typeof THEME_CYCLE)[number])
      : "system";

  const cycleTheme = () => {
    const next = THEME_CYCLE[(THEME_CYCLE.indexOf(current) + 1) % THEME_CYCLE.length];
    setTheme(next);
  };

  const LABEL_KEYS = { light: "themeLight", dark: "themeDark", system: "themeSystem" } as const;
  const ICONS = { light: Sun, dark: Moon, system: Monitor } as const;
  const label = t(LABEL_KEYS[current]);
  const Icon = ICONS[current];

  return (
    <Button
      size="icon"
      variant="ghost"
      onClick={cycleTheme}
      aria-label={`${t("themeSwitch")}: ${label}`}
      title={`${t("themeSwitch")}: ${label}`}
    >
      <Icon />
    </Button>
  );
}
