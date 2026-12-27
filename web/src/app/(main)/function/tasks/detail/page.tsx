"use client";

import * as React from "react";

import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";

import {
  ArchiveIcon,
  ArrowLeftIcon,
  BrainIcon,
  CheckIcon,
  CircleAlertIcon,
  FolderIcon,
  PauseIcon,
  PlayIcon,
} from "lucide-react";
import { toast } from "sonner";

import { VpnStatusPill } from "@/app/(main)/_components/vpn-status-pill";
import { OpenRouterOverrideFields } from "@/components/openrouter-override-editor";
import { StatusBadge } from "@/components/status-badge";
import { TaskLLMProfileChain } from "@/components/task-llm-profile-chain";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverHeader,
  PopoverTitle,
  PopoverTrigger,
} from "@/components/ui/popover";
import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { useI18n } from "@/i18n";
import { translate as swt } from "@/i18n/runtime";
import { api } from "@/lib/api";
import { hasOpenRouterOverride, normalizeOpenRouterOverride, summarizeProviderRouting } from "@/lib/openrouter";
import type { LLMProfile, OpenRouterOverride, Task } from "@/lib/types";
import { cn } from "@/lib/utils";
import { buildWorkspaceHubLink, normalizeTaskKind, TASK_KIND_META } from "@/lib/workspace-helpers";

import { AssetsTab } from "./_tabs/assets-tab";
import { BroadcastTab } from "./_tabs/broadcast-tab";
import { CoverageGraphTab } from "./_tabs/coverage-graph-tab";
import { FindingsTab } from "./_tabs/findings-tab";
import { GraphTab } from "./_tabs/graph-tab";
import { InterceptTab } from "./_tabs/intercept-tab";
import { OverviewTab } from "./_tabs/overview-tab";
import { ReportTab } from "./_tabs/report-tab";
import { RetestsTab } from "./_tabs/retests-tab";
import { SessionsTab } from "./_tabs/sessions-tab";
import { WorkspaceTab } from "./_tabs/workspace-tab";

const TABS = [
  {
    value: "sessions",
    get label() {
      return swt("interface.m0779");
    },
  },
  {
    value: "overview",
    get label() {
      return swt("interface.m0147");
    },
  },
  {
    value: "workspace",
    get label() {
      return swt("app.taskTabWorkspace");
    },
  },
  {
    value: "graph",
    get label() {
      return swt("interface.m0780");
    },
  },
  {
    value: "broadcast",
    get label() {
      return swt("interface.m0781");
    },
  },
  {
    value: "findings",
    get label() {
      return swt("interface.m0188");
    },
  },
  {
    value: "retests",
    get label() {
      return swt("interface.m0332");
    },
  },
  {
    value: "assets",
    get label() {
      return swt("interface.m0510");
    },
  },
  {
    value: "coverage",
    get label() {
      return swt("interface.m0782");
    },
  },
  {
    value: "intercept",
    get label() {
      return swt("interface.m0783");
    },
  },
  {
    value: "report",
    get label() {
      return swt("interface.m0784");
    },
  },
];

function taskProfileIDs(task: Task): string[] {
  if (task.llm_profile_ids && task.llm_profile_ids.length > 0) {
    return task.llm_profile_ids.map(String);
  }
  return task.llm_profile_id ? [String(task.llm_profile_id)] : [];
}

function TaskLLMControl({ task, profiles, onUpdated }: { task: Task; profiles: LLMProfile[]; onUpdated: () => void }) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const [open, setOpen] = React.useState(false);
  const [profileIDs, setProfileIDs] = React.useState<string[]>(() => taskProfileIDs(task));
  const [activeProfileID, setActiveProfileID] = React.useState(
    task.active_llm_profile_id ? String(task.active_llm_profile_id) : (taskProfileIDs(task)[0] ?? ""),
  );
  const [openrouterOverride, setOpenrouterOverride] = React.useState<OpenRouterOverride | null>(
    () => task.openrouter_override ?? null,
  );
  const [overrideOpen, setOverrideOpen] = React.useState(() => hasOpenRouterOverride(task.openrouter_override));
  const [saving, setSaving] = React.useState(false);
  const popoverContentRef = React.useRef<HTMLDivElement>(null);

  const chain = taskProfileIDs(task);
  const exhausted = task.llm_failover_state === "chain_exhausted";
  // Profile chains can change in any state, including final states. Main-Agent conversations still use them
  // after completion, so failed models must remain replaceable for continued interaction.
  const terminal = ["done", "failed", "timeout"].includes(task.status);
  // A null active profile on an exhausted, non-empty chain is a persisted end
  // cursor. Keep the status display honest; choosing the first profile is only
  // the editor's reset draft and does not mean it is currently active.
  let activeID = chain[0] ?? "";
  if (exhausted) activeID = "";
  if (task.active_llm_profile_id) activeID = String(task.active_llm_profile_id);
  const activeProfile = profiles.find((profile) => profile.id === activeID);
  const taskOvActive = hasOpenRouterOverride(task.openrouter_override);
  const baseLabel = exhausted
    ? swt("interface.m0785")
    : (activeProfile?.name ?? (activeID ? swt("interface.m0786", { p0: activeID }) : swt("interface.m0787")));
  const currentLabel = task.openrouter_override?.model ? `${task.openrouter_override.model}` : baseLabel;
  const activeIndex = chain.indexOf(activeID);
  const backupCount = activeIndex >= 0 ? Math.max(0, chain.length - activeIndex - 1) : 0;
  const currentTitle = [
    baseLabel,
    task.openrouter_override?.model ? task.openrouter_override.model : activeProfile?.model,
    summarizeProviderRouting(task.openrouter_override?.provider_routing),
    backupCount > 0 ? swt("interface.m0788", { p0: backupCount }) : "",
  ]
    .filter(Boolean)
    .join(" · ");
  let editorDescription = swt("interface.m0789");
  if (terminal) editorDescription = swt("interface.m0790");
  let saveLabel = swt("interface.m0273");
  if (exhausted) saveLabel = swt("interface.m0791");
  if (saving) saveLabel = swt("interface.m0792");

  const syncDraft = React.useCallback(() => {
    const next = taskProfileIDs(task);
    setProfileIDs(next);
    setActiveProfileID(task.active_llm_profile_id ? String(task.active_llm_profile_id) : (next[0] ?? ""));
    setOpenrouterOverride(task.openrouter_override ?? null);
    setOverrideOpen(hasOpenRouterOverride(task.openrouter_override));
  }, [task]);

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) syncDraft();
  };

  const handleProfileIDsChange = (next: string[]) => {
    setProfileIDs(next);
    setActiveProfileID((current) => (next.includes(current) ? current : (next[0] ?? "")));
  };

  const save = async () => {
    setSaving(true);
    try {
      const nextOv = normalizeOpenRouterOverride(openrouterOverride) ?? null;
      const result = await api.updateTaskLLMProfiles(
        task.id,
        profileIDs.map(Number),
        activeProfileID ? Number(activeProfileID) : undefined,
        nextOv,
      );
      if (result.switch_event) {
        toast.info(result.switch_event.summary, { id: `task-${task.id}-llm-${result.switch_event.seq}` });
      } else {
        toast.success(
          result.reopened_intents > 0
            ? swt("interface.m0793", { p0: result.reopened_intents })
            : swt("interface.m0794"),
        );
      }
      setOpen(false);
      onUpdated();
    } catch (error) {
      toast.error(swt("interface.m0352") + (error as Error).message);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger asChild>
        <Button
          size="sm"
          variant={exhausted ? "destructive" : "outline"}
          className={cn(taskOvActive && !exhausted && "border-cyan-500/45 bg-cyan-500/10")}
          aria-label={swt("interface.m0795")}
          title={currentTitle}
        >
          <BrainIcon data-icon="inline-start" />
          <span className="hidden max-w-40 truncate lg:inline">{currentLabel}</span>
          {taskOvActive && (
            <Badge variant="outline" className="hidden h-4 border-cyan-500/40 px-1 font-mono text-[9px] xl:inline-flex">
              OR
            </Badge>
          )}
          {backupCount > 0 && <span className="hidden text-muted-foreground xl:inline">+{backupCount}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent
        ref={popoverContentRef}
        align="start"
        className="max-h-[85svh] w-[min(34rem,calc(100vw-2rem))] gap-4 overflow-y-auto p-4"
      >
        <PopoverHeader>
          <PopoverTitle>{swt("interface.m0796")}</PopoverTitle>
          <PopoverDescription>{editorDescription}</PopoverDescription>
        </PopoverHeader>

        {exhausted && (
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertTitle>{swt("interface.m0797")}</AlertTitle>
            <AlertDescription>{task.llm_failover_reason ?? swt("interface.m0798")}</AlertDescription>
          </Alert>
        )}

        <TaskLLMProfileChain
          profiles={profiles}
          value={profileIDs}
          onValueChange={handleProfileIDsChange}
          activeProfileId={activeProfileID}
          onActiveProfileChange={setActiveProfileID}
          inputId="task-llm-profiles"
          disabled={saving}
          portalContainer={popoverContentRef}
        />

        <Separator />

        <div className="grid gap-2.5">
          <div className="flex items-center justify-between gap-2">
            <div>
              <div className="font-medium text-xs">{swt("providers.openrouterTaskOverrideTitle")}</div>
              <p className="text-[11px] text-muted-foreground">{swt("providers.openrouterTaskOverrideDesc")}</p>
            </div>
            <div className="flex items-center gap-1.5">
              {hasOpenRouterOverride(openrouterOverride) && (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  className="h-7 px-2 text-destructive text-xs hover:text-destructive"
                  disabled={saving}
                  onClick={() => setOpenrouterOverride(null)}
                >
                  {swt("providers.openrouterClearOverride")}
                </Button>
              )}
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-7 px-2 text-xs"
                onClick={() => setOverrideOpen((v) => !v)}
              >
                {overrideOpen ? "Hide" : "Configure"}
              </Button>
            </div>
          </div>

          {overrideOpen && (
            <div className="rounded-lg border border-border/80 bg-muted/15 p-3">
              <OpenRouterOverrideFields
                idPrefix={`task-${task.id}-or`}
                value={openrouterOverride}
                onChange={setOpenrouterOverride}
                disabled={saving}
                compact
              />
            </div>
          )}
        </div>

        <div className="flex justify-end gap-2">
          <Button type="button" variant="outline" size="sm" onClick={() => setOpen(false)}>
            {swt("interface.m0211")}
          </Button>
          <Button type="button" size="sm" onClick={save} disabled={saving}>
            {saving && <Spinner data-icon="inline-start" />}
            {saveLabel}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}

function TaskDetailInner() {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const router = useRouter();
  const searchParams = useSearchParams();
  const id = searchParams.get("id") ?? "";
  const requestedTab = searchParams.get("tab") ?? "";
  const [task, setTask] = React.useState<Task | null>(null);
  const [paused, setPaused] = React.useState(false);
  const [loaded, setLoaded] = React.useState(false);
  const [tab, setTab] = React.useState(() => (TABS.some((t) => t.value === requestedTab) ? requestedTab : "sessions"));
  const [interceptPendingCount, setInterceptPendingCount] = React.useState(0);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [archiving, setArchiving] = React.useState(false);

  React.useEffect(() => {
    if (requestedTab && TABS.some((t) => t.value === requestedTab)) {
      setTab(requestedTab);
    }
  }, [requestedTab]);

  React.useEffect(() => {
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => setProfiles([]));
  }, []);

  React.useEffect(() => {
    let alive = true;
    let inFlight = false;
    const load = () => {
      if (inFlight) return;
      inFlight = true;
      api
        .interceptTask(id)
        .then((rows) => {
          if (alive) setInterceptPendingCount(rows.filter((r) => r.status === "pending").length);
        })
        .catch(() => {
          // Polling is best-effort; the next interval retries automatically.
        })
        .finally(() => {
          inFlight = false;
        });
    };
    void load();
    const t = setInterval(() => {
      if (typeof document === "undefined" || document.visibilityState === "visible") load();
    }, 5000);
    const onVis = () => {
      if (document.visibilityState === "visible") load();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => {
      alive = false;
      clearInterval(t);
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [id]);

  const taskLoadInFlight = React.useRef<string | null>(null);
  const load = React.useCallback(() => {
    if (taskLoadInFlight.current === id) return;
    taskLoadInFlight.current = id;
    Promise.all([api.task(id), api.stats(id).catch(() => null)])
      .then(([task, s]) => {
        if (taskLoadInFlight.current !== id) return;
        const base = { ...task };
        const at = s?.active_task;
        if (at) {
          base.in_flight = at.in_flight;
          base.goals_total = at.goals_total;
          base.goals_met = at.goals_met;
          base.engine_mode = s?.engine_mode ?? at.engine_mode;
          base.paused = at.paused;
        }
        setTask(base);
        setPaused(at?.paused ?? base.paused ?? false);
      })
      .catch(() => {
        // Keep the last rendered task state during a transient poll failure.
      })
      .finally(() => {
        if (taskLoadInFlight.current === id) {
          taskLoadInFlight.current = null;
          setLoaded(true);
        }
      });
  }, [id]);
  React.useEffect(() => {
    load();
    const timer = setInterval(() => {
      if (typeof document === "undefined" || document.visibilityState === "visible") load();
    }, 5000);
    const onVis = () => {
      if (document.visibilityState === "visible") load();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [load]);

  async function togglePause() {
    if (task && ["done", "failed", "timeout"].includes(task.status)) return;
    const next = !paused;
    try {
      await api.controlTask(id, next ? "pause" : "resume");
      setPaused(next);
      toast.success(next ? swt("interface.m0799") : swt("interface.m0800"));
    } catch (e) {
      toast.error(swt("interface.m0801") + (e as Error).message);
    }
  }

  async function archiveTask() {
    if (!task || archiving) return;
    setArchiving(true);
    try {
      await api.archiveTask(task.id);
      toast.success(swt("interface.m0802"));
      router.push("/function/tasks");
    } catch (error) {
      toast.error(swt("interface.m0803", { p0: (error as Error).message }));
      setArchiving(false);
    }
  }

  if (!task) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-10 text-center">
        <p className="text-muted-foreground">{loaded ? swt("interface.m0804", { p0: id }) : swt("interface.m0260")}</p>
        {loaded && (
          <Button asChild variant="outline">
            <Link href="/function/tasks">
              <ArrowLeftIcon /> {swt("interface.m0805")}
            </Link>
          </Button>
        )}
      </div>
    );
  }

  const completed = task.status === "done";
  const terminal = ["done", "failed", "timeout"].includes(task.status);
  const kindMeta = TASK_KIND_META[normalizeTaskKind(task.task_kind)];
  const archiveLifecycleEligible = terminal || paused || task.status === "paused";
  const canArchive = archiveLifecycleEligible && !task.archive_blocked_by_task_id;
  let archiveDisabledReason = task.queued ? swt("interface.m0806") : swt("interface.m0807");
  if (archiveLifecycleEligible && task.archive_blocked_by_task_id) {
    archiveDisabledReason = swt("interface.m0808", { p0: task.archive_blocked_by_task_id });
  }
  const engineMode = paused ? "paused" : (task.engine_mode ?? "idle");
  let controlVariant: "default" | "secondary" | "outline" = "outline";
  let controlIcon = <PauseIcon data-icon="inline-start" />;
  let controlLabel = swt("interface.m0151");
  if (terminal) {
    controlVariant = "secondary";
    controlIcon = <CheckIcon data-icon="inline-start" />;
    controlLabel = completed ? swt("interface.m0809") : swt("interface.m0810");
  } else if (paused) {
    controlVariant = "default";
    controlIcon = <PlayIcon data-icon="inline-start" />;
    controlLabel = swt("interface.m0811");
  }
  const archiveTrigger = (
    <Button
      size="icon-sm"
      variant="ghost"
      disabled={!canArchive || archiving}
      aria-label={canArchive ? swt("interface.m0812") : archiveDisabledReason}
    >
      {archiving ? <Spinner /> : <ArchiveIcon />}
    </Button>
  );

  return (
    <Tabs value={tab} onValueChange={setTab} className="flex flex-1 flex-col gap-0">
      {/* Top fixed area */}
      <header className="sticky top-0 z-10 flex flex-col gap-2 border-b border-border/80 bg-background/85 px-4 py-2.5 backdrop-blur-xl lg:px-6">
        <div className="flex items-center gap-2">
          <SidebarTrigger className="-ml-1" />
          <Button asChild variant="ghost" size="icon" className="size-7">
            <Link href="/function/tasks">
              <ArrowLeftIcon />
            </Link>
          </Button>
          <h1 className="min-w-0 flex-1 truncate text-sm font-semibold" title={task.name || task.description}>
            {task.name || task.description}
          </h1>
          <Badge
            variant="outline"
            className={cn("hidden shrink-0 font-mono text-[10px] sm:inline-flex", kindMeta.badgeClass)}
          >
            {kindMeta.shortLabel}
          </Badge>
          {task.source_dir ? (
            <Link
              href={buildWorkspaceHubLink(task.source_dir)}
              className="hidden max-w-44 items-center gap-1 truncate rounded border border-border/80 bg-muted/40 px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground hover:border-cyan-500/40 hover:text-foreground xl:inline-flex"
              title={task.source_dir}
            >
              <FolderIcon className="size-3 shrink-0" />
              <span className="truncate">{task.source_dir}</span>
            </Link>
          ) : null}
          <code className="hidden rounded border border-border/80 bg-muted/60 px-1.5 py-0.5 font-mono text-xs text-muted-foreground sm:inline">
            {task.id}
          </code>
          <Separator orientation="vertical" className="mx-1 hidden h-4 sm:block" />
          <VpnStatusPill className="hidden md:inline-flex" />
          <TaskLLMControl task={task} profiles={profiles} onUpdated={load} />
          <StatusBadge domain={terminal ? "task" : "engine"} value={terminal ? task.status : engineMode} dot />
          {task.bootstrapping ? (
            <Badge
              variant="outline"
              className="hidden border-cyan-500/40 bg-cyan-500/10 font-mono text-[10px] text-cyan-700 sm:inline-flex dark:text-cyan-300"
            >
              {task.phase || swt("app.taskBootstrapping")}
            </Badge>
          ) : null}
          {canArchive ? (
            <AlertDialog>
              <AlertDialogTrigger asChild>{archiveTrigger}</AlertDialogTrigger>
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>
                    {swt("interface.m0813")}
                    {task.id}?
                  </AlertDialogTitle>
                  <AlertDialogDescription>{swt("interface.m0814")}</AlertDialogDescription>
                </AlertDialogHeader>
                <AlertDialogFooter>
                  <AlertDialogCancel>{swt("interface.m0063")}</AlertDialogCancel>
                  <AlertDialogAction onClick={() => void archiveTask()}>{swt("interface.m0815")}</AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
          ) : (
            <Tooltip>
              <TooltipTrigger asChild>
                <span className="inline-flex">{archiveTrigger}</span>
              </TooltipTrigger>
              <TooltipContent>{archiveDisabledReason}</TooltipContent>
            </Tooltip>
          )}
          <Button size="sm" variant={controlVariant} onClick={togglePause} disabled={terminal}>
            {controlIcon}
            {controlLabel}
          </Button>
        </div>
        <p className="truncate text-xs text-muted-foreground">{task.goal}</p>
        {/* Tabs */}
        <div className="no-scrollbar min-w-0 overflow-x-auto">
          <TabsList variant="default" className="min-w-max">
            {TABS.map((t) => (
              <TabsTrigger key={t.value} value={t.value}>
                {t.label}
                {t.value === "intercept" && interceptPendingCount > 0 && (
                  <span className="ml-1.5 inline-flex h-4 min-w-[16px] items-center justify-center rounded-full bg-amber-500 px-1 text-[10px] font-semibold leading-none text-white">
                    {interceptPendingCount > 99 ? "99+" : interceptPendingCount}
                  </span>
                )}
              </TabsTrigger>
            ))}
          </TabsList>
        </div>
      </header>

      {/* Tab content */}
      <div className="flex-1 p-4 lg:p-6">
        <TabsContent value="sessions" className="mt-0">
          <SessionsTab taskId={id} />
        </TabsContent>
        <TabsContent value="overview" className="mt-0">
          <OverviewTab taskId={id} />
        </TabsContent>
        <TabsContent value="workspace" className="mt-0">
          <WorkspaceTab task={task} />
        </TabsContent>
        <TabsContent value="graph" className="mt-0">
          <GraphTab taskId={id} />
        </TabsContent>
        <TabsContent value="broadcast" className="mt-0">
          <BroadcastTab taskId={id} />
        </TabsContent>
        <TabsContent value="findings" className="mt-0">
          <FindingsTab taskId={id} />
        </TabsContent>
        <TabsContent value="retests" className="mt-0">
          <RetestsTab key={id} taskId={id} />
        </TabsContent>
        <TabsContent value="assets" className="mt-0">
          <AssetsTab taskId={id} />
        </TabsContent>
        <TabsContent value="coverage" className="mt-0">
          <CoverageGraphTab taskId={id} coverageEnabled={task?.coverage_enabled !== false} />
        </TabsContent>
        <TabsContent value="intercept" className="mt-0">
          <InterceptTab taskId={id} />
        </TabsContent>
        <TabsContent value="report" className="mt-0">
          <ReportTab taskId={id} />
        </TabsContent>
      </div>
    </Tabs>
  );
}

// useSearchParams must sit under a Suspense boundary for static export.
export default function TaskDetailPage() {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  return (
    <React.Suspense fallback={null}>
      <TaskDetailInner />
    </React.Suspense>
  );
}
