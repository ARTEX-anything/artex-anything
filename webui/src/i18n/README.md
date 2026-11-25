# webui i18n convention

Stack: `next-intl` v4, locales `en` + `zh` (see `src/i18n/config.ts`). Messages
live in `webui/messages/<locale>.json`, one top-level namespace per area
(`common`, `nav`, `dashboard`, `transcript`, `graph`, …).

## Rules for page agents (C2/C3)

ARTEX's frontend hardcodes Chinese UI literals. In THIS repo:

1. **No hardcoded user-facing strings in components.** When you copy a page
   from ARTEX, extract its Chinese literals into `messages/zh.json` under the
   right namespace and write the English counterpart in `messages/en.json`.
2. Use `useTranslations("<namespace>")` in client components (or
   `getTranslations` in server components) and reference keys — including
   dynamic ones like `t(\`kinds.${node.kind}\`)` — with both locales defining
   the same key set. Keep en/zh key sets in sync; a missing key renders the
   key name in dev.
3. Interpolation uses ICU syntax: `{count}` → `t("key", { count: n })`.
4. Add a new top-level namespace per page/area rather than one giant
   namespace; shared labels (buttons, generic status words) go in `common`.
5. Locale switching UI is not wired yet; the default locale is `en`. When you
   add locale routing, keep `src/i18n/config.ts` as the single source of the
   locale list.

CI grep-lint (landing later) will flag hardcoded CJK literals in
`webui/src/**` outside `messages/`, so follow rule 1 from the first commit of
your page.
