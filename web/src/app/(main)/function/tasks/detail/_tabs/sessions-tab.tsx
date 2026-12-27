"use client";
import * as React from "react";

import {
  ArrowUpIcon,
  BrainIcon,
  ChevronDownIcon,
  CircleCheckIcon,
  CircleSlashIcon,
  CircleXIcon,
  ClockIcon,
  HistoryIcon,
  Loader2Icon,
  PaperclipIcon,
  PauseIcon,
  PlusIcon,
  RadioIcon,
  RotateCwIcon,
  ShieldAlertIcon,
  SquareIcon,
  Trash2Icon,
  UserIcon,
  WifiOffIcon,
  ZapOffIcon,
} from "lucide-react";
import { toast } from "sonner";

import { ApprovalExecutionFocus, useApprovalFocus, useApprovalHistory } from "@/components/approval-execution-focus";
import { ChatAttachmentChips } from "@/components/chat-attachment-chips";
import { type ChatContextHandle, ChatContextInspector } from "@/components/chat-context-inspector";
import { ChatMessageActions, ChatParentLink } from "@/components/chat-message-actions";
import { ChatQueue } from "@/components/chat-queue";
import { MentionTextarea } from "@/components/mention-textarea";
import { SideQuestionButton, SideQuestionWorkspace } from "@/components/side-question-workspace";
import { TodoPopover } from "@/components/todo-popover";
import { Transcript } from "@/components/transcript";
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
import { InputGroup, InputGroupAddon, InputGroupButton } from "@/components/ui/input-group";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { useChatAttachments, useChatDraft } from "@/hooks/use-chat-attachments";
import { useChatControls } from "@/hooks/use-chat-controls";
import { useSideQuestions } from "@/hooks/use-side-questions";
import { useI18n } from "@/i18n";
import { getIntlLocale, translate as swt } from "@/i18n/runtime";
import { api, HTTPError, sseUrl } from "@/lib/api";
import { newChatID } from "@/lib/chat-attachment-state";
import { parseChatCommand } from "@/lib/chat-commands";
import { shouldSubmitOnKey, useChatSendMode } from "@/lib/chat-send-mode";
import { MOCK } from "@/lib/mock/enabled";
import { formatActiveLLMDisplay } from "@/lib/openrouter";
import { isBtwCommand } from "@/lib/side-questions";
import { taskAssetSourceLabel, taskAssetTypeLabel } from "@/lib/task-assets";
import type {
  Activity,
  ChatHistoryResult,
  ChatSessionRef,
  IntentAsset,
  InterceptApprovalRow,
  Session,
  SessionStatus,
  SessionTokenUsage,
  TaskLLMResolution,
  TaskLLMResolutions,
  TaskNode,
  TokenTotal,
} from "@/lib/types";
import { cn } from "@/lib/utils";

function resolutionLabel(r: TaskLLMResolution): string {
  const model = r.effective_model ? r.effective_model : r.model;
  const profile = r.effective_profile_name ? r.effective_profile_name : r.name;
  return model || profile ? model || profile : swt("interface.m0691");
}

// fmtBytes renders a human file size for attachment chips (mirrors transcript.tsx).
function fmtBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KB`;
  return `${n} B`;
}

// ── Reliability model (see docs/task-session-history-sse-remediation.md) ──────────
// The task's activity is NO LONGER one unbounded `allActivity` array replayed from
// SSE since=0. Instead:
//   • Each UI session (main | plan | intent:<id>) has its own lazily-loaded, reverse-
//     paginated cache (SessionState below). Opening a session loads only its latest
//     page; scrolling up pages older history in.
//   • A single task-level SSE (opened at since=snapshot_cursor from the first history
//     page) tails ALL agents' new activity; frames are dispatched by session_key.
//   • History + SSE meet gap-free at snapshot_cursor and are merged by seq (dedup),
//     so refresh / tab-switch / sleep / reconnect never drop the newest records.

const PAGE = 200; // history page size
const SYSTEM_SCAN_PAGE = 500; // generic activity pages scanned per bounded window to recover sparse system audit events
const SYSTEM_SCAN_MAX_PAGES = 4; // cap initial/older system scan to 2,000 activity rows per step
const MAX_KEEP = 4000; // per-session in-memory cap; older pages re-fetched on scroll-up
const STREAM_WINDOW_MS = 5000; // "live" = activity seen within this window
const MAX_WORKER_MESSAGE_CHARS = 4000;

function newWorkerMessageRequestID(): string {
  return (
    globalThis.crypto?.randomUUID?.() ??
    `worker-message-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`
  );
}

function workerMessageCharCount(value: string): number {
  return Array.from(value).length;
}

// One session's lazily-loaded, reverse-paginated cache. `lastTs`/`unread` are kept
// live even for sessions that were never opened, so the list shows liveness + unread
// without holding their full history.
type SessionState = {
  items: Activity[];
  loaded: boolean;
  loading: boolean;
  loadingMore: boolean;
  hasMore: boolean; // older history remains above the loaded window
  earliestSeq: number; // earliest loaded id — reverse-pagination anchor
  unread: number;
  lastTs: string; // most-recent activity time (drives live badge; updated even when unloaded)
  error?: string;
};
type SessionStore = Record<string, SessionState>;

function emptyState(): SessionState {
  return {
    items: [],
    loaded: false,
    loading: false,
    loadingMore: false,
    hasMore: false,
    earliestSeq: 0,
    unread: 0,
    lastTs: "",
  };
}

// sessionKeyOf routes an activity to its stable session key. worker="planner" covers
// BOTH the Goal Agent's round-0 decomposition and the Planner (single Plan session).
function sessionKeyOf(a: Activity): string {
  if (a.worker === "system" || a.kind === "llm_switch" || a.kind === "llm_failover") return "system";
  if (a.worker === "mainagent") return `main:${a.main_seg ?? 0}`; // one key per conversation segment
  if (a.worker === "planner") return "plan";
  if (a.intent_id) return `intent:${a.intent_id}`;
  return "unknown";
}

// mergeBySeq unions two activity lists by seq (dedup) in ascending seq order. Every
// data source — latest page, older page, SSE compensation, live tail — goes through
// this, so history responses can never clobber live records received meanwhile.
function mergeBySeq(current: Activity[], incoming: Activity[]): Activity[] {
  if (!incoming.length) return current;
  const bySeq = new Map<number, Activity>();
  for (const a of current) bySeq.set(a.seq, a);
  for (const a of incoming) bySeq.set(a.seq, a);
  return [...bySeq.values()].sort((p, q) => p.seq - q.seq);
}

// statusIcon maps a session status to its icon. Worker terminal states are
// Distinct icons/colors: completed green check, canceled/stopped amber slash, error red cross,
// budget exhausted purple, running blue spinner, and pending gray clock.
function statusIcon(status: SessionStatus) {
  switch (status) {
    case "running": // Executing.
      return <Loader2Icon className="size-3.5 animate-spin text-cyan-600 dark:text-cyan-400" />;
    case "paused":
      return <PauseIcon className="size-3.5 text-amber-600 dark:text-amber-400" />;
    case "pending": // Awaiting claim, open intent.
      return <ClockIcon className="size-3.5 text-muted-foreground" />;
    case "done": // Completed.
      return <CircleCheckIcon className="size-3.5 text-emerald-600 dark:text-emerald-400" />;
    case "stopped": // Canceled or stopped by the planner.
      return <CircleSlashIcon className="size-3.5 text-amber-600 dark:text-amber-400" />;
    case "blocked": // Execution error.
      return <CircleXIcon className="size-3.5 text-red-600 dark:text-red-400" />;
    case "exhausted": // Step budget exhausted at max_turns.
      return <ZapOffIcon className="size-3.5 text-violet-600 dark:text-violet-400" />;
    case "deleted": // User soft-deletion.
      return <CircleSlashIcon className="size-3.5 text-muted-foreground" />;
  }
}

const workerStatusMeta: Record<SessionStatus, { label: string; dot: string; badge: string }> = {
  running: {
    label: "Running",
    dot: "bg-cyan-500 animate-pulse",
    badge: "border-cyan-500/35 bg-cyan-500/15 text-cyan-800 dark:text-cyan-300",
  },
  paused: {
    label: "Paused",
    dot: "bg-amber-500",
    badge: "border-amber-500/35 bg-amber-500/15 text-amber-800 dark:text-amber-300",
  },
  pending: {
    label: "Pending",
    dot: "bg-slate-400",
    badge: "border-border bg-muted/70 text-muted-foreground",
  },
  done: {
    label: "Done",
    dot: "bg-emerald-500",
    badge: "border-emerald-500/35 bg-emerald-500/15 text-emerald-800 dark:text-emerald-300",
  },
  blocked: {
    label: "Blocked",
    dot: "bg-red-500",
    badge: "border-red-500/35 bg-red-500/15 text-red-700 dark:text-red-300",
  },
  exhausted: {
    label: "Exhausted",
    dot: "bg-violet-500",
    badge: "border-violet-500/35 bg-violet-500/15 text-violet-800 dark:text-violet-300",
  },
  stopped: {
    label: "Stopped",
    dot: "bg-amber-500",
    badge: "border-amber-500/35 bg-amber-500/15 text-amber-800 dark:text-amber-300",
  },
  deleted: {
    label: "Deleted",
    dot: "bg-slate-500",
    badge: "border-border bg-muted/70 text-muted-foreground",
  },
};

function WorkerStatusPill({ status }: { status: SessionStatus }) {
  const meta = workerStatusMeta[status];
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1.5 rounded border px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wide",
        meta.badge,
      )}
    >
      <span className={cn("size-1.5 rounded-full", meta.dot)} />
      {meta.label}
    </span>
  );
}

// fmtTokens renders a compact token count (1234 → 1.2k, 2_000_000 → 2M).
function fmtTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n >= 10_000_000 ? 0 : 1)}M`;
  if (n >= 1000) return `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}k`;
  return String(n);
}

const TokenMetrics = React.forwardRef<
  HTMLSpanElement,
  React.ComponentPropsWithoutRef<"span"> & {
    input: number;
    cache: number;
    output: number;
    labels?: "short" | "long";
  }
>(({ input, cache, output, labels = "short", className, ...props }, ref) => {
  const names =
    labels === "short"
      ? [swt("interface.m0164"), swt("interface.m0692"), swt("interface.m0693")]
      : ["input", "cache", "output"];
  const values = [input, cache, output];
  return (
    <span
      ref={ref}
      className={cn("inline-flex min-w-0 flex-wrap items-center gap-1 text-muted-foreground", className)}
      {...props}
    >
      {values.map((value, index) => (
        <React.Fragment key={names[index]}>
          <span>{names[index]}</span>
          <Badge variant="secondary" className="h-5 px-1.5 font-mono tabular-nums">
            {fmtTokens(value)}
          </Badge>
        </React.Fragment>
      ))}
    </span>
  );
});
TokenMetrics.displayName = "TokenMetrics";

// fmtDuration renders an elapsed milliseconds span compactly (90s → 1m30s).
function fmtDuration(ms: number): string {
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m${String(s % 60).padStart(2, "0")}s`;
  const h = Math.floor(m / 60);
  return `${h}h${String(m % 60).padStart(2, "0")}m`;
}

const roleMeta = {
  mainagent: {
    get label() {
      return swt("interface.m0694");
    },
    icon: UserIcon,
  },
  planner: {
    get label() {
      return swt("interface.m0695");
    },
    icon: BrainIcon,
  },
  worker: {
    get label() {
      return swt("english.e076");
    },
    icon: RadioIcon,
  },
  system: {
    get label() {
      return swt("interface.m0696");
    },
    icon: HistoryIcon,
  },
} as const;

// The main-agent session is the interactive entry point of this tab and has no
// dedicated backend "sessions" endpoint — it is a fixed UI affordance whose
// transcript is the main-agent activity stream (worker="mainagent") for the task.
// A main-agent session is one resettable conversation segment. Segment 0 is the
// original session; New session creates further segments (seq 1,2,…) so the agent
// starts on a clean transcript while the task's graph/assets/goal stay shared. Each
// segment is a switchable UI session; only the current (highest) one is writable.
const mainSessionId = (seg: number) => `s-main-${seg}`;
const mainSessionKey = (seg: number) => `main:${seg}`;
const mainSessionTitle = (seg: number) => swt("interface.m0697", { p0: seg + 1 });
const MAIN_ID = mainSessionId(0);
const MAIN_SESSION: Session = {
  id: MAIN_ID,
  role: "mainagent",
  title: mainSessionTitle(0),
  status: "running",
  live: true,
  last_activity: "",
  seg: 0,
};

// The planner session is, like the main-agent session, a fixed UI affordance with
// no dedicated backend "sessions" endpoint — its transcript is every activity step
// the planner emits (worker === "planner", which also carries the Goal Agent's
// round-0 decomposition; the planner carries no intent_id since it generates intents).
const PLANNER_ID = "s-planner";
const PLANNER_SESSION: Session = {
  id: PLANNER_ID,
  role: "planner",
  get title() {
    return swt("interface.m0698");
  },
  status: "running",
  live: true,
  last_activity: "",
};

// LLM provider switches are task-level audit events rather than agent output. The
// history endpoint has no "system" filter, so this fixed session is populated by
// scanning the generic incremental activity endpoint and then tailed by task SSE.
const SYSTEM_ID = "s-system";
const SYSTEM_SESSION: Session = {
  id: SYSTEM_ID,
  role: "system",
  get title() {
    return swt("interface.m0699");
  },
  status: "done",
  live: false,
  last_activity: "",
};

// keyForSession maps a UI Session → its stable store key (main:<seg> | plan | intent:<id>).
function keyForSession(s: Session): string {
  if (s.role === "mainagent") return `main:${s.seg ?? 0}`;
  if (s.role === "planner") return "plan";
  if (s.role === "system") return "system";
  return `intent:${s.intent_id}`;
}

// Map an exploration intent (TaskNode) state → a session status the UI renders.
function intentStatus(state: string): SessionStatus {
  switch (state) {
    case "done":
      return "done";
    case "blocked":
      return "blocked";
    case "exhausted":
      return "exhausted";
    case "stopped":
      return "stopped";
    case "paused":
      return "paused";
    case "open": // Awaiting claim, distinct from executing.
      return "pending";
    case "deleted": // User soft-deletion.
      return "deleted";
    default: // running
      return "running";
  }
}

// Derive worker sessions from running/open intents — there is no backend
// sessions endpoint, so intents (≈ worker units) are the closest real source.
function intentToSession(n: TaskNode): Session {
  const label = (n.payload ?? "").trim();
  const state = intentStatus(n.state);
  return {
    id: n.id,
    role: "worker",
    title: label || `Intent ${n.id}`,
    status: state,
    live: !n.inherited && state === "running",
    last_activity: n.ts,
    intent_id: n.id,
    source_task_id: n.source_task_id,
    inherited: n.inherited,
  };
}

// Only a finished worker's output is withdrawn from use: server/task_control.go sets
// OutputDeletion for the terminal states alone, so for an unfinished worker the planner
// is just told the intent will not execute. The soft-delete copy has to match that.
function withdrawsOutput(status: string | undefined): boolean {
  return status === "done" || status === "blocked" || status === "exhausted" || status === "stopped";
}

// Gap between the bold and plain fragments of the delete-confirmation sentence.
function fragmentGap(_locale: string): string {
  return " ";
}

function SessionItem({
  s,
  active,
  displayTitle,
  hasPending,
  unread,
  onClick,
  onCancel,
  controlling,
  deleted,
}: {
  s: Session;
  active: boolean;
  displayTitle: string;
  hasPending?: boolean;
  unread?: number;
  onClick: () => void;
  onCancel?: () => void;
  controlling?: boolean;
  deleted?: boolean;
}) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const icon = deleted ? (
    <Trash2Icon className="size-3.5 text-destructive" />
  ) : s.role === "worker" ? (
    statusIcon(s.status)
  ) : s.live ? (
    <Loader2Icon className="size-3.5 animate-spin text-cyan-600 dark:text-cyan-400" />
  ) : null;

  const cancellable =
    s.role === "worker" &&
    !s.inherited &&
    !deleted &&
    // Pending means unclaimed/open intent; finished workers can also have their output withdrawn or removed.
    (s.status === "running" ||
      s.status === "paused" ||
      s.status === "pending" ||
      s.status === "done" ||
      s.status === "blocked" ||
      s.status === "exhausted" ||
      s.status === "stopped");
  return (
    <div
      className={cn(
        "group/session flex w-full items-center rounded-md border transition-colors",
        active
          ? "border-cyan-500/40 bg-cyan-500/10 text-foreground shadow-xs"
          : "border-transparent hover:border-border/70 hover:bg-muted/50",
      )}
    >
      <button
        type="button"
        onClick={onClick}
        className="flex min-w-0 flex-1 items-center gap-1.5 px-2 py-1.5 text-left text-sm"
      >
        {icon ?? <span className="size-3.5 shrink-0" />}
        {s.intent_id && (
          <span className="shrink-0 rounded border border-border/80 bg-muted/80 px-1.5 py-0.5 font-mono text-[10px] font-medium tabular-nums text-foreground/85 dark:border-slate-700/80 dark:bg-slate-800/80 dark:text-cyan-300">
            #{s.intent_id}
          </span>
        )}
        {s.inherited && s.source_task_id && (
          <Badge variant="outline" className="shrink-0 font-mono text-[10px]">
            {swt("interface.m0570")}
            {s.source_task_id}
          </Badge>
        )}
        <span
          className={cn("min-w-0 flex-1 truncate text-sm font-medium", deleted && "text-muted-foreground line-through")}
        >
          {displayTitle}
        </span>
        {deleted && (
          <Badge variant="outline" className="shrink-0 border-destructive/40 font-mono text-[10px] text-destructive">
            {swt("interface.m0700")}
          </Badge>
        )}
        {hasPending && <ShieldAlertIcon className="size-3.5 shrink-0 text-amber-500" />}
        {!active && unread ? (
          <span className="inline-flex min-w-4 items-center justify-center rounded-full border border-cyan-500/35 bg-cyan-500/15 px-1 font-mono text-[10px] font-medium tabular-nums text-cyan-800 dark:text-cyan-300">
            {unread > 99 ? "99+" : unread}
          </span>
        ) : null}
        {s.live && (
          <span className="inline-flex items-center gap-1 rounded border border-cyan-500/35 bg-cyan-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wide text-cyan-800 dark:text-cyan-300">
            <span className="size-1 animate-pulse rounded-full bg-cyan-500" />
            {swt("interface.m0068")}
          </span>
        )}
      </button>
      {cancellable && (
        <div className="flex shrink-0 items-center gap-0.5 pr-1 opacity-100 sm:opacity-0 sm:transition-opacity sm:group-hover/session:opacity-100 sm:group-focus-within/session:opacity-100">
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            onClick={onCancel}
            disabled={controlling}
            title={swt("interface.m0701")}
            aria-label={swt("interface.m0701")}
            className="text-destructive hover:text-destructive"
          >
            <Trash2Icon />
          </Button>
        </div>
      )}
    </div>
  );
}

function truncateWorkerAssetLabel(value: string, maxChars = 30): string {
  const chars = Array.from(value.trim());
  if (chars.length <= maxChars) return chars.join("");
  return `${chars.slice(0, Math.max(0, maxChars - 1)).join("")}…`;
}

function WorkerAssetBadge({ assets }: { assets: IntentAsset[] }) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const displayAssets = assets.filter(
    (asset) => asset.type === "root_domain" || asset.type === "subdomain" || asset.type === "ip",
  );
  if (displayAssets.length === 0) return null;

  const first = displayAssets[0];
  const firstRawLabel = first.label.trim() || `#${first.asset_id}`;
  const firstLabel = truncateWorkerAssetLabel(firstRawLabel);
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Badge variant="outline" className="max-w-60 shrink-0 font-normal" title={firstRawLabel}>
          <span className="truncate">
            {swt("interface.m0702")}
            {firstLabel}
          </span>
          {displayAssets.length > 1 && <span className="shrink-0 tabular-nums">+{displayAssets.length - 1}</span>}
        </Badge>
      </TooltipTrigger>
      <TooltipContent side="right" align="start" className="max-w-sm">
        <div className="flex flex-col gap-2">
          {displayAssets.map((asset) => (
            <div key={`${asset.intent_id}-${asset.asset_id}`} className="min-w-0">
              <div className="break-all font-mono text-xs">{asset.label.trim() || `#${asset.asset_id}`}</div>
              <div className="mt-0.5 text-xs text-muted-foreground">
                {taskAssetTypeLabel(asset.type)} · {taskAssetSourceLabel(asset.source)}
                {asset.inherited ? swt("interface.m0703", { p0: asset.source_task_id }) : ""}
              </div>
              <div className="mt-0.5 [overflow-wrap:anywhere] text-xs">{asset.source_summary}</div>
            </div>
          ))}
        </div>
      </TooltipContent>
    </Tooltip>
  );
}

export function SessionsTab({ taskId }: { taskId: string }) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const approvalFocus = useApprovalFocus({ taskId });
  const [selectedSessionId, setActiveId] = React.useState(MAIN_ID);
  const focusSession = React.useMemo<Session | undefined>(() => {
    const source = approvalFocus.state?.source;
    if (!source) return undefined;
    if (source.session.startsWith("main:")) {
      const seg = Number(source.session.slice(5));
      return { ...MAIN_SESSION, id: mainSessionId(seg), seg, title: mainSessionTitle(seg), live: false };
    }
    if (source.session === "plan") return { ...PLANNER_SESSION, live: false };
    if (source.session.startsWith("intent:")) {
      const id = source.session.slice(7);
      return {
        id,
        role: "worker",
        intent_id: id,
        title: `Worker #${id}`,
        status: "done",
        live: false,
        last_activity: source.items[0]?.ts ?? "",
      };
    }
    return undefined;
  }, [approvalFocus.state?.source]);
  // Keep a located archived/older session selectable after leaving focus mode.
  const [locatedSession, setLocatedSession] = React.useState<{ taskId: string; session: Session }>();
  React.useEffect(() => {
    if (focusSession) setLocatedSession({ taskId, session: focusSession });
  }, [taskId, focusSession]);
  const retainedSession = locatedSession?.taskId === taskId ? locatedSession.session : undefined;
  const activeId = focusSession?.id ?? selectedSessionId;
  // Main-agent conversation segments (newest-first); currentSeg is the writable one.
  const [mainSegs, setMainSegs] = React.useState<{ seq: number; created_at: string }[]>([{ seq: 0, created_at: "" }]);
  const [currentSeg, setCurrentSeg] = React.useState(0);
  const [creatingMain, setCreatingMain] = React.useState(false);
  const [confirmNewMain, setConfirmNewMain] = React.useState(false);
  // Collapse mobile (<lg) session lists by default. A fixed 10–15rem list would leave too little
  // height for transcript content. Collapsing gives the transcript most of the viewport;
  // open from the header to select a session, then collapse automatically. Desktop stays expanded.
  const [listOpen, setListOpen] = React.useState(false);
  // Per-session lazily-loaded caches, keyed by session_key (main | plan | intent:<id>).
  const [store, setStore] = React.useState<SessionStore>({});
  // Worker sessions derived from exploration intents (paged past the old 300 cap).
  const [intents, setIntents] = React.useState<TaskNode[]>([]);
  const [intentAssets, setIntentAssets] = React.useState<IntentAsset[]>([]);
  const [olderIntents, setOlderIntents] = React.useState<TaskNode[]>([]);
  const [firstIntentsHasMore, setFirstIntentsHasMore] = React.useState(false);
  const [olderIntentsHasMore, setOlderIntentsHasMore] = React.useState(false);
  const [hasLoadedOlderIntentsPage, setHasLoadedOlderIntentsPage] = React.useState(false);
  const [loadingOlderIntents, setLoadingOlderIntents] = React.useState(false);
  const draftKey = `task:${taskId}:${activeId}`;
  const [input, setInput] = useChatDraft(draftKey);
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  const [mainChatRunning, setMainChatRunning] = React.useState<boolean | null>(null);
  const [controllingIntent, setControllingIntent] = React.useState<string | null>(null);
  const [cancelIntent, setCancelIntent] = React.useState<Session | null>(null);
  const [cancelReason, setCancelReason] = React.useState("");
  // Deletion modes: soft (default) records deleted status/reason and retains data; hard removes exclusive descendants.
  const [deleteMode, setDeleteMode] = React.useState<"soft" | "hard">("soft");
  const gap = fragmentGap(swLocale);
  const cancelWithdrawsOutput = withdrawsOutput(cancelIntent?.status);
  const activeTaskRef = React.useRef(taskId);
  activeTaskRef.current = taskId;
  const firstIntentsRef = React.useRef<TaskNode[]>([]);
  const intentsInFlightRef = React.useRef(false);

  const refreshIntentsNow = React.useCallback(async () => {
    if (intentsInFlightRef.current) return;
    intentsInFlightRef.current = true;
    try {
      const r = await api.intentsPage(taskId, 0, 300);
      if (activeTaskRef.current !== taskId) return;
      const freshIds = new Set(r.items.map((item) => item.id));
      const oldestFreshId = r.items.reduce((minimum, item) => Math.min(minimum, Number(item.id)), Infinity);
      const displaced = r.hasMore
        ? firstIntentsRef.current.filter((item) => !freshIds.has(item.id) && Number(item.id) < oldestFreshId)
        : [];
      if (displaced.length > 0) {
        setOlderIntents((previous) => {
          const byId = new Map(previous.map((item) => [item.id, item]));
          for (const item of displaced) byId.set(item.id, item);
          return [...byId.values()];
        });
      }
      firstIntentsRef.current = r.items;
      setIntents(r.items);
      setFirstIntentsHasMore(r.hasMore);
    } catch {
      // Polling and post-action refresh are best-effort; the next interval retries automatically.
    } finally {
      intentsInFlightRef.current = false;
    }
  }, [taskId]);
  const refreshIntentsNowRef = React.useRef(refreshIntentsNow);
  refreshIntentsNowRef.current = refreshIntentsNow;
  const attachmentState = useChatAttachments({ draftKey, ensureOwner: async () => ({ scope: "task", id: taskId }) });
  const attachments = attachmentState.uploaded;
  const uploading = attachmentState.uploading;
  const fileInputRef = React.useRef<HTMLInputElement>(null);
  function pickFiles(files: FileList | null) {
    if (files) attachmentState.addFiles(Array.from(files));
  }

  // Start a fresh main-agent session: only the segment counter advances — the task's
  // graph/assets/goal are untouched, so the agent continues over the same task with a
  // clean context. The old segment stays as read-only history you can switch back to.
  async function createMainSession() {
    if (creatingMain) return;
    setCreatingMain(true);
    try {
      const r = await api.newMainSession(taskId);
      setMainSegs((prev) => [{ seq: r.seq, created_at: r.created_at }, ...prev.filter((m) => m.seq !== r.seq)]);
      setCurrentSeg(r.current ?? r.seq);
      // Seed an empty, loaded state so the new (empty) session renders immediately.
      setStore((prev) => ({ ...prev, [mainSessionKey(r.seq)]: { ...emptyState(), loaded: true } }));
      setActiveId(mainSessionId(r.seq));
      setListOpen(false);
    } catch (e) {
      toast.error(swt("interface.m0705", { p0: (e as Error).message }));
    } finally {
      setCreatingMain(false);
      setConfirmNewMain(false);
    }
  }

  const patchIntentState = React.useCallback((intentId: string, state?: string) => {
    const patch = (rows: TaskNode[]) =>
      state
        ? rows.map((row) => (row.id === intentId ? { ...row, state } : row))
        : rows.filter((row) => row.id !== intentId);
    setIntents(patch);
    setOlderIntents(patch);
  }, []);

  const controlWorker = React.useCallback(
    async (session: Session, action: "pause" | "resume" | "cancel", reason?: string, mode?: "soft" | "hard") => {
      if (!session.intent_id || session.inherited || controllingIntent) return;
      if (action === "cancel" && !reason?.trim()) {
        toast.error(swt("interface.m0706"));
        return;
      }
      setControllingIntent(session.intent_id);
      try {
        const res = await api.controlIntent(taskId, session.intent_id, action, reason, mode);
        if (action === "pause") {
          patchIntentState(session.intent_id, "paused");
          toast.success(swt("interface.m0707", { p0: session.intent_id }));
        } else if (action === "resume") {
          patchIntentState(session.intent_id, "open");
          toast.success(swt("interface.m0708", { p0: session.intent_id }));
        } else if (mode === "hard") {
          // Hard deletion physically removes the intent and exclusive descendants; remove its list row.
          patchIntentState(session.intent_id);
          const d = res.deleted;
          const extra = d ? swt("interface.m0709", { p0: d.intents, p1: d.facts, p2: d.findings }) : "";
          toast.success(swt("interface.m0710", { p0: session.intent_id, p1: extra }));
          setCancelReason("");
        } else {
          // Soft deletion records deleted status/reason and preserves nodes and outputs.
          patchIntentState(session.intent_id, "deleted");
          toast.success(swt("interface.m0711", { p0: session.intent_id }));
          setCancelReason("");
        }
      } catch (error) {
        toast.error(swt("interface.m0712", { p0: (error as Error).message }));
      } finally {
        setControllingIntent(null);
        setCancelIntent(null);
        void refreshIntentsNow();
      }
    },
    [controllingIntent, patchIntentState, refreshIntentsNow, swt, taskId],
  );

  const rerunWorker = React.useCallback(
    async (session: Session) => {
      if (!session.intent_id || session.inherited || controllingIntent) return;
      setControllingIntent(session.intent_id);
      try {
        await api.rerunIntent(taskId, session.intent_id);
        patchIntentState(session.intent_id, "open");
        toast.success(`Worker #${session.intent_id} queued for rerun`);
      } catch (error) {
        toast.error((error as Error).message || "Failed to rerun worker");
      } finally {
        setControllingIntent(null);
        void refreshIntentsNow();
      }
    },
    [controllingIntent, patchIntentState, refreshIntentsNow, taskId],
  );

  // SSE connection state — surfaced so a dropped realtime link is visible, never
  // silently shown as "no messages".
  const [sseLive, setSseLive] = React.useState(false);
  // Brief EventSource reconnects are normal (browser throttling, network jitter,
  // and deliberate stream replacement). Avoid flashing a warning unless the
  // interrupted state persists; history/SSE cursor recovery continues meanwhile.
  const [sseOfflineVisible, setSseOfflineVisible] = React.useState(false);
  // Whole-task token total (all agents), polled from the backend aggregate.
  const [taskTokens, setTaskTokens] = React.useState<TokenTotal | null>(null);
  const [sessionTokens, setSessionTokens] = React.useState<Record<string, SessionTokenUsage>>({});
  const [llmResolutions, setLLMResolutions] = React.useState<TaskLLMResolutions | null>(null);
  // Pending intercept requests for this task — used to show warning icons on sessions.
  const [pendingIntercepts, setPendingIntercepts] = React.useState<InterceptApprovalRow[]>([]);

  // Refs backing SSE/loading without re-render churn.
  const snapshotRef = React.useRef(0); // task-level snapshot cursor → SSE since=
  const esRef = React.useRef<EventSource | null>(null);
  const activeKeyRef = React.useRef(mainSessionKey(0)); // current session key (for SSE dispatch/unread)
  const atBottomRef = React.useRef(true); // transcript pinned to bottom?
  const llmToastSeqRef = React.useRef<Set<number>>(new Set());
  const chatStatusRequestRef = React.useRef(0);
  // Per-key request token: a stale response for a key is ignored (guards fast
  // latest/older interleaving). Writes are ALWAYS keyed, so a late response can only
  // touch its own session cache — never the currently-viewed one (see §7.5).
  const reqTokenRef = React.useRef<Record<string, number>>({});
  // Keys with a latest-page load in flight — dedups the double trigger where the
  // first-load effect and the active-session effect both want "main" on mount (the
  // former also opens the SSE, so it must not be pre-empted).
  const loadingKeysRef = React.useRef<Set<string>>(new Set());
  const systemWindowStartRef = React.useRef<number | null>(null);
  const pendingSseFramesRef = React.useRef<Activity[]>([]);
  const sseFlushTimerRef = React.useRef<ReturnType<typeof setTimeout> | null>(null);
  const sseFlushRafRef = React.useRef<number | null>(null);

  // ── store helpers ──────────────────────────────────────────────────────────────
  const patchStore = React.useCallback((key: string, fn: (s: SessionState) => SessionState) => {
    setStore((prev) => ({ ...prev, [key]: fn(prev[key] ?? emptyState()) }));
  }, []);

  // Load a session's LATEST page (before=0) on first open. Keyed + request-token
  // guarded so a switch away can't corrupt the view.
  const loadSession = React.useCallback(
    (key: string, replace = false) => {
      if (replace) loadingKeysRef.current.delete(key);
      if (MOCK) return; // MOCK preloads everything up front
      if (loadingKeysRef.current.has(key)) return; // already in flight (e.g. main on mount)
      loadingKeysRef.current.add(key);
      const token = (reqTokenRef.current[key] ?? 0) + 1;
      reqTokenRef.current[key] = token;
      patchStore(key, (s) => ({ ...s, loading: true, error: undefined }));

      if (key === "system") {
        void (async () => {
          const tailStart =
            snapshotRef.current > SYSTEM_SCAN_PAGE * SYSTEM_SCAN_MAX_PAGES
              ? snapshotRef.current - SYSTEM_SCAN_PAGE * SYSTEM_SCAN_MAX_PAGES
              : 0;
          let since = tailStart;
          let systemItems: Activity[] = [];
          let pages = 0;
          while (pages < SYSTEM_SCAN_MAX_PAGES) {
            pages += 1;
            const page = await api.activity(taskId, { since, limit: SYSTEM_SCAN_PAGE });
            if (reqTokenRef.current[key] !== token) return;
            systemItems = mergeBySeq(
              systemItems,
              page.items.filter(
                (item) => item.worker === "system" || item.kind === "llm_switch" || item.kind === "llm_failover",
              ),
            );
            if (page.items.length < SYSTEM_SCAN_PAGE || page.cursor <= since) break;
            since = page.cursor;
          }
          systemWindowStartRef.current = tailStart;
          patchStore(key, (s) => {
            const items = mergeBySeq(systemItems, s.items);
            return {
              ...s,
              items,
              loaded: true,
              loading: false,
              hasMore: tailStart > 0,
              earliestSeq: items.length ? items[0].seq : tailStart,
              unread: 0,
              lastTs: items.length ? items[items.length - 1].ts : s.lastTs,
              error: undefined,
            };
          });
        })()
          .catch((error) => {
            if (reqTokenRef.current[key] !== token) return;
            patchStore(key, (s) => ({
              ...s,
              loading: false,
              error: (error as Error).message || swt("interface.m0713"),
            }));
          })
          .finally(() => {
            if (reqTokenRef.current[key] === token) loadingKeysRef.current.delete(key);
          });
        return;
      }

      api
        .activityHistory(taskId, key, 0, PAGE)
        .then((r) => {
          if (reqTokenRef.current[key] !== token) return; // superseded
          if (r.snapshotCursor > snapshotRef.current) snapshotRef.current = r.snapshotCursor;
          patchStore(key, (s) => {
            const items = replace
              ? mergeBySeq(
                  r.items,
                  s.items.filter((item) => item.seq > r.snapshotCursor),
                )
              : mergeBySeq(r.items, s.items); // retain newer live frames
            return {
              ...s,
              items,
              loaded: true,
              loading: false,
              hasMore: r.hasMore,
              earliestSeq: items.length ? items[0].seq : 0,
              unread: 0,
              error: undefined,
            };
          });
        })
        .catch((e) => {
          if (reqTokenRef.current[key] !== token) return;
          patchStore(key, (s) => ({ ...s, loading: false, error: (e as Error).message || swt("interface.m0713") }));
        })
        .finally(() => {
          if (reqTokenRef.current[key] === token) loadingKeysRef.current.delete(key);
        });
    },
    [patchStore, swt, taskId],
  );

  // Load one older page (scroll-up) for a session, preserving scroll position.
  const loadEarlier = React.useCallback(
    (key: string, viewport: () => HTMLElement | null) => {
      const st = store[key];
      if (!st || st.loadingMore || !st.hasMore) return;
      if (key === "system") {
        const prevStart = systemWindowStartRef.current;
        if (prevStart == null || prevStart <= 0) {
          patchStore(key, (s) => ({ ...s, hasMore: false }));
          return;
        }
        const vp = viewport();
        const prevH = vp?.scrollHeight ?? 0;
        const prevTop = vp?.scrollTop ?? 0;
        const windowSize = SYSTEM_SCAN_PAGE * SYSTEM_SCAN_MAX_PAGES;
        const nextStart = Math.max(0, prevStart - windowSize);
        const token = reqTokenRef.current[key] ?? 0;
        patchStore(key, (s) => ({ ...s, loadingMore: true }));
        void (async () => {
          let since = nextStart;
          let olderItems: Activity[] = [];
          let pages = 0;
          while (pages < SYSTEM_SCAN_MAX_PAGES && since < prevStart) {
            pages += 1;
            const page = await api.activity(taskId, { since, limit: SYSTEM_SCAN_PAGE });
            if ((reqTokenRef.current[key] ?? 0) !== token) return;
            const matched = page.items.filter(
              (item) =>
                item.seq <= prevStart &&
                (item.worker === "system" || item.kind === "llm_switch" || item.kind === "llm_failover"),
            );
            olderItems = mergeBySeq(olderItems, matched);
            if (page.items.length < SYSTEM_SCAN_PAGE || page.cursor <= since || page.cursor >= prevStart) break;
            since = page.cursor;
          }
          systemWindowStartRef.current = nextStart;
          patchStore(key, (s) => {
            const items = mergeBySeq(olderItems, s.items);
            return {
              ...s,
              items,
              loadingMore: false,
              hasMore: nextStart > 0,
              earliestSeq: items.length ? items[0].seq : nextStart,
            };
          });
          requestAnimationFrame(() => {
            const v = viewport();
            if (v) v.scrollTop = prevTop + (v.scrollHeight - prevH);
          });
        })().catch(() => {
          patchStore(key, (s) => ({ ...s, loadingMore: false }));
        });
        return;
      }
      if (!st.earliestSeq) return;
      const vp = viewport();
      const prevH = vp?.scrollHeight ?? 0;
      const prevTop = vp?.scrollTop ?? 0;
      patchStore(key, (s) => ({ ...s, loadingMore: true }));
      api
        .activityHistory(taskId, key, st.earliestSeq, PAGE)
        .then((r) => {
          patchStore(key, (s) => {
            const items = mergeBySeq(r.items, s.items);
            return {
              ...s,
              items,
              loadingMore: false,
              hasMore: r.hasMore,
              earliestSeq: items.length ? items[0].seq : s.earliestSeq,
            };
          });
          requestAnimationFrame(() => {
            const v = viewport();
            if (v) v.scrollTop = prevTop + (v.scrollHeight - prevH);
          });
        })
        .catch(() => {
          patchStore(key, (s) => ({ ...s, loadingMore: false }));
        });
    },
    [taskId, store, patchStore],
  );

  // ── task token total (whole task, all agents) ───────────────────────────────────
  React.useEffect(() => {
    let alive = true;
    let inFlight = false;
    const load = () => {
      if (inFlight) return;
      inFlight = true;
      api
        .tokenStats(taskId)
        .then((r) => {
          if (!alive) return;
          setTaskTokens(r.total);
          setSessionTokens(Object.fromEntries(r.sessions.map((item) => [item.session, item])));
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
  }, [taskId]);

  React.useEffect(() => {
    let alive = true;
    let inFlight = false;
    setMainChatRunning(null);
    const load = () => {
      if (inFlight) return;
      inFlight = true;
      const request = ++chatStatusRequestRef.current;
      api
        .chatStatus(taskId)
        .then(({ running }) => {
          if (alive && chatStatusRequestRef.current === request) setMainChatRunning(running);
        })
        .catch(() => {
          // Keep the last authoritative value. Before the first success, recent
          // activity remains a conservative fallback.
        })
        .finally(() => {
          inFlight = false;
        });
    };
    void load();
    const timer = setInterval(() => {
      if (typeof document === "undefined" || document.visibilityState === "visible") load();
    }, 2000);
    const onVis = () => {
      if (document.visibilityState === "visible") load();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => {
      alive = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [taskId]);

  React.useEffect(() => {
    let alive = true;
    let inFlight = false;
    const load = () => {
      if (inFlight) return;
      inFlight = true;
      api
        .taskLLMResolution(taskId)
        .then((value) => {
          if (alive) setLLMResolutions(value);
        })
        .catch(() => {
          // Polling is best-effort; the next interval retries automatically.
        })
        .finally(() => {
          inFlight = false;
        });
    };
    void load();
    const timer = setInterval(() => {
      if (typeof document === "undefined" || document.visibilityState === "visible") load();
    }, 10_000);
    const onVis = () => {
      if (document.visibilityState === "visible") load();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => {
      alive = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [taskId]);

  React.useEffect(() => {
    let alive = true;
    let inFlight = false;
    const load = () => {
      if (inFlight) return;
      inFlight = true;
      api
        .interceptTask(taskId)
        .then((rows) => {
          if (alive) setPendingIntercepts(rows.filter((r) => r.status === "pending"));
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
  }, [taskId]);

  React.useEffect(() => {
    if (sseLive) {
      setSseOfflineVisible(false);
      return;
    }
    const timer = setTimeout(() => setSseOfflineVisible(true), 2500);
    return () => clearTimeout(timer);
  }, [sseLive]);

  const [tabVisible, setTabVisible] = React.useState(
    () => typeof document === "undefined" || document.visibilityState === "visible",
  );
  React.useEffect(() => {
    if (typeof document === "undefined") return;
    const onVis = () => setTabVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", onVis);
    return () => document.removeEventListener("visibilitychange", onVis);
  }, []);

  const hasLiveLivenessTick = React.useMemo(() => {
    if (sending || mainChatRunning) return true;
    if (
      intents.some(
        (n) =>
          !n.inherited &&
          n.state !== "done" &&
          n.state !== "blocked" &&
          n.state !== "exhausted" &&
          n.state !== "stopped" &&
          n.state !== "deleted" &&
          n.state !== "paused" &&
          n.state !== "open",
      )
    ) {
      return true;
    }
    const now = Date.now();
    return Object.values(store).some((s) => {
      if (!s.lastTs) return false;
      const t = Date.parse(s.lastTs);
      return t > 0 && now - t < STREAM_WINDOW_MS;
    });
  }, [sending, mainChatRunning, intents, store]);

  // Re-render on a timer only while a session is live/streaming and the tab is visible.
  const [, setTick] = React.useState(0);
  React.useEffect(() => {
    if (!tabVisible || !hasLiveLivenessTick) return;
    const id = setInterval(() => setTick((t) => t + 1), 1500);
    return () => clearInterval(id);
  }, [tabVisible, hasLiveLivenessTick]);

  // ── first load + single task SSE ────────────────────────────────────────────────
  // On task open: load Main's latest page, take the task-level snapshot cursor from
  // it, THEN open ONE task SSE at since=snapshot_cursor. History covers id≤cursor and
  // the SSE covers id>cursor with no gap. The SSE tails ALL agents; frames are routed
  // by session_key. EventSource auto-reconnects and (via our `id:` lines → Last-Event-
  // ID) resumes from the DB, so a dropped realtime link self-heals; seq-merge dedups.
  React.useEffect(() => {
    setStore({});
    setIntents([]);
    setIntentAssets([]);
    setOlderIntents([]);
    setFirstIntentsHasMore(false);
    setOlderIntentsHasMore(false);
    setHasLoadedOlderIntentsPage(false);
    setTaskTokens(null);
    setSessionTokens({});
    setLLMResolutions(null);
    setSseLive(false);
    setActiveId(MAIN_ID); // a stale worker id from the previous task must not leak in
    setMainSegs([{ seq: 0, created_at: "" }]);
    setCurrentSeg(0);
    snapshotRef.current = 0;
    systemWindowStartRef.current = null;
    pendingSseFramesRef.current = [];
    if (sseFlushTimerRef.current !== null) {
      clearTimeout(sseFlushTimerRef.current);
      sseFlushTimerRef.current = null;
    }
    if (sseFlushRafRef.current !== null) {
      cancelAnimationFrame(sseFlushRafRef.current);
      sseFlushRafRef.current = null;
    }
    llmToastSeqRef.current = new Set();
    reqTokenRef.current = {};
    // Reserve the initial main key so the active-session effect (which fires for main on
    // mount) won't double-load it and pre-empt the SSE opened here.
    loadingKeysRef.current = new Set([mainSessionKey(0)]);
    let alive = true;

    // MOCK demo: no SSE backend — pull one activity snapshot and bucket by session.
    if (MOCK) {
      api
        .activity(taskId)
        .then((r) => {
          if (!alive) return;
          const buckets: SessionStore = {};
          for (const a of r.items) {
            const k = sessionKeyOf(a);
            if (a.intent_id && (a.kind === "result" || a.is_error)) {
              void refreshIntentsNowRef.current();
            }
            if (!buckets[k]) buckets[k] = emptyState();
            buckets[k].items.push(a);
          }
          for (const k of Object.keys(buckets)) {
            const st = buckets[k];
            st.items.sort((p, q) => p.seq - q.seq);
            st.loaded = true;
            st.hasMore = false;
            st.earliestSeq = st.items.length ? st.items[0].seq : 0;
            st.lastTs = st.items.length ? st.items[st.items.length - 1].ts : "";
          }
          buckets[mainSessionKey(0)] ??= { ...emptyState(), loaded: true };
          buckets.system ??= { ...emptyState(), loaded: true };
          setStore(buckets);
        })
        .catch(() =>
          setStore({
            [mainSessionKey(0)]: { ...emptyState(), loaded: true },
            system: { ...emptyState(), loaded: true },
          }),
        );
      return () => {
        alive = false;
      };
    }

    const token = (reqTokenRef.current.mainboot ?? 0) + 1;
    reqTokenRef.current.mainboot = token;
    let bootKey = mainSessionKey(0);
    // Resolve the main-agent segments first, then load the CURRENT segment's history and
    // open the SSE from its snapshot cursor. The SSE tails all segments and routes each
    // frame by session_key (main:<seg>), so switching segments needs no new stream.
    api
      .mainSessions(taskId)
      .then((ms) => {
        if (!alive || reqTokenRef.current.mainboot !== token) throw new Error("superseded");
        const segs = ms.sessions.length ? ms.sessions : [{ seq: 0, created_at: "" }];
        setMainSegs(segs);
        setCurrentSeg(ms.current);
        bootKey = mainSessionKey(ms.current);
        if (bootKey !== mainSessionKey(0)) loadingKeysRef.current.delete(mainSessionKey(0));
        loadingKeysRef.current.add(bootKey);
        setActiveId(mainSessionId(ms.current));
        patchStore(bootKey, (s) => ({ ...s, loading: true }));
        return api.activityHistory(taskId, bootKey, 0, PAGE);
      })
      .then((r) => {
        if (!alive || reqTokenRef.current.mainboot !== token) return;
        snapshotRef.current = r.snapshotCursor;
        patchStore(bootKey, (s) => {
          const items = mergeBySeq(r.items, s.items);
          return {
            ...s,
            items,
            loaded: true,
            loading: false,
            hasMore: r.hasMore,
            earliestSeq: items.length ? items[0].seq : 0,
            unread: 0,
          };
        });
        // Open the single task SSE from the snapshot cursor, coalescing bursts via batch timer + rAF.
        const flushSseFrames = () => {
          if (!alive || pendingSseFramesRef.current.length === 0) return;
          const batch = pendingSseFramesRef.current.splice(0);
          const grouped = new Map<string, Activity[]>();
          for (const frame of batch) {
            const key = sessionKeyOf(frame);
            const list = grouped.get(key);
            if (list) list.push(frame);
            else grouped.set(key, [frame]);
          }
          setStore((prev) => {
            const next = { ...prev };
            const activeK = activeKeyRef.current;
            for (const [k, frames] of grouped) {
              const cur = next[k] ?? emptyState();
              const latestTs = frames[frames.length - 1]?.ts || cur.lastTs;
              if (!cur.loaded && !cur.loading && k !== activeK) {
                const accounting = frames.filter((f) => f.kind === "usage" || f.kind === "result");
                const accountingItems = accounting.length > 0 ? mergeBySeq(cur.items, accounting).slice(-4) : cur.items;
                next[k] = { ...cur, items: accountingItems, lastTs: latestTs, unread: cur.unread + frames.length };
                continue;
              }
              let items = mergeBySeq(cur.items, frames);
              let hasMore = cur.hasMore;
              let earliestSeq = cur.earliestSeq;
              const trimmable = k !== activeK || atBottomRef.current;
              if (trimmable && items.length > MAX_KEEP) {
                items = items.slice(items.length - MAX_KEEP);
                hasMore = true;
                earliestSeq = items[0].seq;
              }
              const unread = k === activeK ? 0 : cur.unread + frames.length;
              next[k] = { ...cur, items, lastTs: latestTs, unread, hasMore, earliestSeq };
            }
            return next;
          });
        };

        const scheduleSseFlush = () => {
          if (sseFlushTimerRef.current !== null || sseFlushRafRef.current !== null) return;
          sseFlushTimerRef.current = setTimeout(() => {
            sseFlushTimerRef.current = null;
            if (!alive) return;
            if (typeof requestAnimationFrame === "function") {
              sseFlushRafRef.current = requestAnimationFrame(() => {
                sseFlushRafRef.current = null;
                flushSseFrames();
              });
            } else {
              flushSseFrames();
            }
          }, 64);
        };

        const es = new EventSource(
          sseUrl(`/api/exploration/activity/stream?task=${encodeURIComponent(taskId)}&since=${snapshotRef.current}`),
        );
        esRef.current = es;
        es.onopen = () => setSseLive(true);
        es.onerror = () => setSseLive(false); // EventSource auto-reconnects; DB compensates the gap
        es.onmessage = (e) => {
          let a: Activity;
          try {
            a = JSON.parse(e.data) as Activity;
          } catch {
            return; // ignore malformed frame
          }
          // Retain the replay cursor across locale-only stream reconnections.
          const eventCursor = Number(e.lastEventId);
          if (Number.isFinite(eventCursor) && eventCursor > snapshotRef.current) snapshotRef.current = eventCursor;
          if ((a.kind === "llm_switch" || a.kind === "llm_failover") && !llmToastSeqRef.current.has(a.seq)) {
            llmToastSeqRef.current.add(a.seq);
            const transition = a.metadata?.llm_transition;
            if (transition?.mode === "exhausted" || a.is_error) {
              toast.error(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
            } else if (transition?.mode === "automatic") {
              toast.success(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
            } else {
              toast.info(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
            }
            void api
              .taskLLMResolution(taskId)
              .then((value) => {
                if (alive) setLLMResolutions(value);
              })
              .catch(() => {
                // The periodic resolver poll will retry if this event-triggered refresh fails.
              });
          }
          if (a.intent_id && (a.kind === "result" || a.is_error)) {
            void refreshIntentsNowRef.current();
          }
          pendingSseFramesRef.current.push(a);
          scheduleSseFlush();
        };
      })
      .catch((err) => {
        if (!alive || reqTokenRef.current.mainboot !== token) return;
        if ((err as Error).message === "superseded") return;
        patchStore(bootKey, (s) => ({ ...s, loading: false, error: (err as Error).message || swt("interface.m0713") }));
      })
      .finally(() => loadingKeysRef.current.delete(bootKey));

    return () => {
      alive = false;
      if (sseFlushTimerRef.current !== null) {
        clearTimeout(sseFlushTimerRef.current);
        sseFlushTimerRef.current = null;
      }
      if (sseFlushRafRef.current !== null) {
        cancelAnimationFrame(sseFlushRafRef.current);
        sseFlushRafRef.current = null;
      }
      pendingSseFramesRef.current = [];
      esRef.current?.close();
      esRef.current = null;
    };
  }, [taskId, patchStore, swt]);

  React.useEffect(() => {
    let active = true;
    let inFlight = false;
    const load = () => {
      if (inFlight) return;
      inFlight = true;
      api
        .taskIntentAssets(taskId)
        .then((assets) => {
          if (active) setIntentAssets(assets);
        })
        .catch(() => {
          // The next poll retries; Worker controls and transcripts remain available.
        })
        .finally(() => {
          inFlight = false;
        });
    };
    void load();
    const timer = setInterval(() => {
      if (typeof document === "undefined" || document.visibilityState === "visible") load();
    }, 5000);
    const onVis = () => {
      if (document.visibilityState === "visible") load();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => {
      active = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [taskId]);

  // ── worker (intent) session list — paged, poll first page lightly ───────────────
  React.useEffect(() => {
    firstIntentsRef.current = [];
    setIntents([]);
    setOlderIntents([]);
    setFirstIntentsHasMore(false);
    setOlderIntentsHasMore(false);
    void refreshIntentsNow();
    const t = setInterval(() => {
      if (typeof document === "undefined" || document.visibilityState === "visible") {
        void refreshIntentsNow();
      }
    }, 5000);
    const onVis = () => {
      if (document.visibilityState === "visible") void refreshIntentsNow();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => {
      clearInterval(t);
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [refreshIntentsNow]);

  const loadOlderIntents = React.useCallback(() => {
    if (loadingOlderIntents) return;
    const all = [...intents, ...olderIntents];
    const minId = all.reduce((m, n) => Math.min(m, Number(n.id)), Infinity);
    if (!Number.isFinite(minId)) return;
    setLoadingOlderIntents(true);
    api
      .intentsPage(taskId, minId, 300)
      .then((r) => {
        setOlderIntents((prev) => {
          const seen = new Set([...intents, ...prev].map((n) => n.id));
          return [...prev, ...r.items.filter((n) => !seen.has(n.id))];
        });
        setOlderIntentsHasMore(r.hasMore);
        setHasLoadedOlderIntentsPage(true);
      })
      .catch(() => {
        // A later manual retry can fetch this page again.
      })
      .finally(() => setLoadingOlderIntents(false));
  }, [taskId, intents, olderIntents, loadingOlderIntents]);

  // Combined, de-duplicated worker list (newest first page + older loaded pages).
  const allIntents = React.useMemo(() => {
    const byId = new Map<string, TaskNode>();
    for (const n of olderIntents) byId.set(n.id, n);
    for (const n of intents) byId.set(n.id, n); // fresh poll wins over older snapshot
    return [...byId.values()].sort((a, b) => Number(b.id) - Number(a.id));
  }, [intents, olderIntents]);
  const intentAssetsByID = React.useMemo(() => {
    const grouped = new Map<string, IntentAsset[]>();
    for (const asset of intentAssets) {
      const key = String(asset.intent_id);
      const current = grouped.get(key);
      if (current) current.push(asset);
      else grouped.set(key, [asset]);
    }
    return grouped;
  }, [intentAssets]);

  const workerSessions = React.useMemo(() => allIntents.map(intentToSession), [allIntents]);
  const intentsHasMore = hasLoadedOlderIntentsPage ? olderIntentsHasMore : firstIntentsHasMore;

  // For each worker session (intent), derive the display title from the intent
  // payload summary. Also store the full TaskNode for the hover-JSON tooltip.
  const sessionMeta = React.useMemo(() => {
    const map = new Map<string, { title: string; json: unknown; deleted: boolean; deleteReason: string }>();
    for (const node of allIntents) {
      let title = `Intent ${node.id}`;
      let parsedPayload: unknown = node.payload;
      // Soft deletion uses state='deleted'; delete_reason is a separate field.
      const deleted = node.state === "deleted";
      const deleteReason = node.delete_reason ?? "";
      if (node.payload) {
        try {
          const p = JSON.parse(node.payload);
          parsedPayload = p;
          if (p?.summary) title = String(p.summary);
        } catch {
          title = node.payload.trim() || title;
        }
      }
      const json = { ...node, payload: parsedPayload };
      map.set(node.id, { title, json, deleted, deleteReason });
    }
    return map;
  }, [allIntents]);

  // Returns true if any pending intercept belongs to this session.
  // Worker agent_name format: "work#N · #intentID". Main/planner match by role key.
  const hasPendingForSession = React.useCallback(
    (s: Session): boolean => {
      if (s.inherited) return false;
      if (!pendingIntercepts.length) return false;
      if (s.role === "mainagent") return pendingIntercepts.some((r) => r.agent_name === "mainagent");
      if (s.role === "planner") return pendingIntercepts.some((r) => r.agent_name === "planner");
      // Worker: extract intent ID from "work#N · #<intentID>"
      return pendingIntercepts.some((r) => {
        const m = r.agent_name.match(/·\s*#(\d+)$/);
        return m ? m[1] === s.intent_id : false;
      });
    },
    [pendingIntercepts],
  );

  // Liveness from each session's last-seen activity time (kept fresh by the 1.5s tick).
  const recentLive = React.useCallback(
    (key: string) => {
      const ts = store[key]?.lastTs;
      if (!ts) return false;
      const t = Date.parse(ts);
      return t > 0 && Date.now() - t < STREAM_WINDOW_MS;
    },
    [store],
  );
  const currentMainKey = mainSessionKey(currentSeg);
  const plannerLive = recentLive("plan");

  // Which main segment is streaming RIGHT NOW. A main turn is serialized per task, so at
  // most one segment is live. Gate on the real running flag (sending / mainChatRunning)
  // rather than "recent activity", and drop it the moment the turn's terminal record
  // (kind='result', or an error) lands — otherwise the badge lingers for STREAM_WINDOW_MS
  // after the agent already finished. null = nothing running.
  const liveMainSeg = React.useMemo<number | null>(() => {
    if (!(sending || mainChatRunning)) return null;
    // the streaming segment is the one with the freshest activity (incl. the just-sent turn)
    let seg = currentSeg;
    let bestTs = -1;
    for (const m of mainSegs) {
      const raw = store[mainSessionKey(m.seq)]?.lastTs;
      const ts = raw ? Date.parse(raw) : -1;
      if (ts > bestTs) {
        bestTs = ts;
        seg = m.seq;
      }
    }
    const items = store[mainSessionKey(seg)]?.items ?? [];
    const last = items[items.length - 1];
    if (last && (last.kind === "result" || (last.kind === "text" && last.is_error))) return null;
    return seg;
  }, [sending, mainChatRunning, mainSegs, store, currentSeg]);

  // Every main-agent segment is an independent, interactive session (like the top-level
  // chat conversations) — you can talk in any of them, newest-first.
  const mainSessions = React.useMemo<Session[]>(
    () =>
      mainSegs.map((m) => ({
        id: mainSessionId(m.seq),
        role: "mainagent",
        title: mainSessionTitle(m.seq),
        status: "running",
        live: m.seq === liveMainSeg,
        last_activity: m.created_at,
        seg: m.seq,
      })),
    [mainSegs, liveMainSeg],
  );

  const sessions = React.useMemo(() => {
    const items = [...mainSessions, { ...PLANNER_SESSION, live: plannerLive }, ...workerSessions, SYSTEM_SESSION];
    const located = focusSession ?? retainedSession;
    if (located && !items.some((s) => s.id === located.id)) items.push(located);
    return items;
  }, [mainSessions, workerSessions, plannerLive, focusSession, retainedSession]);

  const grouped = {
    mainagent: sessions.filter((s) => s.role === "mainagent"),
    planner: sessions.filter((s) => s.role === "planner"),
    worker: sessions.filter((s) => s.role === "worker"),
    system: sessions.filter((s) => s.role === "system"),
  };

  const active = sessions.find((s) => s.id === activeId) ?? MAIN_SESSION;
  const workerDraftKey = `worker:${taskId}:${active.id}`;
  const [workerMessage, setWorkerMessage] = useChatDraft(workerDraftKey);
  const [workerRequestIds, setWorkerRequestIds] = React.useState<Record<string, string>>({});
  const workerMessageRequestId = workerRequestIds[active.id] ?? "";
  const [workerMessageSending, setWorkerMessageSending] = React.useState(false);
  const controls = useChatControls(
    active.role === "mainagent" && !active.inherited
      ? { conversation_id: "0", task_id: taskId, exploration_id: "0", main_seg: active.seg ?? 0 }
      : null,
  );
  const contextInspector = React.useRef<ChatContextHandle>(null);
  const queueMode = !!(
    mainChatRunning ||
    controls.state?.active ||
    controls.state?.context_changing ||
    controls.state?.paused ||
    controls.state?.inputs.some((a) => a.status === "queued")
  );
  const knownHistory = React.useRef<Record<string, string>>({});
  const knownTerminal = React.useRef<Record<string, string>>({});
  React.useEffect(() => {
    const revision = controls.state?.history_revision;
    if (revision === undefined || active.role !== "mainagent") return;
    const key = mainSessionKey(active.seg ?? 0);
    const terminal =
      controls.state?.latest_run_id && controls.state.latest_run_status !== "running"
        ? `${controls.state.latest_run_id}:${controls.state.latest_run_status}`
        : "";
    if (
      (knownHistory.current[key] !== undefined && knownHistory.current[key] !== revision) ||
      (terminal && terminal !== knownTerminal.current[key])
    ) {
      reqTokenRef.current[key] = (reqTokenRef.current[key] ?? 0) + 1;
      patchStore(key, () => emptyState());
      loadSession(key, true);
    }
    knownHistory.current[key] = revision;
    knownTerminal.current[key] = terminal;
  }, [
    controls.state?.history_revision,
    controls.state?.latest_run_id,
    controls.state?.latest_run_status,
    active.role,
    active.seg,
    loadSession,
    patchStore,
  ]);

  async function navigateHistory(ref: ChatSessionRef) {
    if (ref.task_id !== taskId) return;
    const sessions = await api.mainSessions(taskId);
    setMainSegs(sessions.sessions);
    setCurrentSeg(sessions.current);
    setActiveId(mainSessionId(ref.main_seg));
    loadSession(mainSessionKey(ref.main_seg), true);
  }
  async function historyChanged(result: ChatHistoryResult) {
    const key = mainSessionKey(result.session.main_seg);
    reqTokenRef.current[key] = (reqTokenRef.current[key] ?? 0) + 1;
    patchStore(key, () => emptyState());
    if (result.session.main_seg !== (active.seg ?? 0)) await navigateHistory(result.session);
    else loadSession(key, true);
    if (result.run_id) setMainChatRunning(true);
    void controls.reload();
  }
  const side = useSideQuestions(
    active.role === "mainagent"
      ? `/api/tasks/${taskId}/chat?seg=${active.seg ?? 0}`
      : active.role === "worker" && !active.inherited && active.intent_id
        ? `/api/tasks/${taskId}/intents/${active.intent_id}`
        : null,
  );
  const isMain = active.role === "mainagent";
  const isPlanner = active.role === "planner";
  const isSystem = active.role === "system";
  const activeKey = keyForSession(active);
  const activeState = store[activeKey];
  // A main turn is serialized per task (chat lock), so "busy" is task-wide: while any
  // main segment is mid-turn the active composer is disabled. Clear it the moment the
  // active session's terminal record (kind='result', or an error) lands, so the input
  // re-enables immediately instead of waiting for the next chat-status poll.
  const activeItems = activeState?.items ?? [];
  const activeLast = activeItems[activeItems.length - 1];
  const activeSettled =
    !!activeLast && (activeLast.kind === "result" || (activeLast.kind === "text" && activeLast.is_error));
  const mainBusy =
    isMain && (!!controls.state?.active || sending || (!activeSettled && (mainChatRunning ?? recentLive(activeKey))));
  // The collapsed mobile header shows the active session name and other sessions' unread total,
  // so users retain context and awareness of new messages elsewhere.
  const activeDisplayTitle = (active.role === "worker" ? sessionMeta.get(active.id)?.title : "") || active.title;
  const hiddenUnread = React.useMemo(
    () => Object.entries(store).reduce((sum, [key, s]) => (key === activeKey ? sum : sum + s.unread), 0),
    [store, activeKey],
  );

  // Keep the SSE dispatcher's notion of the active session current, and lazily load
  // + clear unread whenever the active session changes.
  // biome-ignore lint/correctness/useExhaustiveDependencies: cache updates must not reactivate the current session.
  React.useEffect(() => {
    activeKeyRef.current = activeKey;
    const st = store[activeKey];
    if (!st || (!st.loaded && !st.loading)) {
      loadSession(activeKey);
    } else if (st.unread) {
      patchStore(activeKey, (s) => ({ ...s, unread: 0 }));
    }
  }, [activeKey]);

  const focusKey = approvalFocus.state?.source?.session;
  const loadFocusPage = React.useCallback(
    (before: number) => api.activityHistory(taskId, focusKey ?? "main", before, PAGE),
    [taskId, focusKey],
  );
  const mergeFocusPage = React.useCallback(
    (page: { items: Activity[]; hasMore: boolean }) => {
      if (!focusKey) return;
      patchStore(focusKey, (s) => {
        const items = mergeBySeq(page.items, s.items);
        return { ...s, items, hasMore: page.hasMore, earliestSeq: items[0]?.seq ?? s.earliestSeq };
      });
    },
    [focusKey, patchStore],
  );
  const focusHistory = useApprovalHistory(
    approvalFocus.state?.source,
    !!focusKey && !!store[focusKey]?.loaded,
    focusKey ? (store[focusKey]?.items ?? []) : [],
    loadFocusPage,
    mergeFocusPage,
  );
  React.useEffect(() => {
    if (approvalFocus.state) atBottomRef.current = false;
  }, [approvalFocus.state]);

  // Main agent is the human↔orchestrator CONSOLE: only the conversation (user msgs +
  // the main agent's own replies/steps). Planner session shows planner steps; a
  // worker session shows only its intent's activity, led by the intent objective.
  const activity = React.useMemo(() => {
    const items = activeState?.items ?? [];
    // The main-agent console renders purely from server data: the human turn is
    // persisted+broadcast by the backend BEFORE it returns, so it arrives over the
    // same SSE stream (worker="mainagent") as every agent step — no client-side
    // optimistic echo, hence no fabricated seq that could collide with real DB ids.
    if (isMain) return items;
    if (isPlanner || isSystem) return items;
    // Worker session: the intent leads the transcript as a right-aligned "user"-style
    // message (the task handed to this worker), followed by its execution steps.
    const intentTitle = sessionMeta.get(active.id)?.title ?? active.title;
    const intentMsg: Activity = {
      seq: -1, // sorts/leads before any real step (real seq ≥ 0)
      worker: items[0]?.worker ?? active.id, // reuse the lane so no worker chips appear
      ts: active.last_activity || "",
      kind: "intent", // LLM-generated objective — rendered as a distinct (non-human) bubble
      summary: intentTitle,
      source_task_id: active.source_task_id,
      inherited: active.inherited,
    };
    return [intentMsg, ...items];
  }, [
    isMain,
    isPlanner,
    isSystem,
    activeState,
    active.id,
    active.title,
    active.last_activity,
    active.source_task_id,
    active.inherited,
    sessionMeta,
  ]);

  // seq of this session's most-recent TodoWrite call — for the Todo popover.
  const latestTodoSeq = React.useMemo(() => {
    for (let i = activity.length - 1; i >= 0; i--) {
      const a = activity[i];
      if (a.kind === "tool_use" && a.tool === "TodoWrite") return a.seq;
    }
    return null;
  }, [activity]);

  // Persisted result totals come from the backend's full activity history. Only
  // the latest unfinished usage frame is added client-side, so partial history
  // pages cannot undercount completed runs or double-count the active one.
  const tokenForSession = React.useCallback(
    (key: string): TokenTotal => {
      const saved = sessionTokens[key];
      const total: TokenTotal = {
        input_tokens: saved?.input_tokens ?? 0,
        output_tokens: saved?.output_tokens ?? 0,
        cache_read_tokens: saved?.cache_read_tokens ?? 0,
        cache_write_tokens: saved?.cache_write_tokens ?? 0,
      };
      const items = store[key]?.items ?? [];
      for (let index = items.length - 1; index >= 0; index--) {
        const item = items[index];
        if (item.kind === "result") break;
        if (item.kind !== "usage") continue;
        total.input_tokens += item.input_tokens ?? 0;
        total.output_tokens += item.output_tokens ?? 0;
        total.cache_read_tokens += item.cache_read_tokens ?? 0;
        total.cache_write_tokens += item.cache_write_tokens ?? 0;
        break;
      }
      return total;
    },
    [sessionTokens, store],
  );

  const activeTokens = tokenForSession(activeKey);
  const tokenTotal = {
    i: activeTokens.input_tokens,
    o: activeTokens.output_tokens,
    cr: activeTokens.cache_read_tokens,
    any:
      activeTokens.input_tokens +
        activeTokens.output_tokens +
        activeTokens.cache_read_tokens +
        activeTokens.cache_write_tokens >
      0,
  };

  // Run duration = span from this session's first step to its last (for a live
  // session, "now" so it ticks up — the 1.5s setTick above re-renders it).
  const runDuration = React.useMemo(() => {
    let min = Infinity,
      max = 0;
    for (const a of activity) {
      const t = Date.parse(a.ts);
      if (!Number.isFinite(t)) continue;
      if (t < min) min = t;
      if (t > max) max = t;
    }
    if (!Number.isFinite(min) || max === 0) return null;
    const end = active.live ? Date.now() : max;
    return Math.max(0, end - min);
  }, [activity, active.live]);

  // ---- transcript auto-scroll (open → bottom; stick to bottom unless scrolled up) ----
  const contentRef = React.useRef<HTMLDivElement | null>(null);
  const viewport = React.useCallback(
    () => (contentRef.current?.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null) ?? null,
    [],
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally rebinds the scroll listener.
  React.useEffect(() => {
    const vp = viewport();
    if (!vp) return;
    const onScroll = () => {
      if (approvalFocus.state && !focusHistory.ready) return;
      atBottomRef.current = vp.scrollTop + vp.clientHeight >= vp.scrollHeight - 60;
      if (vp.scrollTop <= 80) loadEarlier(activeKeyRef.current, viewport); // near top → older page
    };
    vp.addEventListener("scroll", onScroll, { passive: true });
    return () => vp.removeEventListener("scroll", onScroll);
  }, [viewport, activeId, loadEarlier, approvalFocus.state, focusHistory.ready]);
  // open/switch a session → jump to the latest (bottom)
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally scrolls a newly selected session.
  React.useLayoutEffect(() => {
    const vp = viewport();
    if (vp && !approvalFocus.state) {
      vp.scrollTop = vp.scrollHeight;
      atBottomRef.current = true;
    }
  }, [activeId, viewport, approvalFocus.state]);
  // new activity → stick to bottom only if the user is already pinned there
  // biome-ignore lint/correctness/useExhaustiveDependencies: activity growth intentionally drives live-edge scrolling.
  React.useLayoutEffect(() => {
    if (approvalFocus.state || !atBottomRef.current) return;
    const vp = viewport();
    if (vp) vp.scrollTop = vp.scrollHeight;
  }, [activity, viewport, approvalFocus.state]);
  // Lazy detail loads (AnswerBlock / ToolBlock / Markdown) grow the content AFTER the
  // activity array settles, WITHOUT changing its reference — so the layout effects
  // above never re-fire and a freshly opened session would leave its last message
  // scrolled partly off-screen (the final answer expands from a one-line summary to
  // full markdown below the fold). A ResizeObserver re-pins to the bottom on any
  // height change while the user is still at the bottom, so opening the main agent
  // lands on the last message fully shown. contentRef's div is always mounted, so the
  // observer catches the transcript mounting + each detail expanding.
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally rebinds the observer to the new session's content.
  React.useEffect(() => {
    const el = contentRef.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      if (approvalFocus.state || !atBottomRef.current) return;
      const vp = viewport();
      if (vp) vp.scrollTop = vp.scrollHeight;
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [activeId, viewport, approvalFocus.state]);

  function stop() {
    if (stopping) return;
    setStopping(true);
    void api.stopChat(taskId).finally(() => setStopping(false));
  }

  async function send(explicit?: "send" | "queue" | "steer") {
    const original = input;
    let text = input.trim();
    const atts = attachments;
    if (side.handleCommand(text, () => setInput(""))) return;
    const command = parseChatCommand(text);
    if (command?.kind === "context" || command?.kind === "usage") {
      contextInspector.current?.open();
      setInput("");
      return;
    }
    if (command?.kind === "compact") {
      if (await contextInspector.current?.compact(command.options)) setInput("");
      return;
    }
    if (command?.kind === "invalid") {
      toast.error(swt("interface.chatCommandInvalid"));
      return;
    }
    let mode = explicit ?? (queueMode ? "queue" : "send");
    if (command) {
      if (command.kind === "queue" || command.kind === "steer") {
        mode = command.kind;
        text = command.text;
      } else if (command.kind === "retry") {
        if (!controls.state?.capabilities.retry) {
          toast.error(swt("interface.chatControlUnavailable"));
          return;
        }
        try {
          const result = await controls.retry(newChatID());
          await historyChanged(result);
          setInput("");
        } catch (error) {
          toast.error((error as Error).message);
        }
        return;
      } else if (command.kind === "branch") {
        if (!controls.state?.capabilities.branch) {
          toast.error(swt("interface.chatControlUnavailable"));
          return;
        }
        try {
          const result = await controls.branch({
            kind: "branch",
            client_request_id: newChatID(),
            turn_id: controls.state.latest_turn_id,
            title: command.title,
            expected_revision: controls.state.revision,
          });
          await historyChanged(result);
          setInput("");
        } catch (error) {
          toast.error((error as Error).message);
        }
        return;
      } else {
        toast.error(swt("interface.chatControlUnavailable"));
        return;
      }
    }
    if ((!text && !atts.length) || sending || !attachmentState.canSubmit) return;
    if (mode === "steer" && attachmentState.items.length) {
      toast.error("Steering supports text only; remove attachments or Queue instead");
      return;
    }
    if (mode === "steer" && !controls.state?.active) {
      void controls.reload();
      toast.error("Active run finished before steer was delivered — click Send or Queue to deliver your message.");
      return;
    }
    setSending(true);
    chatStatusRequestRef.current++;
    try {
      await controls.submit(
        mode,
        { text, attachments: atts },
        mode === "steer" ? controls.state?.active?.id : undefined,
      );
      attachmentState.clear();
      setInput("");
      chatStatusRequestRef.current++;
      if (mode === "send") setMainChatRunning(true);
    } catch (error) {
      setInput(original);
      if (mode === "steer" && error instanceof HTTPError && error.status === 409) {
        toast.error(
          `Active run finished before steer was delivered — click Send or Queue to deliver your message. (${error.message})`,
        );
      } else {
        toast.error((error as Error).message);
      }
    } finally {
      setSending(false);
    }
  }

  function sendWorkerChat() {
    const intentId = active.intent_id;
    const message = workerMessage.trim();
    if (side.handleCommand(message, () => setWorkerMessage(""))) return;
    if (
      !intentId ||
      active.inherited ||
      (active.status !== "running" && active.status !== "paused") ||
      workerMessageSending ||
      !message
    )
      return;
    if (workerMessageCharCount(message) > MAX_WORKER_MESSAGE_CHARS) {
      toast.error(swt("interface.m0716", { p0: MAX_WORKER_MESSAGE_CHARS }));
      return;
    }
    const requestId = workerMessageRequestId || newWorkerMessageRequestID();
    if (!workerMessageRequestId) {
      setWorkerRequestIds((prev) => ({ ...prev, [active.id]: requestId }));
    }
    setWorkerMessageSending(true);
    const clearDraftAndRequest = () => {
      setWorkerMessage("");
      setWorkerRequestIds((prev) => {
        if (!(active.id in prev)) return prev;
        const next = { ...prev };
        delete next[active.id];
        return next;
      });
    };
    const handleWorkerError = (error: unknown) => {
      if (error instanceof HTTPError && error.status === 409) {
        void refreshIntentsNow();
        toast.error(error.message);
      } else {
        toast.error(swt("interface.m0714", { p0: (error as Error).message || swt("interface.m0715") }));
      }
    };
    if (active.status === "running") {
      api
        .steerWorker(taskId, intentId, message, requestId)
        .then(() => {
          clearDraftAndRequest();
          toast.success(`Steering sent to Worker #${intentId}`);
          void refreshIntentsNow();
        })
        .catch(handleWorkerError)
        .finally(() => setWorkerMessageSending(false));
      return;
    }
    api
      .sendWorkerMessage(taskId, intentId, message, requestId)
      .then((result) => {
        // The server records the user turn and streams the run over SSE, so there is
        // no optimistic insert: the message and the continuation arrive live.
        patchIntentState(intentId, result.state);
        clearDraftAndRequest();
        toast.success(swt("interface.m0717", { p0: intentId }));
        void refreshIntentsNow();
      })
      .catch(handleWorkerError)
      .finally(() => setWorkerMessageSending(false));
  }

  const mainLoaded = !!store[currentMainKey]?.loaded;
  // Send shortcuts follow localStorage settings; Enter sends by default.
  const sendMode = useChatSendMode();
  // What the transcript pane should show for the active session.
  const showLoader = !activeState || (activeState.loading && !activeState.loaded);
  const resolutionForSession = (session: Session): TaskLLMResolution | undefined => {
    if (!llmResolutions || session.inherited || session.role === "system") return undefined;
    if (session.role === "mainagent") return llmResolutions.mainagent;
    if (session.role === "planner") return llmResolutions.planner;
    return llmResolutions.worker;
  };
  const activeResolution = resolutionForSession(active);
  const activeAssets =
    active.role === "worker" && active.intent_id ? intentAssetsByID.get(active.intent_id) : undefined;

  return (
    <TooltipProvider delayDuration={300}>
      {/* Reserve header height (title/objectives/tabs about 7.5rem) plus padding: 10rem on mobile and 13rem on desktop, including desktop scroll allowance. Using 13rem on mobile wastes transcript height. */}
      <div
        className={cn(
          "grid h-[calc(100svh-10rem)] min-h-0 grid-cols-1 gap-4",
          listOpen ? "grid-rows-[minmax(0,40svh)_minmax(0,1fr)]" : "grid-rows-[auto_minmax(0,1fr)]",
          "lg:h-[calc(100svh-13rem)] lg:grid-cols-[18rem_1fr] lg:grid-rows-[minmax(0,1fr)]",
        )}
      >
        {/* Left: session list */}
        <div className="terminal-panel flex min-h-0 flex-col overflow-hidden rounded-lg">
          <div className="border-b border-border/80 bg-muted/25 px-3 py-2.5 dark:bg-slate-950/40">
            <div className="flex items-center justify-between gap-2">
              <button
                type="button"
                onClick={() => setListOpen((open) => !open)}
                aria-expanded={listOpen}
                aria-controls="session-list-panel"
                className="flex min-w-0 flex-1 items-center gap-1.5 text-left font-mono text-[11px] font-semibold uppercase tracking-wider text-muted-foreground lg:pointer-events-none"
              >
                <ChevronDownIcon
                  className={cn("size-3.5 shrink-0 transition-transform lg:hidden", !listOpen && "-rotate-90")}
                />
                <span className="shrink-0">{swt("interface.m0718")}</span>
                {!listOpen && (
                  <>
                    <span
                      className="min-w-0 truncate font-sans font-medium normal-case tracking-normal text-foreground lg:hidden"
                      title={activeDisplayTitle}
                    >
                      · {activeDisplayTitle}
                    </span>
                    {hiddenUnread > 0 && (
                      <span className="inline-flex min-w-4 shrink-0 items-center justify-center rounded-full border border-cyan-500/35 bg-cyan-500/15 px-1 font-mono text-[10px] font-medium tabular-nums text-cyan-800 lg:hidden dark:text-cyan-300">
                        {hiddenUnread > 99 ? "99+" : hiddenUnread}
                      </span>
                    )}
                  </>
                )}
              </button>
              {!MOCK && (sseLive || sseOfflineVisible) && (
                <span
                  className={cn(
                    "inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wide",
                    sseLive
                      ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400"
                      : "border-amber-500/35 bg-amber-500/10 text-amber-700 dark:text-amber-400",
                  )}
                  title={sseLive ? swt("interface.m0719") : swt("interface.m0720")}
                >
                  {sseLive ? (
                    <>
                      <span className="size-1.5 animate-pulse rounded-full bg-emerald-500" />
                      {swt("interface.m0068")}
                    </>
                  ) : (
                    <>
                      <WifiOffIcon className="size-3" />
                      {swt("interface.m0721")}
                    </>
                  )}
                </span>
              )}
            </div>
            {taskTokens && (
              <Tooltip>
                <TooltipTrigger asChild>
                  <div className="mt-2 flex min-w-0 flex-wrap items-center gap-1 font-mono text-[11px] text-muted-foreground">
                    <span>{swt("interface.m0722")}</span>
                    <span>·</span>
                    <TokenMetrics
                      input={taskTokens.input_tokens}
                      cache={taskTokens.cache_read_tokens}
                      output={taskTokens.output_tokens}
                    />
                  </div>
                </TooltipTrigger>
                <TooltipContent>
                  {swt("interface.m0135")} {taskTokens.input_tokens.toLocaleString(getIntlLocale())}{" "}
                  {swt("interface.m0723")} {taskTokens.output_tokens.toLocaleString(getIntlLocale())}{" "}
                  {swt("interface.m0724")} {taskTokens.cache_read_tokens.toLocaleString(getIntlLocale())}{" "}
                  {swt("interface.m0725")} {taskTokens.cache_write_tokens.toLocaleString(getIntlLocale())}
                </TooltipContent>
              </Tooltip>
            )}
          </div>
          <ScrollArea
            id="session-list-panel"
            type="auto"
            className={cn(
              "min-h-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!",
              !listOpen && "max-lg:hidden",
            )}
          >
            <div className="flex w-full flex-col gap-3 p-2">
              {(["mainagent", "planner", "system", "worker"] as const).map((role) => {
                const items = grouped[role];
                if (!items.length) return null;
                const Meta = roleMeta[role];
                return (
                  <div key={role} className="flex flex-col gap-0.5">
                    <div className="flex items-center gap-1.5 px-2 py-1 font-mono text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">
                      <Meta.icon className="size-3.5 text-cyan-600 dark:text-cyan-400" />
                      {Meta.label}
                      {role === "mainagent" && (
                        <button
                          type="button"
                          onClick={() => setConfirmNewMain(true)}
                          disabled={creatingMain}
                          title={swt("interface.m0726")}
                          aria-label={swt("interface.m0727")}
                          className="ml-auto flex items-center gap-1 rounded border border-transparent px-1.5 py-0.5 font-sans text-[11px] font-medium normal-case tracking-normal text-muted-foreground transition-colors hover:border-cyan-500/35 hover:bg-cyan-500/10 hover:text-foreground disabled:opacity-50"
                        >
                          {creatingMain ? (
                            <Loader2Icon className="size-3.5 animate-spin" />
                          ) : (
                            <PlusIcon className="size-3.5" />
                          )}
                          {swt("interface.m0728")}
                        </button>
                      )}
                    </div>
                    {items.map((s) => {
                      const meta = s.role === "worker" ? sessionMeta.get(s.id) : undefined;
                      return (
                        <SessionItem
                          key={s.id}
                          s={s}
                          active={s.id === activeId}
                          displayTitle={meta?.title ?? s.title}
                          hasPending={hasPendingForSession(s)}
                          unread={store[keyForSession(s)]?.unread}
                          onClick={() => {
                            approvalFocus.close();
                            setActiveId(s.id);
                            setListOpen(false); // Collapse after mobile selection to restore transcript height.
                          }}
                          controlling={controllingIntent === s.intent_id}
                          deleted={meta?.deleted}
                          onCancel={() => {
                            setCancelIntent(s);
                          }}
                        />
                      );
                    })}
                    {role === "worker" && intentsHasMore && (
                      <button
                        type="button"
                        onClick={loadOlderIntents}
                        disabled={loadingOlderIntents}
                        className="mt-0.5 flex items-center justify-center gap-1 rounded-md px-2 py-1 text-xs text-muted-foreground hover:bg-accent/50"
                      >
                        {loadingOlderIntents ? (
                          <Loader2Icon className="size-3.5 animate-spin" />
                        ) : (
                          <RotateCwIcon className="size-3.5" />
                        )}
                        {swt("interface.m0729")}
                      </button>
                    )}
                  </div>
                );
              })}
              {mainLoaded && !workerSessions.length && (
                <div className="px-2 py-1 text-xs text-muted-foreground">{swt("interface.m0730")}</div>
              )}
            </div>
          </ScrollArea>
        </div>

        {/* Right: transcript */}
        <SideQuestionWorkspace
          side={side}
          label={active.role === "worker" ? `Worker #${active.intent_id} · ${activeDisplayTitle}` : activeDisplayTitle}
        >
          <div
            className={cn(
              "terminal-panel flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-lg transition-shadow",
              (active.live || mainBusy) && "chat-streaming-ring",
            )}
          >
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1.5 border-b border-border/80 bg-muted/25 px-3 py-2 sm:px-4 sm:py-2.5 dark:bg-slate-950/40">
              {(() => {
                const isWorker = active.role === "worker";
                const meta = isWorker ? sessionMeta.get(active.id) : undefined;
                // Worker: the intent moved into the transcript as a message, so the
                // header shows a stable generic label (intent JSON stays on hover).
                const title = isWorker ? swt("interface.m0731") : active.title;
                const titleEl = (
                  <span className="inline-flex min-w-0 items-center gap-1.5 truncate text-sm font-semibold">
                    {isWorker && active.intent_id && (
                      <span className="shrink-0 rounded border border-border/80 bg-muted/80 px-1.5 py-0.5 font-mono text-[11px] font-medium tabular-nums text-foreground/85 dark:border-slate-700/80 dark:bg-slate-800/80 dark:text-cyan-300">
                        #{active.intent_id}
                      </span>
                    )}
                    <span className="truncate">{title}</span>
                  </span>
                );
                return meta?.json ? (
                  <Tooltip>
                    <TooltipTrigger asChild>{titleEl}</TooltipTrigger>
                    <TooltipContent side="bottom" align="start" className="max-h-80 max-w-sm overflow-auto p-0">
                      <pre className="p-2 font-mono text-[10px] leading-relaxed">
                        {JSON.stringify(meta.json, null, 2)}
                      </pre>
                    </TooltipContent>
                  </Tooltip>
                ) : (
                  titleEl
                );
              })()}
              {active.role === "worker" && <WorkerStatusPill status={active.status} />}
              <SideQuestionButton side={side} />
              {activeResolution &&
                (() => {
                  const resDisplay = formatActiveLLMDisplay({
                    model: activeResolution.effective_model || activeResolution.model,
                    profileName: activeResolution.effective_profile_name || activeResolution.name,
                    overrideSource: activeResolution.override_source,
                    providerRouting: activeResolution.effective_provider_routing ?? activeResolution.provider_routing,
                  });
                  return (
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <Badge
                          variant="outline"
                          className={cn(
                            "max-w-44 shrink-0 border-border/80 font-mono text-[10px] font-normal",
                            resDisplay.hasOverride &&
                              "border-cyan-500/45 bg-cyan-500/10 text-cyan-800 dark:text-cyan-300",
                          )}
                          aria-label={
                            activeResolution.available
                              ? swt("interface.m0732", { p0: resolutionLabel(activeResolution) })
                              : swt("interface.m0733")
                          }
                        >
                          <span className="truncate">
                            {activeResolution.available
                              ? resDisplay.primaryLabel || resolutionLabel(activeResolution)
                              : swt("interface.m0733")}
                          </span>
                        </Badge>
                      </TooltipTrigger>
                      <TooltipContent side="bottom" className="max-w-xs [overflow-wrap:anywhere]">
                        {activeResolution.available
                          ? resDisplay.tooltip || resolutionLabel(activeResolution)
                          : activeResolution.reason || swt("interface.m0734")}
                      </TooltipContent>
                    </Tooltip>
                  );
                })()}
              {activeAssets && activeAssets.length > 0 && <WorkerAssetBadge assets={activeAssets} />}
              {active.inherited && active.source_task_id && (
                <Badge variant="outline" className="font-mono text-[10px]">
                  {swt("interface.m0356")}
                  {active.source_task_id} {swt("interface.m0735")}
                </Badge>
              )}
              {active.live && active.role !== "worker" && (
                <span className="inline-flex items-center gap-1 rounded border border-cyan-500/35 bg-cyan-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wide text-cyan-800 dark:text-cyan-300">
                  <span className="size-1 animate-pulse rounded-full bg-cyan-500" />
                  {swt("interface.m0068")}
                </span>
              )}
              {activeState?.hasMore && (
                <span className="font-mono text-[10px] text-muted-foreground" title={swt("interface.m0736")}>
                  {swt("interface.m0737")}
                </span>
              )}
              <div className="ml-auto flex min-w-0 max-w-full items-center justify-end gap-x-3 gap-y-1 font-mono text-[11px] text-muted-foreground max-sm:w-full max-sm:flex-wrap">
                {tokenTotal.any && (
                  <Tooltip>
                    {/* Compact mobile input/cache/output labels prevent wrapping that would reduce transcript space. */}
                    <TooltipTrigger asChild>
                      <span className="inline-flex min-w-0 items-center">
                        <TokenMetrics
                          input={tokenTotal.i}
                          cache={tokenTotal.cr}
                          output={tokenTotal.o}
                          labels="short"
                          className="sm:hidden"
                        />
                        <TokenMetrics
                          input={tokenTotal.i}
                          cache={tokenTotal.cr}
                          output={tokenTotal.o}
                          labels="long"
                          className="max-sm:hidden"
                        />
                      </span>
                    </TooltipTrigger>
                    <TooltipContent>
                      {swt("interface.m0135")} {activeTokens.input_tokens.toLocaleString(getIntlLocale())}{" "}
                      {swt("interface.m0723")} {activeTokens.output_tokens.toLocaleString(getIntlLocale())}{" "}
                      {swt("interface.m0724")} {activeTokens.cache_read_tokens.toLocaleString(getIntlLocale())}{" "}
                      {swt("interface.m0725")} {activeTokens.cache_write_tokens.toLocaleString(getIntlLocale())}
                    </TooltipContent>
                  </Tooltip>
                )}
                {runDuration != null && (
                  <span className="inline-flex items-center gap-1 tabular-nums" title={swt("interface.m0738")}>
                    <ClockIcon className="size-3 text-cyan-600 dark:text-cyan-400" />
                    {fmtDuration(runDuration)}
                  </span>
                )}
                {isMain && <span>{swt("interface.m0739")}</span>}
              </div>
            </div>
            {(() => {
              const dm = active.role === "worker" ? sessionMeta.get(active.id) : undefined;
              if (!dm?.deleted) return null;
              return (
                <div className="flex items-start gap-2 border-b border-destructive/30 bg-destructive/5 px-4 py-2.5 text-xs">
                  <Trash2Icon className="mt-0.5 size-3.5 shrink-0 text-destructive" />
                  <div className="min-w-0">
                    <span className="font-medium text-destructive">{swt("interface.m0740")}</span>
                    <span className="text-muted-foreground">{swt("interface.m0741")}</span>
                    {dm.deleteReason && (
                      <p className="mt-1 break-words text-foreground">
                        <span className="text-muted-foreground">{swt("interface.m0742")}</span>
                        {dm.deleteReason}
                      </p>
                    )}
                  </div>
                </div>
              );
            })()}
            <ApprovalExecutionFocus
              focus={{
                ...approvalFocus,
                close: () => {
                  setActiveId(activeId);
                  approvalFocus.close();
                },
              }}
              history={focusHistory}
            />
            {/* Force Radix's internal viewport wrapper (display:table, sizes to content)
            to block so wide/unbreakable steps (long commands, code, URLs) can't blow
            out the width and defeat the truncation below — the transcript wraps to
            the panel instead of overflowing horizontally. */}
            {isMain && <ChatParentLink controls={controls} onNavigate={navigateHistory} />}
            <ScrollArea type="auto" className="min-h-0 min-w-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!">
              <div className="min-w-0 max-w-full p-4" ref={contentRef}>
                {isSystem && activeState?.hasMore && !activeState.loadingMore && (
                  <div className="flex justify-center pb-3">
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="h-7 px-3 text-xs"
                      onClick={() => loadEarlier("system", viewport)}
                    >
                      <RotateCwIcon className="size-3.5" />
                      Load older
                    </Button>
                  </div>
                )}
                {activeState?.loadingMore && (
                  <div className="flex items-center justify-center gap-2 pb-2 text-xs text-muted-foreground">
                    <Loader2Icon className="size-3.5 animate-spin" />
                    {swt("interface.m0743")}
                  </div>
                )}
                {showLoader ? (
                  <div className="flex items-center gap-2 pl-9 text-xs text-muted-foreground">
                    <Loader2Icon className="size-3.5 animate-spin" />
                    {swt("interface.m0744")}
                  </div>
                ) : activeState?.error ? (
                  <div className="flex items-center gap-2 pl-9 text-xs text-red-500">
                    <CircleXIcon className="size-3.5" />
                    {swt("interface.m0745")}
                    {activeState.error}
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-6 px-2 text-xs"
                      onClick={() => loadSession(activeKey)}
                    >
                      {swt("interface.m0682")}
                    </Button>
                  </div>
                ) : activity.length ? (
                  <Transcript
                    renderActions={
                      isMain
                        ? (activity) => (
                            <ChatMessageActions activity={activity} controls={controls} onChanged={historyChanged} />
                          )
                        : undefined
                    }
                    activity={activity}
                    live={active.live}
                    taskId={taskId}
                    chat={isMain}
                    focusedSeq={focusHistory.ready ? approvalFocus.state?.source?.seq : undefined}
                  />
                ) : (
                  <div className="pl-9 text-xs text-muted-foreground">
                    {isMain ? swt("interface.m0746") : swt("interface.m0747")}
                  </div>
                )}
              </div>
            </ScrollArea>
            {isMain ? (
              <div className="border-t border-border/80 bg-muted/20 p-3 dark:bg-slate-950/40">
                <ChatContextInspector key={active.id} ref={contextInspector} controls={controls} />
                <ChatQueue controls={controls} />
                <ChatAttachmentChips attachments={attachmentState} />
                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="hidden"
                  onChange={(e) => {
                    pickFiles(e.target.files);
                    e.target.value = "";
                  }}
                />
                <InputGroup className="chat-composer-glow min-h-9 border-border/90 bg-background/90 focus-within:border-cyan-500/70 has-disabled:opacity-100">
                  <MentionTextarea
                    inputGroup
                    rows={1}
                    aria-label={swt("interface.m0748")}
                    data-chat-draft={draftKey}
                    onPaste={attachmentState.onPaste}
                    placeholder={mainBusy ? swt("interface.m0749") : swt("interface.m0750")}
                    value={input}
                    disabled={sending}
                    onValueChange={setInput}
                    onKeyDown={(e) => {
                      if (e.key === "Escape") {
                        e.currentTarget.blur();
                        return;
                      }
                      if (!shouldSubmitOnKey(e, sendMode)) return;
                      e.preventDefault();
                      void send();
                    }}
                    className="max-h-36 min-h-9 overflow-y-auto"
                  />
                  <InputGroupAddon align="block-end">
                    <InputGroupButton
                      size="icon-xs"
                      variant="ghost"
                      className="hover:bg-cyan-500/10 hover:text-cyan-600 dark:hover:text-cyan-400"
                      onClick={() => fileInputRef.current?.click()}
                      disabled={uploading || sending}
                      title={swt("interface.m0070")}
                      aria-label={swt("interface.m0070")}
                    >
                      {uploading ? <Loader2Icon className="animate-spin" /> : <PaperclipIcon />}
                    </InputGroupButton>
                    {mainBusy && isBtwCommand(input) && !controls.state?.capabilities.queue && (
                      <InputGroupButton size="icon-xs" onClick={() => void send()} aria-label={swt("interface.m0071")}>
                        <ArrowUpIcon />
                      </InputGroupButton>
                    )}
                    {mainBusy && controls.state?.capabilities.steer && (
                      <span
                        title={
                          attachmentState.items.length > 0
                            ? "Steering supports text only; remove attachments or Queue instead"
                            : swt("interface.chatSteerHint")
                        }
                        className="inline-flex"
                      >
                        <InputGroupButton
                          size="xs"
                          variant="outline"
                          className="border-cyan-500/45 bg-cyan-500/10 font-medium text-cyan-800 hover:bg-cyan-500/20 dark:border-cyan-400/40 dark:bg-cyan-500/15 dark:text-cyan-300 dark:hover:bg-cyan-500/25"
                          onClick={() => void send("steer")}
                          disabled={sending || attachmentState.items.length > 0 || !input.trim()}
                          title={
                            attachmentState.items.length > 0
                              ? "Steering supports text only; remove attachments or Queue instead"
                              : swt("interface.chatSteerHint")
                          }
                        >
                          {swt("interface.chatSteer")}
                        </InputGroupButton>
                      </span>
                    )}
                    <InputGroupButton
                      className="ml-auto"
                      size="xs"
                      variant="default"
                      onClick={() => void send()}
                      disabled={(!input.trim() && !attachments.length) || sending || !attachmentState.canSubmit}
                      aria-label={swt(queueMode ? "interface.chatQueue" : "interface.m0073")}
                    >
                      {queueMode ? swt("interface.chatQueue") : <ArrowUpIcon />}
                    </InputGroupButton>
                    {mainBusy && (
                      <InputGroupButton
                        size="icon-xs"
                        variant="destructive"
                        onClick={stop}
                        disabled={stopping}
                        aria-label={swt("interface.chatStop")}
                      >
                        <SquareIcon />
                      </InputGroupButton>
                    )}
                  </InputGroupAddon>
                </InputGroup>
                {mainBusy && controls.state?.capabilities.steer && attachmentState.items.length > 0 && (
                  <p className="mt-1.5 text-[11px] text-amber-700 dark:text-amber-400">
                    Steering supports text only; remove attachments or Queue instead
                  </p>
                )}
              </div>
            ) : active.role === "worker" &&
              !active.inherited &&
              (active.status === "running" || active.status === "paused") ? (
              <div className="border-t border-border/80 bg-muted/20 p-3 dark:bg-slate-950/40">
                <div
                  className={cn(
                    "mb-2 flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-xs",
                    active.status === "running"
                      ? "border-cyan-500/35 bg-cyan-500/10 text-cyan-900 dark:text-cyan-200"
                      : "border-amber-500/35 bg-amber-500/10 text-amber-900 dark:text-amber-200",
                  )}
                >
                  <span
                    className={cn(
                      "size-1.5 shrink-0 rounded-full",
                      active.status === "running" ? "animate-pulse bg-cyan-500" : "bg-amber-500",
                    )}
                  />
                  <span>
                    {active.status === "running"
                      ? "Worker running — send steers before its next tool call, or pause to redirect"
                      : "Worker paused — send a message to continue with guidance, or click Resume"}
                  </span>
                </div>
                <InputGroup className="chat-composer-glow min-h-9 border-border/90 bg-background/90 focus-within:border-cyan-500/70 has-disabled:opacity-100">
                  <MentionTextarea
                    inputGroup
                    rows={1}
                    data-chat-draft={workerDraftKey}
                    aria-label={swt("interface.m0752", { p0: active.intent_id })}
                    placeholder={
                      active.status === "running"
                        ? `Steer Worker #${active.intent_id} before its next tool call; use @ to reference records…`
                        : swt("interface.m0753", { p0: active.intent_id })
                    }
                    value={workerMessage}
                    onValueChange={(value) => {
                      setWorkerMessage(value);
                      setWorkerRequestIds((prev) => {
                        if (!(active.id in prev)) return prev;
                        const next = { ...prev };
                        delete next[active.id];
                        return next;
                      });
                    }}
                    onKeyDown={(event) => {
                      if (event.key === "Escape") {
                        event.currentTarget.blur();
                        return;
                      }
                      if (!shouldSubmitOnKey(event, sendMode)) return;
                      event.preventDefault();
                      sendWorkerChat();
                    }}
                    disabled={workerMessageSending}
                    aria-invalid={workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS}
                    className="max-h-36 min-h-9 overflow-y-auto"
                  />
                  <InputGroupAddon align="block-end">
                    <span
                      className={cn(
                        "px-1 font-mono text-[10px] tabular-nums text-muted-foreground",
                        workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS && "text-destructive",
                      )}
                    >
                      {workerMessageCharCount(workerMessage)}/{MAX_WORKER_MESSAGE_CHARS}
                    </span>
                    {active.status === "running" && isBtwCommand(workerMessage) && (
                      <InputGroupButton size="icon-xs" onClick={sendWorkerChat} aria-label={swt("interface.m0071")}>
                        <ArrowUpIcon />
                      </InputGroupButton>
                    )}
                    {active.status === "running" ? (
                      <>
                        <InputGroupButton
                          className="ml-auto border-cyan-500/45 bg-cyan-500/10 font-medium text-cyan-800 hover:bg-cyan-500/20 dark:border-cyan-400/40 dark:bg-cyan-500/15 dark:text-cyan-300 dark:hover:bg-cyan-500/25"
                          size="xs"
                          variant="outline"
                          onClick={sendWorkerChat}
                          disabled={
                            workerMessageSending ||
                            !workerMessage.trim() ||
                            workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS
                          }
                          title="Send steering instruction before next tool call"
                          aria-label="Steer"
                        >
                          {workerMessageSending ? <Spinner /> : null}
                          {swt("interface.chatSteer")}
                        </InputGroupButton>
                        <InputGroupButton
                          size="icon-xs"
                          variant="destructive"
                          onClick={() => void controlWorker(active, "pause")}
                          disabled={controllingIntent === active.intent_id}
                          title={swt("interface.m0754")}
                          aria-label={swt("interface.m0754")}
                        >
                          {controllingIntent === active.intent_id ? (
                            <Loader2Icon className="animate-spin" />
                          ) : (
                            <SquareIcon />
                          )}
                        </InputGroupButton>
                      </>
                    ) : (
                      <>
                        <InputGroupButton
                          className="ml-auto border-amber-500/40 bg-amber-500/10 font-medium text-amber-800 hover:bg-amber-500/20 dark:text-amber-300"
                          size="xs"
                          variant="outline"
                          onClick={() => void controlWorker(active, "resume")}
                          disabled={controllingIntent === active.intent_id || workerMessageSending}
                          title={swt("interface.m0755")}
                          aria-label={swt("interface.m0756")}
                        >
                          {controllingIntent === active.intent_id ? <Loader2Icon className="animate-spin" /> : "Resume"}
                        </InputGroupButton>
                        <InputGroupButton
                          size="xs"
                          variant="default"
                          onClick={sendWorkerChat}
                          disabled={
                            workerMessageSending ||
                            !workerMessage.trim() ||
                            workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS
                          }
                          title="Send guidance and continue worker"
                          aria-label="Send & Continue"
                        >
                          {workerMessageSending ? <Spinner /> : <ArrowUpIcon />}
                          Send &amp; Continue
                        </InputGroupButton>
                      </>
                    )}
                  </InputGroupAddon>
                </InputGroup>
              </div>
            ) : active.role === "worker" &&
              !active.inherited &&
              (active.status === "blocked" || active.status === "exhausted" || active.status === "stopped") ? (
              <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border/80 bg-muted/25 px-4 py-2.5 text-xs dark:bg-slate-950/40">
                <div className="flex items-center gap-2 text-muted-foreground">
                  {statusIcon(active.status)}
                  <span>Worker {active.status} — click Rerun Worker to reopen and retry this intent</span>
                </div>
                <div className="flex items-center gap-2">
                  <TodoPopover
                    seq={latestTodoSeq}
                    fetchDetail={(seq) => api.activityDetail(seq, taskId).then((r) => r.detail ?? "")}
                  />
                  <Button
                    size="sm"
                    variant="outline"
                    className="border-cyan-500/45 bg-cyan-500/10 font-medium text-cyan-800 hover:bg-cyan-500/20 dark:border-cyan-400/40 dark:bg-cyan-500/15 dark:text-cyan-300 dark:hover:bg-cyan-500/25"
                    onClick={() => void rerunWorker(active)}
                    disabled={controllingIntent === active.intent_id}
                  >
                    {controllingIntent === active.intent_id ? (
                      <Loader2Icon className="size-3.5 animate-spin" />
                    ) : (
                      <RotateCwIcon className="size-3.5" />
                    )}
                    Rerun Worker
                  </Button>
                </div>
              </div>
            ) : (
              <div className="flex items-center border-t border-border/80 bg-muted/15 px-4 py-2 dark:bg-slate-950/30">
                <TodoPopover
                  seq={latestTodoSeq}
                  fetchDetail={(seq) => api.activityDetail(seq, taskId).then((r) => r.detail ?? "")}
                />
              </div>
            )}
          </div>
        </SideQuestionWorkspace>
        <AlertDialog
          open={cancelIntent !== null}
          onOpenChange={(open) => {
            if (!open) {
              setCancelIntent(null);
              setCancelReason("");
              setDeleteMode("soft");
            }
          }}
        >
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>
                {swt("interface.m0758")}
                {cancelIntent?.intent_id}?
              </AlertDialogTitle>
              <AlertDialogDescription className="break-words whitespace-normal">
                {deleteMode === "hard" ? (
                  <>
                    <strong>{swt("interface.m0759")}</strong>
                    {gap}
                    {swt("interface.m0760")}
                    {gap}
                    <strong>{swt("interface.m0761")}</strong>
                    {gap}
                    {swt("interface.m0762")}
                    {gap}
                    <strong>{swt("interface.m0763")}</strong>
                    {gap}
                    {swt("interface.m0764")}
                  </>
                ) : (
                  <>
                    <strong>{swt("interface.m0765")}</strong>
                    {gap}
                    {swt(cancelWithdrawsOutput ? "interface.m0766" : "interface.m2886")}
                    {gap}
                    <strong>{swt("interface.m0767")}</strong>
                    {swt(cancelWithdrawsOutput ? "interface.m0768" : "interface.m2887")}
                  </>
                )}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <div className="grid gap-3 py-1">
              <div className="grid grid-cols-2 gap-2">
                <button
                  type="button"
                  onClick={() => setDeleteMode("soft")}
                  className={cn(
                    "rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    deleteMode === "soft" ? "border-primary bg-primary/5" : "hover:bg-accent",
                  )}
                >
                  <div className="font-medium">{swt("interface.m0765")}</div>
                  <div className="text-xs text-muted-foreground">
                    {swt(cancelWithdrawsOutput ? "interface.m0769" : "interface.m2888")}
                  </div>
                </button>
                <button
                  type="button"
                  onClick={() => setDeleteMode("hard")}
                  className={cn(
                    "rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    deleteMode === "hard" ? "border-destructive bg-destructive/5" : "hover:bg-accent",
                  )}
                >
                  <div className="font-medium">{swt("interface.m0759")}</div>
                  <div className="text-xs text-muted-foreground">{swt("interface.m0770")}</div>
                </button>
              </div>
              <div className="grid gap-2">
                <label htmlFor="cancel-reason" className="text-sm font-medium">
                  {swt("interface.m0771")}
                </label>
                <Textarea
                  id="cancel-reason"
                  value={cancelReason}
                  onChange={(e) => setCancelReason(e.target.value)}
                  placeholder={swt("interface.m0772")}
                  rows={3}
                  autoFocus
                />
              </div>
            </div>
            <AlertDialogFooter>
              <AlertDialogCancel>{swt("interface.m0773")}</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive"
                disabled={!cancelIntent || controllingIntent !== null || !cancelReason.trim()}
                onClick={() => cancelIntent && void controlWorker(cancelIntent, "cancel", cancelReason, deleteMode)}
              >
                {controllingIntent ? <Loader2Icon className="animate-spin" /> : <Trash2Icon />}
                {deleteMode === "hard" ? swt("interface.m0774") : swt("interface.m0134")}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>

        <AlertDialog open={confirmNewMain} onOpenChange={(open) => !open && setConfirmNewMain(false)}>
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>{swt("interface.m0775")}</AlertDialogTitle>
              <AlertDialogDescription className="break-words whitespace-normal">
                {swt("interface.m0776")}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={creatingMain}>{swt("interface.m0063")}</AlertDialogCancel>
              <AlertDialogAction disabled={creatingMain} onClick={() => void createMainSession()}>
                {creatingMain ? swt("interface.m0777") : swt("interface.m0778")}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </TooltipProvider>
  );
}
