"use client";

import { useEffect, useState } from "react";

import { ArrowDown, ArrowUp, Loader2, Pencil, X } from "lucide-react";
import { toast } from "sonner";

import { ChatAttachmentChips } from "@/components/chat-attachment-chips";
import { MentionTextarea } from "@/components/mention-textarea";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { useChatAttachments, useChatDraft } from "@/hooks/use-chat-attachments";
import type { useChatControls } from "@/hooks/use-chat-controls";
import { useI18n } from "@/i18n";
import type { ChatAdmission } from "@/lib/types";

type Controls = ReturnType<typeof useChatControls>;
function QueueEditor({ item, controls, onClose }: { item: ChatAdmission; controls: Controls; onClose: () => void }) {
  const { t } = useI18n();
  const key = `queue:${item.id}`;
  const [text, setText] = useChatDraft(key, item.prompt.text);
  const [saving, setSaving] = useState(false);
  const attachments = useChatAttachments({
    draftKey: key,
    ensureOwner: async () =>
      item.session.conversation_id !== "0"
        ? { scope: "session", id: `conv-${item.session.conversation_id}` }
        : { scope: "task", id: item.session.task_id },
  });
  // biome-ignore lint/correctness/useExhaustiveDependencies: QueueEditor is keyed by item.id and intentionally seeds draft once per edited item.
  useEffect(() => {
    setText(item.prompt.text);
    attachments.loadUploaded(item.prompt.attachments);
  }, [item.id]);
  async function save() {
    setSaving(true);
    try {
      await controls.updateInput(item.id, item.revision, { text, attachments: attachments.uploaded });
      onClose();
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setSaving(false);
    }
  }
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t("interface.chatQueueEdit")}</DialogTitle>
          <DialogDescription>{t("interface.chatQueue")}</DialogDescription>
        </DialogHeader>
        <MentionTextarea
          value={text}
          onValueChange={setText}
          data-chat-draft={key}
          onPaste={attachments.onPaste}
          disabled={saving}
        />
        <ChatAttachmentChips attachments={attachments} />
        <input
          type="file"
          multiple
          aria-label={t("interface.m0070")}
          onChange={(event) => {
            attachments.addFiles(Array.from(event.target.files ?? []));
            event.target.value = "";
          }}
        />
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>
            {t("interface.chatCancelEdit")}
          </Button>
          <Button
            onClick={save}
            disabled={saving || !attachments.canSubmit || (!text.trim() && !attachments.uploaded.length)}
          >
            {t("interface.chatQueueSave")}
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  );
}
export function ChatQueue({ controls }: { controls: Controls }) {
  const { t } = useI18n();
  const { state, error } = controls;
  const [editing, setEditing] = useState<ChatAdmission | null>(null);
  const [pending, setPending] = useState(false);
  async function action(fn: () => Promise<unknown>) {
    setPending(true);
    try {
      await fn();
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setPending(false);
    }
  }
  if (!state && !error) return null;
  if (!state)
    return (
      <div role="alert" className="px-3 text-xs text-destructive">
        {error}
        <Button variant="ghost" onClick={() => void controls.reload()}>
          {t("interface.chatReloadControls")}
        </Button>
      </div>
    );
  const queued = state.inputs.filter((a) => a.kind === "turn" && a.status === "queued");
  const steering = state.inputs.filter((a) => a.kind === "steer" && (a.status === "queued" || a.status === "claimed"));
  const warnings = state.inputs.filter((a) => a.status === "unknown" || a.status === "undelivered");
  function move(index: number, delta: number) {
    const ids = queued.map((a) => a.id);
    [ids[index], ids[index + delta]] = [ids[index + delta], ids[index]];
    void action(() => controls.reorder(state!.revision, ids));
  }
  return (
    <section
      className="chat-reveal border-t border-border/80 bg-muted/25 px-3 py-2.5 text-xs dark:bg-slate-950/45"
      aria-label={t("interface.chatQueue")}
      data-chat-queue
    >
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-mono text-[11px] font-semibold uppercase tracking-wider text-foreground">
          {t("interface.chatQueue")}
          {queued.length ? ` (${queued.length})` : ""}
        </span>
        {state.paused && (
          <span className="rounded border border-amber-500/35 bg-amber-500/15 px-1.5 py-0.5 font-mono text-[10px] font-medium text-amber-800 dark:text-amber-300">
            {t("interface.chatQueuePaused")}
          </span>
        )}
        <Button
          className="ml-auto h-7 text-xs hover:border-cyan-500/40 hover:bg-cyan-500/10"
          size="sm"
          variant="ghost"
          disabled={pending || (state.paused && warnings.some((a) => a.status === "unknown"))}
          onClick={() => void action(state.paused ? controls.resume : controls.pause)}
        >
          {pending ? <Loader2 className="size-3 animate-spin" /> : null}
          {t(state.paused ? "interface.chatResumeQueue" : "interface.chatPauseQueue")}
        </Button>
      </div>
      {state.session.task_id !== "0" && (
        <p className="mt-1 text-muted-foreground">{t("interface.chatTaskQueuePause")}</p>
      )}
      {error && (
        <p role="alert" className="mt-1 text-destructive">
          {error}
        </p>
      )}
      {queued.length > 0 && (
        <div className="mt-2 space-y-1">
          <p className="font-mono text-[10px] font-semibold uppercase tracking-wider text-muted-foreground">
            Pending Queue ({queued.length})
          </p>
          <ol className="max-h-48 overflow-y-auto rounded-md border border-border/80 bg-card/80 dark:border-slate-800/90 dark:bg-slate-900/60">
            {queued.map((item, index) => (
              <li
                key={item.id}
                data-queue-input={item.id}
                className="flex items-start gap-1 border-t border-border/60 px-2.5 py-1.5 first:border-t-0"
              >
                <details className="min-w-0 flex-1">
                  <summary className="cursor-pointer truncate font-medium text-foreground">
                    {item.prompt.text || item.prompt.attachments.map((a) => a.name).join(", ")}
                  </summary>
                  <p className="mt-1 whitespace-pre-wrap break-words text-muted-foreground">{item.prompt.text}</p>
                  {item.prompt.attachments.map((a) => (
                    <p key={a.path} className="font-mono text-[11px] text-muted-foreground">
                      {a.name}
                    </p>
                  ))}
                </details>
                {item.session.task_id !== "0" && (
                  <span className="shrink-0 font-mono text-[10px] text-muted-foreground">
                    {t("interface.chatQueueSegment")} {item.session.main_seg + 1}
                  </span>
                )}
                <Button
                  size="icon"
                  variant="ghost"
                  className="size-6"
                  aria-label={t("interface.chatMoveUp")}
                  disabled={pending || index === 0}
                  onClick={() => move(index, -1)}
                >
                  <ArrowUp className="size-3" />
                </Button>
                <Button
                  size="icon"
                  variant="ghost"
                  className="size-6"
                  aria-label={t("interface.chatMoveDown")}
                  disabled={pending || index === queued.length - 1}
                  onClick={() => move(index, 1)}
                >
                  <ArrowDown className="size-3" />
                </Button>
                <Button
                  size="icon"
                  variant="ghost"
                  className="size-6"
                  aria-label={t("interface.chatQueueEdit")}
                  disabled={pending}
                  onClick={() => setEditing(item)}
                >
                  <Pencil className="size-3" />
                </Button>
                <Button
                  size="icon"
                  variant="ghost"
                  className="size-6"
                  aria-label={t("interface.chatQueueRemove")}
                  disabled={pending}
                  onClick={() => void action(() => controls.removeInput(item.id, item.revision))}
                >
                  <X className="size-3" />
                </Button>
              </li>
            ))}
          </ol>
        </div>
      )}
      {steering.length > 0 && (
        <div className="mt-2 space-y-1">
          <p className="font-mono text-[10px] font-semibold uppercase tracking-wider text-cyan-700 dark:text-cyan-400">
            Active Steering ({steering.length})
          </p>
          <div className="space-y-1.5">
            {steering.map((item) => (
              <div
                role="status"
                key={item.id}
                data-steer-input={item.id}
                className="chat-reveal rounded-md border border-cyan-500/40 bg-cyan-500/10 px-2.5 py-2"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <p className="font-medium text-foreground">
                    {t(item.status === "claimed" ? "interface.chatSteerDelivering" : "interface.chatSteerPending")}
                  </p>
                  <span className="rounded border border-cyan-500/35 bg-cyan-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wide text-cyan-800 dark:text-cyan-300">
                    {item.status}
                  </span>
                </div>
                <p className="mt-0.5 break-all font-mono text-[11px] text-muted-foreground">
                  {t("interface.chatSteerTarget")}: {item.target_run_id}
                </p>
                <details className="mt-1">
                  <summary className="cursor-pointer truncate text-foreground">{item.prompt.text}</summary>
                  <p className="mt-1 whitespace-pre-wrap break-words text-muted-foreground">{item.prompt.text}</p>
                </details>
              </div>
            ))}
          </div>
        </div>
      )}
      {warnings.length > 0 && (
        <div className="mt-2 space-y-1">
          <p className="font-mono text-[10px] font-semibold uppercase tracking-wider text-amber-700 dark:text-amber-400">
            Attention Required ({warnings.length})
          </p>
          <div className="space-y-1.5">
            {warnings.map((item) => (
              <div
                role="status"
                key={item.id}
                className="rounded-md border border-amber-500/45 bg-amber-500/10 px-2.5 py-2"
              >
                <p className="font-medium text-amber-800 dark:text-amber-300">
                  {t(item.status === "unknown" ? "interface.chatLostRun" : "interface.chatSteerUndelivered")}
                </p>
                <p className="mt-1 whitespace-pre-wrap break-words text-foreground">{item.prompt.text}</p>
                <div className="mt-2 flex flex-wrap gap-2">
                  {item.status === "undelivered" && (
                    <Button
                      size="sm"
                      variant="outline"
                      className="h-7 border-amber-500/45 bg-background/60 text-xs hover:bg-amber-500/15"
                      disabled={pending}
                      onClick={() => void action(() => controls.queueSteerFollowup(item.id, item.revision))}
                    >
                      {t("interface.chatSteerFollowUp")}
                    </Button>
                  )}
                  {item.status === "unknown" && (
                    <Button
                      size="sm"
                      variant="outline"
                      className="h-7 border-amber-500/45 bg-background/60 text-xs hover:bg-amber-500/15"
                      disabled={pending}
                      onClick={() => void action(() => controls.discardUnknown(item.id, state.revision))}
                    >
                      {t("interface.chatDiscardLost")}
                    </Button>
                  )}
                </div>
              </div>
            ))}
          </div>
        </div>
      )}
      {editing && <QueueEditor key={editing.id} item={editing} controls={controls} onClose={() => setEditing(null)} />}
    </section>
  );
}
