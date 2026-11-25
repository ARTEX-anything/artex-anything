// Shared page header for the /system/* pages — the title/subtitle block every
// ARTEX system page repeats (`<h1 class="text-xl…">…</h1>` + muted subtitle).
// Extracted so the stub pages and the real pages stay visually identical.
export function SystemPageHeader({ title, subtitle }: { readonly title: string; readonly subtitle?: string }) {
  return (
    <div>
      <h1 className="font-semibold text-xl tracking-tight">{title}</h1>
      {subtitle && <p className="text-muted-foreground text-sm">{subtitle}</p>}
    </div>
  );
}
