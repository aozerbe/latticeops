"use client";

import * as React from "react";

import Link from "next/link";

import {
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
  MessageSquareIcon,
  RefreshCwIcon,
  Trash2Icon,
  UploadIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { WorkspaceFileInspector } from "@/components/workspace-file-inspector";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import type { Conversation, Task, TaskWorkspace, WorkspaceEntry, WorkspaceFile } from "@/lib/types";
import { cn } from "@/lib/utils";
import {
  buildChatDeepLink,
  buildMasterDeepLink,
  buildWorkspaceHubLink,
  formatWorkspaceBytes,
  resolveTaskWorkspaceRoot,
} from "@/lib/workspace-helpers";

export function WorkspaceTab({ task }: { task: Task }) {
  "use no memo";
  const { t: swt } = useI18n();

  const fallbackRoot = resolveTaskWorkspaceRoot(task);
  const defaultArtifactsRoot = task.id ? `tasks/${task.id}` : "";
  const [sourceRoot, setSourceRoot] = React.useState((task.source_dir ?? "").trim().replace(/^\/+|\/+$/g, ""));
  const [artifactsRoot, setArtifactsRoot] = React.useState(defaultArtifactsRoot);
  const [workspaceRoot, setWorkspaceRoot] = React.useState(fallbackRoot);
  const workspaceRootRef = React.useRef(workspaceRoot);
  workspaceRootRef.current = workspaceRoot;
  const [activeRoot, setActiveRoot] = React.useState(fallbackRoot);
  const activeRootRef = React.useRef(activeRoot);
  activeRootRef.current = activeRoot;
  const [currentPath, setCurrentPath] = React.useState(fallbackRoot);
  const [entries, setEntries] = React.useState<WorkspaceEntry[]>([]);
  const [conversations, setConversations] = React.useState<Conversation[]>([]);
  const [sourceStats, setSourceStats] = React.useState<TaskWorkspace["stats"]>({
    file_count: 0,
    total_bytes: 0,
    binary_count: 0,
  });
  const [artifactsStats, setArtifactsStats] = React.useState<TaskWorkspace["stats"]>({
    file_count: 0,
    total_bytes: 0,
    binary_count: 0,
  });
  const [stats, setStats] = React.useState<TaskWorkspace["stats"]>({
    file_count: 0,
    total_bytes: 0,
    binary_count: 0,
  });
  const [loading, setLoading] = React.useState(true);

  const [selectedFile, setSelectedFile] = React.useState<WorkspaceFile | null>(null);
  const [fileLoading, setFileLoading] = React.useState(false);
  const [content, setContent] = React.useState("");
  const [originalContent, setOriginalContent] = React.useState("");
  const [saving, setSaving] = React.useState(false);

  const [mkdirOpen, setMkdirOpen] = React.useState(false);
  const [mkdirName, setMkdirName] = React.useState("");
  const [newFileOpen, setNewFileOpen] = React.useState(false);
  const [newFileName, setNewFileName] = React.useState("");

  const uploadRef = React.useRef<HTMLInputElement>(null);
  const dirSeqRef = React.useRef(0);
  const dirAbortRef = React.useRef<AbortController | null>(null);
  const fileSeqRef = React.useRef(0);
  const fileAbortRef = React.useRef<AbortController | null>(null);

  React.useEffect(() => {
    return () => {
      dirAbortRef.current?.abort();
      fileAbortRef.current?.abort();
    };
  }, []);

  const loadDir = React.useCallback(
    async (dirPath: string, nextActiveRoot?: string) => {
      dirAbortRef.current?.abort();
      const controller = new AbortController();
      dirAbortRef.current = controller;
      const seq = ++dirSeqRef.current;
      setLoading(true);
      try {
        const cleanDir = dirPath.trim().replace(/^\/+|\/+$/g, "");
        const resolvedActive = (nextActiveRoot ?? activeRootRef.current).trim().replace(/^\/+|\/+$/g, "");
        if (!cleanDir || cleanDir === workspaceRootRef.current || cleanDir === defaultArtifactsRoot) {
          try {
            const tw = await api.taskWorkspace(task.id);
            if (controller.signal.aborted || seq !== dirSeqRef.current) return;
            const root = (tw.workspace_root || fallbackRoot).replace(/^\/+|\/+$/g, "");
            const src = (tw.source_dir || "").replace(/^\/+|\/+$/g, "");
            const art = (tw.artifacts_dir || defaultArtifactsRoot).replace(/^\/+|\/+$/g, "");
            const sStats = tw.stats ?? { file_count: 0, total_bytes: 0, binary_count: 0 };
            const aStats = tw.artifacts_stats ?? sStats;
            workspaceRootRef.current = root;
            setWorkspaceRoot(root);
            setSourceRoot(src);
            setArtifactsRoot(art);
            setSourceStats(sStats);
            setArtifactsStats(aStats);
            setConversations(tw.conversations);

            const wantsArtifacts = Boolean(art && art !== root && (cleanDir === art || resolvedActive === art));
            if (wantsArtifacts) {
              activeRootRef.current = art;
              setActiveRoot(art);
              setCurrentPath(art);
              setEntries(tw.artifacts_entries ?? []);
              setStats(aStats);
            } else {
              activeRootRef.current = root;
              setActiveRoot(root);
              setCurrentPath(root);
              setEntries(tw.entries);
              setStats(sStats);
            }
            return;
          } catch {
            if (controller.signal.aborted || seq !== dirSeqRef.current) return;
            // Fall back to generic workspace listing if /api/tasks/{id}/workspace is not yet available.
          }
        }
        const target = cleanDir || fallbackRoot;
        if (nextActiveRoot) {
          const cleanActive = nextActiveRoot.trim().replace(/^\/+|\/+$/g, "");
          activeRootRef.current = cleanActive;
          setActiveRoot(cleanActive);
        }
        const listing = await api.workspaceList(target);
        if (controller.signal.aborted || seq !== dirSeqRef.current) return;
        setCurrentPath(listing.path);
        setEntries(listing.entries);
        setStats({
          file_count: listing.entries.filter((e) => !e.dir).length,
          total_bytes: listing.entries.reduce((acc, e) => acc + (e.dir ? 0 : e.size), 0),
          binary_count: 0,
        });
      } catch {
        if (controller.signal.aborted || seq !== dirSeqRef.current) return;
        setEntries([]);
      } finally {
        if (!controller.signal.aborted && seq === dirSeqRef.current) {
          setLoading(false);
        }
      }
    },
    [task.id, fallbackRoot, defaultArtifactsRoot],
  );

  // Reset selected file/editor state whenever switching tasks (even when tasks share source_dir).
  // biome-ignore lint/correctness/useExhaustiveDependencies: task.id intentionally clears task-scoped file preview state.
  React.useEffect(() => {
    fileAbortRef.current?.abort();
    fileSeqRef.current += 1;
    setSelectedFile(null);
    setContent("");
    setOriginalContent("");
    setFileLoading(false);
    setSaving(false);
    setEntries([]);
    setConversations([]);
  }, [task.id]);

  React.useEffect(() => {
    activeRootRef.current = fallbackRoot;
    setActiveRoot(fallbackRoot);
    void loadDir(fallbackRoot, fallbackRoot);
  }, [fallbackRoot, loadDir]);

  const openFile = (entry: WorkspaceEntry) => {
    fileAbortRef.current?.abort();
    const controller = new AbortController();
    fileAbortRef.current = controller;
    const seq = ++fileSeqRef.current;
    setFileLoading(true);
    api
      .workspaceRead(entry.path)
      .then((file) => {
        if (controller.signal.aborted || seq !== fileSeqRef.current) return;
        setSelectedFile(file);
        const text = file.content ?? "";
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
        void loadDir(currentPath);
      })
      .catch((err) => toast.error(swt("interface.m0267", { p0: (err as Error).message })))
      .finally(() => setSaving(false));
  };

  const deleteEntry = (entry: WorkspaceEntry) => {
    if (
      !window.confirm(
        swt("interface.m1115", {
          p0: entry.dir ? swt("interface.m1116") : swt("interface.m1117"),
          p1: entry.name,
          p2: entry.dir ? swt("interface.m1118") : "",
        }),
      )
    ) {
      return;
    }
    api
      .workspaceDelete(entry.path)
      .then(() => {
        toast.success(swt("interface.m0700"));
        if (selectedFile?.path === entry.path) {
          setSelectedFile(null);
          setContent("");
          setOriginalContent("");
        }
        void loadDir(currentPath);
      })
      .catch((err) => toast.error(swt("interface.m0379", { p0: (err as Error).message })));
  };

  const handleUpload = (files: FileList | null) => {
    if (!files || files.length === 0) return;
    const target = currentPath || workspaceRoot;
    api
      .workspaceMkdir(target)
      .catch(() => undefined)
      .then(() => api.workspaceUpload(target, Array.from(files)))
      .then((res) => {
        toast.success(swt("interface.m1119", { p0: res.uploaded }));
        void loadDir(target);
      })
      .catch((err) => toast.error(swt("interface.m0704", { p0: (err as Error).message })))
      .finally(() => {
        if (uploadRef.current) uploadRef.current.value = "";
      });
  };

  const createFolder = () => {
    const trimmed = mkdirName.trim();
    if (!trimmed) return;
    const target = currentPath ? `${currentPath}/${trimmed}` : trimmed;
    api
      .workspaceMkdir(target)
      .then(() => {
        toast.success(swt("interface.m1120"));
        setMkdirOpen(false);
        setMkdirName("");
        void loadDir(currentPath);
      })
      .catch((err) => toast.error(swt("interface.m0450", { p0: (err as Error).message })));
  };

  const createFile = () => {
    const trimmed = newFileName.trim().replace(/^\/+/, "");
    if (!trimmed) return;
    const target = currentPath ? `${currentPath}/${trimmed}` : trimmed;
    api
      .workspaceWrite(target, "")
      .then(() => {
        toast.success(swt("app.workspaceFileCreated"));
        setNewFileOpen(false);
        setNewFileName("");
        void loadDir(currentPath);
        openFile({ name: trimmed.split("/").pop() || trimmed, path: target, dir: false, size: 0, mtime: Date.now() });
      })
      .catch((err) => toast.error(swt("interface.m0267", { p0: (err as Error).message })));
  };

  const hasDualRoots = Boolean(sourceRoot && artifactsRoot && sourceRoot !== artifactsRoot);

  const crumbs = React.useMemo(() => {
    const base = (activeRoot || workspaceRoot).replace(/^\/+|\/+$/g, "");
    const cur = currentPath.replace(/^\/+|\/+$/g, "");
    if (!cur || cur === base) {
      return [{ label: base || "/", path: base }];
    }
    const rel = cur.startsWith(`${base}/`) ? cur.slice(base.length + 1) : cur;
    const parts = rel.split("/").filter(Boolean);
    const out = [{ label: base || "/", path: base }];
    let acc = base;
    for (const part of parts) {
      acc = acc ? `${acc}/${part}` : part;
      out.push({ label: part, path: acc });
    }
    return out;
  }, [currentPath, activeRoot, workspaceRoot]);

  const dirty = content !== originalContent;

  return (
    <div className="flex flex-col gap-4">
      {/* Header Toolbar */}
      <Card>
        <CardContent className="flex flex-col gap-2.5 py-3">
          {hasDualRoots && (
            <div className="flex flex-wrap items-center gap-1.5 border-b border-border/60 pb-2.5">
              <button
                type="button"
                onClick={() => {
                  setSelectedFile(null);
                  void loadDir(sourceRoot, sourceRoot);
                }}
                className={cn(
                  "inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 font-mono text-xs transition-colors",
                  activeRoot === sourceRoot
                    ? "border-cyan-500/50 bg-cyan-500/12 font-semibold text-foreground"
                    : "border-border/70 bg-muted/30 text-muted-foreground hover:bg-muted/60 hover:text-foreground",
                )}
              >
                <FolderIcon className="size-3.5 text-cyan-600 dark:text-cyan-400" />
                <span>{swt("app.taskWorkspaceSourceRoot")}</span>
                <span className="max-w-40 truncate text-[10px] opacity-75">({sourceRoot})</span>
                <Badge variant="outline" className="ml-0.5 px-1.5 py-0 font-mono text-[10px]">
                  {sourceStats.file_count}
                </Badge>
              </button>
              <button
                type="button"
                onClick={() => {
                  setSelectedFile(null);
                  void loadDir(artifactsRoot, artifactsRoot);
                }}
                className={cn(
                  "inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 font-mono text-xs transition-colors",
                  activeRoot === artifactsRoot
                    ? "border-cyan-500/50 bg-cyan-500/12 font-semibold text-foreground"
                    : "border-border/70 bg-muted/30 text-muted-foreground hover:bg-muted/60 hover:text-foreground",
                )}
              >
                <HardDriveIcon className="size-3.5 text-violet-600 dark:text-violet-400" />
                <span>{swt("app.taskWorkspaceArtifactsRoot")}</span>
                <span className="max-w-40 truncate text-[10px] opacity-75">({artifactsRoot})</span>
                <Badge variant="outline" className="ml-0.5 px-1.5 py-0 font-mono text-[10px]">
                  {artifactsStats.file_count}
                </Badge>
              </button>
            </div>
          )}
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <HardDriveIcon className="size-4 shrink-0 text-cyan-600 dark:text-cyan-400" />
              <div className="flex min-w-0 flex-wrap items-center gap-1 font-mono text-xs">
                {crumbs.map((c, idx) => (
                  <React.Fragment key={c.path}>
                    {idx > 0 && <span className="text-muted-foreground">/</span>}
                    <button
                      type="button"
                      onClick={() => void loadDir(c.path)}
                      className={cn(
                        "max-w-52 truncate rounded px-1.5 py-0.5 hover:bg-accent",
                        idx === crumbs.length - 1 ? "font-semibold text-foreground" : "text-muted-foreground",
                      )}
                    >
                      {c.label}
                    </button>
                  </React.Fragment>
                ))}
              </div>
              <Badge variant="outline" className="font-mono text-[10px]">
                {swt("app.workspaceFilesCount", { count: stats.file_count })}
              </Badge>
              <Badge variant="outline" className="font-mono text-[10px]">
                {formatWorkspaceBytes(stats.total_bytes)}
              </Badge>
              {stats.binary_count > 0 && (
                <Badge
                  variant="outline"
                  className="border-violet-500/35 bg-violet-500/10 font-mono text-[10px] text-violet-700 dark:text-violet-300"
                >
                  {swt("app.workspaceBinariesCount", { count: stats.binary_count })}
                </Badge>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <Button type="button" size="sm" variant="outline" onClick={() => setNewFileOpen(true)}>
                <FilePlus2Icon className="size-3.5" />
                {swt("app.workspaceNewFile")}
              </Button>
              <Button type="button" size="sm" variant="outline" onClick={() => setMkdirOpen(true)}>
                <FolderPlusIcon className="size-3.5" />
                {swt("interface.m1121")}
              </Button>
              <Button type="button" size="sm" variant="outline" onClick={() => uploadRef.current?.click()}>
                <UploadIcon className="size-3.5" />
                {swt("interface.m1122")}
              </Button>
              <Button asChild size="sm" variant="secondary">
                <Link href={buildWorkspaceHubLink(currentPath || workspaceRoot)}>
                  <ExternalLinkIcon className="size-3.5" />
                  {swt("app.workspaceOpenIDE")}
                </Link>
              </Button>
              <Button
                type="button"
                size="icon"
                variant="ghost"
                className="size-8"
                onClick={() => void loadDir(currentPath)}
                title={swt("interface.m0225")}
              >
                <RefreshCwIcon className={cn("size-4", loading && "animate-spin")} />
              </Button>
              <input
                ref={uploadRef}
                type="file"
                multiple
                className="hidden"
                onChange={(e) => handleUpload(e.target.files)}
              />
            </div>
          </div>
        </CardContent>
      </Card>

      {/* Main Grid: File Explorer + Inspector + Linked Chats */}
      <div className="grid min-w-0 grid-cols-1 gap-4 lg:grid-cols-12">
        {/* File list */}
        <Card className="min-w-0 lg:col-span-4">
          <CardHeader className="border-b py-3">
            <CardTitle className="font-mono text-xs uppercase tracking-wider text-muted-foreground">
              {swt("app.workspaceDirectoryTree")}
            </CardTitle>
          </CardHeader>
          <CardContent className="p-2">
            {loading && entries.length === 0 ? (
              <p className="py-8 text-center text-muted-foreground text-xs">{swt("interface.m0260")}</p>
            ) : entries.length === 0 ? (
              <div className="flex flex-col items-center gap-3 px-4 py-8 text-center">
                <p className="text-muted-foreground text-xs">{swt("app.taskWorkspaceEmpty")}</p>
                <div className="flex flex-wrap items-center justify-center gap-2">
                  <Button type="button" size="sm" variant="outline" onClick={() => uploadRef.current?.click()}>
                    <UploadIcon className="size-3.5" />
                    {swt("interface.m1122")}
                  </Button>
                  {hasDualRoots && activeRoot === sourceRoot && artifactsStats.file_count > 0 && (
                    <Button
                      type="button"
                      size="sm"
                      variant="secondary"
                      onClick={() => {
                        setSelectedFile(null);
                        void loadDir(artifactsRoot, artifactsRoot);
                      }}
                    >
                      <HardDriveIcon className="size-3.5" />
                      {swt("app.taskWorkspaceViewArtifacts", {
                        count: artifactsStats.file_count,
                        dir: artifactsRoot,
                      })}
                    </Button>
                  )}
                </div>
              </div>
            ) : (
              <div className="flex max-h-[30rem] flex-col gap-0.5 overflow-y-auto">
                {entries.map((entry) => {
                  const active = selectedFile?.path === entry.path;
                  return (
                    <div
                      key={entry.path}
                      className={cn(
                        "group flex min-w-0 items-center gap-1.5 rounded-md px-2 py-1.5 transition-colors",
                        active ? "bg-cyan-500/15 text-foreground" : "hover:bg-muted/60",
                      )}
                    >
                      <button
                        type="button"
                        onClick={() => (entry.dir ? void loadDir(entry.path) : openFile(entry))}
                        className="flex min-w-0 flex-1 items-center gap-2 text-left"
                      >
                        {entry.dir ? (
                          <FolderIcon className="size-4 shrink-0 text-blue-500" />
                        ) : entry.name.match(/\.(elf|so|dll|exe|bin|dylib|apk)$/i) ? (
                          <BinaryIcon className="size-4 shrink-0 text-violet-500" />
                        ) : (
                          <FileIcon className="size-4 shrink-0 text-muted-foreground" />
                        )}
                        <span className="min-w-0 flex-1 truncate font-mono text-xs">{entry.name}</span>
                        {!entry.dir && (
                          <span className="shrink-0 font-mono text-[10px] text-muted-foreground">
                            {formatWorkspaceBytes(entry.size)}
                          </span>
                        )}
                      </button>
                      {!entry.dir && (
                        <Button
                          type="button"
                          size="icon"
                          variant="ghost"
                          className="size-6 shrink-0 opacity-70 group-hover:opacity-100"
                          title={swt("interface.m1126")}
                          onClick={() =>
                            api.workspaceDownload(entry.path).catch((err) => toast.error((err as Error).message))
                          }
                        >
                          <DownloadIcon className="size-3" />
                        </Button>
                      )}
                      <Button
                        type="button"
                        size="icon"
                        variant="ghost"
                        className="size-6 shrink-0 text-destructive opacity-70 group-hover:opacity-100"
                        title={swt("interface.m0101")}
                        onClick={() => deleteEntry(entry)}
                      >
                        <Trash2Icon className="size-3" />
                      </Button>
                    </div>
                  );
                })}
              </div>
            )}
          </CardContent>
        </Card>

        {/* Inline File & Binary Inspector */}
        <Card className="min-w-0 overflow-hidden lg:col-span-8">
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
              api.workspaceDownload(p).catch((err) => toast.error((err as Error).message));
            }}
          />
        </Card>
      </div>

      {/* Continue in Chat or Master */}
      <Card>
        <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-3 border-b py-3">
          <CardTitle className="flex items-center gap-2 text-sm">
            <MessageSquareIcon className="size-4 text-cyan-600 dark:text-cyan-400" />
            {swt("app.taskContinueChatTitle")}
          </CardTitle>
          <div className="flex flex-wrap items-center gap-2">
            <Button asChild size="sm" variant="outline">
              <Link href={buildMasterDeepLink({ contextTaskId: task.id, workspace: workspaceRoot })}>
                <CpuIcon className="size-3.5 text-cyan-600 dark:text-cyan-400" />
                {swt("app.workspaceAskMaster")}
              </Link>
            </Button>
            <Button asChild size="sm" variant="outline">
              <Link href={buildChatDeepLink({ contextTaskId: task.id, workspace: workspaceRoot })}>
                <BotIcon className="size-3.5 text-cyan-600 dark:text-cyan-400" />
                {swt("app.workspaceNewChat")}
              </Link>
            </Button>
          </div>
        </CardHeader>
        <CardContent className="pt-3">
          {conversations.length === 0 ? (
            <p className="text-muted-foreground text-xs">{swt("app.workspaceNoLinkedChats")}</p>
          ) : (
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
              {conversations.map((conv) => {
                const isMaster = conv.agent_key === "master";
                const href = isMaster
                  ? buildMasterDeepLink({ session: conv.id, contextTaskId: task.id, workspace: workspaceRoot })
                  : buildChatDeepLink({ conversationId: conv.id, contextTaskId: task.id, workspace: workspaceRoot });
                return (
                  <Link
                    key={conv.id}
                    href={href}
                    className="flex min-w-0 items-center justify-between gap-2 rounded-lg border border-border/80 bg-card/50 p-2.5 transition-colors hover:border-cyan-500/40 hover:bg-muted/50"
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
              })}
            </div>
          )}
        </CardContent>
      </Card>

      {/* New Folder Dialog */}
      <Dialog open={mkdirOpen} onOpenChange={setMkdirOpen}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>{swt("interface.m1121")}</DialogTitle>
          </DialogHeader>
          <Input
            autoFocus
            value={mkdirName}
            onChange={(e) => setMkdirName(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && createFolder()}
            placeholder={swt("interface.m1133")}
          />
          <DialogFooter>
            <Button variant="outline" onClick={() => setMkdirOpen(false)}>
              {swt("interface.m0063")}
            </Button>
            <Button onClick={createFolder} disabled={!mkdirName.trim()}>
              {swt("interface.m0995")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* New File Dialog */}
      <Dialog open={newFileOpen} onOpenChange={setNewFileOpen}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>{swt("app.workspaceNewFileTitle")}</DialogTitle>
          </DialogHeader>
          <Input
            autoFocus
            value={newFileName}
            onChange={(e) => setNewFileName(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && createFile()}
            placeholder={swt("app.workspaceNewFilePlaceholder")}
            className="font-mono text-xs"
          />
          <DialogFooter>
            <Button variant="outline" onClick={() => setNewFileOpen(false)}>
              {swt("interface.m0063")}
            </Button>
            <Button onClick={createFile} disabled={!newFileName.trim()}>
              {swt("interface.m0995")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
