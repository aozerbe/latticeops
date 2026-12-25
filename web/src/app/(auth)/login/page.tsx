"use client";

import { useEffect, useState } from "react";

import { useRouter } from "next/navigation";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useI18n } from "@/i18n";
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
      <div
        role="status"
        className="flex min-h-dvh items-center justify-center bg-background font-mono text-muted-foreground text-sm"
      >
        {swt("interface.m0004")}
      </div>
    );
  }

  return (
    <div className="relative flex min-h-dvh bg-background">
      {/* Left tactical panel */}
      <div className="relative hidden flex-col items-center justify-center overflow-hidden border-slate-800/80 border-r bg-[#020617] p-12 text-center lg:flex lg:w-5/12">
        <div className="bg-dot-grid pointer-events-none absolute inset-0 opacity-60" aria-hidden="true" />
        <div className="bg-tech-grid pointer-events-none absolute inset-0 opacity-20" aria-hidden="true" />
        <div
          className="pointer-events-none absolute inset-0 bg-[radial-gradient(circle_at_center,rgba(6,182,212,0.12),transparent_65%)]"
          aria-hidden="true"
        />

        <div className="relative z-10 flex flex-col items-center gap-8">
          <div className="relative flex items-center justify-center">
            <div className="absolute size-80 rounded-full border border-cyan-500/15" />
            <div className="absolute size-60 rounded-full border border-[#1779FF]/25" />
            <div className="absolute size-40 rounded-full border border-cyan-400/35" />
            {/* eslint-disable-next-line @next/next/no-img-element */}
            <img src="/latticeops.svg" alt="LatticeOps" width={144} height={144} className="relative drop-shadow-lg" />
          </div>

          <div className="space-y-3">
            <div className="inline-flex items-center gap-2 rounded-sm border border-cyan-500/30 bg-slate-900/80 px-3 py-1.5 font-mono font-bold text-cyan-400 text-sm tracking-wider">
              <span className="text-cyan-500">&gt;_</span>
              <span>[LATTICEOPS]</span>
            </div>
            <p className="font-mono text-[11px] text-slate-400 uppercase tracking-widest">
              {"//"} AUTHORIZED SECURITY CONSOLE
            </p>
          </div>
        </div>
      </div>

      {/* Right form panel */}
      <div className="relative flex w-full items-center justify-center overflow-hidden bg-background p-6 sm:p-10 lg:w-7/12">
        <div className="bg-dot-grid pointer-events-none absolute inset-0 opacity-25" aria-hidden="true" />
        <div className="terminal-panel relative z-10 w-full max-w-md space-y-8 rounded-xl p-8 shadow-xl">
          <div className="space-y-3 text-center">
            <div className="inline-flex items-center gap-2 rounded-sm border border-cyan-500/30 bg-cyan-500/10 px-2.5 py-1 font-mono font-semibold text-cyan-600 text-xs tracking-wider lg:hidden dark:text-cyan-400">
              <span>&gt;_</span>
              <span>[LATTICEOPS]</span>
            </div>
            <div className="font-mono text-[11px] text-cyan-600 uppercase tracking-widest dark:text-cyan-400">
              {"//"} AUTHENTICATION
            </div>
            <h1 className="font-semibold text-2xl tracking-tight">{swt("interface.m0005")}</h1>
            <p className="mx-auto max-w-sm text-muted-foreground text-sm">{swt("interface.m0006")}</p>
          </div>
          <form onSubmit={handleSubmit} className="flex flex-col gap-4">
            <div className="space-y-1.5">
              <Label htmlFor="username" className="font-mono text-xs uppercase tracking-wider text-muted-foreground">
                {swt("interface.m0007")}
              </Label>
              <Input
                id="username"
                value="LATTICEOPS"
                readOnly
                className="bg-muted/70 font-mono text-muted-foreground text-sm"
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="password" className="font-mono text-xs uppercase tracking-wider text-muted-foreground">
                {swt("interface.m0008")}
              </Label>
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
            {error && (
              <p className="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive text-sm">
                {error}
              </p>
            )}
            <Button type="submit" className="mt-1 w-full font-mono font-semibold" disabled={loading || !password}>
              {loading ? swt("interface.m0012") : swt("interface.m0005")}
            </Button>
          </form>
        </div>
      </div>
    </div>
  );
}
