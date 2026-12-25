import type { Task, TaskKind, WorkspaceEntry } from "./types.ts";

export interface TaskKindMeta {
  kind: TaskKind;
  label: string;
  shortLabel: string;
  description: string;
  defaultCoverageEnabled: boolean;
  highlightWorkspace: boolean;
  badgeClass: string;
}

export const TASK_KIND_ORDER: readonly TaskKind[] = ["pentest", "reverse_engineering", "source_audit", "general"];

export const TASK_KIND_META: Record<TaskKind, TaskKindMeta> = {
  pentest: {
    kind: "pentest",
    label: "Pentest",
    shortLabel: "PENTEST",
    description: "Authorized web, API, or network security assessment with asset discovery and coverage tracking.",
    defaultCoverageEnabled: true,
    highlightWorkspace: false,
    badgeClass: "border-cyan-500/35 bg-cyan-500/10 text-cyan-800 dark:text-cyan-300",
  },
  reverse_engineering: {
    kind: "reverse_engineering",
    label: "Reverse Engineering / Binary",
    shortLabel: "BIN / RE",
    description: "Binary analysis, firmware unpacking, ELF/PE/Mach-O disassembly, and exploit research.",
    defaultCoverageEnabled: false,
    highlightWorkspace: true,
    badgeClass: "border-violet-500/35 bg-violet-500/10 text-violet-800 dark:text-violet-300",
  },
  source_audit: {
    kind: "source_audit",
    label: "Source Audit",
    shortLabel: "SRC AUDIT",
    description: "White-box code review, static analysis, and vulnerability verification against a codebase folder.",
    defaultCoverageEnabled: false,
    highlightWorkspace: true,
    badgeClass: "border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300",
  },
  general: {
    kind: "general",
    label: "General",
    shortLabel: "GENERAL",
    description: "Flexible operational task without domain-specific coverage assumptions.",
    defaultCoverageEnabled: false,
    highlightWorkspace: false,
    badgeClass: "border-border bg-muted/70 text-muted-foreground",
  },
};

export function normalizeTaskKind(kind?: string | null): TaskKind {
  if (kind === "reverse_engineering" || kind === "source_audit" || kind === "general" || kind === "pentest") {
    return kind;
  }
  return "pentest";
}

export function slugifyWorkspaceName(raw: string, fallback = "task"): string {
  const cleaned = raw
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48);
  return cleaned || fallback;
}

export function defaultWorkspaceDirForName(name: string): string {
  return `workspaces/${slugifyWorkspaceName(name, `proj-${Date.now().toString(36)}`)}`;
}

export function resolveTaskWorkspaceRoot(task: Pick<Task, "id" | "source_dir">): string {
  const src = (task.source_dir ?? "").trim().replace(/^\/+|\/+$/g, "");
  if (src) return src;
  return task.id ? `tasks/${task.id}` : "";
}

export function buildMasterDeepLink(opts: {
  contextTaskId?: string | number | null;
  workspace?: string;
  session?: string | number | null;
}): string {
  const params = new URLSearchParams();
  if (opts.session != null && String(opts.session).trim() !== "") {
    params.set("session", String(opts.session));
  }
  if (opts.contextTaskId != null && String(opts.contextTaskId).trim() !== "" && Number(opts.contextTaskId) > 0) {
    params.set("context_task_id", String(opts.contextTaskId));
  }
  if (opts.workspace?.trim()) {
    params.set("workspace", opts.workspace.trim());
  }
  const qs = params.toString();
  return qs ? `/master?${qs}` : "/master";
}

export function buildChatDeepLink(opts: {
  contextTaskId?: string | number | null;
  workspace?: string;
  conversationId?: string | number | null;
}): string {
  const params = new URLSearchParams();
  if (opts.conversationId != null && String(opts.conversationId).trim() !== "") {
    params.set("c", String(opts.conversationId));
  }
  if (opts.contextTaskId != null && String(opts.contextTaskId).trim() !== "" && Number(opts.contextTaskId) > 0) {
    params.set("context_task_id", String(opts.contextTaskId));
  }
  if (opts.workspace?.trim()) {
    params.set("workspace", opts.workspace.trim());
  }
  const qs = params.toString();
  return qs ? `/chat?${qs}` : "/chat";
}

export function buildTaskDetailWorkspaceLink(taskId: string | number, tab = "workspace"): string {
  const params = new URLSearchParams({ id: String(taskId), tab });
  return `/function/tasks/detail?${params.toString()}`;
}

export function buildWorkspaceHubLink(path: string): string {
  const clean = path.trim().replace(/^\/+|\/+$/g, "");
  return clean ? `/function/workspace?path=${encodeURIComponent(clean)}` : "/function/workspace";
}

export function formatWorkspaceBytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0 B";
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`;
  return `${(n / 1024 / 1024 / 1024).toFixed(1)} GB`;
}

const BINARY_EXTS = new Set([".elf", ".so", ".dll", ".exe", ".bin", ".dylib", ".apk", ".o", ".a", ".ko", ".img"]);
const SOURCE_EXTS = new Set([
  ".go",
  ".py",
  ".ts",
  ".tsx",
  ".js",
  ".jsx",
  ".rs",
  ".c",
  ".cpp",
  ".cc",
  ".h",
  ".hpp",
  ".php",
  ".java",
  ".rb",
]);

export function inferTaskKindFromEntries(entries: Pick<WorkspaceEntry, "name" | "dir">[]): TaskKind {
  let hasBinary = false;
  let hasSource = false;
  for (const entry of entries) {
    if (entry.dir) continue;
    const dot = entry.name.lastIndexOf(".");
    const ext = dot >= 0 ? entry.name.slice(dot).toLowerCase() : "";
    if (BINARY_EXTS.has(ext) || (!ext && !entry.name.startsWith("."))) {
      if (BINARY_EXTS.has(ext)) hasBinary = true;
    }
    if (SOURCE_EXTS.has(ext)) hasSource = true;
  }
  if (hasBinary) return "reverse_engineering";
  if (hasSource) return "source_audit";
  return "pentest";
}
