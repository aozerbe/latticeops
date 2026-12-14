"use client";

import { useEffect, useState } from "react";

import { useRouter } from "next/navigation";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useI18n } from "@/i18n";
import { LanguageSelector } from "@/i18n/language-selector";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

export default function LoginPage() {
  "use no memo";
  const { t: swt } = useI18n();

  const router = useRouter();
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [checking, setChecking] = useState(true);

  useEffect(() => {
    // Authenticated users go straight to the app; static export has no middleware redirect.
    const token = auth.getToken();
    if (token) {
      // localStorage may retain credentials after the cookie is lost. Synchronize before a fresh request,
      // so server guards or cached routes do not send users back to a login page still checking authentication.
      auth.setToken(token);
      window.location.replace("/function/tasks");
      return;
    }
    api
      .authStatus()
      .then(({ initialized }) => {
        if (!initialized) router.replace("/setup");
      })
      .catch(() => setError(swt("interface.m0001")))
      .finally(() => setChecking(false));
  }, [router, swt]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setLoading(true);
    setError("");
    try {
      const { token } = await api.login("LATTICEOPS", password);
      auth.setToken(token);
      window.location.replace("/function/tasks");
    } catch {
      setError(swt("interface.m0003"));
    } finally {
      setLoading(false);
    }
  }

  if (checking) {
    return (
      <div role="status" className="flex min-h-dvh items-center justify-center text-muted-foreground">
        {swt("interface.m0004")}
      </div>
    );
  }

  return (
    <div className="relative flex min-h-dvh">
      <div className="absolute top-4 right-4 z-10">
        <LanguageSelector />
      </div>
      {/* Left panel */}
      <div className="hidden flex-col items-center justify-center bg-primary p-12 text-center lg:flex lg:w-1/3">
        <div className="relative flex items-center justify-center">
          <div className="absolute size-80 rounded-full border border-primary-foreground/10" />
          <div className="absolute size-60 rounded-full border border-primary-foreground/15" />
          <div className="absolute size-40 rounded-full border border-primary-foreground/20" />
          {/* eslint-disable-next-line @next/next/no-img-element */}
          <img src="/latticeops.svg" alt="LatticeOps" width={160} height={160} className="relative" />
        </div>
      </div>

      {/* Right panel */}
      <div className="flex w-full items-center justify-center bg-background p-8 lg:w-2/3">
        <div className="w-full max-w-md space-y-10 py-24 lg:py-32">
          <div className="space-y-4 text-center">
            <h2 className="font-medium text-2xl tracking-tight">{swt("interface.m0005")}</h2>
            <p className="mx-auto max-w-xl text-muted-foreground">{swt("interface.m0006")}</p>
          </div>
          <form onSubmit={handleSubmit} className="flex flex-col gap-4">
            <div className="space-y-1.5">
              <Label htmlFor="username">{swt("interface.m0007")}</Label>
              <Input id="username" value="LATTICEOPS" readOnly className="bg-muted text-muted-foreground" />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="password">{swt("interface.m0008")}</Label>
              <Input
                id="password"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder={swt("interface.m0009")}
                autoFocus
                autoComplete="current-password"
              />
            </div>
            {error && <p className="text-destructive text-sm">{error}</p>}
            <Button type="submit" className="w-full" disabled={loading || !password}>
              {loading ? swt("interface.m0012") : swt("interface.m0005")}
            </Button>
          </form>
        </div>
      </div>
    </div>
  );
}
