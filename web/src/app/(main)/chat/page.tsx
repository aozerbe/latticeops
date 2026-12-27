"use client";
import * as React from "react";

import Link from "next/link";

import {
  ArrowUpIcon,
  Bot,
  ChevronDownIcon,
  ChevronRightIcon,
  FolderIcon,
  ListChecksIcon,
  Loader2Icon,
  MoreHorizontalIcon,
  PaperclipIcon,
  PencilIcon,
  PinIcon,
  PinOffIcon,
  PlusIcon,
  Square,
  Trash2Icon,
  XIcon,
  ZapIcon,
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
import { Checkbox } from "@/components/ui/checkbox";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { useChatAttachments, useChatDraft } from "@/hooks/use-chat-attachments";
import { submitChatAdmission, useChatControls } from "@/hooks/use-chat-controls";
import { useSideQuestions } from "@/hooks/use-side-questions";
import { useI18n } from "@/i18n";
import { getIntlLocale } from "@/i18n/runtime";
import { mergeActivities } from "@/lib/activity-merge";
import { api, HTTPError } from "@/lib/api";
import { newChatID } from "@/lib/chat-attachment-state";
import { parseChatCommand } from "@/lib/chat-commands";
import { shouldSubmitOnKey, useChatSendMode } from "@/lib/chat-send-mode";
import { getLocalStorageValue, setLocalStorageValue } from "@/lib/local-storage.client";
import { formatActiveLLMDisplay, resolveChatEffectiveDisplay } from "@/lib/openrouter";
import { isBtwCommand } from "@/lib/side-questions";
import type {
  Activity,
  Agent,
  ChatAttachment,
  ChatContextView,
  ChatHistoryResult,
  ChatSessionRef,
  Conversation,
  EffectiveLLM,
  LLMProfile,
} from "@/lib/types";
import { cn } from "@/lib/utils";
import { buildTaskDetailWorkspaceLink, buildWorkspaceHubLink } from "@/lib/workspace-helpers";

// fmtBytes renders a human file size for attachment chips (mirrors transcript.tsx).
function _fmtBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KB`;
  return `${n} B`;
}

// fmtTokens renders a compact token count (1234 → 1.2k, 2_000_000 → 2M).
function fmtTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n >= 10_000_000 ? 0 : 1)}M`;
  if (n >= 1000) return `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}k`;
  return String(n);
}

// fmtDuration renders an elapsed milliseconds span compactly (90s → 1m30s).
function _fmtDuration(ms: number): string {
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m${String(s % 60).padStart(2, "0")}s`;
  const h = Math.floor(m / 60);
  return `${h}h${String(m % 60).padStart(2, "0")}m`;
}

// HISTORY_PAGE is how many steps one history page loads: the latest page on open,
// then one more page each time the user scrolls to the top. Kept modest so a long
// thread stays snappy (only ~a page of rows is in the DOM until you scroll up).
const HISTORY_PAGE = 200;
const CONVERSATION_LIST_PAGE = 100;

// Which agent groups the user has collapsed in the left rail. Persisted so the
// rail looks the same after a reload; unknown keys are harmless (a deleted agent
// simply never renders a group again).
const COLLAPSED_AGENTS_KEY = "latticeops.chat.collapsed-agents";

function conversationIsPinned(conversation: Conversation): boolean {
  return conversation.pinned ?? Boolean(conversation.pinned_at);
}

// AgentGroup is one collapsible section of the left rail: all unpinned
// conversations of a single agent, newest activity first.
interface AgentGroup {
  key: string;
  name: string;
  conversations: Conversation[];
  runningCount: number;
}

// groupByAgent buckets conversations by agent, preserving the incoming order
// both inside a group and across groups. The server already sorts by updated_at
// DESC, so first-appearance order == most-recently-active group first.
function groupByAgent(conversations: Conversation[], agentByKey: Map<string, Agent>): AgentGroup[] {
  const groups = new Map<string, AgentGroup>();
  for (const conversation of conversations) {
    let group = groups.get(conversation.agent_key);
    if (!group) {
      group = {
        key: conversation.agent_key,
        name: agentByKey.get(conversation.agent_key)?.name || conversation.agent_key,
        conversations: [],
        runningCount: 0,
      };
      groups.set(conversation.agent_key, group);
    }
    group.conversations.push(conversation);
    if (conversation.running) group.runningCount++;
  }
  return [...groups.values()];
}

// LiveBadge is the small pulsing Live chip reused from the task's main-agent
// console — shown while a turn is streaming.
function LiveBadge() {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  return (
    <span className="inline-flex items-center gap-1.5 rounded border border-cyan-500/35 bg-cyan-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wide text-cyan-800 dark:text-cyan-300">
      <span className="size-1.5 animate-pulse rounded-full bg-cyan-500" />
      {swt("interface.m0068")}
    </span>
  );
}

// Composer is the shared bottom input (textarea grows to a cap, Enter sends,
// Shift+Enter newlines) — the same affordance across DraftChat and ChatView.
function Composer({
  value,
  onChange,
  onSend,
  disabled,
  placeholder,
  leftSlot,
  running,
  onStop,
  stopDisabled,
  attachmentState,
  draftKey,
  allowBtw,
  queueMode,
  onSteer,
}: {
  value: string;
  onChange: (v: string) => void;
  onSend: () => void;
  disabled: boolean;
  placeholder: string;
  leftSlot?: React.ReactNode;
  running?: boolean;
  onStop?: () => void;
  stopDisabled?: boolean;
  attachmentState: ReturnType<typeof useChatAttachments>;
  draftKey: string;
  allowBtw?: boolean;
  queueMode?: boolean;
  onSteer?: () => void;
}) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const fileInputRef = React.useRef<HTMLInputElement>(null);
  const atts = attachmentState.uploaded;
  const uploading = attachmentState.uploading;
  const onPickFiles = attachmentState.addFiles;
  // The send shortcut follows localStorage settings; Enter sends by default.
  const sendMode = useChatSendMode();
  function onKeyDown(e: React.KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === "Escape") {
      e.currentTarget.blur();
      return;
    }
    if (!shouldSubmitOnKey(e, sendMode)) return;
    e.preventDefault();
    onSend();
  }
  const steerHasAttachments = attachmentState.items.length > 0;
  const steerTitle = steerHasAttachments
    ? "Steering supports text only; remove attachments or Queue instead"
    : swt("interface.chatSteerHint");
  return (
    <div
      className={cn(
        "chat-composer-glow border-t border-border/80 bg-muted/20 p-3 transition-shadow dark:bg-slate-950/40",
        running && "chat-streaming-ring",
      )}
    >
      <ChatAttachmentChips attachments={attachmentState} />
      <div className="flex flex-wrap items-center gap-2">
        {leftSlot ? <div className="w-full sm:w-auto">{leftSlot}</div> : null}
        {onPickFiles && (
          <>
            <input
              ref={fileInputRef}
              type="file"
              multiple
              className="hidden"
              onChange={(e) => {
                // FileList is live-bound to the input. Snapshot it before clearing value,
                // or asynchronous onPickFiles handlers that create a session first will receive an empty list.
                const picked = Array.from(e.target.files ?? []);
                e.target.value = ""; // allow re-picking the same file
                if (picked.length > 0) onPickFiles(picked);
              }}
            />
            <Button
              size="icon"
              variant="ghost"
              className="hover:bg-cyan-500/10 hover:text-cyan-600 dark:hover:text-cyan-400"
              onClick={() => fileInputRef.current?.click()}
              disabled={disabled || uploading}
              title={swt("interface.m0070")}
            >
              {uploading ? <Loader2Icon className="size-4 animate-spin" /> : <PaperclipIcon className="size-4" />}
            </Button>
          </>
        )}
        <MentionTextarea
          className="max-h-40 min-h-10 min-w-0 flex-1 resize-none border-border/90 bg-background/90 focus-visible:border-cyan-500 focus-visible:ring-cyan-500/20"
          rows={1}
          data-chat-draft={draftKey}
          onPaste={attachmentState.onPaste}
          placeholder={placeholder}
          value={value}
          disabled={disabled}
          onValueChange={onChange}
          onKeyDown={onKeyDown}
        />
        {running && allowBtw && isBtwCommand(value) && !queueMode && (
          <Button size="icon" onClick={onSend} aria-label={swt("interface.m0071")} title={swt("interface.m0071")}>
            <ArrowUpIcon />
          </Button>
        )}
        {running && onSteer && (
          <span title={steerTitle} className="inline-flex">
            <Button
              variant="outline"
              className="border-cyan-500/45 bg-cyan-500/10 font-medium text-cyan-800 hover:bg-cyan-500/20 dark:border-cyan-400/40 dark:bg-cyan-500/15 dark:text-cyan-300 dark:hover:bg-cyan-500/25"
              onClick={onSteer}
              disabled={disabled || steerHasAttachments || !value.trim()}
              title={steerTitle}
            >
              {swt("interface.chatSteer")}
            </Button>
          </span>
        )}
        {(!running || queueMode) && (
          <Button
            onClick={onSend}
            disabled={disabled || !attachmentState.canSubmit || (!value.trim() && atts.length === 0)}
            title={swt(queueMode ? "interface.chatQueue" : "interface.m0073")}
            aria-label={swt(queueMode ? "interface.chatQueue" : "interface.m0073")}
          >
            {queueMode ? swt("interface.chatQueue") : <ArrowUpIcon />}
          </Button>
        )}
        {running && (
          <Button
            size="icon"
            variant="destructive"
            onClick={onStop}
            disabled={stopDisabled}
            aria-label={swt("interface.chatStop")}
            title={swt("interface.chatStop")}
          >
            <Square className="size-3.5 fill-current" />
          </Button>
        )}
      </div>
      {running && onSteer && steerHasAttachments && (
        <p className="mt-1.5 text-[11px] text-amber-600 dark:text-amber-400">
          Steering supports text only; remove attachments or Queue instead
        </p>
      )}
    </div>
  );
}

// LLMProfileRow shows the active effective LLM config below the composer and lets the user
// switch the conversation's profile override via a Popover. `selected` is the profile id or null for default/inherited.
function LLMProfileRow({
  profiles,
  agent,
  contextEffectiveLLM,
  selected,
  onChange,
  disabled,
  rightSlot,
}: {
  profiles: LLMProfile[];
  agent?: Agent;
  contextEffectiveLLM?: EffectiveLLM | null;
  selected: number | null;
  onChange: (id: number | null) => void;
  disabled?: boolean;
  rightSlot?: React.ReactNode;
}) {
  "use no memo";
  const { t: swt } = useI18n();

  const [open, setOpen] = React.useState(false);
  const activeDefault = profiles.find((p) => p.is_default);
  const resolved = resolveChatEffectiveDisplay({
    profiles,
    agent,
    convProfileId: selected,
    contextEffectiveLLM,
  });
  const formatted = formatActiveLLMDisplay({
    model: resolved.model,
    profileName: resolved.profileName,
    overrideSource: resolved.overrideSource,
    providerRouting: contextEffectiveLLM?.effective_provider_routing,
  });
  const routingSummary = formatted.routingSummary || resolved.routingSummary;
  const label = formatted.customProfileName
    ? `${formatted.primaryLabel} (${formatted.customProfileName})`
    : formatted.primaryLabel || swt("interface.m0077");
  const tooltip = [
    formatted.customProfileName,
    formatted.primaryLabel,
    formatted.hasOverride && resolved.overrideSource !== "none" ? resolved.overrideSource : "",
    routingSummary,
  ]
    .filter(Boolean)
    .join(" · ");

  return (
    <div className="flex min-w-0 shrink-0 items-center gap-1.5 border-t border-border/50 bg-muted/15 px-3 py-1.5 dark:bg-slate-950/30">
      <ZapIcon className="size-3 shrink-0 text-cyan-600 dark:text-cyan-400" />
      <span className="truncate font-mono text-[11px] text-muted-foreground" title={tooltip || label}>
        {label}
      </span>
      {resolved.differsFromGlobal && resolved.badgeLabel && (
        <Badge
          variant="outline"
          className="h-4 shrink-0 border-cyan-500/40 bg-cyan-500/10 px-1 font-mono text-[9px] text-cyan-700 dark:text-cyan-300"
          title={tooltip || label}
        >
          {resolved.badgeLabel}
        </Badge>
      )}
      {routingSummary && (
        <span
          className="hidden max-w-44 truncate rounded border border-border/60 px-1 font-mono text-[9px] text-muted-foreground lg:inline"
          title={routingSummary}
        >
          {routingSummary}
        </span>
      )}
      <Popover open={open} onOpenChange={disabled ? undefined : setOpen}>
        <PopoverTrigger asChild>
          <button
            type="button"
            disabled={disabled}
            className="flex shrink-0 items-center gap-0.5 font-mono text-xs text-cyan-700 hover:underline disabled:pointer-events-none disabled:opacity-40 dark:text-cyan-400"
          >
            {swt("interface.m0075")}
            <ChevronDownIcon className="size-3" />
          </button>
        </PopoverTrigger>
        <PopoverContent align="start" className="w-72 p-1">
          <p className="px-2 py-1 font-medium text-[11px] text-muted-foreground">{swt("interface.m0076")}</p>
          {/* default / agent-inherited option */}
          <button
            type="button"
            onClick={() => {
              onChange(null);
              setOpen(false);
            }}
            className={cn(
              "flex w-full flex-col rounded px-2 py-1.5 text-left hover:bg-accent",
              selected == null && "bg-accent",
            )}
          >
            <span className="text-sm">
              {swt("interface.m0077")}{" "}
              {agent?.llm_profile_id != null && agent.effective_llm?.effective_profile_name
                ? `(${agent.effective_llm.effective_profile_name})`
                : activeDefault
                  ? `(${activeDefault.name})`
                  : ""}
            </span>
            {(agent?.effective_llm?.effective_model || activeDefault) && (
              <span className="text-[11px] text-muted-foreground">
                {agent?.effective_llm?.effective_model || `${activeDefault?.format} · ${activeDefault?.model}`}
              </span>
            )}
          </button>
          {profiles.map((p) => (
            <button
              key={p.id}
              type="button"
              onClick={() => {
                onChange(Number(p.id));
                setOpen(false);
              }}
              className={cn(
                "flex w-full flex-col rounded px-2 py-1.5 text-left hover:bg-accent",
                selected === Number(p.id) && "bg-accent",
              )}
            >
              <span className="text-sm">{p.name}</span>
              <span className="text-[11px] text-muted-foreground">
                {p.format} · {p.model}
              </span>
            </button>
          ))}
        </PopoverContent>
      </Popover>
      {rightSlot}
    </div>
  );
}

// DraftChat is the default right-pane view: a fresh chat (agent picker in the
// header, centered empty state, composer) with NO conversation created yet. The
// conversation is created lazily on the first send (ChatGPT-style), then the
// parent switches to the real ChatView.
function DraftChat({
  agents,
  profiles,
  initialWorkspace,
  initialContextTaskId,
  onClearWorkspace,
  onClearContextTask,
  onStarted,
}: {
  agents: Agent[];
  profiles: LLMProfile[];
  initialWorkspace?: string;
  initialContextTaskId?: number | null;
  onClearWorkspace?: () => void;
  onClearContextTask?: () => void;
  onStarted: (c: Conversation, pending?: { input?: string; attachments?: ChatAttachment[] }) => void;
}) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const [agentKey, setAgentKey] = useChatDraft("chat:draft:agent");
  const [profileDraft, setProfileDraft] = useChatDraft("chat:draft:profile");
  const llmProfileId = profileDraft ? Number(profileDraft) : null;
  const setLlmProfileId = (id: number | null) => setProfileDraft(id == null ? "" : String(id));
  const draftKey = "chat:draft";
  const contextInspector = React.useRef<ChatContextHandle>(null);
  const [input, setInput] = useChatDraft(draftKey);
  const [sending, setSending] = React.useState(false);
  const attachmentState = useChatAttachments({
    draftKey,
    ensureOwner: async () => {
      const conversation = await api.createConversation(agentKey, "", llmProfileId, {
        workspace_path: initialWorkspace ?? undefined,
        context_task_id: initialContextTaskId ?? undefined,
      });
      return { scope: "session", id: `conv-${conversation.id}` };
    },
  });
  const uploading = attachmentState.uploading;

  // default the agent to Auto once agents load.
  React.useEffect(() => {
    if (!agentKey && agents.some((a) => a.key === "auto")) setAgentKey("auto");
  }, [agentKey, agents, setAgentKey]);

  const agent = agents.find((a) => a.key === agentKey);
  const draftEffective = React.useMemo(
    () => resolveChatEffectiveDisplay({ profiles, agent, convProfileId: llmProfileId }),
    [profiles, agent, llmProfileId],
  );

  async function send() {
    let msg = input.trim();
    const command = parseChatCommand(msg);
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
    if (command && command.kind !== "queue") {
      toast.error(swt("interface.chatControlUnavailable"));
      return;
    }
    if (command?.kind === "queue") msg = command.text;
    if ((!msg && attachmentState.uploaded.length === 0) || !agentKey || sending || !attachmentState.canSubmit) return;
    setSending(true);
    try {
      const owner = await attachmentState.owner();
      const c = (await api.conversations()).find((item) => `conv-${item.id}` === owner.id);
      if (!c) throw new Error(swt("interface.chatOwnerMissing"));
      await submitChatAdmission(
        { conversation_id: String(c.id), task_id: "0", exploration_id: "0", main_seg: 0 },
        command?.kind === "queue" ? "queue" : "send",
        { text: msg, attachments: attachmentState.uploaded },
      );
      attachmentState.clear();
      setInput("");
      onStarted(c);
    } catch (e) {
      toast.error(swt("interface.m0078") + (e as Error).message);
      setSending(false);
    }
  }

  const agentPicker = (
    <Select
      value={agentKey}
      onValueChange={(key) => {
        attachmentState.clear();
        setAgentKey(key);
      }}
      disabled={attachmentState.items.length > 0}
    >
      <SelectTrigger className="w-full sm:w-40">
        <SelectValue placeholder={swt("interface.m0080")} />
      </SelectTrigger>
      <SelectContent>
        <SelectGroup>
          {agents.map((a) => (
            <SelectItem key={a.key} value={a.key}>
              <span className="flex items-center gap-2">
                <Bot className="size-3.5" />
                {a.name}
                {!a.builtin && (
                  <Badge variant="outline" className="px-1 py-0 text-[9px]">
                    {swt("interface.m0081")}
                  </Badge>
                )}
              </span>
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  );

  return (
    <>
      {/* empty / landing state fills the panel */}
      <div className="bg-dot-grid flex min-h-0 flex-1 flex-col items-center justify-center gap-3 px-4 text-center">
        <div className="flex items-center gap-1.5 rounded-md border border-cyan-500/30 bg-card/90 px-2.5 py-1 font-mono text-[11px] font-semibold tracking-wider text-cyan-700 shadow-xs backdrop-blur-sm dark:bg-slate-950/80 dark:text-cyan-400">
          <span className="text-cyan-500">&gt;_</span>
          <span>[LATTICEOPS]</span>
        </div>
        <div className="flex size-12 items-center justify-center rounded-xl border border-cyan-500/35 bg-cyan-500/10 shadow-xs">
          <Bot className="size-6 text-cyan-600 dark:text-cyan-400" />
        </div>
        <div className="font-mono text-sm font-semibold tracking-tight text-foreground">
          {swt("interface.m0082")}
          {agent?.name ?? "Agent"}
          {swt("interface.m0083")}
        </div>
        {agent?.description && (
          <p className="max-w-md rounded-md border border-border/60 bg-card/75 px-3 py-1.5 text-xs text-muted-foreground backdrop-blur-xs">
            {agent.description}
          </p>
        )}
        {draftEffective.model && (
          <div className="flex flex-wrap items-center justify-center gap-1.5 font-mono text-[11px]">
            <Badge
              variant="outline"
              className="border-cyan-500/35 bg-card/85 font-mono text-[11px] text-foreground backdrop-blur-xs"
            >
              <ZapIcon className="mr-1 size-3 text-cyan-500" />
              {draftEffective.model}
            </Badge>
            {draftEffective.differsFromGlobal && draftEffective.badgeLabel && (
              <Badge
                variant="outline"
                className="border-cyan-500/40 bg-cyan-500/10 font-mono text-[10px] text-cyan-700 dark:text-cyan-300"
              >
                {draftEffective.badgeLabel}
              </Badge>
            )}
          </div>
        )}
        {(Boolean(initialWorkspace) || Boolean(initialContextTaskId)) && (
          <div className="flex flex-wrap items-center justify-center gap-2 pt-1 font-mono text-[11px]">
            {initialWorkspace && (
              <div className="inline-flex max-w-64 items-center gap-1 rounded border border-cyan-500/35 bg-cyan-500/10 px-2 py-0.5 text-cyan-700 dark:text-cyan-300">
                <Link
                  href={buildWorkspaceHubLink(initialWorkspace)}
                  className="flex min-w-0 items-center gap-1 hover:underline"
                >
                  <FolderIcon className="size-3 shrink-0" />
                  <span className="truncate">{initialWorkspace}</span>
                </Link>
                {onClearWorkspace && (
                  <button
                    type="button"
                    onClick={onClearWorkspace}
                    className="ml-0.5 text-muted-foreground hover:text-foreground"
                    aria-label="Clear workspace context"
                  >
                    <XIcon className="size-3" />
                  </button>
                )}
              </div>
            )}
            {initialContextTaskId ? (
              <div className="inline-flex items-center gap-1 rounded border border-border/80 bg-card/80 px-2 py-0.5 text-muted-foreground">
                <Link
                  href={buildTaskDetailWorkspaceLink(initialContextTaskId)}
                  className="hover:text-foreground hover:underline"
                >
                  Task #{initialContextTaskId}
                </Link>
                {onClearContextTask && (
                  <button
                    type="button"
                    onClick={onClearContextTask}
                    className="ml-0.5 text-muted-foreground hover:text-foreground"
                    aria-label="Clear task context"
                  >
                    <XIcon className="size-3" />
                  </button>
                )}
              </div>
            ) : null}
          </div>
        )}
      </div>

      <ChatContextInspector ref={contextInspector} controls={null} />
      <Composer
        value={input}
        onChange={setInput}
        onSend={send}
        disabled={sending || uploading || !agentKey}
        placeholder={swt("interface.m0084")}
        leftSlot={agentPicker}
        attachmentState={attachmentState}
        draftKey={draftKey}
      />
      <LLMProfileRow
        profiles={profiles}
        agent={agent}
        selected={llmProfileId}
        onChange={(id) => {
          attachmentState.clear();
          setLlmProfileId(id);
        }}
        disabled={sending || uploading || attachmentState.items.length > 0}
      />
    </>
  );
}

// ChatView is the right pane for one conversation — mirrors the task detail's
// main-agent console: header with agent + live badge + token/duration meta, a
// scroll-stick transcript (chat mode), and the composer.
function ChatView({
  conv,
  agents,
  profiles,
  initial,
  onTitleMaybeChanged,
  onConvUpdated,
  onNavigate,
}: {
  conv: Conversation;
  agents: Agent[];
  profiles: LLMProfile[];
  // pending text + already-uploaded attachments handed off from a draft that
  // created this conversation via the paperclip (consumed once, on mount).
  initial?: { input?: string; attachments?: ChatAttachment[] };
  onTitleMaybeChanged: () => void;
  onConvUpdated: () => void;
  onNavigate: (ref: ChatSessionRef) => Promise<void>;
}) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const approvalFocus = useApprovalFocus({ conversationId: conv.id });
  const [_historyVersion, setHistoryVersion] = React.useState(0);
  const historyEpoch = React.useRef(0);
  const knownHistory = React.useRef<string | null>(null);
  const knownTerminal = React.useRef("");
  const [messages, setMessages] = React.useState<Activity[]>([]);
  const [running, setRunning] = React.useState(false);
  const draftKey = `chat:conv-${conv.id}`;
  const [input, setInput] = useChatDraft(draftKey, initial?.input ?? "");
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  // Uploaded attachments live in sessions/conv-<id>/uploads/ and accompany the next message.
  const contextInspector = React.useRef<ChatContextHandle>(null);
  const controls = useChatControls({
    conversation_id: String(conv.id),
    task_id: "0",
    exploration_id: "0",
    main_seg: 0,
  });
  const attachmentState = useChatAttachments({
    draftKey,
    ensureOwner: async () => ({ scope: "session", id: `conv-${conv.id}` }),
  });
  React.useEffect(() => {
    if (initial?.attachments?.length && !attachmentState.items.length)
      attachmentState.loadUploaded(initial.attachments);
  }, [initial?.attachments, attachmentState.items.length, attachmentState.loadUploaded]);
  const cursorRef = React.useRef(0); // newest loaded id — incremental-tail anchor
  const earliestRef = React.useRef(0); // earliest loaded id — reverse-pagination anchor
  const hasMoreRef = React.useRef(false); // older history remains above the loaded window
  const loadingMoreRef = React.useRef(false); // guard: one scroll-up load at a time
  const [historyLoaded, setHistoryLoaded] = React.useState(false);
  const [hasMore, setHasMore] = React.useState(false); // drives the "load earlier" hint
  const agent = agents.find((a) => a.key === conv.agent_key);
  const currentProfileId = conv.llm_profile_id ?? null;
  const side = useSideQuestions(`/api/conversations/${conv.id}`);
  const [convContext, setConvContext] = React.useState<ChatContextView | null>(null);

  const reloadConvContext = React.useCallback(() => {
    api
      .conversationContext(conv.id)
      .then(setConvContext)
      .catch(() => {
        /* best effort; header falls back to agent/profile metadata */
      });
  }, [conv.id]);

  const contextSyncKey = `${conv.id}:${conv.llm_profile_id ?? ""}:${conv.context_task_id ?? ""}:${controls.state?.history_revision ?? ""}`;
  React.useEffect(() => {
    if (!contextSyncKey) return;
    reloadConvContext();
  }, [contextSyncKey, reloadConvContext]);

  const effectiveDisplay = React.useMemo(
    () =>
      resolveChatEffectiveDisplay({
        profiles,
        agent,
        convProfileId: currentProfileId,
        contextEffectiveLLM: convContext?.effective_llm,
      }),
    [profiles, agent, currentProfileId, convContext?.effective_llm],
  );

  async function changeProfile(id: number | null) {
    try {
      await api.updateConversationProfile(conv.id, id);
      onConvUpdated();
      reloadConvContext();
      void controls.reload();
    } catch (e) {
      toast.error(swt("interface.m0085") + (e as Error).message);
    }
  }

  // conversation-scoped detail fetcher for the reused Transcript renderer.
  const fetchDetail = React.useCallback((seq: number) => api.conversationMsgDetail(conv.id, seq), [conv.id]);

  React.useEffect(() => {
    const revision = controls.state?.history_revision;
    if (revision === undefined) return;
    const terminal =
      controls.state?.latest_run_id && controls.state.latest_run_status !== "running"
        ? `${controls.state.latest_run_id}:${controls.state.latest_run_status}`
        : "";
    if (
      (knownHistory.current !== null && knownHistory.current !== revision) ||
      (terminal && terminal !== knownTerminal.current)
    ) {
      historyEpoch.current++;
      setHistoryVersion((value) => value + 1);
    }
    knownHistory.current = revision;
    knownTerminal.current = terminal;
  }, [controls.state?.history_revision, controls.state?.latest_run_id, controls.state?.latest_run_status]);

  async function historyChanged(result: ChatHistoryResult) {
    if (result.session.conversation_id !== String(conv.id)) {
      await onNavigate(result.session);
      return;
    }
    historyEpoch.current++;
    setHistoryVersion((value) => value + 1);
    setRunning(!!result.run_id);
    onTitleMaybeChanged();
    void controls.reload();
  }
  // seq of the most-recent TodoWrite tool call (for the Todo popover); null if none.
  const latestTodoSeq = React.useMemo(() => {
    for (let i = messages.length - 1; i >= 0; i--) {
      const a = messages[i];
      if (a.kind === "tool_use" && a.tool === "TodoWrite") return a.seq;
    }
    return null;
  }, [messages]);

  // reset + load whenever the selected conversation changes. Load only the LATEST
  // page on open — a long thread's final answer sits at the very end, so the newest
  // page shows it immediately (issue #3: opening/refresh used to load the oldest
  // page, so the completed result was missing until another message advanced the
  // cursor). Older history streams in on scroll-up (loadEarlier below).
  React.useEffect(() => {
    cursorRef.current = 0;
    earliestRef.current = 0;
    hasMoreRef.current = false;
    setHasMore(false);
    setMessages([]);
    setHistoryLoaded(false);
    setRunning(false);
    let live = true;
    api
      .conversationHistory(conv.id, 0, HISTORY_PAGE)
      .then((r) => {
        if (!live) return;
        setMessages((current) => mergeActivities(r.items, current));
        cursorRef.current = Math.max(cursorRef.current, r.cursor);
        earliestRef.current = r.items.length ? r.items[0].seq : 0;
        hasMoreRef.current = r.hasMore;
        setHasMore(r.hasMore);
        setRunning((current) => current || r.running);
        setHistoryLoaded(true);
      })
      .catch(() => {
        // A source link can retry history through its locator; ordinary chats
        // retain the existing usable empty state on a transient failure.
        if (live) setHistoryLoaded(true);
      });
    return () => {
      live = false;
    };
  }, [conv.id]);

  // A trigger or another tab may start a turn while this conversation is open.
  // A false list snapshot must not stop the tail before its final messages load.
  React.useEffect(() => {
    if (conv.running) setRunning(true);
  }, [conv.running]);

  // poll while a turn is running: pull new steps after the cursor.
  React.useEffect(() => {
    if (!running) return;
    let live = true;
    let timer: ReturnType<typeof setTimeout>;
    const tick = async () => {
      let keepPolling = true;
      try {
        const r = await api.conversationMessages(conv.id, cursorRef.current);
        if (!live) return;
        if (r.items.length) {
          setMessages((prev) => mergeActivities(prev, r.items));
        }
        cursorRef.current = Math.max(cursorRef.current, r.cursor);
        keepPolling = r.running;
        setRunning(r.running);
        if (!r.running) onTitleMaybeChanged(); // first-turn auto-title landed
      } catch {
        /* transient — keep polling */
      } finally {
        // Slow responses must not overlap another poll with the same cursor.
        if (live && keepPolling) timer = setTimeout(() => void tick(), 1000);
      }
    };
    void tick();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [running, conv.id, onTitleMaybeChanged]);

  const loadFocusPage = React.useCallback(
    (before: number) => api.conversationHistory(conv.id, before, HISTORY_PAGE),
    [conv.id],
  );
  const mergeFocusPage = React.useCallback((page: { items: Activity[]; hasMore: boolean }) => {
    setMessages((prev) => mergeActivities(page.items, prev));
    earliestRef.current = page.items[0]?.seq ?? earliestRef.current;
    hasMoreRef.current = page.hasMore;
    setHasMore(page.hasMore);
  }, []);
  const focusHistory = useApprovalHistory(
    approvalFocus.state?.source,
    historyLoaded,
    messages,
    loadFocusPage,
    mergeFocusPage,
  );

  // ---- transcript auto-scroll (open → bottom; stick to bottom unless scrolled up) ----
  const contentRef = React.useRef<HTMLDivElement | null>(null);
  const atBottomRef = React.useRef(true);
  const viewport = React.useCallback(
    () => (contentRef.current?.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null) ?? null,
    [],
  );
  // Scroll-up loads one older page and prepends it, preserving the visual position
  // so the view doesn't jump (record height/offset before, restore the delta after).
  const loadEarlier = React.useCallback(async () => {
    if (loadingMoreRef.current || !hasMoreRef.current) return;
    const vp = viewport();
    if (!vp) return;
    loadingMoreRef.current = true;
    const prevH = vp.scrollHeight;
    const prevTop = vp.scrollTop;
    try {
      const epoch = historyEpoch.current;
      const r = await api.conversationHistory(conv.id, earliestRef.current, HISTORY_PAGE);
      if (epoch !== historyEpoch.current) return;
      if (r.items.length) {
        setMessages((prev) => mergeActivities(r.items, prev));
        earliestRef.current = r.items[0].seq;
      }
      hasMoreRef.current = r.hasMore;
      setHasMore(r.hasMore);
      requestAnimationFrame(() => {
        const v = viewport();
        if (v) v.scrollTop = prevTop + (v.scrollHeight - prevH);
      });
    } catch {
      /* transient — a later scroll retries */
    } finally {
      loadingMoreRef.current = false;
    }
  }, [conv.id, viewport]);
  React.useEffect(() => {
    const vp = viewport();
    if (!vp) return;
    const onScroll = () => {
      if (approvalFocus.state && !focusHistory.ready) return;
      atBottomRef.current = vp.scrollTop + vp.clientHeight >= vp.scrollHeight - 60;
      if (vp.scrollTop <= 80) void loadEarlier(); // near top → pull an older page
    };
    vp.addEventListener("scroll", onScroll, { passive: true });
    return () => vp.removeEventListener("scroll", onScroll);
  }, [viewport, loadEarlier, approvalFocus.state, focusHistory.ready]);
  // open/switch a conversation → jump to the latest (bottom)
  // biome-ignore lint/correctness/useExhaustiveDependencies: changing conversations intentionally retriggers the scroll reset.
  React.useLayoutEffect(() => {
    const vp = viewport();
    if (vp) {
      vp.scrollTop = vp.scrollHeight;
      atBottomRef.current = true;
    }
  }, [conv.id, viewport]);
  // new activity → stick to bottom only if the user is already pinned there
  // biome-ignore lint/correctness/useExhaustiveDependencies: message and running changes intentionally retrigger bottom anchoring.
  React.useLayoutEffect(() => {
    if (approvalFocus.state || !atBottomRef.current) return;
    const vp = viewport();
    if (vp) vp.scrollTop = vp.scrollHeight;
  }, [messages, running, viewport, approvalFocus.state]);

  // Authoritative billing includes previous attempts, independently of occupancy.
  const billed = controls.state?.billed_usage;
  const tokenTotal = {
    i: billed?.input_tokens ?? 0,
    o: billed?.output_tokens ?? 0,
    cr: billed?.cache_read_tokens ?? 0,
    turns: billed?.turns ?? 0,
    any: !!billed && billed.input_tokens + billed.output_tokens + billed.cache_read_tokens > 0,
  };

  async function send(explicit?: "send" | "queue" | "steer") {
    const original = input;
    let msg = input.trim();
    const atts = attachmentState.uploaded;
    if (side.handleCommand(msg, () => setInput(""))) return;
    const command = parseChatCommand(msg);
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
    let mode =
      explicit ??
      (running ||
      controls.state?.active ||
      controls.state?.context_changing ||
      controls.state?.paused ||
      controls.state?.inputs.some((a) => a.status === "queued")
        ? "queue"
        : "send");
    if (command) {
      if (command.kind === "queue" || command.kind === "steer") {
        mode = command.kind;
        msg = command.text;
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
    if ((!msg && !atts.length) || sending || !attachmentState.canSubmit) return;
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
    try {
      await controls.submit(
        mode,
        { text: msg, attachments: atts },
        mode === "steer" ? controls.state?.active?.id : undefined,
      );
      attachmentState.clear();
      setInput("");
      if (mode === "send") setRunning(true);
    } catch (e) {
      setInput(original);
      if (mode === "steer" && e instanceof HTTPError && e.status === 409) {
        toast.error(
          `Active run finished before steer was delivered — click Send or Queue to deliver your message. (${e.message})`,
        );
      } else {
        toast.error(swt("interface.m0078") + (e as Error).message);
      }
    } finally {
      setSending(false);
    }
  }

  // stop aborts the in-flight run for this conversation. running flips to false on
  // the next 1s poll once the backend unwinds the agent; the trigger queue is not
  // affected — the agent's next queued fire still starts.
  async function stop() {
    if (stopping) return;
    setStopping(true);
    try {
      await api.stopConversation(conv.id);
    } catch (e) {
      toast.error(swt("interface.m0086") + (e as Error).message);
    } finally {
      setStopping(false);
    }
  }

  return (
    <SideQuestionWorkspace side={side} label={agent?.name ?? conv.agent_key} composerLayout="inline">
      {/* header: which agent + live + token meta */}
      <div
        className={cn(
          "flex min-w-0 flex-wrap items-center gap-2 border-b border-border/80 bg-muted/25 px-4 py-2.5 transition-colors dark:bg-slate-950/40",
          running && "border-b-cyan-500/35 bg-cyan-500/5 dark:bg-cyan-950/20",
        )}
      >
        <Bot className="size-4 shrink-0 text-cyan-600 dark:text-cyan-400" />
        <span className="min-w-0 max-w-48 truncate font-semibold text-sm">{agent?.name ?? conv.agent_key}</span>
        <span className="hidden shrink-0 rounded border border-border/70 bg-muted/60 px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground sm:inline">
          {conv.agent_key}
        </span>
        {agent && !agent.builtin && (
          <Badge variant="outline" className="shrink-0 px-1.5 py-0 font-mono text-[10px]">
            {swt("interface.m0081")}
          </Badge>
        )}
        {agent?.description && (
          <span className="min-w-0 truncate text-muted-foreground text-xs">{agent.description}</span>
        )}
        {conv.workspace_path && (
          <Link
            href={buildWorkspaceHubLink(conv.workspace_path)}
            className="inline-flex max-w-44 items-center gap-1 truncate rounded border border-cyan-500/35 bg-cyan-500/10 px-1.5 py-0.5 font-mono text-[10px] text-cyan-700 hover:underline dark:text-cyan-300"
            title={conv.workspace_path}
          >
            <FolderIcon className="size-3 shrink-0" />
            <span className="truncate">{conv.workspace_path}</span>
          </Link>
        )}
        {conv.context_task_id ? (
          <Link
            href={buildTaskDetailWorkspaceLink(conv.context_task_id)}
            className="inline-flex items-center rounded border border-border/70 bg-muted/60 px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground hover:text-foreground hover:underline"
          >
            Task #{conv.context_task_id}
          </Link>
        ) : null}
        {effectiveDisplay.model &&
          (() => {
            const headerDisplay = formatActiveLLMDisplay({
              model: effectiveDisplay.model,
              profileName: effectiveDisplay.profileName,
              overrideSource: effectiveDisplay.overrideSource,
              providerRouting: convContext?.effective_llm?.effective_provider_routing,
            });
            return (
              <Badge
                variant="outline"
                className={cn(
                  "hidden max-w-52 shrink-0 truncate font-mono text-[10px] sm:inline-flex",
                  effectiveDisplay.differsFromGlobal &&
                    "border-cyan-500/40 bg-cyan-500/10 text-cyan-700 dark:text-cyan-300",
                )}
                title={headerDisplay.tooltip || effectiveDisplay.model}
              >
                <span className="truncate">{headerDisplay.primaryLabel}</span>
              </Badge>
            );
          })()}
        {running && <LiveBadge />}
        <SideQuestionButton side={side} />
        <div className="ml-auto flex min-w-0 max-w-full items-center justify-end gap-x-3 gap-y-1 font-mono text-[11px] text-muted-foreground max-sm:w-full max-sm:flex-wrap">
          {tokenTotal.turns > 0 && (
            <span title={swt("interface.m0087")} className="tabular-nums">
              {tokenTotal.turns} {swt("interface.m0088")}
            </span>
          )}
          {tokenTotal.any && (
            <span title={swt("english.e052")} className="min-w-0 truncate tabular-nums">
              {swt("english.e053")} {fmtTokens(tokenTotal.i)} {swt("english.e054")} {fmtTokens(tokenTotal.cr)}{" "}
              {swt("english.e055")} {fmtTokens(tokenTotal.o)}
            </span>
          )}
        </div>
      </div>

      <ApprovalExecutionFocus focus={approvalFocus} history={focusHistory} />

      {/* messages */}
      <ChatParentLink controls={controls} onNavigate={onNavigate} />
      <ScrollArea type="auto" className="[&_[data-slot=scroll-area-viewport]>div]:block! min-h-0 min-w-0 flex-1">
        <div className="min-w-0 max-w-full px-4 py-3" ref={contentRef}>
          {messages.length === 0 && !running ? (
            <div className="flex flex-col items-center justify-center gap-2 py-12 text-center">
              <span className="rounded border border-cyan-500/30 bg-cyan-500/10 px-2 py-0.5 font-mono text-[11px] font-semibold tracking-wider text-cyan-700 dark:text-cyan-400">
                &gt;_ [LATTICEOPS]
              </span>
              <p className="text-sm text-muted-foreground">
                {swt("interface.m0082")}
                {agent?.name ?? conv.agent_key}
                {swt("interface.m0083")}
              </p>
            </div>
          ) : (
            <>
              {hasMore && (
                <div className="pb-2 text-center text-[11px] text-muted-foreground/70">{swt("interface.m0089")}</div>
              )}
              <Transcript
                renderActions={(activity) => (
                  <ChatMessageActions activity={activity} controls={controls} onChanged={historyChanged} />
                )}
                activity={messages}
                live={running}
                chat
                fetchDetail={fetchDetail}
                focusedSeq={focusHistory.ready ? approvalFocus.state?.source?.seq : undefined}
              />
            </>
          )}
        </div>
      </ScrollArea>

      <ChatContextInspector ref={contextInspector} controls={controls} />
      <ChatQueue controls={controls} />
      <Composer
        value={input}
        onChange={setInput}
        onSend={() => void send()}
        disabled={sending}
        queueMode={
          !!(
            running ||
            controls.state?.active ||
            controls.state?.context_changing ||
            controls.state?.paused ||
            controls.state?.inputs.some((a) => a.status === "queued")
          )
        }
        onSteer={controls.state?.capabilities.steer ? () => void send("steer") : undefined}
        allowBtw
        placeholder={running ? swt("interface.m0090") : swt("interface.m0084")}
        running={running || !!controls.state?.active}
        onStop={stop}
        stopDisabled={stopping}
        attachmentState={attachmentState}
        draftKey={draftKey}
      />
      <LLMProfileRow
        profiles={profiles}
        agent={agent}
        contextEffectiveLLM={convContext?.effective_llm}
        selected={currentProfileId}
        onChange={changeProfile}
        disabled={running || sending}
        rightSlot={<TodoPopover seq={latestTodoSeq} fetchDetail={fetchDetail} />}
      />
    </SideQuestionWorkspace>
  );
}

// ConversationItem is one row in the left rail: title, agent subtitle, inline
// rename, pin marker, and a compact action menu. Rows nested under an agent
// group drop the agent subtitle (showAgent=false) — the header already says it.
const ConversationItem = React.memo(function ConversationItem({
  conv,
  agent,
  showAgent = true,
  active,
  renaming,
  renameText,
  onSelect,
  onStartRename,
  onRenameText,
  onCommitRename,
  onCancelRename,
  onTogglePinned,
  onDelete,
  selectionMode,
  selectedForDelete,
  onSelectedForDeleteChange,
}: {
  conv: Conversation;
  agent?: Agent;
  showAgent?: boolean;
  active: boolean;
  renaming: boolean;
  renameText: string;
  onSelect: (id: number) => void;
  onStartRename: (conversation: Conversation) => void;
  onRenameText: (v: string) => void;
  onCommitRename: (id: number, title: string) => void;
  onCancelRename: () => void;
  onTogglePinned: (conversation: Conversation) => void;
  onDelete: (id: number) => void;
  selectionMode: boolean;
  selectedForDelete: boolean;
  onSelectedForDeleteChange: (id: number, checked: boolean) => void;
}) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const [deleteOpen, setDeleteOpen] = React.useState(false);
  const renameInputRef = React.useRef<HTMLInputElement>(null);
  const cancelRenameRef = React.useRef(false);
  const pinned = conversationIsPinned(conv);

  React.useEffect(() => {
    if (!renaming) return;
    cancelRenameRef.current = false;
    renameInputRef.current?.focus();
    renameInputRef.current?.select();
  }, [renaming]);

  return (
    <div
      className={cn(
        "group flex min-w-0 items-center gap-1 rounded-md border pr-1 transition-colors",
        active
          ? "border-cyan-500/40 bg-cyan-500/10 text-foreground shadow-xs"
          : "border-transparent hover:border-border/70 hover:bg-muted/50",
      )}
    >
      {selectionMode && (
        <Checkbox
          checked={selectedForDelete}
          onCheckedChange={(checked) => onSelectedForDeleteChange(conv.id, checked === true)}
          aria-label={swt("interface.m0091", { p0: conv.title || swt("interface.m0092") })}
          className="ml-1 shrink-0"
        />
      )}
      {renaming ? (
        <input
          ref={renameInputRef}
          value={renameText}
          onChange={(e) => onRenameText(e.target.value)}
          onBlur={() => {
            if (!cancelRenameRef.current) onCommitRename(conv.id, renameText);
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") onCommitRename(conv.id, renameText);
            if (e.key === "Escape") {
              e.preventDefault();
              cancelRenameRef.current = true;
              onCancelRename();
            }
          }}
          className="min-w-0 flex-1 rounded-md border border-input bg-background px-2 py-1 text-sm"
        />
      ) : (
        <button
          type="button"
          onClick={() => onSelect(conv.id)}
          onDoubleClick={() => onStartRename(conv)}
          title={swt("interface.m0093")}
          className="min-w-0 flex-1 rounded-md px-2 py-1.5 text-left"
        >
          <div className="flex min-w-0 items-center gap-1.5">
            {pinned && (
              <PinIcon
                className="size-3 shrink-0 text-cyan-600 dark:text-cyan-400"
                aria-label={swt("interface.m0094")}
              />
            )}
            <div className="truncate font-medium text-sm">{conv.title || swt("interface.m0092")}</div>
            {conv.running ? (
              <Badge
                variant="secondary"
                className="shrink-0 gap-1 border border-cyan-500/35 bg-cyan-500/15 font-mono text-[10px] text-cyan-800 dark:text-cyan-300"
                title={swt("interface.m0095")}
              >
                <Spinner className="size-3 text-cyan-600 dark:text-cyan-400" aria-hidden="true" />
                {swt("interface.m0096")}
              </Badge>
            ) : null}
          </div>
          <div className="flex min-w-0 items-center gap-1 text-[11px] text-muted-foreground">
            {showAgent && (
              <>
                <Bot className="size-3 shrink-0 text-cyan-600/80 dark:text-cyan-400/80" />
                <span className="min-w-0 truncate">{agent?.name ?? conv.agent_key}</span>
                <span className="shrink-0">·</span>
              </>
            )}
            <span className="shrink-0 font-mono text-[10px]">
              {new Date(conv.created_at).toLocaleDateString(getIntlLocale(), {
                month: "numeric",
                day: "numeric",
                hour: "2-digit",
                minute: "2-digit",
              })}
            </span>
            <span className="shrink-0 font-mono text-[10px] opacity-75">#{conv.id}</span>
          </div>
        </button>
      )}
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon-sm"
            className="shrink-0 text-muted-foreground"
            aria-label={swt("interface.m0097", { p0: conv.title || swt("interface.m0092") })}
          >
            <MoreHorizontalIcon />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            <DropdownMenuItem onSelect={() => onStartRename(conv)}>
              <PencilIcon />
              {swt("interface.m0098")}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onTogglePinned(conv)}>
              {pinned ? <PinOffIcon /> : <PinIcon />}
              {pinned ? swt("interface.m0099") : swt("interface.m0100")}
            </DropdownMenuItem>
          </DropdownMenuGroup>
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuItem variant="destructive" onSelect={() => setDeleteOpen(true)}>
              <Trash2Icon />
              {swt("interface.m0101")}
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <AlertDialog open={deleteOpen} onOpenChange={setDeleteOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {swt("interface.m0102")}
              {conv.title || swt("interface.m0092")}”?
            </AlertDialogTitle>
            <AlertDialogDescription>{swt("interface.m0103")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{swt("interface.m0063")}</AlertDialogCancel>
            <AlertDialogAction onClick={() => onDelete(conv.id)}>{swt("interface.m0101")}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
});

// AgentGroupHeader is the sticky, clickable divider above one agent's rows:
// collapse chevron, agent name, a running marker, and the row count.
function AgentGroupHeader({
  group,
  collapsed,
  hasActive,
  onToggle,
}: {
  group: AgentGroup;
  collapsed: boolean;
  hasActive: boolean;
  onToggle: (key: string) => void;
}) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  return (
    <button
      type="button"
      onClick={() => onToggle(group.key)}
      aria-expanded={!collapsed}
      title={collapsed ? swt("interface.m0104", { p0: group.name }) : swt("interface.m0105", { p0: group.name })}
      className={cn(
        "sticky top-0 z-10 flex min-w-0 items-center gap-1.5 rounded-md bg-card/95 px-2 py-1 text-left font-mono text-[11px] font-semibold uppercase tracking-wider backdrop-blur-sm transition-colors hover:bg-muted/60",
        collapsed && hasActive ? "text-foreground" : "text-muted-foreground",
      )}
    >
      <ChevronRightIcon className={cn("size-3 shrink-0 transition-transform", !collapsed && "rotate-90")} />
      <Bot className="size-3 shrink-0 text-cyan-600 dark:text-cyan-400" />
      <span className="min-w-0 flex-1 truncate">{group.name}</span>
      {collapsed && hasActive && (
        <span className="size-1.5 shrink-0 rounded-full bg-cyan-500" title={swt("interface.m0106")} />
      )}
      {group.runningCount > 0 && (
        <Spinner className="size-3 shrink-0" aria-label={swt("interface.m0107", { p0: group.runningCount })} />
      )}
      <span className="shrink-0 tabular-nums opacity-60">{group.conversations.length}</span>
    </button>
  );
}

export default function ChatPage() {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [convs, setConvs] = React.useState<Conversation[]>([]);
  const [agentFilter, setAgentFilter] = React.useState<string | null>(null);
  const [selectedId, setSelectedId] = React.useState<number | null>(null);
  const [sourceRequested, setSourceRequested] = React.useState(false);
  const [convsLoaded, setConvsLoaded] = React.useState(false);
  const [draftWorkspace, setDraftWorkspace] = React.useState("");
  const [draftContextTaskId, setDraftContextTaskId] = React.useState<number | null>(null);
  const selectConversation = React.useCallback(
    (id: number | null) => {
      if (id !== selectedId || id === null) {
        const url = new URL(window.location.href);
        url.searchParams.delete("approval");
        if (id === null) {
          setDraftWorkspace("");
          setDraftContextTaskId(null);
          url.searchParams.delete("workspace");
          url.searchParams.delete("context_task_id");
          url.searchParams.delete("task");
        }
        setSourceRequested(false);
        window.history.replaceState(null, "", url);
      }
      setSelectedId(id);
    },
    [selectedId],
  );

  const [renamingId, setRenamingId] = React.useState<number | null>(null);
  const [renameText, setRenameText] = React.useState("");
  const [selectedConversationIds, setSelectedConversationIds] = React.useState<Set<number>>(() => new Set());
  // selectionMode gates the multi-select UI: off by default (clean list, no
  // checkboxes); the header Select multiple button enables it, and Done disables it and
  // clears the selection.
  const [selectionMode, setSelectionMode] = React.useState(false);
  const [bulkDeleteOpen, setBulkDeleteOpen] = React.useState(false);
  const [bulkDeleting, setBulkDeleting] = React.useState(false);
  const [visibleConversationCount, setVisibleConversationCount] = React.useState(CONVERSATION_LIST_PAGE);
  // Collapsed agent groups. Hydrated from localStorage after mount (not a lazy
  // useState init) so the server and client render the same first pass.
  const [collapsedAgents, setCollapsedAgents] = React.useState<Set<string>>(() => new Set());
  // Pending text + uploaded attachments handed off from a draft that created a
  // conversation via the paperclip, keyed by the new conversation id (consumed once
  // by ChatView on mount; ids never repeat, so leftover entries are harmless).
  const [pendingByConv, setPendingByConv] = React.useState<
    Record<number, { input?: string; attachments?: ChatAttachment[] }>
  >({});

  const conversationListSeq = React.useRef(0);
  const reloadConvs = React.useCallback(async () => {
    const seq = ++conversationListSeq.current;
    try {
      const items = await api.conversations();
      if (seq === conversationListSeq.current) {
        setConvs(items);
        setConvsLoaded(true);
      }
    } catch {
      // Preserve the selected transcript and list on a transient poll failure.
    }
  }, []);
  React.useEffect(() => {
    api
      .agents()
      .then(setAgents)
      .catch(() => {
        /* Agent metadata is optional for rendering an existing conversation. */
      });
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => {
        /* The conversation remains usable without profile labels. */
      });
  }, []);

  // One list poll supplies runtime state for all sidebar rows, including the
  // unselected ones. Await completion so slow requests do not overlap.
  React.useEffect(() => {
    let disposed = false;
    let timer: ReturnType<typeof setTimeout>;
    async function poll() {
      await reloadConvs();
      if (!disposed) timer = setTimeout(() => void poll(), 2000);
    }
    void poll();
    return () => {
      disposed = true;
      conversationListSeq.current++;
      clearTimeout(timer);
    };
  }, [reloadConvs]);

  React.useEffect(() => {
    setSelectedConversationIds((current) => {
      if (current.size === 0) return current;
      const live = new Set(convs.map((conversation) => conversation.id));
      const next = new Set([...current].filter((id) => live.has(id)));
      return next.size === current.size ? current : next;
    });
  }, [convs]);

  React.useEffect(() => {
    const raw = getLocalStorageValue(COLLAPSED_AGENTS_KEY);
    if (!raw) return;
    try {
      const keys = JSON.parse(raw);
      if (Array.isArray(keys))
        setCollapsedAgents(new Set(keys.filter((key): key is string => typeof key === "string")));
    } catch {
      // Corrupted entry → start with everything expanded.
    }
  }, []);

  const toggleAgentCollapsed = React.useCallback((key: string) => {
    setCollapsedAgents((current) => {
      const next = new Set(current);
      if (!next.delete(key)) next.add(key);
      setLocalStorageValue(COLLAPSED_AGENTS_KEY, JSON.stringify([...next]));
      return next;
    });
  }, []);

  // Restore the open conversation from the URL (?c=<id>) on mount, so a refresh
  // returns to the same thread instead of the empty draft view. Runs after
  // hydration (not a lazy useState init) to avoid a server/client mismatch.
  React.useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    setSourceRequested(params.has("approval"));
    const c = params.get("c");
    const id = c ? Number(c) : NaN;
    if (Number.isFinite(id)) setSelectedId(id);
    const w = params.get("workspace");
    if (w) setDraftWorkspace(w.trim());
    const t = params.get("context_task_id") ?? params.get("task");
    const tid = t ? Number(t) : NaN;
    if (Number.isFinite(tid) && tid > 0) setDraftContextTaskId(tid);
  }, []);
  // Mirror the current selection into the URL (replaceState → no history spam).
  // A missing selection falls back to a new draft only after the first list loads;
  // while it is pending, keep the requested ID and show the loading state instead
  // of an unrelated editable draft. Do NOT auto-clear it here: that raced creation.
  React.useEffect(() => {
    const url = new URL(window.location.href);
    if (selectedId != null) url.searchParams.set("c", String(selectedId));
    else url.searchParams.delete("c");
    window.history.replaceState(null, "", url);
  }, [selectedId]);

  const selected = React.useMemo(() => convs.find((c) => c.id === selectedId) ?? null, [convs, selectedId]);
  const agentByKey = React.useMemo(() => new Map(agents.map((agent) => [agent.key, agent])), [agents]);
  const filteredConversations = React.useMemo(
    () => (agentFilter === null ? convs : convs.filter((conversation) => conversation.agent_key === agentFilter)),
    [convs, agentFilter],
  );
  const visibleConversations = React.useMemo(
    () => filteredConversations.slice(0, visibleConversationCount),
    [filteredConversations, visibleConversationCount],
  );
  // Pinned rows stay a flat block above the groups (server order = pinned_at DESC);
  // everything else is bucketed per agent, most-recently-active agent first.
  const pinnedConversations = React.useMemo(
    () => visibleConversations.filter(conversationIsPinned),
    [visibleConversations],
  );
  const agentGroups = React.useMemo(
    () =>
      groupByAgent(
        visibleConversations.filter((c) => !conversationIsPinned(c)),
        agentByKey,
      ),
    [visibleConversations, agentByKey],
  );
  // conversation agents: custom agents + conversational built-ins (role=assistant,
  // e.g. Auto / Penetration testing). The orchestration built-ins (goals/planner/mainagent/worker)
  // are task-specific and stay hidden from the chat page.
  const chatAgents = React.useMemo(() => agents.filter((a) => !a.builtin || a.role === "assistant"), [agents]);
  const agentFilterOptions = React.useMemo(() => {
    const counts = new Map<string, number>();
    for (const conversation of convs) {
      counts.set(conversation.agent_key, (counts.get(conversation.agent_key) ?? 0) + 1);
    }
    // Include historical sources even if their Agent has since been disabled or deleted.
    const keys = new Set([...chatAgents.map((agent) => agent.key), ...counts.keys()]);
    if (agentFilter !== null) keys.add(agentFilter);
    return [...keys]
      .map((key) => ({ key, name: agentByKey.get(key)?.name || key, count: counts.get(key) ?? 0 }))
      .sort((a, b) => a.name.localeCompare(b.name, getIntlLocale()));
  }, [convs, chatAgents, agentByKey, agentFilter]);
  const conversationCountLabel =
    agentFilter === null
      ? swt("interface.m0108", { p0: convs.length })
      : swt("interface.m0109", { p0: filteredConversations.length, p1: convs.length });

  function changeAgentFilter(key: string | null) {
    setAgentFilter(key);
    setVisibleConversationCount(CONVERSATION_LIST_PAGE);
    setSelectedConversationIds(new Set());
    setBulkDeleteOpen(false);
    setRenamingId(null);
  }

  const selectedConversationCount = selectedConversationIds.size;
  const allConversationsSelected =
    filteredConversations.length > 0 && selectedConversationCount === filteredConversations.length;
  const someConversationsSelected = selectedConversationCount > 0 && !allConversationsSelected;
  let conversationHeaderChecked: boolean | "indeterminate" = false;
  if (allConversationsSelected) conversationHeaderChecked = true;
  else if (someConversationsSelected) conversationHeaderChecked = "indeterminate";

  const toggleConversationSelected = React.useCallback((id: number, checked: boolean) => {
    setSelectedConversationIds((current) => {
      const next = new Set(current);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);

  function toggleAllConversations(checked: boolean) {
    setSelectedConversationIds(
      checked ? new Set(filteredConversations.map((conversation) => conversation.id)) : new Set(),
    );
  }

  function exitSelectionMode() {
    setSelectionMode(false);
    setSelectedConversationIds(new Set());
  }

  const del = React.useCallback(
    async (id: number) => {
      try {
        await api.deleteConversation(id);
        setSelectedId((current) => (current === id ? null : current));
        setSelectedConversationIds((current) => {
          if (!current.has(id)) return current;
          const next = new Set(current);
          next.delete(id);
          return next;
        });
        void reloadConvs();
      } catch (e) {
        toast.error(swt("interface.m0110") + (e as Error).message);
      }
    },
    [reloadConvs, swt],
  );

  async function deleteSelectedConversations() {
    const ids = [...selectedConversationIds];
    if (ids.length === 0 || bulkDeleting) return;
    setBulkDeleting(true);
    const deleted = new Set<number>();
    const failed: { id: number; error: string }[] = [];
    try {
      for (let offset = 0; offset < ids.length; offset += 100) {
        const result = await api.deleteConversations(ids.slice(offset, offset + 100));
        for (const item of result.items) {
          if (item.ok) deleted.add(item.id);
          else failed.push({ id: item.id, error: item.error ?? swt("interface.m0111") });
        }
      }
      if (deleted.has(selectedId ?? -1)) selectConversation(null);
      setSelectedConversationIds((current) => {
        const next = new Set(current);
        for (const id of deleted) next.delete(id);
        return next;
      });
      if (deleted.size > 0) toast.success(swt("interface.m0112", { p0: deleted.size }));
      if (failed.length > 0) {
        const details = failed
          .slice(0, 3)
          .map((item) => `#${item.id} (${item.error})`)
          .join("; ");
        toast.error(
          swt("interface.m0113", {
            p0: failed.length,
            p1: details,
            p2: failed.length > 3 ? swt("interface.m0114") : "",
          }),
        );
      }
      setBulkDeleteOpen(false);
      // Fully successful → return to the clean list; keep selection mode on if
      // some failed so the user can retry the remaining ones.
      if (failed.length === 0) setSelectionMode(false);
      void reloadConvs();
    } catch (error) {
      toast.error(swt("interface.m0115", { p0: (error as Error).message }));
      void reloadConvs();
    } finally {
      setBulkDeleting(false);
    }
  }

  const togglePinned = React.useCallback(
    async (conversation: Conversation) => {
      const pinned = conversationIsPinned(conversation);
      try {
        await api.pinConversation(conversation.id, !pinned);
        void reloadConvs();
      } catch (e) {
        toast.error(
          swt("interface.m0116", {
            p0: pinned ? swt("interface.m0099") : swt("interface.m0100"),
            p1: (e as Error).message,
          }),
        );
      }
    },
    [reloadConvs, swt],
  );

  const startRename = React.useCallback((c: Conversation) => {
    setRenamingId(c.id);
    setRenameText(c.title || "");
  }, []);
  const commitRename = React.useCallback(
    async (id: number, value: string) => {
      const title = value.trim();
      setRenamingId(null);
      if (!title) return;
      try {
        await api.renameConversation(id, title);
        void reloadConvs();
      } catch (e) {
        toast.error(swt("interface.m0117") + (e as Error).message);
      }
    },
    [reloadConvs, swt],
  );
  const cancelRename = React.useCallback(() => setRenamingId(null), []);

  return (
    <div
      data-content-padding="false"
      className="flex h-[calc(100svh-3rem)] min-w-0 flex-col overflow-hidden p-3 sm:p-4 md:h-[calc(100svh-4rem)] md:p-6"
    >
      <div className="grid min-h-0 min-w-0 flex-1 grid-cols-1 grid-rows-[minmax(10rem,15rem)_minmax(0,1fr)] gap-3 md:grid-cols-[18rem_minmax(0,1fr)] md:grid-rows-[minmax(0,1fr)] md:gap-4">
        {/* left: conversation list */}
        <div className="terminal-panel flex flex-col overflow-hidden rounded-lg">
          <div className="flex flex-col gap-2 border-b border-border/80 bg-muted/20 p-2.5 dark:bg-slate-950/40">
            <Button size="sm" className="w-full font-medium" onClick={() => selectConversation(null)}>
              <PlusIcon /> {swt("interface.m0118")}
            </Button>
            <Select
              value={agentFilter === null ? "all" : `agent:${agentFilter}`}
              onValueChange={(value) => changeAgentFilter(value === "all" ? null : value.slice(6))}
              disabled={bulkDeleting}
            >
              <SelectTrigger size="sm" className="w-full min-w-0" aria-label={swt("interface.m0119")}>
                <Bot />
                <SelectValue placeholder={swt("interface.m0120")} />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value="all">{swt("interface.m0120")}</SelectItem>
                  {agentFilterOptions.map((agent) => (
                    <SelectItem key={agent.key} value={`agent:${agent.key}`}>
                      {agent.name} ({agent.count})
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            {convs.length > 0 &&
              (selectionMode ? (
                <div className="flex items-center gap-2 px-1">
                  <Checkbox
                    checked={conversationHeaderChecked}
                    onCheckedChange={(checked) => toggleAllConversations(checked === true)}
                    aria-label={swt("interface.m0121")}
                    disabled={filteredConversations.length === 0 || bulkDeleting}
                  />
                  <span className="min-w-0 flex-1 text-muted-foreground text-xs tabular-nums">
                    {selectedConversationCount > 0
                      ? swt("interface.m0122", { p0: selectedConversationCount })
                      : conversationCountLabel}
                  </span>
                  {selectedConversationCount > 0 && (
                    <Button
                      size="sm"
                      variant="destructive"
                      disabled={bulkDeleting}
                      onClick={() => setBulkDeleteOpen(true)}
                    >
                      <Trash2Icon data-icon="inline-start" />
                      {swt("interface.m0101")}
                    </Button>
                  )}
                  <Button size="sm" variant="ghost" onClick={exitSelectionMode}>
                    {swt("interface.m0123")}
                  </Button>
                </div>
              ) : (
                <div className="flex items-center gap-2 px-1">
                  <span className="min-w-0 flex-1 text-muted-foreground text-xs tabular-nums">
                    {conversationCountLabel}
                  </span>
                  <Button
                    size="sm"
                    variant="ghost"
                    className="text-muted-foreground"
                    onClick={() => setSelectionMode(true)}
                    disabled={filteredConversations.length === 0}
                  >
                    <ListChecksIcon data-icon="inline-start" />
                    {swt("interface.m0124")}
                  </Button>
                </div>
              ))}
          </div>
          <ScrollArea
            key={agentFilter === null ? "all" : `agent:${agentFilter}`}
            type="auto"
            className="[&_[data-slot=scroll-area-viewport]>div]:block! min-h-0 min-w-0 flex-1"
          >
            <div className="flex min-w-0 flex-col gap-0.5 p-2">
              {filteredConversations.length === 0 && (
                <p className="px-2 py-6 text-center text-muted-foreground text-xs">
                  {agentFilter === null ? swt("interface.m0125") : swt("interface.m0126")}
                </p>
              )}
              {pinnedConversations.map((c) => (
                <ConversationItem
                  key={c.id}
                  conv={c}
                  agent={agentByKey.get(c.agent_key)}
                  active={selectedId === c.id}
                  renaming={renamingId === c.id}
                  renameText={renamingId === c.id ? renameText : ""}
                  onSelect={selectConversation}
                  onStartRename={startRename}
                  onRenameText={setRenameText}
                  onCommitRename={commitRename}
                  onCancelRename={cancelRename}
                  onTogglePinned={togglePinned}
                  onDelete={del}
                  selectionMode={selectionMode}
                  selectedForDelete={selectedConversationIds.has(c.id)}
                  onSelectedForDeleteChange={toggleConversationSelected}
                />
              ))}
              {agentGroups.map((group) => {
                const collapsed = collapsedAgents.has(group.key);
                return (
                  <React.Fragment key={group.key}>
                    <AgentGroupHeader
                      group={group}
                      collapsed={collapsed}
                      hasActive={group.conversations.some((c) => c.id === selectedId)}
                      onToggle={toggleAgentCollapsed}
                    />
                    {!collapsed &&
                      group.conversations.map((c) => (
                        <ConversationItem
                          key={c.id}
                          conv={c}
                          agent={agentByKey.get(c.agent_key)}
                          showAgent={false}
                          active={selectedId === c.id}
                          renaming={renamingId === c.id}
                          renameText={renamingId === c.id ? renameText : ""}
                          onSelect={selectConversation}
                          onStartRename={startRename}
                          onRenameText={setRenameText}
                          onCommitRename={commitRename}
                          onCancelRename={cancelRename}
                          onTogglePinned={togglePinned}
                          onDelete={del}
                          selectionMode={selectionMode}
                          selectedForDelete={selectedConversationIds.has(c.id)}
                          onSelectedForDeleteChange={toggleConversationSelected}
                        />
                      ))}
                  </React.Fragment>
                );
              })}
              {visibleConversationCount < filteredConversations.length && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="mt-1 w-full"
                  onClick={() => setVisibleConversationCount((count) => count + CONVERSATION_LIST_PAGE)}
                >
                  {swt("interface.m0127")}
                </Button>
              )}
            </div>
          </ScrollArea>
        </div>

        {/* right: chat view */}
        <div
          className={cn(
            "terminal-panel flex min-w-0 flex-col overflow-hidden rounded-lg transition-shadow",
            selected?.running && "chat-streaming-ring",
          )}
        >
          {selected ? (
            <ChatView
              key={selected.id}
              conv={selected}
              agents={agents}
              profiles={profiles}
              initial={pendingByConv[selected.id]}
              onTitleMaybeChanged={reloadConvs}
              onConvUpdated={reloadConvs}
              onNavigate={async (ref) => {
                await reloadConvs();
                selectConversation(Number(ref.conversation_id));
              }}
            />
          ) : sourceRequested || (selectedId !== null && !convsLoaded) ? (
            <div role="status" className="p-6 text-muted-foreground text-sm">
              {convsLoaded ? swt("interface.m0128") : swt("interface.m0129")}
            </div>
          ) : (
            <DraftChat
              agents={chatAgents}
              profiles={profiles}
              initialWorkspace={draftWorkspace}
              initialContextTaskId={draftContextTaskId}
              onClearWorkspace={() => {
                setDraftWorkspace("");
                const url = new URL(window.location.href);
                url.searchParams.delete("workspace");
                window.history.replaceState(null, "", url);
              }}
              onClearContextTask={() => {
                setDraftContextTaskId(null);
                const url = new URL(window.location.href);
                url.searchParams.delete("context_task_id");
                url.searchParams.delete("task");
                window.history.replaceState(null, "", url);
              }}
              onStarted={(c, pending) => {
                setDraftWorkspace("");
                setDraftContextTaskId(null);
                const url = new URL(window.location.href);
                url.searchParams.delete("workspace");
                url.searchParams.delete("context_task_id");
                url.searchParams.delete("task");
                window.history.replaceState(null, "", url);
                if (agentFilter !== null && agentFilter !== c.agent_key) changeAgentFilter(null);
                // Insert the new conversation immediately so `selected` resolves to
                // it on this render (switching to ChatView right away, before the
                // async reloadConvs lands); reloadConvs then reconciles titles etc.
                if (pending) setPendingByConv((p) => ({ ...p, [c.id]: pending }));
                setConvs((prev) => {
                  if (prev.some((item) => item.id === c.id)) return prev;
                  const firstUnpinned = prev.findIndex((item) => !conversationIsPinned(item));
                  const insertAt = firstUnpinned < 0 ? prev.length : firstUnpinned;
                  return [...prev.slice(0, insertAt), c, ...prev.slice(insertAt)];
                });
                setSelectedId(c.id);
                void reloadConvs();
              }}
            />
          )}
        </div>
      </div>
      <AlertDialog open={bulkDeleteOpen} onOpenChange={setBulkDeleteOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {swt("interface.m0130")} {selectedConversationCount} {swt("interface.m0131")}
            </AlertDialogTitle>
            <AlertDialogDescription>{swt("interface.m0132")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={bulkDeleting}>{swt("interface.m0063")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={bulkDeleting || selectedConversationCount === 0}
              onClick={(event) => {
                event.preventDefault();
                void deleteSelectedConversations();
              }}
            >
              {bulkDeleting && <Loader2Icon data-icon="inline-start" className="animate-spin" />}
              {bulkDeleting ? swt("interface.m0133") : swt("interface.m0134")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
