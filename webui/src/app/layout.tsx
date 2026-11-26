import type { ReactNode } from "react";

import { GeistMono } from "geist/font/mono";
import { GeistSans } from "geist/font/sans";
import type { Metadata } from "next";
import { NextIntlClientProvider } from "next-intl";
import { ThemeProvider } from "next-themes";

import { Toaster } from "@/components/ui/sonner";
import { TooltipProvider } from "@/components/ui/tooltip";
import { defaultLocale, getMessages } from "@/i18n/config";

import "./globals.css";

export const metadata: Metadata = {
  title: "ARTEX-anything",
  description: "Agentic task packs — web UI",
};

// Skeleton root layout: fonts, theme provider, i18n provider. Locale routing
// ([locale] segments) is intentionally not wired yet — see src/i18n/README.md.
export default function RootLayout({ children }: Readonly<{ children: ReactNode }>) {
  const messages = getMessages(defaultLocale);
  return (
    <html lang={defaultLocale} suppressHydrationWarning>
      <body className={`${GeistSans.variable} ${GeistMono.variable} min-h-screen font-sans antialiased`}>
        <ThemeProvider attribute="class" defaultTheme="system" enableSystem disableTransitionOnChange>
          <NextIntlClientProvider locale={defaultLocale} messages={messages}>
            <TooltipProvider>
              {children}
              <Toaster />
            </TooltipProvider>
          </NextIntlClientProvider>
        </ThemeProvider>
      </body>
    </html>
  );
}
