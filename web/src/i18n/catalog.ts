// Assemble the English catalog from all message namespaces.
// Keys are "<namespace>.<key>".

import { DEFAULT_LOCALE, type Locale } from "./config.ts";
import * as app from "./messages/app.ts";
import * as common from "./messages/common.ts";
import * as english from "./messages/english.ts";
import * as interfaceMessages from "./messages/interface.ts";
import * as providers from "./messages/providers.ts";
import * as settings from "./messages/settings.ts";

const namespaces = {
  providers,
  settings,
  english,
  interface: interfaceMessages,
  app,
  common,
};

type Namespaces = typeof namespaces;
type NamespaceName = keyof Namespaces & string;

export type MessageKey = {
  [N in NamespaceName]: `${N}.${keyof Namespaces[N]["en"] & string}`;
}[NamespaceName];

export type Catalog = Record<MessageKey, string>;

type NamespaceCatalogs = { [N in NamespaceName]: Record<keyof Namespaces[N]["en"], string> };

function namespaceTables(): NamespaceCatalogs {
  return Object.fromEntries(Object.entries(namespaces).map(([ns, mod]) => [ns, mod.en])) as NamespaceCatalogs;
}

const resources = {
  en: namespaceTables(),
} satisfies Record<Locale, NamespaceCatalogs>;

export const catalogLocales = Object.keys(resources);

function flatten(locale: Locale): Catalog {
  const out: Record<string, string> = {};
  for (const [ns, table] of Object.entries(resources[locale])) {
    for (const [key, value] of Object.entries(table)) out[`${ns}.${key}`] = value;
  }
  return out as Catalog;
}

export const catalogs: Record<Locale, Catalog> = {
  [DEFAULT_LOCALE]: flatten(DEFAULT_LOCALE),
};

export const namespaceNames = Object.keys(namespaces);
