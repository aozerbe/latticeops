"use client";

function legacyStorageKeys(key: string): string[] {
  if (key.startsWith("latticeops_") || key.startsWith("latticeops.")) {
    const suffix = key.slice("latticeops".length);
    return [`scopeweaver${suffix}`, `artex${suffix}`];
  }
  if (key.startsWith("scopeweaver_") || key.startsWith("scopeweaver.")) {
    return [`artex${key.slice("scopeweaver".length)}`];
  }
  return [];
}

export function setLocalStorageValue(key: string, value: string) {
  try {
    window.localStorage.setItem(key, value);
    for (const legacy of legacyStorageKeys(key)) window.localStorage.removeItem(legacy);
  } catch (error) {
    if (process.env.NODE_ENV !== "production") {
      console.error("[localStorage] Failed to write value:", error);
    }
  }
}

export function getLocalStorageValue(key: string): string | null {
  try {
    const value = window.localStorage.getItem(key);
    if (value !== null) return value;
    for (const legacy of legacyStorageKeys(key)) {
      const migrated = window.localStorage.getItem(legacy);
      if (migrated !== null) return migrated;
    }
    return null;
  } catch {
    return null;
  }
}
