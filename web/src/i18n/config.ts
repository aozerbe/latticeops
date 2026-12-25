// English-only locale constants and pure helpers shared by the UI runtime, the
// API client, and the node tests. Keep this module free of DOM access and path
// aliases so `node --test` can import it directly.

export type Locale = "en";
export const SUPPORTED_LOCALES = ["en"] as const;
export const LOCALES = SUPPORTED_LOCALES;
export const DEFAULT_LOCALE: Locale = "en";

// Persistence contract shared with the backend:
// localStorage for the UI, a cookie so the server can align responses.
export const LOCALE_STORAGE_KEY = "latticeops.locale";
export const LOCALE_STORAGE_KEYS = [LOCALE_STORAGE_KEY, "scopeweaver.locale", "artex.locale"];
export const LOCALE_COOKIE = "latticeops_locale";
export const LOCALE_COOKIES = [LOCALE_COOKIE, "scopeweaver_locale", "artex_locale"];
export const LOCALE_COOKIE_MAX_AGE = 365 * 24 * 60 * 60;

// Query parameter used where headers cannot be set (EventSource, downloads).
export const LOCALE_QUERY_PARAM = "lang";

export const LOCALE_NATIVE_NAMES: Record<Locale, string> = {
  en: "English",
};

export function isLocale(value: unknown): value is Locale {
  return value === "en";
}

// normalizeLocale accepts "en" and English BCP-47 regional tags ("en-US", "en_GB")
// and maps them onto "en"; anything else yields null.
export function normalizeLocale(value: unknown): Locale | null {
  if (typeof value !== "string") return null;
  const tag = value.trim().toLowerCase().replaceAll("_", "-");
  if (!tag) return null;
  const [base, ...parts] = tag.split("-");
  if (base !== "en") return null;
  if (parts.some((part) => !part || /[ ;]/.test(part))) return null;
  return "en";
}

export function intlLocale(_locale: Locale = DEFAULT_LOCALE): string {
  return "en-US";
}

export function localeCookie(_locale: Locale = DEFAULT_LOCALE): string {
  return `${LOCALE_COOKIE}=${DEFAULT_LOCALE}; Path=/; Max-Age=${LOCALE_COOKIE_MAX_AGE}; SameSite=Lax`;
}

export function readCookieLocale(cookie: string): Locale | null {
  const values = new Map<string, string>();
  for (const part of cookie.split(";")) {
    const [name, ...rest] = part.trim().split("=");
    if (LOCALE_COOKIES.includes(name)) values.set(name, rest.join("="));
  }
  for (const name of LOCALE_COOKIES) {
    const value = values.get(name);
    if (value === undefined) continue;
    try {
      return normalizeLocale(decodeURIComponent(value));
    } catch {
      return null;
    }
  }
  return null;
}

// withLocaleQuery appends lang=en to a URL (absolute or path-only),
// keeping any hash fragment and leaving an explicit lang parameter untouched.
export function withLocaleQuery(url: string, locale: Locale = DEFAULT_LOCALE): string {
  const hashIndex = url.indexOf("#");
  const base = hashIndex >= 0 ? url.slice(0, hashIndex) : url;
  const hash = hashIndex >= 0 ? url.slice(hashIndex) : "";
  const queryIndex = base.indexOf("?");
  if (queryIndex >= 0) {
    const params = new URLSearchParams(base.slice(queryIndex + 1));
    if (params.has(LOCALE_QUERY_PARAM)) return url;
  }
  const sep = queryIndex >= 0 ? (base.endsWith("?") || base.endsWith("&") ? "" : "&") : "?";
  return `${base}${sep}${LOCALE_QUERY_PARAM}=${locale}${hash}`;
}

// withLocaleHeaders returns a header record carrying Accept-Language. Headers
// supplied by the caller (auth, content type, or an explicit Accept-Language)
// always win.
export function withLocaleHeaders(locale: Locale = DEFAULT_LOCALE, headers?: HeadersInit): Record<string, string> {
  const out: Record<string, string> = { "Accept-Language": locale };
  if (!headers) return out;
  const entries: [string, string][] =
    typeof Headers !== "undefined" && headers instanceof Headers
      ? Array.from(headers.entries())
      : Array.isArray(headers)
        ? (headers as [string, string][])
        : Object.entries(headers as Record<string, string>);
  for (const [key, value] of entries) {
    if (key.toLowerCase() === "accept-language") delete out["Accept-Language"];
    out[key] = value;
  }
  return out;
}
