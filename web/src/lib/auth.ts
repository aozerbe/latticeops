const TOKEN_KEY = "latticeops_token";
const LEGACY_TOKEN_KEYS = ["scopeweaver_token", "artex_token"];
const TOKEN_KEYS = [TOKEN_KEY, ...LEGACY_TOKEN_KEYS];
const COOKIE_MAX_AGE = 7 * 24 * 60 * 60; // Seven days in seconds.

export interface CurrentUser {
  id: string;
  name: string;
  username: string;
  email: string;
  avatar: string;
  role: string;
}

export const auth = {
  getToken(): string | null {
    if (typeof window === "undefined") return null;
    // Mock mode returns a fake token without real authentication so route guards allow the demo.
    for (const key of TOKEN_KEYS) {
      const token = localStorage.getItem(key);
      if (token !== null) return token;
    }
    return process.env.NEXT_PUBLIC_MOCK === "1" ? "mock-demo" : null;
  },

  setToken(token: string): void {
    localStorage.setItem(TOKEN_KEY, token);
    for (const key of LEGACY_TOKEN_KEYS) localStorage.removeItem(key);
    // Write the cookie synchronously for Next.js server middleware.
    document.cookie = `${TOKEN_KEY}=${encodeURIComponent(token)}; path=/; max-age=${COOKIE_MAX_AGE}; SameSite=Lax`;
    for (const key of LEGACY_TOKEN_KEYS) document.cookie = `${key}=; path=/; max-age=0`;
  },

  clearToken(): void {
    for (const key of TOKEN_KEYS) {
      localStorage.removeItem(key);
      document.cookie = `${key}=; path=/; max-age=0`;
    }
  },

  // Read JWT sub for display only; this does not verify signatures.
  getCurrentUser(): CurrentUser | null {
    const token = this.getToken();
    if (!token) return null;
    try {
      const parts = token.split(".");
      if (parts.length !== 3) return null;
      // base64url → base64
      const payload = JSON.parse(atob(parts[1].replace(/-/g, "+").replace(/_/g, "/")));
      const username: string = payload.sub ?? "LATTICEOPS";
      return { id: "1", name: username, username, email: "", avatar: "", role: "operator" };
    } catch {
      return null;
    }
  },
};
