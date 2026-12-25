"use client";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { ArrowUpIcon, MessageCircleQuestionIcon, SquareIcon, Trash2Icon, XIcon } from "lucide-react";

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
import { Drawer, DrawerContent, DrawerDescription, DrawerHeader, DrawerTitle } from "@/components/ui/drawer";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupTextarea } from "@/components/ui/input-group";
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "@/components/ui/resizable";
import { Skeleton } from "@/components/ui/skeleton";
import { useIsMobile } from "@/hooks/use-mobile";
import type { SideQuestions } from "@/hooks/use-side-questions";
import { useI18n } from "@/i18n";
import { getIntlLocale, translate as swt } from "@/i18n/runtime";
import { cn } from "@/lib/utils";

type ComposerLayout = "inline" | "stacked";

const preparationLabels = {
  get preparing() {
    return swt("interface.m2290");
  },
  get summarizing_history() {
    return swt("interface.m2291");
  },
  get compressing_snapshot() {
    return swt("interface.m2292");
  },
  get retrying() {
    return swt("interface.m2293");
  },
  get answering() {
    return swt("interface.m2294");
  },
};

export function SideQuestionButton({ side }: { side: SideQuestions }) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  if (!side.enabled) return null;
  return (
    <Button
      variant="outline"
      size="sm"
      className="h-7 gap-1.5 border-border/80 font-mono text-xs hover:border-cyan-500/45 hover:bg-cyan-500/10"
      onClick={() => side.setOpen(true)}
      title={swt("interface.m2295")}
    >
      <MessageCircleQuestionIcon data-icon="inline-start" className="text-cyan-600 dark:text-cyan-400" />
      {swt("interface.m2296")}
    </Button>
  );
}

function SidePanel({
  side,
  label,
  composerLayout,
}: {
  side: SideQuestions;
  label: string;
  composerLayout: ComposerLayout;
}) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const inlineComposer = composerLayout === "inline";
  const [confirm, setConfirm] = useState(false);
  const viewport = useRef<HTMLDivElement>(null);
  const pinned = useRef(true);
  const tail = side.items.at(-1);
  // biome-ignore lint/correctness/useExhaustiveDependencies: New cumulative text scrolls only readers who remain at the bottom.
  useEffect(() => {
    if (pinned.current && viewport.current) viewport.current.scrollTop = viewport.current.scrollHeight;
  }, [tail?.answer, tail?.id]);
  const status = {
    running: swt("interface.m2297"),
    completed: swt("interface.m0809"),
    failed: swt("interface.m0294"),
    cancelled: swt("interface.m2218"),
    interrupted: swt("interface.m2298"),
  };
  return (
    <section
      className={cn(
        "terminal-panel flex h-full min-h-0 flex-col rounded-lg transition-shadow",
        side.running && "chat-streaming-ring",
      )}
      aria-label={swt("interface.m2299")}
    >
      <div className="flex items-center gap-2 border-b border-border/80 bg-muted/25 px-3 py-2.5 dark:bg-slate-950/45">
        <div className="min-w-0 flex-1">
          <p className="flex items-center gap-1.5 font-mono text-xs font-semibold uppercase tracking-wider">
            <span>{swt("interface.m2296")}</span>
            <span className="rounded border border-cyan-500/35 bg-cyan-500/10 px-1.5 py-0.5 font-mono text-[10px] font-medium lowercase tracking-normal text-cyan-700 dark:text-cyan-300">
              /btw
            </span>
          </p>
          <p className="mt-0.5 truncate text-xs text-muted-foreground">{label}</p>
        </div>
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={() => setConfirm(true)}
          disabled={!side.items.length || side.busy}
          aria-label={swt("interface.m2300")}
        >
          <Trash2Icon />
        </Button>
        <Button variant="ghost" size="icon-sm" onClick={() => side.setOpen(false)} aria-label={swt("interface.m2301")}>
          <XIcon />
        </Button>
      </div>
      <div className="border-b border-border/70 bg-muted/15 px-3 py-2 font-mono text-[11px] text-muted-foreground dark:bg-slate-950/30">
        {side.snapshot ? (
          <>
            <p className="truncate text-foreground/85">{side.snapshot.model.model}</p>
            <p>
              {swt("interface.m2302")} {new Date(side.snapshot.captured_at).toLocaleString(getIntlLocale())}
            </p>
          </>
        ) : (
          swt("interface.m2303")
        )}
      </div>
      <div
        ref={viewport}
        onScroll={(event) => {
          const el = event.currentTarget;
          pinned.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
        }}
        className="min-h-0 flex-1 overflow-y-auto p-3"
      >
        {side.nextCursor > 0 && (
          <Button variant="ghost" size="sm" onClick={() => void side.load(side.nextCursor)}>
            {swt("interface.m2304")}
          </Button>
        )}
        {side.loading && <Skeleton className="h-16 w-full" />}
        {!side.loading && side.items.length === 0 && (
          <Empty>
            <EmptyHeader>
              <EmptyTitle className="font-mono text-xs uppercase tracking-wider">{swt("interface.m2305")}</EmptyTitle>
              <EmptyDescription>{swt("interface.m2306")}</EmptyDescription>
            </EmptyHeader>
          </Empty>
        )}
        <div className="flex flex-col gap-5">
          {side.items.map((item) => (
            <article key={item.id} className="chat-reveal flex min-w-0 flex-col gap-2">
              <div className="whitespace-pre-wrap break-words rounded-lg border border-border/80 bg-muted/60 p-3 text-sm dark:border-slate-800 dark:bg-slate-900/70">
                {item.question}
              </div>
              <div className="flex flex-wrap items-center gap-2 font-mono text-[11px] text-muted-foreground">
                <Badge
                  variant="secondary"
                  className={cn(
                    "font-mono text-[10px]",
                    item.status === "running" &&
                      "border border-cyan-500/35 bg-cyan-500/15 text-cyan-800 dark:text-cyan-300",
                    item.status === "completed" &&
                      "border border-emerald-500/30 bg-emerald-500/15 text-emerald-800 dark:text-emerald-300",
                    item.status === "failed" && "border border-red-500/30 bg-red-500/15 text-red-700 dark:text-red-300",
                  )}
                >
                  {status[item.status]}
                </Badge>
                <span className="truncate">{item.model.model}</span>
                <time dateTime={item.snapshot_at} title={new Date(item.snapshot_at).toLocaleString(getIntlLocale())}>
                  {swt("interface.m2307")} {new Date(item.snapshot_at).toLocaleTimeString(getIntlLocale())}
                </time>
              </div>
              {item.context?.estimated_input_tokens != null && (
                <p className="font-mono text-[11px] text-muted-foreground">
                  {swt("interface.m1810")} {item.context.recent_exchanges} {swt("interface.m2308")}{" "}
                  {item.context.history_summarized && swt("interface.m2309")}
                  {item.context.snapshot_summarized && swt("interface.m2310")}
                </p>
              )}
              {item.answer && (
                <div className="rounded-lg border border-border/70 bg-card/60 px-3 py-2 dark:border-slate-800/80 dark:bg-slate-900/50">
                  <Markdown text={item.answer} />
                </div>
              )}
              {!item.answer && item.status === "running" && (
                <p role="status" className="font-mono text-xs text-cyan-700 dark:text-cyan-400">
                  {preparationLabels[item.context?.phase ?? "answering"]}
                </p>
              )}
              {item.error && (
                <Alert variant="destructive">
                  <AlertDescription>{item.error}</AlertDescription>
                </Alert>
              )}
            </article>
          ))}
        </div>
      </div>
      <div className="shrink-0 border-t border-border/80 bg-muted/20 p-3 dark:bg-slate-950/45">
        {(side.error || side.snapshot?.reason) && (
          <Alert variant="destructive" className="mb-2">
            <AlertDescription>{side.error || side.snapshot?.reason}</AlertDescription>
          </Alert>
        )}
        <InputGroup
          className={cn(
            "chat-composer-glow border-border/90 bg-background/90 focus-within:border-cyan-500/60",
            inlineComposer ? "min-h-10" : "min-h-9",
          )}
        >
          <InputGroupTextarea
            rows={1}
            className={cn("overflow-y-auto", inlineComposer ? "max-h-40 min-h-0" : "max-h-36 min-h-9")}
            aria-label={swt("interface.m2311")}
            placeholder={swt("interface.m2312")}
            value={side.draft}
            maxLength={4000}
            disabled={side.busy}
            onChange={(event) => side.setDraft(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing) {
                event.preventDefault();
                void side.ask(side.draft);
              }
            }}
          />
          <InputGroupAddon align={inlineComposer ? "inline-end" : "block-end"}>
            {!inlineComposer && <span className="text-muted-foreground text-xs">{swt("interface.m2313")}</span>}
            {side.running ? (
              <InputGroupButton
                className="ml-auto"
                variant="destructive"
                size="icon-xs"
                onClick={() => void side.stop()}
                aria-label={swt("interface.m2314")}
              >
                <SquareIcon />
              </InputGroupButton>
            ) : (
              <InputGroupButton
                className="ml-auto"
                variant="default"
                size="icon-xs"
                onClick={() => void side.ask(side.draft)}
                disabled={side.busy || !side.draft.trim() || !side.snapshot?.available}
                aria-label={swt("interface.m0071")}
              >
                <ArrowUpIcon />
              </InputGroupButton>
            )}
          </InputGroupAddon>
        </InputGroup>
      </div>
      {inlineComposer && (
        <div className="shrink-0 truncate px-3 pt-0.5 pb-1 text-muted-foreground text-xs">{swt("interface.m2313")}</div>
      )}
      <AlertDialog open={confirm} onOpenChange={setConfirm}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{swt("interface.m2315")}</AlertDialogTitle>
            <AlertDialogDescription>{swt("interface.m2316")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{swt("interface.m0063")}</AlertDialogCancel>
            <AlertDialogAction onClick={() => void side.clear()}>{swt("interface.m2317")}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </section>
  );
}

export function SideQuestionWorkspace({
  side,
  label,
  children,
  composerLayout = "stacked",
}: {
  side: SideQuestions;
  label: string;
  children: ReactNode;
  composerLayout?: ComposerLayout;
}) {
  "use no memo";
  const { t: swt, locale: swLocale } = useI18n();

  const mobile = useIsMobile();
  return (
    <>
      <ResizablePanelGroup orientation="horizontal" className="min-h-0 min-w-0 flex-1">
        <ResizablePanel id="main-conversation" minSize="35%" className="flex min-h-0 min-w-0 flex-col">
          {children}
        </ResizablePanel>
        {side.open && side.enabled && !mobile && (
          <>
            <ResizableHandle withHandle />
            <ResizablePanel id="side-question" defaultSize="38%" minSize="280px" maxSize="65%">
              <SidePanel side={side} label={label} composerLayout={composerLayout} />
            </ResizablePanel>
          </>
        )}
      </ResizablePanelGroup>
      <Drawer open={mobile && side.open && side.enabled} onOpenChange={side.setOpen}>
        <DrawerContent className="h-[85svh]">
          <DrawerHeader className="sr-only">
            <DrawerTitle>{swt("interface.m2296")}</DrawerTitle>
            <DrawerDescription>
              {label} {swt("interface.m2318")}
            </DrawerDescription>
          </DrawerHeader>
          <SidePanel side={side} label={label} composerLayout={composerLayout} />
        </DrawerContent>
      </Drawer>
    </>
  );
}
