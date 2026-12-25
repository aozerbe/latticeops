"use client";

import { setClientCookie } from "../cookie.client";
import { setLocalStorageValue } from "../local-storage.client";
import { PREFERENCE_PERSISTENCE, type PreferenceKey, resolveFontKey } from "./preferences-config";

export async function persistPreference(key: PreferenceKey, value: string) {
  const mode = PREFERENCE_PERSISTENCE[key];
  const nextValue = key === "font" ? resolveFontKey(value) : value;

  switch (mode) {
    case "none":
      return;

    // Static export has no Node server; browser cookies replace server-cookie writes with equivalent semantics.
    case "server-cookie":
    case "client-cookie":
      setClientCookie(key, nextValue);
      return;

    case "localStorage":
      setLocalStorageValue(key, nextValue);
      return;

    default:
      return;
  }
}
