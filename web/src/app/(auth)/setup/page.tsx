"use client";

import { useEffect, useState } from "react";

import { useRouter } from "next/navigation";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

export default function SetupPage() {
  "use no memo";
  const { t: swt } = useI18n();

  const router = useRouter();
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [checking, setChecking] = useState(true);
  const [unavailable, setUnavailable] = useState(false);

  useEffect(() => {
    api
      .authStatus()
      .then(({ initialized }) => {
        if (initialized) router.replace("/login");
      })
      .catch((err) => {
        setError(err instanceof Error ? err.message : swt("interface.m0001"));
        setUnavailable(true);
      })
      .finally(() => setChecking(false));
  }, [router, swt]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (password !== confirm) {
      setError(swt("interface.m0041"));
      return;
    }
    if (password.length < 8) {
      setError(swt("interface.m0042"));
      return;
    }
    setLoading(true);
    setError("");
    try {
      const { token } = await api.initPassword(password);
      auth.setToken(token);
      router.replace("/function/tasks");
    } catch (err) {
      setError(err instanceof Error ? err.message : swt("interface.m0043"));
    } finally {
      setLoading(false);
    }
  }

  if (checking) return null;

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
              {"//"} INITIAL OPERATOR PROVISIONING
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
              {"//"} {unavailable ? "SERVICE_STATUS" : "BOOTSTRAP"}
            </div>
            <h1 className="font-semibold text-2xl tracking-tight">
              {unavailable ? swt("settings.setupUnavailableTitle") : swt("interface.m0044")}
            </h1>
            <p className="mx-auto max-w-sm text-muted-foreground text-sm">
              {unavailable ? swt("settings.setupUnavailableHelp") : swt("interface.m0045")}
            </p>
          </div>
          {unavailable ? (
            <div className="flex flex-col gap-4">
              {error && (
                <p className="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-center text-destructive text-sm">
                  {error}
                </p>
              )}
              <Button type="button" className="w-full font-mono font-semibold" onClick={() => window.location.reload()}>
                {swt("common.retry")}
              </Button>
            </div>
          ) : (
            <form onSubmit={handleSubmit} className="flex flex-col gap-4">
              <div className="space-y-1.5">
                <Label htmlFor="password" className="font-mono text-xs uppercase tracking-wider text-muted-foreground">
                  {swt("interface.m0046")}
                </Label>
                <Input
                  id="password"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder={swt("interface.m0047")}
                  autoFocus
                  autoComplete="new-password"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="confirm" className="font-mono text-xs uppercase tracking-wider text-muted-foreground">
                  {swt("interface.m0048")}
                </Label>
                <Input
                  id="confirm"
                  type="password"
                  value={confirm}
                  onChange={(e) => setConfirm(e.target.value)}
                  placeholder={swt("interface.m0049")}
                  autoComplete="new-password"
                />
              </div>
              {error && (
                <p className="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive text-sm">
                  {error}
                </p>
              )}
              <Button
                type="submit"
                className="mt-1 w-full font-mono font-semibold"
                disabled={loading || !password || !confirm}
              >
                {loading ? swt("interface.m0050") : swt("interface.m0051")}
              </Button>
            </form>
          )}
        </div>
      </div>
    </div>
  );
}
