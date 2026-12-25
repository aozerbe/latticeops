"use client";

import * as React from "react";

import Link from "next/link";

import { RefreshCwIcon, ShieldAlertIcon, ShieldCheckIcon, ShieldOffIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverHeader, PopoverTitle, PopoverTrigger } from "@/components/ui/popover";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import type { VPNStatus } from "@/lib/types";
import { cn } from "@/lib/utils";

export function VpnStatusPill({ className }: { className?: string }) {
  "use no memo";
  const { t: swt } = useI18n();

  const [status, setStatus] = React.useState<VPNStatus | null>(null);
  const [unavailable, setUnavailable] = React.useState(false);
  const [verifying, setVerifying] = React.useState(false);
  const [open, setOpen] = React.useState(false);

  const load = React.useCallback(async () => {
    try {
      const next = await api.vpnStatus();
      setStatus(next);
      setUnavailable(false);
    } catch {
      setUnavailable(true);
    }
  }, []);

  React.useEffect(() => {
    let alive = true;
    const run = async () => {
      try {
        const next = await api.vpnStatus();
        if (alive) {
          setStatus(next);
          setUnavailable(false);
        }
      } catch {
        if (alive) setUnavailable(true);
      }
    };
    const onVpnChanged = (event: Event) => {
      const detail = (event as CustomEvent<VPNStatus | undefined>).detail;
      if (detail && typeof detail.enabled === "boolean") {
        if (alive) {
          setStatus(detail);
          setUnavailable(false);
        }
        return;
      }
      void run();
    };
    void run();
    window.addEventListener("latticeops:vpn-changed", onVpnChanged);
    const timer = setInterval(() => void run(), 30_000);
    return () => {
      alive = false;
      window.removeEventListener("latticeops:vpn-changed", onVpnChanged);
      clearInterval(timer);
    };
  }, []);

  async function handleVerify() {
    setVerifying(true);
    try {
      const next = await api.vpnVerify();
      setStatus(next);
      setUnavailable(false);
      window.dispatchEvent(new CustomEvent("latticeops:vpn-changed", { detail: next }));
      if (next.ready) {
        toast.success(next.message || swt("settings.vpnVerifySuccess"));
      } else if (next.enabled) {
        toast.error(next.error || next.message || swt("settings.vpnVerifyFailed"));
      } else {
        toast.info(swt("settings.vpnVerifyDisabledNoTunnel"));
      }
    } catch (err) {
      toast.error((err as Error).message);
    } finally {
      setVerifying(false);
    }
  }

  if (unavailable && !status) {
    return null;
  }

  const enabled = Boolean(status?.enabled);
  const ready = Boolean(status?.ready);
  const degraded = enabled && !ready;

  let pillClass = "border-border/80 bg-muted/40 text-muted-foreground hover:bg-muted/70";
  let Icon = ShieldOffIcon;
  let label = swt("app.vpnOff");

  if (enabled && ready) {
    pillClass =
      "border-emerald-500/40 bg-emerald-500/15 text-emerald-700 hover:bg-emerald-500/25 dark:text-emerald-300";
    Icon = ShieldCheckIcon;
    label = status?.interface ? `${swt("app.vpnProtected")} · ${status.interface}` : swt("app.vpnProtected");
  } else if (degraded) {
    pillClass = "border-red-500/45 bg-red-500/15 text-red-700 hover:bg-red-500/25 dark:text-red-300";
    Icon = ShieldAlertIcon;
    label = swt("app.vpnDegraded");
  }

  return (
    <Popover
      open={open}
      onOpenChange={(nextOpen) => {
        setOpen(nextOpen);
        if (nextOpen) void load();
      }}
    >
      <PopoverTrigger asChild>
        <button
          type="button"
          className={cn(
            "inline-flex max-w-44 items-center gap-1.5 rounded-full border px-2.5 py-1 font-mono text-[11px] font-medium transition-colors",
            pillClass,
            className,
          )}
          title={swt("app.vpnModeTitle")}
          aria-label={swt("app.vpnModeTitle")}
        >
          <Icon className="size-3.5 shrink-0" />
          <span className="hidden truncate sm:inline">{label}</span>
        </button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-[min(22rem,calc(100vw-2rem))] gap-3 p-4">
        <PopoverHeader>
          <div className="flex items-center justify-between gap-2">
            <PopoverTitle className="flex items-center gap-1.5 text-sm">
              <Icon className="size-4 shrink-0" />
              {swt("app.vpnModeTitle")}
            </PopoverTitle>
            <Badge variant={degraded ? "destructive" : "outline"} className="font-mono text-[10px] uppercase">
              {enabled ? (ready ? swt("app.vpnProtected") : swt("app.vpnDegraded")) : swt("app.vpnOff")}
            </Badge>
          </div>
        </PopoverHeader>

        <div className="grid gap-2 text-xs">
          {enabled && status?.error && (
            <div className="rounded-md border border-red-500/35 bg-red-500/10 p-2 text-red-700 dark:text-red-300">
              {status.error}
            </div>
          )}
          {!enabled && !ready ? (
            <p className="text-muted-foreground leading-relaxed">{swt("settings.vpnVerifyDisabledNoTunnel")}</p>
          ) : (
            status?.message &&
            !status.error && <p className="text-muted-foreground leading-relaxed">{status.message}</p>
          )}
          <div className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 rounded-md border border-border/70 bg-muted/25 p-2.5 font-mono text-[11px]">
            <span className="text-muted-foreground">{swt("app.vpnInterfaceLabel")}</span>
            <span className="truncate text-right text-foreground">
              {status?.interface || status?.requested_interface || "auto"}
            </span>
            {status?.addresses && status.addresses.length > 0 && (
              <>
                <span className="text-muted-foreground">IP</span>
                <span className="truncate text-right text-foreground">{status.addresses.join(", ")}</span>
              </>
            )}
            <span className="text-muted-foreground">{swt("app.vpnEgressGateLabel")}</span>
            <span className="text-right text-foreground">
              {status?.egress_gate_active ? swt("app.vpnEgressGateActive") : swt("app.vpnEgressGateInactive")}
            </span>
            {status?.exempt_cidrs && status.exempt_cidrs.length > 0 && (
              <>
                <span className="text-muted-foreground">{swt("app.vpnExemptCidrsLabel")}</span>
                <span className="truncate text-right text-foreground">{status.exempt_cidrs.join(", ")}</span>
              </>
            )}
          </div>
        </div>

        <div className="flex items-center justify-between gap-2 pt-1">
          <Button type="button" size="sm" variant="outline" onClick={() => void handleVerify()} disabled={verifying}>
            <RefreshCwIcon className={cn("size-3.5", verifying && "animate-spin")} />
            {verifying ? swt("app.vpnVerifying") : swt("app.vpnVerify")}
          </Button>
          <Button asChild size="sm" variant="ghost" onClick={() => setOpen(false)}>
            <Link href="/system/settings#vpn">{swt("app.vpnConfigure")}</Link>
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}
