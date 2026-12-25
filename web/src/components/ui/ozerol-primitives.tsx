"use client";

import * as React from "react";

import { TerminalIcon } from "lucide-react";

import { Card } from "@/components/ui/card";
import { cn } from "@/lib/utils";

export interface SpotlightCardProps extends React.ComponentProps<typeof Card> {
  spotlight?: boolean;
  spotlightColor?: string;
  reticles?: boolean;
  indexLabel?: string;
}

export function SpotlightCard({
  children,
  className,
  spotlight = true,
  spotlightColor = "rgba(6, 182, 212, 0.14)",
  reticles = false,
  indexLabel,
  onMouseMove,
  ...props
}: SpotlightCardProps) {
  const cardRef = React.useRef<HTMLDivElement | null>(null);
  const canHoverRef = React.useRef(false);

  React.useEffect(() => {
    if (!spotlight || typeof window === "undefined") return;
    const hover = window.matchMedia?.("(hover: hover)")?.matches ?? false;
    const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches ?? false;
    canHoverRef.current = hover && !reduced;
  }, [spotlight]);

  const handleMouseMove = (event: React.MouseEvent<HTMLDivElement>) => {
    if (spotlight && canHoverRef.current && cardRef.current) {
      const rect = cardRef.current.getBoundingClientRect();
      cardRef.current.style.setProperty("--spot-x", `${event.clientX - rect.left}px`);
      cardRef.current.style.setProperty("--spot-y", `${event.clientY - rect.top}px`);
    }
    onMouseMove?.(event);
  };

  return (
    <Card
      ref={cardRef}
      onMouseMove={spotlight || onMouseMove ? handleMouseMove : undefined}
      className={cn("group/spot relative overflow-hidden transition-colors hover:border-cyan-500/45", className)}
      {...props}
    >
      {spotlight && (
        <div
          aria-hidden="true"
          className="ozerol-spotlight-overlay pointer-events-none absolute inset-0 z-0"
          style={{
            background: `radial-gradient(280px circle at var(--spot-x, 50%) var(--spot-y, 50%), ${spotlightColor}, transparent 80%)`,
          }}
        />
      )}
      {reticles && (
        <div
          aria-hidden="true"
          className="ozerol-reticle pointer-events-none absolute inset-0 z-20 opacity-0 transition-opacity duration-200"
        >
          <span className="absolute top-0 left-0 size-2 border-cyan-500/60 border-t border-l dark:border-cyan-400/60" />
          <span className="absolute top-0 right-0 size-2 border-cyan-500/60 border-t border-r dark:border-cyan-400/60" />
          <span className="absolute bottom-0 left-0 size-2 border-cyan-500/60 border-b border-l dark:border-cyan-400/60" />
          <span className="absolute right-0 bottom-0 size-2 border-cyan-500/60 border-r border-b dark:border-cyan-400/60" />
        </div>
      )}
      {indexLabel && (
        <span
          aria-hidden="true"
          className="pointer-events-none absolute top-2.5 right-3 z-20 select-none font-mono text-[10px] text-muted-foreground/70"
        >
          {indexLabel}
        </span>
      )}
      <div className="relative z-10 flex min-w-0 flex-1 flex-col gap-(--card-spacing)">{children}</div>
    </Card>
  );
}

export function SectionDivider({ label, className }: { label?: string; className?: string }) {
  if (label) {
    return (
      <div className={cn("flex items-center gap-3", className)}>
        <div className="h-px flex-1 bg-gradient-to-r from-transparent via-cyan-500/40 to-transparent" />
        <span className="shrink-0 font-mono text-[11px] uppercase tracking-widest text-cyan-600 dark:text-cyan-400">
          {label}
        </span>
        <div className="h-px flex-1 bg-gradient-to-r from-transparent via-cyan-500/40 to-transparent" />
      </div>
    );
  }
  return <div className={cn("h-px w-full bg-gradient-to-r from-transparent via-cyan-500/40 to-transparent", className)} />;
}

export function SectionEyebrow({
  eyebrow,
  title,
  subtitle,
  rightSlot,
  className,
}: {
  eyebrow: string;
  title?: React.ReactNode;
  subtitle?: React.ReactNode;
  rightSlot?: React.ReactNode;
  className?: string;
}) {
  return (
    <div className={cn("flex flex-wrap items-end justify-between gap-3", className)}>
      <div className="min-w-0 border-l-2 border-cyan-500 pl-3">
        <p className="font-mono text-[11px] uppercase tracking-widest text-cyan-600 dark:text-cyan-400">{eyebrow}</p>
        {title ? <h2 className="font-semibold text-base tracking-tight text-foreground">{title}</h2> : null}
        {subtitle ? <p className="text-muted-foreground text-xs">{subtitle}</p> : null}
      </div>
      {rightSlot ? <div className="flex flex-wrap items-center gap-2">{rightSlot}</div> : null}
    </div>
  );
}

export interface TerminalBootLine {
  label: string;
  value: string;
  tone?: "cyan" | "emerald" | "amber" | "muted";
}

const TONE_CLASS: Record<NonNullable<TerminalBootLine["tone"]>, string> = {
  cyan: "text-cyan-400",
  emerald: "text-emerald-400",
  amber: "text-amber-400",
  muted: "text-slate-300",
};

export function TerminalBootCard({
  title,
  statusText,
  lines,
  footerHint,
  className,
}: {
  title: string;
  statusText?: string;
  lines: TerminalBootLine[];
  footerHint?: string;
  className?: string;
}) {
  return (
    <div
      className={cn(
        "relative flex min-w-0 flex-col justify-between overflow-hidden rounded-xl border border-slate-800/90 bg-slate-950/95 p-4 font-mono text-xs text-slate-300 shadow-sm",
        className,
      )}
    >
      <div className="mb-3 flex items-center justify-between gap-2 border-b border-slate-800 pb-2.5 text-cyan-400">
        <div className="flex min-w-0 items-center gap-2">
          <TerminalIcon className="size-3.5 shrink-0" />
          <span className="truncate font-semibold uppercase tracking-wider">{title}</span>
        </div>
        {statusText ? (
          <span className="inline-flex shrink-0 items-center gap-1.5 rounded border border-cyan-500/35 bg-cyan-500/10 px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wider text-cyan-300">
            <span className="size-1.5 animate-pulse rounded-full bg-cyan-400" />
            {statusText}
          </span>
        ) : null}
      </div>
      <div className="space-y-1.5">
        {lines.map((line) => (
          <div key={line.label} className="flex min-w-0 items-baseline gap-2">
            <span className="shrink-0 text-slate-500" aria-hidden="true">
              <span className="text-cyan-500">#</span>!
            </span>
            <span className="shrink-0 text-slate-400">{line.label}:</span>
            <span className={cn("min-w-0 truncate font-semibold tabular-nums", TONE_CLASS[line.tone ?? "cyan"])}>
              {line.value}
            </span>
          </div>
        ))}
      </div>
      <div className="mt-3 flex items-center justify-between border-t border-slate-800/80 pt-2 text-[11px] text-slate-400">
        <span className="truncate">{footerHint ?? "// 127.0.0.1 loopback control plane"}</span>
        <span aria-hidden="true" className="animate-pulse text-cyan-400">
          &#9610;
        </span>
      </div>
    </div>
  );
}
