"use client";

import * as React from "react";
import { Suspense } from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import {
  ArrowUpIcon,
  BookOpenIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  ClockIcon,
  CpuIcon,
  DatabaseIcon,
  FolderIcon,
  Loader2Icon,
  PanelLeftIcon,
  PlusIcon,
  SearchIcon,
  ShieldCheckIcon,
  SparklesIcon,
  SquareIcon,
  TerminalIcon,
  Trash2Icon,
  UserIcon,
  WrenchIcon,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Markdown } from "@/components/markdown";
import { Alert, AlertDescription } from "@/components/ui/alert";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { useI18n } from "@/i18n";
import { getIntlLocale } from "@/i18n/runtime";
import { api } from "@/lib/api";
import { formatActiveLLMDisplay } from "@/lib/openrouter";
import { taskTitle } from "@/lib/task-title";
import type {
  Activity,
  MasterAPIEndpointSpec,
  MasterCapabilities,
  MasterSession,
  MasterStreamEvent,
  Task,
} from "@/lib/types";
import { cn } from "@/lib/utils";
import { buildWorkspaceHubLink } from "@/lib/workspace-helpers";

interface LiveToolCard {
  id: string;
  tool: string;
  argsText: string;
  outputText?: string;
  status: "running" | "ok" | "error";
  durationMs?: number;
}

type TimelineItem =
  | { kind: "user"; key: string; text: string; ts?: string }
  | { kind: "assistant"; key: string; text: string; ts?: string; isError?: boolean; streaming?: boolean }
  | { kind: "tool"; key: string; tool: LiveToolCard };

function formatJsonPreview(value: unknown): string {
  if (value === undefined || value === null) return "";
  if (typeof value === "string") {
    try {
      const parsed = JSON.parse(value);
      return JSON.stringify(parsed, null, 2);
    } catch {
      return value;
    }
  }
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

function pickNonEmpty(...values: (string | undefined | null)[]): string {
  for (const v of values) {
    if (v && v.trim().length > 0) return v;
  }
  return "";
}

function buildTimeline(
  activities: Activity[],
  streamText: string,
  liveTools: LiveToolCard[],
  streaming: boolean,
): TimelineItem[] {
  const items: TimelineItem[] = [];
  const toolIndexByUseId = new Map<string, number>();

  for (const act of activities) {
    if (act.kind === "usage" || act.kind === "thinking") continue;
    if (act.kind === "user") {
      const text = pickNonEmpty(act.detail, act.summary);
      items.push({ kind: "user", key: `u-${act.seq}`, text, ts: act.ts });
      continue;
    }
    if (act.kind === "tool_use") {
      const toolName = pickNonEmpty(act.tool, "tool");
      const rawArgs = pickNonEmpty(act.detail, act.summary);
      const card: LiveToolCard = {
        id: pickNonEmpty(act.tool_use_id, `seq-${act.seq}`),
        tool: toolName,
        argsText: formatJsonPreview(rawArgs),
        status: "running",
      };
      const idx = items.length;
      items.push({ kind: "tool", key: `t-${act.seq}`, tool: card });
      if (act.tool_use_id) toolIndexByUseId.set(act.tool_use_id, idx);
      continue;
    }
    if (act.kind === "tool_result") {
      const idx = act.tool_use_id ? toolIndexByUseId.get(act.tool_use_id) : undefined;
      const output = pickNonEmpty(act.detail, act.summary);
      if (idx !== undefined && items[idx]?.kind === "tool") {
        items[idx] = {
          ...items[idx],
          tool: {
            ...items[idx].tool,
            outputText: output,
            status: act.is_error ? "error" : "ok",
          },
        };
      } else {
        items.push({
          kind: "tool",
          key: `tr-${act.seq}`,
          tool: {
            id: pickNonEmpty(act.tool_use_id, `seq-${act.seq}`),
            tool: pickNonEmpty(act.tool, "tool"),
            argsText: "",
            outputText: output,
            status: act.is_error ? "error" : "ok",
          },
        });
      }
      continue;
    }
    if (act.kind === "text" || act.kind === "result") {
      const text = pickNonEmpty(act.detail, act.summary);
      if (!text) continue;
      items.push({
        kind: "assistant",
        key: `a-${act.seq}`,
        text,
        ts: act.ts,
        isError: act.is_error,
      });
    }
  }

  for (const lt of liveTools) {
    const existingIdx = items.findIndex((item) => item.kind === "tool" && item.tool.id === lt.id);
    if (existingIdx >= 0 && items[existingIdx]?.kind === "tool") {
      items[existingIdx] = {
        ...items[existingIdx],
        tool: {
          ...items[existingIdx].tool,
          ...lt,
          argsText: lt.argsText || items[existingIdx].tool.argsText,
        },
      };
    } else {
      items.push({ kind: "tool", key: `live-t-${lt.id}`, tool: lt });
    }
  }

  if (streamText.trim().length > 0 || streaming) {
    items.push({
      kind: "assistant",
      key: "live-assistant",
      text: streamText,
      streaming,
    });
  }

  return items;
}

function toolStatusTone(status: LiveToolCard["status"]): string {
  if (status === "running") return "border-cyan-500/35 bg-cyan-500/15 text-cyan-800 dark:text-cyan-300";
  if (status === "ok") return "border-emerald-500/35 bg-emerald-500/15 text-emerald-800 dark:text-emerald-300";
  return "border-red-500/35 bg-red-500/15 text-red-700 dark:text-red-300";
}

function methodBadgeTone(method: string): string {
  if (method === "GET") return "border-emerald-500/35 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400";
  if (method === "DELETE") return "border-red-500/35 bg-red-500/10 text-red-700 dark:text-red-400";
  return "border-cyan-500/35 bg-cyan-500/10 text-cyan-700 dark:text-cyan-300";
}

function MasterToolCard({ card }: { card: LiveToolCard }) {
  const { t: swt } = useI18n();
  const [open, setOpen] = React.useState(card.status === "error");

  const statusTone = toolStatusTone(card.status);
  let statusLabel = swt("app.masterToolError");
  if (card.status === "running") statusLabel = swt("app.masterToolRunning");
  else if (card.status === "ok") statusLabel = swt("app.masterToolDone");

  return (
    <section className="chat-reveal chat-tool-card my-0.5 text-xs">
      <button
        type="button"
        onClick={() => setOpen((prev) => !prev)}
        className="flex w-full min-w-0 items-center gap-2 rounded-md px-2.5 py-2 text-left transition-colors hover:bg-muted/60"
      >
        <span className="shrink-0 text-muted-foreground">
          {open ? <ChevronDownIcon className="size-3.5" /> : <ChevronRightIcon className="size-3.5" />}
        </span>
        <WrenchIcon className="size-3.5 shrink-0 text-cyan-600 dark:text-cyan-400" />
        <span className="min-w-0 truncate font-mono font-semibold text-cyan-700 dark:text-cyan-400">{card.tool}</span>
        {card.durationMs != null && (
          <span className="shrink-0 font-mono text-[10px] text-muted-foreground tabular-nums">{card.durationMs}ms</span>
        )}
        <span
          className={cn(
            "ml-auto inline-flex shrink-0 items-center gap-1 rounded border px-1.5 py-0.5 font-mono font-semibold text-[10px] uppercase tracking-wide",
            statusTone,
          )}
        >
          {card.status === "running" && <Loader2Icon className="size-2.5 animate-spin" />}
          {statusLabel}
        </span>
      </button>
      {open && (
        <div className="space-y-2 border-border/60 border-t px-3 py-2.5">
          {card.argsText && (
            <div className="min-w-0">
              <p className="mb-1 font-mono text-[10px] text-muted-foreground uppercase tracking-wider">
                {swt("app.masterToolArgs")}
              </p>
              <pre className="max-h-56 overflow-auto whitespace-pre-wrap break-all rounded-md border border-border/80 bg-muted/60 p-2 font-mono text-[11px] leading-relaxed dark:border-slate-800 dark:bg-slate-950/80">
                {card.argsText}
              </pre>
            </div>
          )}
          {card.outputText !== undefined && (
            <div className="min-w-0">
              <p className="mb-1 font-mono text-[10px] text-muted-foreground uppercase tracking-wider">
                {swt("app.masterToolOutput")}
              </p>
              <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-md border border-border/80 bg-muted/60 p-2 font-mono text-[11px] leading-relaxed dark:border-slate-800 dark:bg-slate-950/80">
                {card.outputText.length > 0 ? card.outputText : "—"}
              </pre>
            </div>
          )}
        </div>
      )}
    </section>
  );
}

function ApiCatalogDialog({
  open,
  onOpenChange,
  capabilities,
}: {
  open: boolean;
  onOpenChange: (v: boolean) => void;
  capabilities: MasterCapabilities | null;
}) {
  const { t: swt } = useI18n();
  const [filter, setFilter] = React.useState("");

  const endpoints = React.useMemo<MasterAPIEndpointSpec[]>(() => {
    const list = capabilities?.catalog ?? [];
    const q = filter.trim().toLowerCase();
    if (!q) return list;
    return list.filter(
      (ep) =>
        ep.path.toLowerCase().includes(q) ||
        ep.method.toLowerCase().includes(q) ||
        ep.category.toLowerCase().includes(q) ||
        (ep.summary ?? ep.description ?? "").toLowerCase().includes(q),
    );
  }, [capabilities?.catalog, filter]);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[85svh] max-w-[min(56rem,calc(100vw-2rem))] flex-col overflow-hidden p-0">
        <DialogHeader className="border-border/80 border-b bg-muted/25 px-5 py-4 dark:bg-slate-950/50">
          <DialogTitle className="flex items-center gap-2 font-mono text-sm uppercase tracking-wider">
            <BookOpenIcon className="size-4 text-cyan-600 dark:text-cyan-400" />
            {swt("app.masterApiCatalogTitle")}
          </DialogTitle>
          <DialogDescription className="text-xs">{swt("app.masterApiCatalogDesc")}</DialogDescription>
        </DialogHeader>
        <div className="space-y-3 border-border/70 border-b px-5 py-3">
          {capabilities?.tools && capabilities.tools.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="mr-1 font-mono font-semibold text-[11px] text-muted-foreground uppercase tracking-wider">
                {swt("app.masterToolsAvailable", { count: capabilities.tools.length })}:
              </span>
              {capabilities.tools.map((tool) => (
                <Badge
                  key={tool}
                  variant="outline"
                  className="border-cyan-500/35 bg-cyan-500/10 font-mono text-[10px] text-cyan-800 dark:text-cyan-300"
                >
                  {tool}
                </Badge>
              ))}
            </div>
          )}
          <div className="relative">
            <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              placeholder={swt("app.masterApiCatalogSearch")}
              className="h-8 pl-8 font-mono text-xs"
            />
          </div>
        </div>
        <ScrollArea className="min-h-0 flex-1 px-5 py-3">
          <div className="space-y-2 pb-4">
            {endpoints.length === 0 ? (
              <p className="py-8 text-center font-mono text-muted-foreground text-xs">—</p>
            ) : (
              endpoints.map((ep) => (
                <details
                  key={`${ep.method}:${ep.path}`}
                  className="rounded-md border border-border/80 bg-card/70 px-3 py-2 text-xs dark:border-slate-800 dark:bg-slate-900/50"
                >
                  <summary className="flex cursor-pointer flex-wrap items-center gap-2">
                    <span
                      className={cn(
                        "rounded border px-1.5 py-0.5 font-mono font-semibold text-[10px] uppercase",
                        methodBadgeTone(ep.method),
                      )}
                    >
                      {ep.method}
                    </span>
                    <code className="min-w-0 flex-1 break-all font-mono text-foreground">{ep.path}</code>
                    <Badge variant="outline" className="font-mono text-[10px]">
                      {ep.category}
                    </Badge>
                  </summary>
                  <div className="mt-2 space-y-2 border-border/60 border-t pt-2 text-muted-foreground">
                    {(ep.summary || ep.description) && <p>{ep.summary ?? ep.description}</p>}
                    {ep.response_summary && <p className="font-mono text-[11px]">Response: {ep.response_summary}</p>}
                    {ep.body_schema !== undefined && (
                      <pre className="max-h-40 overflow-auto rounded border border-border/70 bg-muted/50 p-2 font-mono text-[11px]">
                        {formatJsonPreview(ep.body_schema)}
                      </pre>
                    )}
                    {ep.example_payload !== undefined && (
                      <pre className="max-h-40 overflow-auto rounded border border-border/70 bg-muted/50 p-2 font-mono text-[11px]">
                        {formatJsonPreview(ep.example_payload)}
                      </pre>
                    )}
                  </div>
                </details>
              ))
            )}
          </div>
        </ScrollArea>
      </DialogContent>
    </Dialog>
  );
}

function MasterWorkspace() {
  "use no memo";
  const { t: swt } = useI18n();
  const searchParams = useSearchParams();

  const [capabilities, setCapabilities] = React.useState<MasterCapabilities | null>(null);
  const [sessions, setSessions] = React.useState<MasterSession[]>([]);
  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [selectedId, setSelectedId] = React.useState<number | null>(null);
  const [activities, setActivities] = React.useState<Activity[]>([]);
  const [activeSession, setActiveSession] = React.useState<MasterSession | null>(null);
  const [contextTaskId, setContextTaskId] = React.useState<number | null>(null);
  const [workspacePath, setWorkspacePath] = React.useState("");
  const [sessionFilter, setSessionFilter] = React.useState("");
  const [mobileRailOpen, setMobileRailOpen] = React.useState(false);

  const [input, setInput] = React.useState("");
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  const [streaming, setStreaming] = React.useState(false);
  const [streamStatus, setStreamStatus] = React.useState<string>("idle");
  const [streamText, setStreamText] = React.useState("");
  const [liveTools, setLiveTools] = React.useState<LiveToolCard[]>([]);
  const [streamError, setStreamError] = React.useState("");
  const [transport, setTransport] = React.useState<"ws" | "sse">("ws");

  const [catalogOpen, setCatalogOpen] = React.useState(false);
  const [deleteTarget, setDeleteTarget] = React.useState<MasterSession | null>(null);

  const scrollViewportRef = React.useRef<HTMLDivElement | null>(null);
  const inputRef = React.useRef<HTMLTextAreaElement | null>(null);
  const pinnedRef = React.useRef(true);
  const activeWsRef = React.useRef<WebSocket | null>(null);
  const activeEsRef = React.useRef<EventSource | null>(null);
  const lastEventIdRef = React.useRef<number>(0);
  const activeRunIdRef = React.useRef<string>("");
  const knownCompletedRunIdsRef = React.useRef<Set<string>>(new Set());
  const inFlightSendRef = React.useRef<boolean>(false);
  const skipNextLoadForIdRef = React.useRef<number | null>(null);
  const selectedIdRef = React.useRef<number | null>(null);
  selectedIdRef.current = selectedId;

  const refreshCapabilities = React.useCallback(async () => {
    try {
      const caps = await api.masterCapabilities();
      setCapabilities(caps);
    } catch {
      // Transient refresh failure leaves existing capabilities intact.
    }
  }, []);

  const loadMetadata = React.useCallback(async () => {
    try {
      const [caps, sessList, taskResp] = await Promise.all([
        api.masterCapabilities().catch(() => null),
        api.masterSessions().catch(() => [] as MasterSession[]),
        api.tasks().catch(() => ({ tasks: [] as Task[], active: "" })),
      ]);
      if (caps) setCapabilities(caps);
      setSessions(sessList);
      setTasks(taskResp.tasks);
    } catch {
      // Transient load failure remains retryable.
    }
  }, []);

  const refreshSessions = React.useCallback(async () => {
    try {
      const list = await api.masterSessions();
      setSessions(list);
    } catch {
      // Keep existing list on transient error.
    }
  }, []);

  const loadSessionDetail = React.useCallback(
    async (id: number) => {
      try {
        const detail = await api.masterSession(id);
        if (selectedIdRef.current !== id) return;
        if (inFlightSendRef.current) return;
        setActiveSession(detail.session);
        setActivities(detail.activities);
        if (detail.session.context_task_id !== undefined) {
          setContextTaskId(detail.session.context_task_id ?? null);
        }
        if (detail.session.workspace_path !== undefined) {
          setWorkspacePath(detail.session.workspace_path ?? "");
        }
        const isRunning = Boolean(
          detail.running ||
            detail.session.running ||
            detail.run_status === "running" ||
            detail.run_status === "streaming" ||
            detail.run_status === "executing",
        );
        const currentRunId = detail.active_run_id ?? detail.session.active_run_id ?? "";
        for (const act of detail.activities) {
          if (act.run_id && (!isRunning || act.run_id !== currentRunId)) {
            knownCompletedRunIdsRef.current.add(act.run_id);
          }
        }
        if (isRunning && currentRunId) {
          activeRunIdRef.current = currentRunId;
        } else if (!isRunning) {
          activeRunIdRef.current = "";
        }
        setStreaming(isRunning);
        setStreamStatus(detail.run_status ?? detail.session.run_status ?? (isRunning ? "running" : "idle"));
      } catch (err) {
        toast.error(`${swt("app.masterSessionLoadFailed")}: ${(err as Error).message}`);
      }
    },
    [swt],
  );

  React.useEffect(() => {
    void loadMetadata();
  }, [loadMetadata]);

  React.useEffect(() => {
    if (typeof window === "undefined") return;
    const onFocus = () => {
      void refreshCapabilities();
    };
    const onVisibilityChange = () => {
      if (document.visibilityState === "visible") {
        void refreshCapabilities();
      }
    };
    window.addEventListener("focus", onFocus);
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      window.removeEventListener("focus", onFocus);
      document.removeEventListener("visibilitychange", onVisibilityChange);
    };
  }, [refreshCapabilities]);

  React.useEffect(() => {
    const sParam = searchParams.get("session");
    const tParam = searchParams.get("context_task_id") ?? searchParams.get("task");
    const wParam = searchParams.get("workspace");
    if (sParam) {
      const parsed = Number(sParam);
      if (Number.isFinite(parsed) && parsed > 0) setSelectedId(parsed);
    }
    if (tParam) {
      const parsedTask = Number(tParam);
      if (Number.isFinite(parsedTask) && parsedTask > 0) setContextTaskId(parsedTask);
    }
    if (wParam) {
      setWorkspacePath(wParam.trim());
    }
  }, [searchParams]);

  React.useEffect(() => {
    if (typeof window === "undefined") return;
    const url = new URL(window.location.href);
    if (selectedId != null) url.searchParams.set("session", String(selectedId));
    else url.searchParams.delete("session");
    window.history.replaceState(null, "", url);
  }, [selectedId]);

  React.useEffect(() => {
    lastEventIdRef.current = 0;
    activeRunIdRef.current = "";
    knownCompletedRunIdsRef.current = new Set();
    if (selectedId == null) {
      setActiveSession(null);
      setActivities([]);
      setStreamText("");
      setLiveTools([]);
      setStreaming(false);
      setStreamStatus("idle");
      setStreamError("");
      return;
    }
    if (skipNextLoadForIdRef.current === selectedId) {
      skipNextLoadForIdRef.current = null;
      return;
    }
    setStreamText("");
    setLiveTools([]);
    setStreamError("");
    void loadSessionDetail(selectedId);
    void refreshCapabilities();
  }, [selectedId, loadSessionDetail, refreshCapabilities]);

  const handleStreamEvent = React.useCallback(
    (ev: MasterStreamEvent, sessionId: number) => {
      if (ev.id !== undefined) {
        const parsedId = Number(ev.id);
        if (Number.isFinite(parsedId) && parsedId > lastEventIdRef.current) {
          lastEventIdRef.current = parsedId;
        }
      }
      const evRunId = ev.run_id ?? "";
      const activeRunId = activeRunIdRef.current;
      // Ignore replayed events belonging to a different or previously completed run.
      if (evRunId) {
        if (activeRunId && evRunId !== activeRunId) {
          return;
        }
        if (!activeRunId && knownCompletedRunIdsRef.current.has(evRunId)) {
          return;
        }
      }

      switch (ev.type) {
        case "ping":
          break;
        case "session_state": {
          const st = ev.run_status ?? ev.status ?? (ev.running ? "running" : "idle");
          const nextRunning = Boolean(ev.running ?? (st === "running" || st === "streaming" || st === "executing"));
          if (!nextRunning) {
            // Do not let a pre-POST idle session_state or a stale empty-run_id frame
            // kill streaming while a send is in flight or an active run is open.
            if (inFlightSendRef.current || activeRunIdRef.current !== "") {
              return;
            }
          } else if (evRunId && !activeRunIdRef.current) {
            activeRunIdRef.current = evRunId;
          }
          setStreamStatus(st);
          setStreaming(nextRunning);
          break;
        }
        case "assistant_delta": {
          const chunk = ev.delta ?? ev.text ?? ev.content ?? "";
          if (chunk) {
            if (evRunId && !activeRunIdRef.current) activeRunIdRef.current = evRunId;
            setStreaming(true);
            setStreamStatus("streaming");
            setStreamText((prev) => prev + chunk);
          }
          break;
        }
        case "tool_start": {
          const id = pickNonEmpty(ev.tool_use_id, `${ev.tool ?? "tool"}-${Date.now()}`);
          const argsText = formatJsonPreview(ev.args ?? ev.input);
          if (evRunId && !activeRunIdRef.current) activeRunIdRef.current = evRunId;
          setStreaming(true);
          setStreamStatus("executing");
          setLiveTools((prev) => {
            const idx = prev.findIndex((item) => item.id === id);
            const nextCard: LiveToolCard = {
              id,
              tool: pickNonEmpty(ev.tool, "tool"),
              argsText,
              status: "running",
            };
            if (idx >= 0) {
              const copy = [...prev];
              copy[idx] = nextCard;
              return copy;
            }
            return [...prev, nextCard];
          });
          break;
        }
        case "tool_result": {
          const id = ev.tool_use_id ?? "";
          const outputText = ev.output ?? ev.detail ?? "";
          setLiveTools((prev) => {
            let idx = id ? prev.findIndex((item) => item.id === id) : -1;
            if (idx < 0) {
              for (let i = prev.length - 1; i >= 0; i--) {
                if (prev[i].tool === ev.tool && prev[i].status === "running") {
                  idx = i;
                  break;
                }
              }
            }
            if (idx < 0) {
              return [
                ...prev,
                {
                  id: pickNonEmpty(id, `${ev.tool ?? "tool"}-${Date.now()}`),
                  tool: pickNonEmpty(ev.tool, "tool"),
                  argsText: "",
                  outputText,
                  status: ev.is_error ? "error" : "ok",
                  durationMs: ev.duration_ms,
                },
              ];
            }
            const copy = [...prev];
            copy[idx] = {
              ...copy[idx],
              outputText,
              status: ev.is_error ? "error" : "ok",
              durationMs: ev.duration_ms ?? copy[idx].durationMs,
            };
            return copy;
          });
          break;
        }
        case "assistant_done": {
          if (inFlightSendRef.current && !evRunId) return;
          if (evRunId) knownCompletedRunIdsRef.current.add(evRunId);
          activeRunIdRef.current = "";
          setStreaming(false);
          setStreamStatus("idle");
          setStreamText("");
          setLiveTools([]);
          void loadSessionDetail(sessionId);
          void refreshSessions();
          break;
        }
        case "error": {
          if (inFlightSendRef.current && !evRunId) return;
          if (evRunId) knownCompletedRunIdsRef.current.add(evRunId);
          activeRunIdRef.current = "";
          const msg = ev.error ?? ev.message ?? "Master Agent run error";
          setStreamError(msg);
          setStreaming(false);
          setStreamStatus("idle");
          void loadSessionDetail(sessionId);
          void refreshSessions();
          break;
        }
      }
    },
    [loadSessionDetail, refreshSessions],
  );

  // Maintain live WS (with automatic SSE fallback) while a session is selected and streaming.
  React.useEffect(() => {
    if (selectedId == null || !streaming) return;
    let disposed = false;
    let usingSse = false;

    const closeStreams = () => {
      if (activeWsRef.current) {
        activeWsRef.current.close();
        activeWsRef.current = null;
      }
      if (activeEsRef.current) {
        activeEsRef.current.close();
        activeEsRef.current = null;
      }
    };

    const connectSse = () => {
      if (disposed || usingSse) return;
      usingSse = true;
      setTransport("sse");
      const sinceCursor = lastEventIdRef.current > 0 ? lastEventIdRef.current : undefined;
      const es = new EventSource(api.masterEventsUrl(selectedId, sinceCursor));
      activeEsRef.current = es;
      const onJson = (raw: string) => {
        try {
          const parsed = JSON.parse(raw) as MasterStreamEvent;
          handleStreamEvent(parsed, selectedId);
        } catch {
          // Ignore malformed keepalive frames.
        }
      };
      es.onmessage = (msg) => onJson(msg.data);
      for (const evtName of [
        "session_state",
        "assistant_delta",
        "tool_start",
        "tool_result",
        "assistant_done",
        "error",
        "ping",
      ]) {
        es.addEventListener(evtName, (msg) => {
          onJson((msg as MessageEvent).data);
        });
      }
      es.onerror = () => {
        if (disposed) return;
        // EventSource retries automatically; refresh state as a safety net.
        void loadSessionDetail(selectedId);
      };
    };

    if (typeof WebSocket !== "undefined") {
      try {
        const sinceCursor = lastEventIdRef.current > 0 ? lastEventIdRef.current : undefined;
        const ws = new WebSocket(api.masterWsUrl(selectedId, sinceCursor));
        activeWsRef.current = ws;
        let opened = false;
        ws.onopen = () => {
          opened = true;
          if (!disposed) setTransport("ws");
        };
        ws.onmessage = (msg) => {
          if (disposed) return;
          try {
            const parsed = JSON.parse(String(msg.data)) as MasterStreamEvent;
            handleStreamEvent(parsed, selectedId);
          } catch {
            // Ignore non-JSON frames.
          }
        };
        ws.onerror = () => {
          if (!disposed && !opened) {
            ws.close();
            connectSse();
          }
        };
        ws.onclose = () => {
          if (!disposed && !opened) connectSse();
        };
      } catch {
        connectSse();
      }
    } else {
      connectSse();
    }

    return () => {
      disposed = true;
      closeStreams();
    };
  }, [selectedId, streaming, handleStreamEvent, loadSessionDetail]);

  const timeline = React.useMemo(
    () => buildTimeline(activities, streamText, liveTools, streaming),
    [activities, streamText, liveTools, streaming],
  );

  // Auto-scroll to bottom when pinned.
  // biome-ignore lint/correctness/useExhaustiveDependencies: timeline updates intentionally stick to the bottom when pinned.
  React.useLayoutEffect(() => {
    const vp = scrollViewportRef.current?.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null;
    if (vp && pinnedRef.current) {
      vp.scrollTop = vp.scrollHeight;
    }
  }, [timeline.length, streamText, streaming]);

  async function createSession(
    initialTaskId = contextTaskId,
    opts?: { skipDetailLoad?: boolean },
  ): Promise<MasterSession | null> {
    try {
      const created = await api.createMasterSession({
        context_task_id: initialTaskId ?? undefined,
        workspace_path: workspacePath || undefined,
      });
      if (opts?.skipDetailLoad) {
        skipNextLoadForIdRef.current = created.id;
      }
      setSessions((prev) => [created, ...prev.filter((s) => s.id !== created.id)]);
      setSelectedId(created.id);
      setActiveSession(created);
      setActivities([]);
      setStreamText("");
      setLiveTools([]);
      setStreamError("");
      setMobileRailOpen(false);
      void refreshCapabilities();
      return created;
    } catch (err) {
      toast.error(`${swt("app.masterSessionLoadFailed")}: ${(err as Error).message}`);
      return null;
    }
  }

  async function sendPrompt(overrideText?: string) {
    const rawInput = input;
    const text = (overrideText ?? rawInput).trim();
    if (!text || sending || streaming) return;
    const optimisticSeq = -Date.now();
    inFlightSendRef.current = true;
    activeRunIdRef.current = "";
    setSending(true);
    setStreamError("");
    let optimisticAdded = false;
    try {
      let targetId = selectedId;
      if (targetId == null) {
        const created = await createSession(contextTaskId, { skipDetailLoad: true });
        if (!created) return;
        targetId = created.id;
      }
      if (!overrideText) setInput("");
      optimisticAdded = true;
      setActivities((prev) => [
        ...prev,
        {
          seq: optimisticSeq,
          worker: "operator",
          ts: new Date().toISOString(),
          kind: "user",
          summary: text,
          detail: text,
        },
      ]);
      setStreamText("");
      setLiveTools([]);
      setStreaming(true);
      setStreamStatus("streaming");

      const resp = await api.sendMasterMessage(targetId, text, {
        context_task_id: contextTaskId ?? 0,
        workspace_path: workspacePath || (activeSession?.workspace_path ? "" : undefined),
        async: true,
      });
      inFlightSendRef.current = false;
      if (resp.run_id && !knownCompletedRunIdsRef.current.has(resp.run_id)) {
        activeRunIdRef.current = resp.run_id;
      }
      if (resp.status === "done" || resp.status === "completed") {
        if (resp.run_id) knownCompletedRunIdsRef.current.add(resp.run_id);
        activeRunIdRef.current = "";
        setStreaming(false);
        setStreamStatus("idle");
        void loadSessionDetail(targetId);
      }
      void refreshSessions();
    } catch (err) {
      inFlightSendRef.current = false;
      activeRunIdRef.current = "";
      if (optimisticAdded) {
        setActivities((prev) => prev.filter((a) => a.seq !== optimisticSeq));
      }
      if (!overrideText) setInput(rawInput);
      setStreaming(false);
      setStreamStatus("idle");
      toast.error(`${swt("app.masterSendFailed")}: ${(err as Error).message}`);
    } finally {
      inFlightSendRef.current = false;
      setSending(false);
    }
  }

  async function stopRun() {
    if (selectedId == null || stopping) return;
    setStopping(true);
    try {
      await api.stopMasterSession(selectedId);
      if (activeRunIdRef.current) {
        knownCompletedRunIdsRef.current.add(activeRunIdRef.current);
      }
      activeRunIdRef.current = "";
      inFlightSendRef.current = false;
      setStreaming(false);
      setStreamStatus("idle");
      void loadSessionDetail(selectedId);
      void refreshSessions();
    } catch (err) {
      toast.error(`${swt("app.masterStopFailed")}: ${(err as Error).message}`);
    } finally {
      setStopping(false);
    }
  }

  async function confirmDeleteSession() {
    if (!deleteTarget) return;
    const id = deleteTarget.id;
    setDeleteTarget(null);
    try {
      await api.deleteMasterSession(id);
      setSessions((prev) => prev.filter((s) => s.id !== id));
      if (selectedId === id) setSelectedId(null);
    } catch (err) {
      toast.error(`${swt("app.masterDeleteFailed")}: ${(err as Error).message}`);
    }
  }

  const filteredSessions = React.useMemo(() => {
    const q = sessionFilter.trim().toLowerCase();
    if (!q) return sessions;
    return sessions.filter(
      (s) =>
        (s.title || "").toLowerCase().includes(q) ||
        String(s.id).includes(q) ||
        (s.last_message_preview ?? "").toLowerCase().includes(q),
    );
  }, [sessions, sessionFilter]);

  const quickActions = React.useMemo(
    () => [
      { label: swt("app.masterQuickHealth"), prompt: swt("app.masterQuickHealthPrompt"), icon: ShieldCheckIcon },
      { label: swt("app.masterQuickTasks"), prompt: swt("app.masterQuickTasksPrompt"), icon: TerminalIcon },
      { label: swt("app.masterQuickLatestTask"), prompt: swt("app.masterQuickLatestTaskPrompt"), icon: ClockIcon },
      { label: swt("app.masterQuickDbSchema"), prompt: swt("app.masterQuickDbSchemaPrompt"), icon: DatabaseIcon },
      { label: swt("app.masterQuickPool"), prompt: swt("app.masterQuickPoolPrompt"), icon: SparklesIcon },
    ],
    [swt],
  );

  const statusBadgeMeta = React.useMemo(() => {
    if (streaming || streamStatus === "streaming" || streamStatus === "running") {
      return {
        label: streamStatus === "executing" ? swt("app.masterStatusExecuting") : swt("app.masterStatusStreaming"),
        cls: "border-cyan-500/40 bg-cyan-500/15 text-cyan-700 dark:text-cyan-300",
        dot: "bg-cyan-500 animate-pulse",
      };
    }
    if (streamStatus === "executing") {
      return {
        label: swt("app.masterStatusExecuting"),
        cls: "border-cyan-500/40 bg-cyan-500/15 text-cyan-700 dark:text-cyan-300",
        dot: "bg-cyan-500 animate-pulse",
      };
    }
    if (streamStatus === "interrupted") {
      return {
        label: swt("app.masterStatusInterrupted"),
        cls: "border-amber-500/40 bg-amber-500/15 text-amber-700 dark:text-amber-300",
        dot: "bg-amber-500",
      };
    }
    return {
      label: swt("app.masterStatusIdle"),
      cls: "border-emerald-500/35 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400",
      dot: "bg-emerald-500",
    };
  }, [streaming, streamStatus, swt]);

  return (
    <div
      data-content-padding="false"
      className="flex h-[calc(100svh-3rem)] min-w-0 flex-col overflow-hidden p-3 sm:p-4 md:h-[calc(100svh-4rem)] md:p-6"
    >
      <div className="grid min-h-0 min-w-0 flex-1 grid-cols-1 gap-3 md:grid-cols-[18rem_minmax(0,1fr)] md:gap-4">
        {/* Left Session Drawer */}
        <div
          className={cn(
            "terminal-panel flex min-h-0 flex-col overflow-hidden rounded-lg",
            mobileRailOpen ? "max-md:max-h-72" : "max-md:hidden",
          )}
        >
          <div className="flex flex-col gap-2 border-border/80 border-b bg-muted/25 p-3 dark:bg-slate-950/45">
            <div className="flex items-center justify-between gap-2">
              <span className="font-mono font-semibold text-[11px] text-cyan-700 uppercase tracking-wider dark:text-cyan-400">
                {swt("app.masterSessionsCount", { count: sessions.length })}
              </span>
              <Button
                size="icon-sm"
                variant="ghost"
                className="md:hidden"
                onClick={() => setMobileRailOpen(false)}
                aria-label="Close sessions"
              >
                <XIcon className="size-4" />
              </Button>
            </div>
            <Button size="sm" className="w-full gap-1.5 font-mono text-xs" onClick={() => void createSession()}>
              <PlusIcon className="size-3.5" />
              {swt("app.masterNewSession")}
            </Button>
            <div className="relative">
              <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                value={sessionFilter}
                onChange={(e) => setSessionFilter(e.target.value)}
                placeholder={swt("app.masterSearchSessions")}
                className="h-8 pl-8 text-xs"
              />
            </div>
          </div>

          <ScrollArea type="auto" className="[&_[data-slot=scroll-area-viewport]>div]:block! min-h-0 min-w-0 flex-1">
            <div className="flex min-w-0 flex-col gap-1 p-2">
              {filteredSessions.length === 0 ? (
                <p className="px-2 py-8 text-center text-muted-foreground text-xs">
                  {sessions.length === 0 ? swt("app.masterNoSessions") : swt("app.masterNoSessionMatch")}
                </p>
              ) : (
                filteredSessions.map((sess) => {
                  const isActive = sess.id === selectedId;
                  const isRunning = Boolean(
                    sess.running || sess.run_status === "running" || sess.run_status === "streaming",
                  );
                  return (
                    <div
                      key={sess.id}
                      className={cn(
                        "group flex min-w-0 items-center gap-1 rounded-md border pr-1 transition-colors",
                        isActive
                          ? "border-cyan-500/45 bg-cyan-500/10 text-foreground shadow-xs"
                          : "border-transparent hover:border-border/70 hover:bg-muted/50",
                      )}
                    >
                      <button
                        type="button"
                        onClick={() => {
                          setSelectedId(sess.id);
                          setMobileRailOpen(false);
                        }}
                        className="min-w-0 flex-1 px-2.5 py-2 text-left"
                      >
                        <div className="flex min-w-0 items-center gap-1.5">
                          <span className="truncate font-medium text-xs">
                            {sess.title || swt("app.masterUntrackedSession")}
                          </span>
                          {isRunning && <span className="size-1.5 shrink-0 animate-pulse rounded-full bg-cyan-500" />}
                        </div>
                        <div className="mt-0.5 flex flex-wrap items-center gap-1.5 font-mono text-[10px] text-muted-foreground">
                          <span>#{sess.id}</span>
                          {sess.context_task_id ? (
                            <span className="rounded border border-cyan-500/30 bg-cyan-500/10 px-1 text-cyan-700 dark:text-cyan-300">
                              Task #{sess.context_task_id}
                            </span>
                          ) : null}
                          {sess.message_count != null && (
                            <span>{swt("app.masterMessagesCount", { count: sess.message_count })}</span>
                          )}
                          <span>
                            {new Date(sess.updated_at || sess.created_at).toLocaleDateString(getIntlLocale(), {
                              month: "numeric",
                              day: "numeric",
                              hour: "2-digit",
                              minute: "2-digit",
                            })}
                          </span>
                        </div>
                      </button>
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        className="size-6 shrink-0 text-muted-foreground opacity-70 hover:text-destructive group-hover:opacity-100"
                        onClick={() => setDeleteTarget(sess)}
                        aria-label={`Delete session ${sess.id}`}
                      >
                        <Trash2Icon className="size-3.5" />
                      </Button>
                    </div>
                  );
                })
              )}
            </div>
          </ScrollArea>
        </div>

        {/* Main Master Agent Canvas */}
        <div
          className={cn(
            "terminal-panel flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-lg transition-shadow",
            streaming && "chat-streaming-ring",
          )}
        >
          {/* Top Status Strip */}
          <div
            className={cn(
              "flex min-w-0 flex-wrap items-center gap-2 border-border/80 border-b bg-muted/25 px-3 py-2.5 transition-colors sm:px-4 dark:bg-slate-950/45",
              streaming && "border-b-cyan-500/35 bg-cyan-500/5 dark:bg-cyan-950/20",
            )}
          >
            <Button
              size="sm"
              variant="outline"
              className="h-7 gap-1.5 font-mono text-xs md:hidden"
              onClick={() => setMobileRailOpen((prev) => !prev)}
            >
              <PanelLeftIcon className="size-3.5" />
              {swt("app.masterShowSessions")}
            </Button>

            <div className="flex min-w-0 items-center gap-2">
              <CpuIcon className="size-4 shrink-0 text-cyan-600 dark:text-cyan-400" />
              <h1 className="truncate font-mono font-semibold text-sm tracking-tight">{swt("app.masterAgent")}</h1>
            </div>

            <span
              className={cn(
                "inline-flex shrink-0 items-center gap-1.5 rounded border px-2 py-0.5 font-mono font-semibold text-[10px] uppercase tracking-wider",
                statusBadgeMeta.cls,
              )}
            >
              <span className={cn("size-1.5 rounded-full", statusBadgeMeta.dot)} />
              {statusBadgeMeta.label}
            </span>

            {(() => {
              const eff = capabilities?.effective_llm;
              const display = formatActiveLLMDisplay({
                model: eff?.effective_model || capabilities?.model,
                profileName: eff?.effective_profile_name || capabilities?.llm_profile_name,
                overrideSource: eff?.override_source,
                providerRouting: eff?.effective_provider_routing,
              });
              if (!display.primaryLabel) return null;
              return (
                <div className="hidden items-center gap-1 sm:inline-flex" title={display.tooltip}>
                  <Badge
                    variant="outline"
                    className={cn(
                      "max-w-64 truncate font-mono text-[10px]",
                      display.hasOverride && "border-cyan-500/40 bg-cyan-500/10 text-cyan-800 dark:text-cyan-300",
                    )}
                  >
                    <span className="truncate">{display.primaryLabel}</span>
                  </Badge>
                  {display.hasOverride && display.overrideBadge && (
                    <Badge
                      variant="outline"
                      className="hidden border-cyan-500/35 px-1.5 font-mono text-[9px] text-cyan-700 md:inline-flex dark:text-cyan-300"
                    >
                      {display.overrideBadge}
                    </Badge>
                  )}
                </div>
              );
            })()}

            <Badge variant="outline" className="hidden font-mono text-[10px] text-muted-foreground lg:inline-flex">
              {transport === "ws" ? swt("app.masterTransportWs") : swt("app.masterTransportSse")}
            </Badge>

            <div className="ml-auto flex min-w-0 flex-wrap items-center gap-2">
              {workspacePath && (
                <div className="inline-flex max-w-48 items-center gap-1 rounded border border-cyan-500/35 bg-cyan-500/10 px-2 py-0.5 font-mono text-[11px] text-cyan-800 dark:text-cyan-300">
                  <Link
                    href={buildWorkspaceHubLink(workspacePath)}
                    className="flex min-w-0 items-center gap-1 hover:underline"
                  >
                    <FolderIcon className="size-3 shrink-0" />
                    <span className="truncate">{workspacePath}</span>
                  </Link>
                  <button
                    type="button"
                    onClick={() => setWorkspacePath("")}
                    className="ml-0.5 text-muted-foreground hover:text-foreground"
                    aria-label="Clear workspace context"
                  >
                    <XIcon className="size-3" />
                  </button>
                </div>
              )}
              <Select
                value={contextTaskId != null ? String(contextTaskId) : "none"}
                onValueChange={(v) => setContextTaskId(v === "none" ? null : Number(v))}
              >
                <SelectTrigger
                  size="sm"
                  className="h-7 max-w-44 font-mono text-xs"
                  aria-label={swt("app.masterTaskContext")}
                >
                  <SelectValue placeholder={swt("app.masterTaskContext")} />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    <SelectItem value="none">{swt("app.masterTaskContextNone")}</SelectItem>
                    {tasks.map((task) => (
                      <SelectItem key={task.id} value={String(task.id)}>
                        #{task.id} · {taskTitle(task)}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>

              <Button
                size="sm"
                variant="outline"
                className="h-7 gap-1.5 border-cyan-500/35 font-mono text-xs hover:bg-cyan-500/10"
                onClick={() => setCatalogOpen(true)}
              >
                <BookOpenIcon className="size-3.5 text-cyan-600 dark:text-cyan-400" />
                {swt("app.masterApiCatalog")}
              </Button>

              {streaming && (
                <Button
                  size="sm"
                  variant="destructive"
                  className="h-7 gap-1 font-mono text-xs"
                  onClick={() => void stopRun()}
                  disabled={stopping}
                >
                  <SquareIcon className="size-3 fill-current" />
                  {swt("app.masterStopRun")}
                </Button>
              )}
            </div>
          </div>

          {/* Quick Action Chips */}
          <div className="flex min-w-0 flex-wrap items-center gap-1.5 border-border/60 border-b bg-muted/10 px-3 py-2 sm:px-4 dark:bg-slate-950/25">
            {quickActions.map((qa) => {
              const Icon = qa.icon;
              return (
                <button
                  key={qa.label}
                  type="button"
                  onClick={() => {
                    setInput(qa.prompt);
                    inputRef.current?.focus();
                  }}
                  className="inline-flex items-center gap-1.5 rounded-md border border-border/80 bg-background/70 px-2 py-1 font-mono text-[11px] text-muted-foreground transition-colors hover:border-cyan-500/45 hover:bg-cyan-500/10 hover:text-foreground dark:border-slate-800 dark:bg-slate-900/60"
                >
                  <Icon className="size-3 text-cyan-600 dark:text-cyan-400" />
                  <span>{qa.label}</span>
                </button>
              );
            })}
          </div>

          {/* Message Stream */}
          <ScrollArea type="auto" className="[&_[data-slot=scroll-area-viewport]>div]:block! min-h-0 min-w-0 flex-1">
            <div
              ref={scrollViewportRef}
              onScroll={() => {
                const vp = scrollViewportRef.current?.closest('[data-slot="scroll-area-viewport"]');
                if (!vp) return;
                pinnedRef.current = vp.scrollHeight - vp.scrollTop - vp.clientHeight < 80;
              }}
              className="min-w-0 max-w-full px-4 py-4"
            >
              {streamError && (
                <Alert variant="destructive" className="mb-4">
                  <AlertDescription>{streamError}</AlertDescription>
                </Alert>
              )}

              {timeline.length === 0 ? (
                <div className="flex flex-col items-center justify-center gap-3 rounded-xl border border-border/80 border-dashed bg-dot-grid px-4 py-12 text-center">
                  <span className="rounded border border-cyan-500/30 bg-cyan-500/10 px-2.5 py-1 font-mono font-semibold text-[11px] text-cyan-700 tracking-wider dark:text-cyan-400">
                    {swt("app.masterEyebrow")}
                  </span>
                  <div className="flex size-12 items-center justify-center rounded-xl border border-cyan-500/35 bg-cyan-500/10">
                    <CpuIcon className="size-6 text-cyan-600 dark:text-cyan-400" />
                  </div>
                  <h2 className="font-mono font-semibold text-sm">{swt("app.masterEmptyHeading")}</h2>
                  <p className="max-w-lg text-muted-foreground text-xs leading-relaxed">{swt("app.masterEmptyBody")}</p>
                  {capabilities?.tools && capabilities.tools.length > 0 && (
                    <p className="font-mono text-[11px] text-cyan-700 dark:text-cyan-400">
                      {swt("app.masterToolsAvailable", { count: capabilities.tools.length })}
                    </p>
                  )}
                </div>
              ) : (
                <div className="flex flex-col gap-3">
                  {timeline.map((item) => {
                    if (item.kind === "user") {
                      return (
                        <div key={item.key} className="chat-reveal flex min-w-0 justify-end gap-2">
                          <div className="min-w-0 max-w-[85%] whitespace-pre-wrap rounded-lg rounded-tr-sm border border-cyan-400/25 bg-cyan-950/55 px-3.5 py-2 text-slate-100 text-sm shadow-xs [overflow-wrap:anywhere] selection:bg-cyan-400/85 selection:text-slate-950">
                            {item.text}
                          </div>
                          <div className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full border border-cyan-500/30 bg-cyan-500/10">
                            <UserIcon className="size-3.5 text-cyan-600 dark:text-cyan-400" />
                          </div>
                        </div>
                      );
                    }
                    if (item.kind === "tool") {
                      return <MasterToolCard key={item.key} card={item.tool} />;
                    }
                    return (
                      <div key={item.key} className="chat-reveal flex min-w-0 flex-col gap-1">
                        <div
                          className={cn(
                            "min-w-0 rounded-lg border px-3.5 py-2.5",
                            item.isError
                              ? "border-red-500/40 bg-red-500/10 text-red-700 text-sm dark:text-red-300"
                              : "border-border/80 bg-muted/60 dark:border-slate-800/80 dark:bg-slate-900/70",
                          )}
                        >
                          {item.isError && <span className="whitespace-pre-wrap">{item.text}</span>}
                          {!item.isError && item.text && <Markdown text={item.text} />}
                          {!item.isError && !item.text && (
                            <span className="inline-flex items-center gap-2 font-mono text-cyan-700 text-xs dark:text-cyan-400">
                              <Loader2Icon className="size-3.5 animate-spin" />
                              {swt("app.masterStatusStreaming")}…
                            </span>
                          )}
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          </ScrollArea>

          {/* Composer */}
          <div
            className={cn(
              "chat-composer-glow border-border/80 border-t bg-muted/20 p-3 dark:bg-slate-950/45",
              streaming && "chat-streaming-ring",
            )}
          >
            <div className="mb-2 flex flex-wrap items-center gap-2 font-mono text-[11px] text-muted-foreground">
              <span>{swt("app.masterTaskContext")}:</span>
              <span className="rounded border border-cyan-500/30 bg-cyan-500/10 px-1.5 py-0.5 text-cyan-700 dark:text-cyan-300">
                {contextTaskId != null ? `Task #${contextTaskId}` : swt("app.masterTaskContextNone")}
              </span>
              {activeSession?.title && <span className="truncate opacity-80">· {activeSession.title}</span>}
            </div>
            <div className="flex items-end gap-2">
              <Textarea
                ref={inputRef}
                rows={2}
                value={input}
                onChange={(e) => setInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
                    e.preventDefault();
                    void sendPrompt();
                  }
                }}
                placeholder={swt("app.masterSendPlaceholder")}
                disabled={sending}
                className="max-h-40 min-h-11 min-w-0 flex-1 resize-none border-border/90 bg-background/90 focus-visible:border-cyan-500 focus-visible:ring-cyan-500/20"
              />
              {streaming ? (
                <Button
                  type="button"
                  size="icon"
                  variant="destructive"
                  onClick={() => void stopRun()}
                  disabled={stopping}
                  aria-label={swt("app.masterStopRun")}
                >
                  <SquareIcon className="size-3.5 fill-current" />
                </Button>
              ) : (
                <Button
                  type="button"
                  size="icon"
                  onClick={() => void sendPrompt()}
                  disabled={sending || !input.trim()}
                  aria-label={swt("app.masterSend")}
                >
                  {sending ? <Loader2Icon className="size-4 animate-spin" /> : <ArrowUpIcon className="size-4" />}
                </Button>
              )}
            </div>
          </div>
        </div>
      </div>

      <ApiCatalogDialog open={catalogOpen} onOpenChange={setCatalogOpen} capabilities={capabilities} />

      <AlertDialog open={deleteTarget !== null} onOpenChange={(open) => !open && setDeleteTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{swt("app.masterDeleteSessionTitle")}</AlertDialogTitle>
            <AlertDialogDescription>{swt("app.masterDeleteSessionBody")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{swt("interface.m0063")}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" onClick={() => void confirmDeleteSession()}>
              {swt("interface.m0101")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

export default function MasterPage() {
  return (
    <Suspense fallback={<div className="p-6 font-mono text-muted-foreground text-xs">Loading Master Agent…</div>}>
      <MasterWorkspace />
    </Suspense>
  );
}
