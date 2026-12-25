import { format } from "date-fns";
import { enUS } from "date-fns/locale";
import type { Locale as CalendarLocale } from "react-day-picker";

import type { Locale } from "./config.ts";

export const DATE_FNS_LOCALES = { en: enUS } satisfies Record<Locale, CalendarLocale>;

export function calendarLocale(locale: Locale, supplied?: Partial<CalendarLocale>): Partial<CalendarLocale> {
  return supplied ?? DATE_FNS_LOCALES[locale];
}

export function formatRangeDate(locale: Locale, date: Date): string {
  return format(date, "d MMM yyyy", { locale: DATE_FNS_LOCALES[locale] });
}
