"use client";

import * as React from "react";

import Link from "next/link";

import { useShallow } from "zustand/react/shallow";

import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar";
import { useCurrentUser } from "@/hooks/use-current-user";
import { api } from "@/lib/api";
import { sidebarItems } from "@/navigation/sidebar/sidebar-items";
import { usePreferencesStore } from "@/stores/preferences/preferences-provider";

import { NavMain } from "./nav-main";
import { NavUser } from "./nav-user";

let cachedBackendVersion: string | null = null;
let inflightBackendVersion: Promise<string | null> | null = null;

function formatBackendVersion(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed) return "";
  if (trimmed === "dev" || trimmed.startsWith("v")) return trimmed;
  return `v${trimmed}`;
}

function useBackendVersion(): string | null {
  const [version, setVersion] = React.useState<string | null>(cachedBackendVersion);

  React.useEffect(() => {
    if (cachedBackendVersion !== null) {
      setVersion(cachedBackendVersion);
      return;
    }
    let active = true;
    if (!inflightBackendVersion) {
      inflightBackendVersion = api
        .health()
        .then((res) => {
          const formatted = formatBackendVersion(res?.version ?? "");
          cachedBackendVersion = formatted || null;
          return cachedBackendVersion;
        })
        .catch(() => null)
        .finally(() => {
          inflightBackendVersion = null;
        });
    }
    void inflightBackendVersion.then((resolved) => {
      if (active && resolved) setVersion(resolved);
    });
    return () => {
      active = false;
    };
  }, []);

  return version;
}

export function AppSidebar({ ...props }: React.ComponentProps<typeof Sidebar>) {
  "use no memo";
  const currentUser = useCurrentUser();
  const backendVersion = useBackendVersion();
  const { sidebarVariant, sidebarCollapsible, isSynced } = usePreferencesStore(
    useShallow((s) => ({
      sidebarVariant: s.sidebarVariant,
      sidebarCollapsible: s.sidebarCollapsible,
      isSynced: s.isSynced,
    })),
  );

  const variant = isSynced ? sidebarVariant : props.variant;
  const collapsible = isSynced ? sidebarCollapsible : props.collapsible;

  return (
    <Sidebar {...props} variant={variant} collapsible={collapsible}>
      <SidebarHeader className="border-b border-sidebar-border/70 pb-2">
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton
              asChild
              size="lg"
              className="group/brand hover:bg-cyan-500/10 data-[active=true]:bg-cyan-500/10"
            >
              <Link prefetch={false} href="/function/tasks">
                {/* eslint-disable-next-line @next/next/no-img-element */}
                <img
                  src="/latticeops.svg"
                  alt="LatticeOps"
                  width={32}
                  height={32}
                  className="size-8 shrink-0 rounded-md"
                />
                <div className="flex min-w-0 flex-1 flex-col gap-0.5 leading-none group-data-[collapsible=icon]:hidden">
                  <span className="flex items-center gap-1 truncate font-mono font-bold text-cyan-600 text-xs tracking-wider dark:text-cyan-400">
                    <span className="text-cyan-500">&gt;_</span>
                    <span>[LATTICEOPS]</span>
                  </span>
                  <span
                    className="truncate font-mono text-[10px] text-muted-foreground"
                    title={backendVersion ?? undefined}
                  >
                    {backendVersion ? `${backendVersion} · ops` : "ops"}
                  </span>
                </div>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        <NavMain items={sidebarItems} />
      </SidebarContent>
      <SidebarFooter className="border-t border-sidebar-border/70 pt-2">
        <NavUser user={currentUser} />
      </SidebarFooter>
    </Sidebar>
  );
}
