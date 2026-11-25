// Locale config for next-intl. Locale routing ([locale] segments) is NOT
// wired yet — C2/C3 can add it when real pages land. For now the app renders
// in the default locale and NextIntlClientProvider is fed static messages in
// src/app/layout.tsx.

import en from "@/../messages/en.json";
import zh from "@/../messages/zh.json";

export const locales = ["en", "zh"] as const;
export type Locale = (typeof locales)[number];
export const defaultLocale: Locale = "en";

export const messages = {
  en,
  zh,
} as const;

export function getMessages(locale: Locale = defaultLocale) {
  return messages[locale];
}
