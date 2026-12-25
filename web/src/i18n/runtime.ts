// Framework-agnostic English locale store. React components read it through
// LocaleProvider/useI18n (src/i18n/index.tsx); non-React modules such as the
// API client call getLocale()/translate() directly.

import { catalogs, type MessageKey } from "./catalog.ts";
import {
  DEFAULT_LOCALE,
  intlLocale,
  LOCALE_STORAGE_KEY,
  LOCALE_STORAGE_KEYS,
  type Locale,
  localeCookie,
  normalizeLocale,
  readCookieLocale,
  withLocaleHeaders,
  withLocaleQuery,
} from "./config.ts";
import { interpolate, type MessageParams } from "./format.ts";

type Listener = (locale: Locale) => void;

const current: Locale = DEFAULT_LOCALE;
let initialized = false;
const listeners = new Set<Listener>();

export function readStoredLocale(): Locale | null {
  if (typeof window === "undefined") return null;
  try {
    for (const key of LOCALE_STORAGE_KEYS) {
      const stored = normalizeLocale(window.localStorage.getItem(key));
      if (stored) return stored;
    }
  } catch {
    // Storage can be unavailable (privacy mode); fall through to the cookie.
  }
  return typeof document === "undefined" ? null : readCookieLocale(document.cookie);
}

export function initializeLocale() {
  if (initialized || typeof window === "undefined") return;
  initialized = true;
  persist(DEFAULT_LOCALE);
}

export function getLocale(): Locale {
  return current;
}

function persist(locale: Locale) {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(LOCALE_STORAGE_KEY, locale);
    for (const key of LOCALE_STORAGE_KEYS.slice(1)) window.localStorage.removeItem(key);
  } catch {
    // Ignore storage failures; the cookie still carries the preference.
  }
  // biome-ignore lint/suspicious/noDocumentCookie: plain cookie write keeps static export working.
  document.cookie = localeCookie(locale);
  document.documentElement.lang = locale;
}

export function setLocale(_next: Locale) {
  initialized = true;
  persist(DEFAULT_LOCALE);
}

export function subscribeLocale(listener: Listener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function hasMessage(key: string): key is MessageKey {
  return Object.hasOwn(catalogs.en, key);
}

// translateIn resolves English messages from the shipped catalog; an unknown key renders as itself.
export function translateIn(_locale: Locale, key: MessageKey, params?: MessageParams): string {
  const message = catalogs.en[key];
  return message === undefined ? key : interpolate(message, params);
}

export function translate(key: MessageKey, params?: MessageParams): string {
  return translateIn(DEFAULT_LOCALE, key, params);
}

export function localeHeaders(headers?: HeadersInit): Record<string, string> {
  return withLocaleHeaders(DEFAULT_LOCALE, headers);
}

export function localizedUrl(url: string): string {
  return withLocaleQuery(url, DEFAULT_LOCALE);
}

// Test hook: reset module state between cases.
export function __resetLocaleForTests() {
  initialized = false;
  listeners.clear();
}

export function getIntlLocale(): string {
  return intlLocale(DEFAULT_LOCALE);
}
