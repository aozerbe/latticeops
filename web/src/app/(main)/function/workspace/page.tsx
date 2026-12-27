"use client";

import * as React from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import {
  ArrowUpIcon,
  BinaryIcon,
  BotIcon,
  CpuIcon,
  DownloadIcon,
  ExternalLinkIcon,
  FileIcon,
  FilePlus2Icon,
  FolderIcon,
  FolderPlusIcon,
  HardDriveIcon,
  PauseIcon,
  PlayIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  Trash2Icon,
  UploadIcon,
} from "lucide-react";
import { toast } from "sonner";

import { StatusBadge } from "@/components/status-badge";
import { TaskCreateSheet } from "@/components/task-create-sheet";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "@/components/ui/resizable";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { WorkspaceFileInspector } from "@/components/workspace-file-inspector";
import { useI18n } from "@/i18n";
import { getIntlLocale } from "@/i18n/runtime";
import { api } from "@/lib/api";
import { taskTitle } from "@/lib/task-title";
import type { Task, WorkspaceContext, WorkspaceEntry, WorkspaceFile } from "@/lib/types";
import { cn } from "@/lib/utils";
import {
  buildChatDeepLink,
  buildMasterDeepLink,
  buildTaskDetailWorkspaceLink,
  formatWorkspaceBytes,
  inferTaskKindFromEntries,
  normalizeTaskKind,
  resolveTaskWorkspaceRoot,
  TASK_KIND_META,
} from "@/lib/workspace-helpers";

function fmtTime(ms: number): string {
  return new Date(ms).toLocaleString(getIntlLocale(), {
    year: "2-digit",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
}

function WorkspacePageInner() {
  "use no memo";
  const { t: swt } = useI18n();
  const searchParams = useSearchParams();
  const initialPath = searchParams.get("path") ?? "";

  const [path, setPath] = React.useState(initialPath);
  const [entries, setEntries] = React.useState<WorkspaceEntry[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [filter, setFilter] = React.useState("");

  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [contextData, setContextData] = React.useState<WorkspaceContext | null>(null);
  const [contextLoading, setContextLoading] = React.useState(false);

  const [selectedFile, setSelectedFile] = React.useState<WorkspaceFile | null>(null);
  const [fileLoading, setFileLoading] = React.useState(false);
  const [content, setContent] = React.useState("");
  const [originalContent, setOriginalContent] = React.useState("");
  const [saving, setSaving] = React.useState(false);

  const [mkdirOpen, setMkdirOpen] = React.useState(false);
  const [mkdirName, setMkdirName] = React.useState("");
  const [newFileOpen, setNewFileOpen] = React.useState(false);
  const [newFileName, setNewFileName] = React.useState("");
  const [createTaskOpen, setCreateTaskOpen] = React.useState(false);
  const [dragOver, setDragOver] = React.useState(false);
  const [mobileTab, setMobileTab] = React.useState<"files" | "workspaces" | "context">("files");

  const uploadRef = React.useRef<HTMLInputElement>(null);
  const tasksRef = React.useRef<Task[]>([]);
  tasksRef.current = tasks;
  const loadSeqRef = React.useRef(0);
  const loadAbortRef = React.useRef<AbortController | null>(null);
  const contextSeqRef = React.useRef(0);
  const contextAbortRef = React.useRef<AbortController | null>(null);
  const fileSeqRef = React.useRef(0);
  const fileAbortRef = React.useRef<AbortController | null>(null);

  React.useEffect(() => {
    return () => {
      loadAbortRef.current?.abort();
      contextAbortRef.current?.abort();
      fileAbortRef.current?.abort();
    };
  }, []);

  const loadContext = React.useCallback(
    (targetPath: string, currentEntries: WorkspaceEntry[], currentTasks: Task[]) => {
      contextAbortRef.current?.abort();
      const controller = new AbortController();
      contextAbortRef.current = controller;
      const seq = ++contextSeqRef.current;
      setContextLoading(true);
      api
        .workspaceContext(targetPath)
        .then((ctx) => {
          if (controller.signal.aborted || seq !== contextSeqRef.current) return;
          setContextData(ctx);
        })
        .catch(() => {
          if (controller.signal.aborted || seq !== contextSeqRef.current) return;
          const clean = targetPath.replace(/^\/+|\/+$/g, "");
          const matchingTasks = currentTasks.filter((t) => {
            const root = resolveTaskWorkspaceRoot(t);
            return root === clean || (clean !== "" && root.startsWith(`${clean}/`));
          });
          setContextData({
            path: clean,
            tasks: matchingTasks,
            conversations: [],
            stats: {
              file_count: currentEntries.filter((e) => !e.dir).length,
              total_bytes: currentEntries.reduce((acc, e) => acc + (e.dir ? 0 : e.size), 0),
              binary_count: 0,
            },
          });
        })
        .finally(() => {
          if (!controller.signal.aborted && seq === contextSeqRef.current) {
            setContextLoading(false);
          }
        });
    },
    [],
  );

  const loadTasks = React.useCallback(() => {
    api
      .tasks()
      .then((r) => {
        setTasks(r.tasks);
      })
      .catch(() => setTasks([]));
  }, []);

  const load = React.useCallback(
    (p: string) => {
      loadAbortRef.current?.abort();
      const controller = new AbortController();
      loadAbortRef.current = controller;
      const seq = ++loadSeqRef.current;
      setLoading(true);
      api
        .workspaceList(p)
        .then((r) => {
          if (controller.signal.aborted || seq !== loadSeqRef.current) return;
          setEntries(r.entries);
          setPath(r.path);
          if (typeof window !== "undefined") {
            const url = new URL(window.location.href);
            if (r.path) url.searchParams.set("path", r.path);
            else url.searchParams.delete("path");
            window.history.replaceState(null, "", url);
          }
          loadContext(r.path, r.entries, tasksRef.current);
        })
        .catch((e) => {
          if (controller.signal.aborted || seq !== loadSeqRef.current) return;
          toast.error(swt("interface.m1112", { p0: (e as Error).message }));
        })
        .finally(() => {
          if (!controller.signal.aborted && seq === loadSeqRef.current) {
            setLoading(false);
          }
        });
    },
    [loadContext, swt],
  );

  React.useEffect(() => {
    loadTasks();
  }, [loadTasks]);

  React.useEffect(() => {
    load(initialPath);
  }, [initialPath, load]);

  const crumbs = React.useMemo(() => {
    const parts = path ? path.split("/").filter(Boolean) : [];
    const acc: { name: string; path: string }[] = [{ name: swt("interface.m1113"), path: "" }];
    let cur = "";
    for (const part of parts) {
      cur = cur ? `${cur}/${part}` : part;
      acc.push({ name: part, path: cur });
    }
    return acc;
  }, [path, swt]);

  const parentPath = React.useMemo(() => {
    const parts = path ? path.split("/").filter(Boolean) : [];
    parts.pop();
    return parts.join("/");
  }, [path]);

  const filteredEntries = React.useMemo(() => {
    const q = filter.trim().toLowerCase();
    if (!q) return entries;
    return entries.filter((e) => e.name.toLowerCase().includes(q));
  }, [entries, filter]);

  const openFile = (e: WorkspaceEntry) => {
    fileAbortRef.current?.abort();
    const controller = new AbortController();
    fileAbortRef.current = controller;
    const seq = ++fileSeqRef.current;
    setFileLoading(true);
    api
      .workspaceRead(e.path)
      .then((f) => {
        if (controller.signal.aborted || seq !== fileSeqRef.current) return;
        setSelectedFile(f);
        const text = f.content ?? "";
        setContent(text);
        setOriginalContent(text);
      })
      .catch((err) => {
        if (controller.signal.aborted || seq !== fileSeqRef.current) return;
        toast.error(swt("interface.m1114", { p0: (err as Error).message }));
      })
      .finally(() => {
        if (!controller.signal.aborted && seq === fileSeqRef.current) {
          setFileLoading(false);
        }
      });
  };

  const saveFile = () => {
    if (!selectedFile) return;
    setSaving(true);
    api
      .workspaceWrite(selectedFile.path, content)
      .then(() => {
        toast.success(swt("interface.m0377"));
        setOriginalContent(content);
        load(path);
      })
      .catch((err) => toast.error(swt("interface.m0267", { p0: (err as Error).message })))
      .finally(() => setSaving(false));
  };

  const del = (e: WorkspaceEntry) => {
    if (
      !window.confirm(
        swt("interface.m1115", {
          p0: e.dir ? swt("interface.m1116") : swt("interface.m1117"),
          p1: e.name,
          p2: e.dir ? swt("interface.m1118") : "",
        }),
      )
    ) {
      return;
    }
    api
      .workspaceDelete(e.path)
      .then(() => {
        toast.success(swt("interface.m0700"));
        if (selectedFile?.path === e.path) {
          setSelectedFile(null);
          setContent("");
          setOriginalContent("");
        }
        load(path);
      })
      .catch((err) => toast.error(swt("interface.m0379", { p0: (err as Error).message })));
  };

  const doUpload = (files: FileList | null) => {
    if (!files || files.length === 0) return;
    api
      .workspaceUpload(path, Array.from(files))
      .then((r) => {
        toast.success(swt("interface.m1119", { p0: r.uploaded }));
        load(path);
      })
      .catch((err) => toast.error(swt("interface.m0704", { p0: (err as Error).message })))
      .finally(() => {
        if (uploadRef.current) uploadRef.current.value = "";
      });
  };

  const doMkdir = () => {
    const name = mkdirName.trim();
    if (!name) return;
    const target = path ? `${path}/${name}` : name;
    api
      .workspaceMkdir(target)
      .then(() => {
        toast.success(swt("interface.m1120"));
        setMkdirOpen(false);
        setMkdirName("");
        load(path);
      })
      .catch((err) => toast.error(swt("interface.m0450", { p0: (err as Error).message })));
  };

  const doCreateFile = () => {
    const name = newFileName.trim().replace(/^\/+/, "");
    if (!name) return;
    const target = path ? `${path}/${name}` : name;
    api
      .workspaceWrite(target, "")
      .then(() => {
        toast.success(swt("app.workspaceFileCreated"));
        setNewFileOpen(false);
        setNewFileName("");
        load(path);
        openFile({ name: name.split("/").pop() || name, path: target, dir: false, size: 0, mtime: Date.now() });
      })
      .catch((err) => toast.error(swt("interface.m0267", { p0: (err as Error).message })));
  };

  const toggleBoundTask = (t: Task) => {
    const action = t.status === "paused" ? "resume" : "pause";
    api
      .controlTask(t.id, action)
      .then(() => {
        toast.success(action === "pause" ? swt("interface.m0799") : swt("interface.m0800"));
        loadTasks();
        loadContext(path, entries, tasks);
      })
      .catch((err) => toast.error((err as Error).message));
  };

  const boundTasks = contextData?.tasks ?? [];
  const linkedChats = contextData?.conversations ?? [];
  const primaryTaskId = boundTasks[0]?.id;
  const inferredKind = React.useMemo(() => inferTaskKindFromEntries(entries), [entries]);
  const dirty = content !== originalContent;

  const leftRailContent = (
    <div className="flex h-full min-h-0 min-w-0 flex-col overflow-hidden bg-card/40">
      <div className="border-b border-border/80 px-3 py-2.5">
        <p className="font-mono font-semibold text-[11px] uppercase tracking-wider text-cyan-700 dark:text-cyan-400">
          {swt("app.workspaceTaskWorkspaces")}
        </p>
      </div>
      <ScrollArea className="[&_[data-slot=scroll-area-viewport]>div]:block! min-h-0 min-w-0 flex-1">
        <div className="flex flex-col gap-3 p-2.5">
          <div className="flex flex-col gap-1">
            <button
              type="button"
              onClick={() => load("")}
              className={cn(
                "flex items-center gap-2 rounded-md px-2 py-1.5 text-left font-mono text-xs transition-colors",
                path === "" ? "bg-cyan-500/15 font-medium text-foreground" : "text-muted-foreground hover:bg-muted/60",
              )}
            >
              <HardDriveIcon className="size-3.5 shrink-0 text-cyan-600 dark:text-cyan-400" />
              <span className="truncate">{swt("interface.m1113")}</span>
            </button>

            {tasks.slice(0, 15).map((task) => {
              const root = resolveTaskWorkspaceRoot(task);
              const kind = normalizeTaskKind(task.task_kind);
              const meta = TASK_KIND_META[kind];
              const active = path === root || (root !== "" && path.startsWith(`${root}/`));
              return (
                <button
                  key={task.id}
                  type="button"
                  onClick={() => {
                    load(root);
                    setMobileTab("files");
                  }}
                  className={cn(
                    "flex flex-col gap-1 rounded-md border px-2 py-1.5 text-left transition-colors",
                    active
                      ? "border-cyan-500/45 bg-cyan-500/10 text-foreground"
                      : "border-transparent hover:border-border/70 hover:bg-muted/50",
                  )}
                >
                  <div className="flex min-w-0 items-center justify-between gap-1.5">
                    <span className="truncate font-medium text-xs">{taskTitle(task)}</span>
                    <Badge variant="outline" className={cn("shrink-0 px-1 py-0 font-mono text-[9px]", meta.badgeClass)}>
                      {meta.shortLabel}
                    </Badge>
                  </div>
                  <div className="flex min-w-0 items-center justify-between gap-1 font-mono text-[10px] text-muted-foreground">
                    <span className="truncate">{root}</span>
                    <span className="shrink-0">#{task.id}</span>
                  </div>
                </button>
              );
            })}
          </div>

          <div className="border-t border-border/70 pt-2.5">
            <p className="mb-1.5 px-1 font-mono font-semibold text-[10px] uppercase tracking-wider text-muted-foreground">
              {swt("app.workspaceDirectoryTree")}
            </p>
            <div className="flex flex-col gap-0.5">
              {entries
                .filter((e) => e.dir)
                .map((dir) => (
                  <button
                    key={dir.path}
                    type="button"
                    onClick={() => {
                      load(dir.path);
                      setMobileTab("files");
                    }}
                    className="flex min-w-0 items-center gap-2 rounded px-2 py-1 text-left font-mono text-xs text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                  >
                    <FolderIcon className="size-3.5 shrink-0 text-blue-500" />
                    <span className="truncate">{dir.name}</span>
                  </button>
                ))}
            </div>
          </div>
        </div>
      </ScrollArea>
    </div>
  );

  const centerPaneContent = (
    <section
      aria-label={swt("app.workspaceDirectoryTree")}
      className={cn(
        "flex h-full min-h-0 min-w-0 flex-col overflow-hidden transition-colors",
        dragOver && "bg-cyan-500/5 ring-2 ring-cyan-500/40 ring-inset",
      )}
      onDragOver={(e) => {
        e.preventDefault();
        setDragOver(true);
      }}
      onDragLeave={() => setDragOver(false)}
      onDrop={(e) => {
        e.preventDefault();
        setDragOver(false);
        doUpload(e.dataTransfer.files);
      }}
    >
      {/* Top explorer toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/80 bg-muted/20 px-3 py-2 dark:bg-slate-950/40">
        <div className="flex min-w-0 flex-wrap items-center gap-1 text-xs">
          {path && (
            <Button
              type="button"
              size="icon"
              variant="ghost"
              className="size-7 shrink-0"
              onClick={() => load(parentPath)}
              title={swt("app.workspaceUpDir")}
            >
              <ArrowUpIcon className="size-3.5" />
            </Button>
          )}
          {crumbs.map((c, i) => (
            <React.Fragment key={c.path}>
              {i > 0 && <span className="text-muted-foreground">/</span>}
              <button
                type="button"
                onClick={() => load(c.path)}
                className={cn(
                  "max-w-36 truncate rounded px-1.5 py-0.5 font-mono hover:bg-accent",
                  i === crumbs.length - 1 ? "font-semibold text-foreground" : "text-muted-foreground",
                )}
              >
                {c.name}
              </button>
            </React.Fragment>
          ))}
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <div className="relative w-36 sm:w-44">
            <SearchIcon className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              placeholder={swt("app.workspaceFilterPlaceholder")}
              className="h-7 pl-7 text-xs"
            />
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-7 text-xs"
            onClick={() => setNewFileOpen(true)}
          >
            <FilePlus2Icon className="size-3.5" />
            <span className="hidden sm:inline">{swt("app.workspaceNewFile")}</span>
          </Button>
          <Button type="button" variant="outline" size="sm" className="h-7 text-xs" onClick={() => setMkdirOpen(true)}>
            <FolderPlusIcon className="size-3.5" />
            <span className="hidden sm:inline">{swt("interface.m1121")}</span>
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-7 text-xs"
            onClick={() => uploadRef.current?.click()}
          >
            <UploadIcon className="size-3.5" />
            <span className="hidden sm:inline">{swt("interface.m1122")}</span>
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-7"
            onClick={() => load(path)}
            title={swt("interface.m0225")}
          >
            <RefreshCwIcon className={cn("size-3.5", loading && "animate-spin")} />
          </Button>
          <input ref={uploadRef} type="file" multiple className="hidden" onChange={(e) => doUpload(e.target.files)} />
        </div>
      </div>

      {/* File table + Inline Inspector */}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <div className="max-h-56 min-h-36 shrink-0 overflow-y-auto border-b border-border/80">
          {filteredEntries.length === 0 ? (
            <div className="flex flex-col items-center justify-center gap-1 py-8 text-center text-muted-foreground text-xs">
              <p>{loading ? swt("interface.m0260") : swt("interface.m1125")}</p>
              <p className="text-[11px] opacity-75">{swt("app.workspaceDropHint")}</p>
            </div>
          ) : (
            <div className="divide-y divide-border/50">
              {filteredEntries.map((e) => {
                const isSelected = selectedFile?.path === e.path;
                return (
                  <div
                    key={e.path}
                    className={cn(
                      "group flex min-w-0 items-center gap-2 px-3 py-1.5 transition-colors",
                      isSelected ? "bg-cyan-500/10" : "hover:bg-muted/40",
                    )}
                  >
                    <button
                      type="button"
                      onClick={() => (e.dir ? load(e.path) : openFile(e))}
                      className="flex min-w-0 flex-1 items-center gap-2 text-left"
                    >
                      {e.dir ? (
                        <FolderIcon className="size-4 shrink-0 text-blue-500" />
                      ) : e.name.match(/\.(elf|so|dll|exe|bin|dylib|apk)$/i) ? (
                        <BinaryIcon className="size-4 shrink-0 text-violet-500" />
                      ) : (
                        <FileIcon className="size-4 shrink-0 text-muted-foreground" />
                      )}
                      <span className="min-w-0 flex-1 truncate font-mono text-xs">{e.name}</span>
                    </button>
                    <span className="hidden w-20 shrink-0 text-right font-mono text-[11px] text-muted-foreground sm:inline">
                      {e.dir ? "—" : formatWorkspaceBytes(e.size)}
                    </span>
                    <span className="hidden w-28 shrink-0 text-right font-mono text-[11px] text-muted-foreground xl:inline">
                      {fmtTime(e.mtime)}
                    </span>
                    <div className="flex shrink-0 items-center gap-0.5">
                      {!e.dir && (
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon"
                          className="size-6"
                          title={swt("interface.m1126")}
                          onClick={() =>
                            api
                              .workspaceDownload(e.path)
                              .catch((err) => toast.error(swt("interface.m1127", { p0: (err as Error).message })))
                          }
                        >
                          <DownloadIcon className="size-3.5" />
                        </Button>
                      )}
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        className="size-6 text-destructive"
                        title={swt("interface.m0101")}
                        onClick={() => del(e)}
                      >
                        <Trash2Icon className="size-3.5" />
                      </Button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>

        <div className="min-h-0 flex-1 overflow-hidden">
          <WorkspaceFileInspector
            file={selectedFile}
            content={content}
            dirty={dirty}
            saving={saving}
            loading={fileLoading}
            onContentChange={setContent}
            onSave={saveFile}
            onRevert={() => setContent(originalContent)}
            onDownload={(p) => {
              api
                .workspaceDownload(p)
                .catch((err) => toast.error(swt("interface.m1127", { p0: (err as Error).message })));
            }}
          />
        </div>
      </div>
    </section>
  );

  const rightContextContent = (
    <div className="flex h-full min-h-0 min-w-0 flex-col overflow-hidden bg-card/40">
      <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 border-b border-border/80 px-3 py-2.5">
        <p className="font-mono font-semibold text-[11px] uppercase tracking-wider text-cyan-700 dark:text-cyan-400">
          {swt("app.workspaceLinkedContext")}
        </p>
        {contextData?.stats && (
          <span className="font-mono text-[10px] text-muted-foreground">
            {swt("app.workspaceFilesCount", { count: contextData.stats.file_count })} ·{" "}
            {formatWorkspaceBytes(contextData.stats.total_bytes)}
          </span>
        )}
      </div>
      <ScrollArea className="[&_[data-slot=scroll-area-viewport]>div]:block! min-h-0 min-w-0 flex-1">
        <div className="flex min-w-0 flex-col gap-4 p-3">
          {/* Primary CTAs */}
          <div className="flex min-w-0 flex-col gap-2">
            <Button type="button" size="sm" className="w-full" onClick={() => setCreateTaskOpen(true)}>
              <PlusIcon className="size-3.5 shrink-0" />
              {swt("app.workspaceLaunchTask")}
            </Button>
            <div className="flex min-w-0 flex-wrap gap-2">
              <Button asChild size="sm" variant="outline" className="min-w-[6.75rem] flex-1">
                <Link href={buildMasterDeepLink({ contextTaskId: primaryTaskId, workspace: path })}>
                  <CpuIcon className="size-3.5 shrink-0 text-cyan-600 dark:text-cyan-400" />
                  <span>{swt("app.workspaceAskMaster")}</span>
                </Link>
              </Button>
              <Button asChild size="sm" variant="outline" className="min-w-[6.75rem] flex-1">
                <Link href={buildChatDeepLink({ contextTaskId: primaryTaskId, workspace: path })}>
                  <BotIcon className="size-3.5 shrink-0 text-cyan-600 dark:text-cyan-400" />
                  <span>{swt("app.workspaceNewChat")}</span>
                </Link>
              </Button>
            </div>
          </div>

          {/* Bound Tasks */}
          <div className="flex flex-col gap-2">
            <div className="flex items-center justify-between">
              <span className="font-mono text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">
                {swt("app.workspaceBoundTasks")} ({boundTasks.length})
              </span>
              {contextLoading && <RefreshCwIcon className="size-3 animate-spin text-muted-foreground" />}
            </div>
            {boundTasks.length === 0 ? (
              <p className="rounded-md border border-dashed p-3 text-center text-muted-foreground text-xs">
                {swt("app.workspaceNoBoundTasks")}
              </p>
            ) : (
              boundTasks.map((t) => {
                const kind = normalizeTaskKind(t.task_kind);
                const meta = TASK_KIND_META[kind];
                const canToggle =
                  t.status === "running" || t.status === "paused" || t.status === "created" || t.status === "queued";
                return (
                  <Card key={t.id} className="min-w-0 gap-2 py-2.5">
                    <CardHeader className="min-w-0 px-3 py-0">
                      <div className="flex min-w-0 flex-wrap items-center justify-between gap-1.5">
                        <Link
                          href={buildTaskDetailWorkspaceLink(t.id)}
                          className="min-w-0 flex-1 truncate font-medium text-xs hover:underline"
                          title={taskTitle(t)}
                        >
                          #{t.id} · {taskTitle(t)}
                        </Link>
                        <StatusBadge domain="task" value={t.status} dot className="shrink-0" />
                      </div>
                    </CardHeader>
                    <CardContent className="flex items-center justify-between gap-2 px-3 py-0">
                      <Badge variant="outline" className={cn("font-mono text-[9px]", meta.badgeClass)}>
                        {meta.shortLabel}
                      </Badge>
                      <div className="flex items-center gap-1">
                        {canToggle && (
                          <Button
                            type="button"
                            size="icon"
                            variant="ghost"
                            className="size-6"
                            onClick={() => toggleBoundTask(t)}
                            title={t.status === "paused" ? swt("interface.m0833") : swt("interface.m0151")}
                          >
                            {t.status === "paused" ? <PlayIcon className="size-3" /> : <PauseIcon className="size-3" />}
                          </Button>
                        )}
                        <Button asChild size="icon" variant="ghost" className="size-6">
                          <Link href={buildTaskDetailWorkspaceLink(t.id)} title={swt("interface.m0805")}>
                            <ExternalLinkIcon className="size-3" />
                          </Link>
                        </Button>
                      </div>
                    </CardContent>
                  </Card>
                );
              })
            )}
          </div>

          {/* Linked Chats & Master */}
          <div className="flex flex-col gap-2">
            <span className="font-mono text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">
              {swt("app.workspaceLinkedChats")} ({linkedChats.length})
            </span>
            {linkedChats.length === 0 ? (
              <p className="rounded-md border border-dashed p-3 text-center text-muted-foreground text-xs">
                {swt("app.workspaceNoLinkedChats")}
              </p>
            ) : (
              linkedChats.map((conv) => {
                const isMaster = conv.agent_key === "master";
                const href = isMaster
                  ? buildMasterDeepLink({
                      session: conv.id,
                      contextTaskId: conv.context_task_id ?? primaryTaskId,
                      workspace: path,
                    })
                  : buildChatDeepLink({
                      conversationId: conv.id,
                      contextTaskId: conv.context_task_id ?? primaryTaskId,
                      workspace: path,
                    });
                return (
                  <Link
                    key={conv.id}
                    href={href}
                    className="flex min-w-0 items-center justify-between gap-2 rounded-md border border-border/80 bg-background/60 px-2.5 py-2 transition-colors hover:border-cyan-500/40 hover:bg-muted/50"
                  >
                    <div className="min-w-0 flex-1">
                      <p className="truncate font-medium text-xs">{conv.title || `#${conv.id}`}</p>
                      <p className="mt-0.5 truncate font-mono text-[10px] text-muted-foreground">
                        {conv.agent_key} · #{conv.id}
                      </p>
                    </div>
                    <ExternalLinkIcon className="size-3.5 shrink-0 text-muted-foreground" />
                  </Link>
                );
              })
            )}
          </div>
        </div>
      </ScrollArea>
    </div>
  );

  return (
    <div
      data-content-padding="false"
      className="flex h-[calc(100svh-3rem)] min-w-0 flex-col overflow-hidden p-3 sm:p-4 md:h-[calc(100svh-4rem)] md:p-5"
    >
      {/* Page Title Strip */}
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <HardDriveIcon className="size-4 shrink-0 text-cyan-600 dark:text-cyan-400" />
          <h1 className="truncate font-semibold text-base tracking-tight">{swt("app.workspaceTitle")}</h1>
          {path && (
            <Badge variant="outline" className="hidden max-w-64 truncate font-mono text-[11px] sm:inline-flex">
              /{path}
            </Badge>
          )}
        </div>
        <div className="flex items-center gap-2 lg:hidden">
          <Button type="button" size="sm" onClick={() => setCreateTaskOpen(true)}>
            <PlusIcon className="size-3.5" />
            {swt("app.workspaceLaunchTask")}
          </Button>
        </div>
      </div>

      {/* Desktop 3-pane Resizable IDE */}
      <div className="terminal-panel hidden min-h-0 flex-1 overflow-hidden rounded-lg border lg:block">
        <ResizablePanelGroup orientation="horizontal" className="h-full">
          <ResizablePanel defaultSize="20%" minSize="15%" maxSize="36%">
            {leftRailContent}
          </ResizablePanel>
          <ResizableHandle withHandle />
          <ResizablePanel defaultSize="52%" minSize="32%">
            {centerPaneContent}
          </ResizablePanel>
          <ResizableHandle withHandle />
          <ResizablePanel defaultSize="28%" minSize="22%" maxSize="42%">
            {rightContextContent}
          </ResizablePanel>
        </ResizablePanelGroup>
      </div>

      {/* Mobile / Tablet Responsive Tabs */}
      <Tabs
        value={mobileTab}
        onValueChange={(v) => setMobileTab(v as "files" | "workspaces" | "context")}
        className="flex min-h-0 flex-1 flex-col overflow-hidden lg:hidden"
      >
        <TabsList className="w-full shrink-0">
          <TabsTrigger value="files" className="flex-1 text-xs">
            {swt("app.workspaceDirectoryTree")}
          </TabsTrigger>
          <TabsTrigger value="workspaces" className="flex-1 text-xs">
            {swt("app.workspaceTaskWorkspaces")}
          </TabsTrigger>
          <TabsTrigger value="context" className="flex-1 text-xs">
            {swt("app.workspaceLinkedContext")}
          </TabsTrigger>
        </TabsList>
        <TabsContent value="files" className="terminal-panel mt-2 min-h-0 flex-1 overflow-hidden rounded-lg border">
          {centerPaneContent}
        </TabsContent>
        <TabsContent
          value="workspaces"
          className="terminal-panel mt-2 min-h-0 flex-1 overflow-hidden rounded-lg border"
        >
          {leftRailContent}
        </TabsContent>
        <TabsContent value="context" className="terminal-panel mt-2 min-h-0 flex-1 overflow-hidden rounded-lg border">
          {rightContextContent}
        </TabsContent>
      </Tabs>

      {/* Launch Task Sheet */}
      <TaskCreateSheet
        open={createTaskOpen}
        onOpenChange={setCreateTaskOpen}
        tasks={tasks}
        initialSourceDir={path}
        initialTaskKind={inferredKind}
        renderTrigger={false}
        onCreated={() => {
          loadTasks();
          load(path);
        }}
      />

      {/* New folder */}
      <Dialog open={mkdirOpen} onOpenChange={setMkdirOpen}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>{swt("interface.m1121")}</DialogTitle>
          </DialogHeader>
          <Input
            autoFocus
            value={mkdirName}
            onChange={(e) => setMkdirName(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && doMkdir()}
            placeholder={swt("interface.m1133")}
          />
          <DialogFooter>
            <Button variant="outline" onClick={() => setMkdirOpen(false)}>
              {swt("interface.m0063")}
            </Button>
            <Button onClick={doMkdir} disabled={!mkdirName.trim()}>
              {swt("interface.m0995")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* New file */}
      <Dialog open={newFileOpen} onOpenChange={setNewFileOpen}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>{swt("app.workspaceNewFileTitle")}</DialogTitle>
          </DialogHeader>
          <Input
            autoFocus
            value={newFileName}
            onChange={(e) => setNewFileName(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && doCreateFile()}
            placeholder={swt("app.workspaceNewFilePlaceholder")}
            className="font-mono text-xs"
          />
          <DialogFooter>
            <Button variant="outline" onClick={() => setNewFileOpen(false)}>
              {swt("interface.m0063")}
            </Button>
            <Button onClick={doCreateFile} disabled={!newFileName.trim()}>
              {swt("interface.m0995")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}

export default function WorkspacePage() {
  "use no memo";
  return (
    <React.Suspense fallback={null}>
      <WorkspacePageInner />
    </React.Suspense>
  );
}
