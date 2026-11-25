import Link from "next/link";

export default function NotFound() {
  return (
    <div className="flex min-h-screen flex-col items-center justify-center gap-3">
      <p className="text-muted-foreground text-sm">404</p>
      <Link href="/dashboard" className="text-primary text-sm underline underline-offset-2">
        /dashboard
      </Link>
    </div>
  );
}
