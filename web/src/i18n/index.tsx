"use client";

// React binding for the English message store. Components call useI18n() and
// render t("namespace.key").

import { createContext, Fragment, type ReactNode, useContext, useEffect } from "react";

import type { MessageKey } from "./catalog.ts";
import { DEFAULT_LOCALE, type Locale } from "./config.ts";
import { createFormatters, type Formatters, type MessageParams } from "./format.ts";
import { getLocale, initializeLocale, setLocale, translateIn } from "./runtime.ts";

export type { MessageKey } from "./catalog.ts";
export type { Locale } from "./config.ts";
export { DEFAULT_LOCALE, LOCALE_NATIVE_NAMES, LOCALES, SUPPORTED_LOCALES } from "./config.ts";
export { getLocale, hasMessage, localeHeaders, localizedUrl, setLocale, translate } from "./runtime.ts";

export type TFunction = (key: MessageKey, params?: MessageParams) => string;
export type RichParams = Record<string, ReactNode>;
export type RichTags = Record<string, (chunk: ReactNode) => ReactNode>;
export type RichFunction = (key: MessageKey, params?: RichParams, tags?: RichTags) => ReactNode;

export interface I18n {
  locale: Locale;
  setLocale: (locale: Locale) => void;
  t: TFunction;
  rich: RichFunction;
  fmt: Formatters;
}

const TOKEN = /<([A-Za-z][A-Za-z0-9]*)>([\s\S]*?)<\/\1>|\{([A-Za-z_][A-Za-z0-9_]*)\}/g;

// renderRich supports ReactNode placeholders ({name}) and simple non-nested
// tags (<code>text</code>) rendered through the supplied tag functions.
export function renderRich(message: string, params: RichParams = {}, tagFns: RichTags = {}): ReactNode {
  const out: ReactNode[] = [];
  let last = 0;
  let index = 0;
  const pushText = (text: string) => {
    if (text) out.push(text);
  };
  for (const match of message.matchAll(TOKEN)) {
    const start = match.index ?? 0;
    pushText(message.slice(last, start));
    last = start + match[0].length;
    if (match[1] !== undefined) {
      const fn = tagFns[match[1]];
      const inner = renderRich(match[2], params, tagFns);
      out.push(<Fragment key={`t${index++}`}>{fn ? fn(inner) : inner}</Fragment>);
    } else {
      const name = match[3];
      out.push(<Fragment key={`p${index++}`}>{Object.hasOwn(params, name) ? params[name] : match[0]}</Fragment>);
    }
  }
  pushText(message.slice(last));
  return out.length === 1 ? out[0] : out;
}

const t: TFunction = (key, params) => translateIn(DEFAULT_LOCALE, key, params);

const englishI18n: I18n = {
  locale: DEFAULT_LOCALE,
  setLocale,
  t,
  rich: (key, params, tags) => renderRich(translateIn(DEFAULT_LOCALE, key), params, tags),
  fmt: createFormatters(DEFAULT_LOCALE),
};

const I18nContext = createContext<I18n>(englishI18n);

export function LocaleProvider({ children }: { children: ReactNode }) {
  useEffect(() => {
    initializeLocale();
    document.documentElement.lang = getLocale();
    document.title = englishI18n.t("app.metaTitle");
  }, []);
  return <I18nContext.Provider value={englishI18n}>{children}</I18nContext.Provider>;
}

export function useI18n(): I18n {
  return useContext(I18nContext);
}

export function useT(): TFunction {
  return useContext(I18nContext).t;
}
