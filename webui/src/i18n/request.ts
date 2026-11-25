// next-intl request config. Locale routing is not wired yet (see README.md in
// this directory), so this serves the default locale statically — compatible
// with `output: "export"`.
import { getRequestConfig } from "next-intl/server";

import { defaultLocale, getMessages } from "./config";

export default getRequestConfig(async () => ({
  locale: defaultLocale,
  messages: getMessages(defaultLocale),
}));
