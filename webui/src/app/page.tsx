"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

// Landing page → dashboard. A client-side replace (not next/navigation's
// redirect()) because server redirects don't survive `output: "export"` —
// they prerender to an error page.
export default function Home() {
  const router = useRouter();
  React.useEffect(() => {
    router.replace("/dashboard");
  }, [router]);
  return (
    <div className="flex min-h-screen items-center justify-center">
      <a href="/dashboard" className="text-primary text-sm underline underline-offset-2">
        /dashboard
      </a>
    </div>
  );
}
