"use client";

import Link from "next/link";

import { Button } from "@/components/ui/button";
import { useI18n } from "@/i18n";
import { translate as swt } from "@/i18n/runtime";

export default function NotFound() {
  "use no memo";
  useI18n();

  return (
    <div className="relative flex h-dvh flex-col items-center justify-center overflow-hidden bg-background px-4 text-center">
      <div className="bg-dot-grid pointer-events-none absolute inset-0 opacity-40" aria-hidden="true" />
      <div className="terminal-panel relative z-10 flex max-w-md flex-col items-center gap-3 rounded-xl px-8 py-10 shadow-lg">
        <span className="font-mono text-xs tracking-widest text-cyan-600 uppercase dark:text-cyan-400">
          {"//"} 404 · NOT_FOUND
        </span>
        <h1 className="font-semibold text-2xl tracking-tight">{swt("english.e140")}</h1>
        <p className="text-muted-foreground text-sm">{swt("english.e141")}</p>
        <Button asChild variant="outline" className="mt-2 font-mono text-xs">
          <Link prefetch={false} replace href="/function/tasks">
            {swt("english.e142")}
          </Link>
        </Button>
      </div>
    </div>
  );
}
