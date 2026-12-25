"use client";

import * as React from "react";

import Link from "next/link";

import {
  BinaryIcon,
  ChevronRightIcon,
  FileCode2Icon,
  FolderIcon,
  FolderPlusIcon,
  LayersIcon,
  Loader2Icon,
  PaperclipIcon,
  PlusIcon,
  ShieldAlertIcon,
  ShieldCheckIcon,
  TargetIcon,
  Trash2Icon,
  TriangleAlertIcon,
} from "lucide-react";
import { toast } from "sonner";

import { AssetInterceptRulesEditor } from "@/components/asset-intercept-rules-editor";
import { StatusBadge } from "@/components/status-badge";
import { TaskLLMProfileChain } from "@/components/task-llm-profile-chain";
import { TaskTemplateControls } from "@/components/task-template-controls";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  Combobox,
  ComboboxChip,
  ComboboxChips,
  ComboboxChipsInput,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxItem,
  ComboboxList,
  ComboboxValue,
} from "@/components/ui/combobox";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { useI18n } from "@/i18n";
import { translate as swt } from "@/i18n/runtime";
import { api } from "@/lib/api";
import type {
  AssetInterceptRuleInput,
  ChatAttachment,
  Company,
  LLMProfile,
  Task,
  TaskCategory,
  TaskKind,
  VPNStatus,
  WorkspaceEntry,
} from "@/lib/types";
import { cn } from "@/lib/utils";
import {
  defaultWorkspaceDirForName,
  formatWorkspaceBytes,
  TASK_KIND_META,
  TASK_KIND_ORDER,
} from "@/lib/workspace-helpers";

const MAX_SOURCE_TASKS = 8;

const UPLOAD_MARKER = swt("interface.m0816");

function appendUploads(desc: string, atts: ChatAttachment[]): string {
  const bullets = atts.map((a) => `- ${a.abs ?? a.path} (${formatWorkspaceBytes(a.size)})`).join("\n");
  if (desc.includes(UPLOAD_MARKER)) {
    return `${desc.replace(/\s*$/, "")}\n${bullets}\n`;
  }
  const head = desc.trim() ? `${desc.replace(/\s*$/, "")}\n\n` : "";
  return swt("interface.m0817", { p0: head, p1: UPLOAD_MARKER, p2: bullets });
}

function SourceTaskPicker({
  tasks,
  value,
  onValueChange,
  portalContainer,
}: {
  tasks: Task[];
  value: string[];
  onValueChange: (value: string[]) => void;
  portalContainer?: React.RefObject<HTMLElement | null>;
}) {
  "use no memo";
  const { t: swt } = useI18n();

  const tasksByID = React.useMemo(() => new Map(tasks.map((task) => [task.id, task])), [tasks]);
  const taskIDs = React.useMemo(() => tasks.map((task) => task.id), [tasks]);
  const atLimit = value.length >= MAX_SOURCE_TASKS;

  const handleValueChange = (next: string[]) => {
    onValueChange(next.slice(0, MAX_SOURCE_TASKS));
  };

  return (
    <Combobox
      items={taskIDs}
      itemToStringValue={(taskID) => {
        const task = tasksByID.get(taskID);
        return task ? `${task.id} ${task.description} ${task.goal}` : taskID;
      }}
      multiple
      value={value}
      onValueChange={handleValueChange}
    >
      <ComboboxChips>
        <ComboboxValue>
          {value.map((taskID) => (
            <ComboboxChip key={taskID}>#{taskID}</ComboboxChip>
          ))}
        </ComboboxValue>
        <ComboboxChipsInput
          id="source-tasks"
          placeholder={atLimit ? swt("interface.m0973", { p0: MAX_SOURCE_TASKS }) : swt("interface.m0974")}
          disabled={atLimit}
        />
      </ComboboxChips>
      <ComboboxContent portalContainer={portalContainer}>
        <ComboboxEmpty>{swt("interface.m0975")}</ComboboxEmpty>
        <ComboboxList>
          {(taskID) => {
            const task = tasksByID.get(taskID);
            return (
              <ComboboxItem key={taskID} value={taskID} disabled={atLimit && !value.includes(taskID)}>
                <div className="flex min-w-0 flex-1 items-center gap-2">
                  <div className="min-w-0 flex-1">
                    <p className="truncate font-medium text-sm">
                      #{taskID} · {task?.description ?? swt("interface.m0976")}
                    </p>
                    {task?.goal && <p className="truncate text-muted-foreground text-xs">{task.goal}</p>}
                  </div>
                  {task && <StatusBadge domain="task" value={task.status} />}
                </div>
              </ComboboxItem>
            );
          }}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  );
}

function CategoryPicker({
  categories,
  value,
  onValueChange,
  onCategoryCreated,
  portalContainer,
}: {
  categories: TaskCategory[];
  value?: number;
  onValueChange: (categoryID?: number) => void;
  onCategoryCreated: () => void;
  portalContainer?: React.RefObject<HTMLElement | null>;
}) {
  "use no memo";
  const { t: swt } = useI18n();

  const [inputValue, setInputValue] = React.useState("");
  const [creating, setCreating] = React.useState(false);
  const [localExtra, setLocalExtra] = React.useState<TaskCategory[]>([]);

  const allCategories = React.useMemo(() => {
    const byID = new Map<number, TaskCategory>();
    for (const category of categories) byID.set(category.id, category);
    for (const category of localExtra) if (!byID.has(category.id)) byID.set(category.id, category);
    return [...byID.values()];
  }, [categories, localExtra]);

  const byID = React.useMemo(() => new Map(allCategories.map((c) => [String(c.id), c])), [allCategories]);
  const categoryIDs = React.useMemo(() => allCategories.map((c) => String(c.id)), [allCategories]);
  const selectedIDs = value != null ? [String(value)] : [];

  const trimmed = inputValue.trim();
  const lower = trimmed.toLowerCase();
  const matchCount = trimmed
    ? allCategories.filter((c) => c.name.toLowerCase().includes(lower)).length
    : allCategories.length;

  const createAndSelect = async () => {
    if (!trimmed || creating) return;
    const existing = allCategories.find((c) => c.name.toLowerCase() === lower);
    if (existing) {
      onValueChange(existing.id);
      setInputValue("");
      return;
    }
    setCreating(true);
    try {
      const created = await api.createTaskCategory(trimmed);
      setLocalExtra((prev) => [...prev, created]);
      onValueChange(created.id);
      setInputValue("");
      onCategoryCreated();
      toast.success(swt("interface.m0977", { p0: created.name }));
    } catch (e) {
      toast.error(swt("interface.m0978", { p0: (e as Error).message }));
    } finally {
      setCreating(false);
    }
  };

  return (
    <Combobox
      items={categoryIDs}
      itemToStringValue={(id) => byID.get(id)?.name ?? id}
      multiple
      value={selectedIDs}
      onValueChange={(next: string[]) => {
        const last = next[next.length - 1];
        onValueChange(last ? Number(last) : undefined);
        setInputValue("");
      }}
      inputValue={inputValue}
      onInputValueChange={setInputValue}
    >
      <ComboboxChips>
        <ComboboxValue>
          {selectedIDs.map((id) => (
            <ComboboxChip key={id}>{byID.get(id)?.name ?? swt("interface.m0979")}</ComboboxChip>
          ))}
        </ComboboxValue>
        <ComboboxChipsInput
          id="task-category"
          placeholder={selectedIDs.length ? "" : swt("interface.m0980")}
          onKeyDown={(e) => {
            if (e.key === "Enter" && matchCount === 0 && trimmed) {
              e.preventDefault();
              void createAndSelect();
            }
          }}
        />
      </ComboboxChips>
      <ComboboxContent portalContainer={portalContainer}>
        <ComboboxList>
          {(id: string) => (
            <ComboboxItem key={id} value={id}>
              {byID.get(id)?.name ?? id}
            </ComboboxItem>
          )}
        </ComboboxList>
        {matchCount === 0 &&
          (trimmed ? (
            <button
              type="button"
              disabled={creating}
              onClick={() => void createAndSelect()}
              className="flex w-full items-center gap-2 px-2 py-2 text-left text-sm hover:bg-accent hover:text-accent-foreground disabled:opacity-50"
            >
              {creating ? <Spinner className="size-4" /> : <PlusIcon className="size-4" />}
              {swt("interface.m0981")}
              {trimmed}”
            </button>
          ) : (
            <div className="px-2 py-2 text-muted-foreground text-sm">{swt("interface.m0982")}</div>
          ))}
      </ComboboxContent>
    </Combobox>
  );
}

const COMPANY_SCOPE_LABELS: Record<string, string> = {
  get domain() {
    return swt("interface.m0232");
  },
  get host() {
    return swt("interface.m2883");
  },
  ip: "IP",
  cidr: "CIDR",
  icp: "ICP",
  get keyword() {
    return swt("interface.m0599");
  },
};

function companyScopeSummary(company: Company): string {
  const rows = company.scope ?? [];
  if (rows.length === 0) return swt("interface.m0983");
  const preview = rows.slice(0, 3).map((row) => {
    const value = row.raw || row.value || row.domain || row.net || "";
    return `${COMPANY_SCOPE_LABELS[row.kind] ?? row.kind}: ${value}`;
  });
  return `${preview.join(" · ")}${rows.length > preview.length ? swt("interface.m0984", { p0: rows.length - preview.length }) : ""}`;
}

function CompanyPicker({
  companies,
  value,
  onValueChange,
  portalContainer,
}: {
  companies: Company[];
  value: number[];
  onValueChange: (value: number[]) => void;
  portalContainer?: React.RefObject<HTMLElement | null>;
}) {
  "use no memo";
  const { t: swt } = useI18n();

  const companiesByID = React.useMemo(
    () => new Map(companies.map((company) => [String(company.id), company])),
    [companies],
  );
  const companyIDs = React.useMemo(() => companies.map((company) => String(company.id)), [companies]);
  const selectedIDs = React.useMemo(() => value.map(String), [value]);

  return (
    <Combobox
      items={companyIDs}
      itemToStringValue={(companyID) => {
        const company = companiesByID.get(companyID);
        return company ? `${company.name} ${companyScopeSummary(company)}` : companyID;
      }}
      multiple
      value={selectedIDs}
      onValueChange={(next) => onValueChange(next.map(Number).filter(Number.isFinite))}
    >
      <ComboboxChips>
        <ComboboxValue>
          {selectedIDs.map((companyID) => (
            <ComboboxChip key={companyID}>
              {companiesByID.get(companyID)?.name ?? swt("interface.m0597", { p0: companyID })}
            </ComboboxChip>
          ))}
        </ComboboxValue>
        <ComboboxChipsInput id="task-companies" placeholder={swt("interface.m0985")} />
      </ComboboxChips>
      <ComboboxContent portalContainer={portalContainer}>
        <ComboboxEmpty>{swt("interface.m0986")}</ComboboxEmpty>
        <ComboboxList>
          {(companyID) => {
            const company = companiesByID.get(companyID);
            return (
              <ComboboxItem key={companyID} value={companyID}>
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="min-w-0 flex-1 truncate font-medium">
                      {company?.name ?? swt("interface.m0597", { p0: companyID })}
                    </span>
                    <span className="shrink-0 text-muted-foreground text-xs tabular-nums">
                      {company?.asset_count ?? 0} {swt("interface.m0987")}
                    </span>
                  </div>
                  {company && (
                    <span className="truncate text-muted-foreground text-xs" title={companyScopeSummary(company)}>
                      {companyScopeSummary(company)}
                    </span>
                  )}
                </div>
              </ComboboxItem>
            );
          }}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  );
}

function kindIcon(kind: TaskKind) {
  switch (kind) {
    case "reverse_engineering":
      return BinaryIcon;
    case "source_audit":
      return FileCode2Icon;
    case "general":
      return LayersIcon;
    default:
      return TargetIcon;
  }
}

type WorkspaceMode = "auto" | "new" | "existing";

export function TaskCreateSheet({
  open,
  onOpenChange: setOpen,
  tasks: externalTasks,
  categories: externalCategories,
  onCreated,
  onCategoriesChanged,
  initialSourceDir,
  initialTaskKind,
  renderTrigger = true,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  tasks?: Task[];
  categories?: TaskCategory[];
  onCreated: (created?: Task) => void;
  onCategoriesChanged?: () => void;
  initialSourceDir?: string;
  initialTaskKind?: TaskKind;
  renderTrigger?: boolean;
}) {
  "use no memo";
  const { t: swt } = useI18n();

  const [modelMissing, setModelMissing] = React.useState(false);
  const [vpnStatus, setVpnStatus] = React.useState<VPNStatus | null>(null);

  const [taskKind, setTaskKind] = React.useState<TaskKind>(initialTaskKind ?? "pentest");
  const [workspaceMode, setWorkspaceMode] = React.useState<WorkspaceMode>(initialSourceDir ? "existing" : "auto");
  const [sourceDir, setSourceDir] = React.useState(initialSourceDir ?? "");
  const [sourceDirTouched, setSourceDirTouched] = React.useState(Boolean(initialSourceDir));
  const [uploadedToSourceDir, setUploadedToSourceDir] = React.useState(false);
  const [sourceDirBrowsePath, setSourceDirBrowsePath] = React.useState("");
  const [browseEntries, setBrowseEntries] = React.useState<WorkspaceEntry[]>([]);
  const [browseOpen, setBrowseOpen] = React.useState(false);
  const [browseLoading, setBrowseLoading] = React.useState(false);

  const [name, setName] = React.useState("");
  const [categoryID, setCategoryID] = React.useState<number | undefined>(undefined);
  const [description, setDescription] = React.useState("");
  const [goal, setGoal] = React.useState("");
  const [selectedTemplateID, setSelectedTemplateID] = React.useState<number | null>(null);

  const [localTasks, setLocalTasks] = React.useState<Task[]>([]);
  const [localCategories, setLocalCategories] = React.useState<TaskCategory[]>([]);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [companies, setCompanies] = React.useState<Company[]>([]);

  const [sourceTaskIDs, setSourceTaskIDs] = React.useState<string[]>([]);
  const [companyIDs, setCompanyIDs] = React.useState<number[]>([]);
  const [llmProfileIDs, setLLMProfileIDs] = React.useState<string[]>([]);
  const [constraints, setConstraints] = React.useState<{ id: string; kind: "allow" | "deny"; text: string }[]>([]);
  const [constraintKind, setConstraintKind] = React.useState<"allow" | "deny">("deny");
  const [constraintText, setConstraintText] = React.useState("");
  const [destructiveAllowed, setDestructiveAllowed] = React.useState(false);
  const [scannersAllowed, setScannersAllowed] = React.useState(true);
  const [reviewPolicy, setReviewPolicy] = React.useState("");

  const [creating, setCreating] = React.useState(false);
  const [timeoutMin, setTimeoutMin] = React.useState("");
  const [heartbeatMin, setHeartbeatMin] = React.useState("10");
  const [seedFirstIntent, setSeedFirstIntent] = React.useState(false);
  const [coverageEnabled, setCoverageEnabled] = React.useState(
    TASK_KIND_META[initialTaskKind ?? "pentest"].defaultCoverageEnabled,
  );
  const [coverageTouched, setCoverageTouched] = React.useState(false);
  const [interceptRules, setInterceptRules] = React.useState<AssetInterceptRuleInput[]>([]);

  const [uploading, setUploading] = React.useState(false);
  const [uploadCount, setUploadCount] = React.useState(0);
  const [uploadedNames, setUploadedNames] = React.useState<string[]>([]);
  const draftIdRef = React.useRef<string>("");
  const fileInputRef = React.useRef<HTMLInputElement>(null);
  const sheetContentRef = React.useRef<HTMLDivElement>(null);
  const appliedDeepLinkRef = React.useRef<boolean>(false);
  const coverageTouchedRef = React.useRef<boolean>(coverageTouched);
  coverageTouchedRef.current = coverageTouched;

  const tasks = externalTasks ?? localTasks;
  const categories = externalCategories ?? localCategories;

  React.useEffect(() => {
    if (!open) return;
    let applied = false;
    if (initialSourceDir !== undefined) {
      const clean = initialSourceDir.trim().replace(/^\/+|\/+$/g, "");
      if (clean) {
        setWorkspaceMode("existing");
        setSourceDir(clean);
        setSourceDirTouched(true);
        applied = true;
      }
    }
    if (initialTaskKind) {
      setTaskKind(initialTaskKind);
      if (!coverageTouchedRef.current) {
        setCoverageEnabled(TASK_KIND_META[initialTaskKind].defaultCoverageEnabled);
      }
      applied = true;
    }
    if (applied) {
      appliedDeepLinkRef.current = true;
    } else if (appliedDeepLinkRef.current) {
      appliedDeepLinkRef.current = false;
      setTaskKind("pentest");
      setWorkspaceMode("auto");
      setSourceDir("");
      setSourceDirTouched(false);
      if (!coverageTouchedRef.current) {
        setCoverageEnabled(TASK_KIND_META.pentest.defaultCoverageEnabled);
      }
    }
  }, [open, initialSourceDir, initialTaskKind]);

  React.useEffect(() => {
    if (!open) return;
    api
      .stats()
      .then((stats) => setModelMissing(!stats.llm_configured))
      .catch(() => setModelMissing(false));
    api
      .vpnStatus()
      .then(setVpnStatus)
      .catch(() => setVpnStatus(null));
    if (!externalTasks) {
      api
        .tasks()
        .then((r) => setLocalTasks(r.tasks))
        .catch(() => setLocalTasks([]));
    }
    if (!externalCategories) {
      api
        .taskCategories()
        .then(setLocalCategories)
        .catch(() => setLocalCategories([]));
    }
  }, [open, externalTasks, externalCategories]);

  React.useEffect(() => {
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => setProfiles([]));
    api
      .companies()
      .then(setCompanies)
      .catch(() => setCompanies([]));
  }, []);

  const loadWorkspaceDirs = React.useCallback((dir: string) => {
    setBrowseLoading(true);
    api
      .workspaceList(dir)
      .then((res) => {
        setSourceDirBrowsePath(res.path);
        setBrowseEntries(res.entries.filter((e) => e.dir));
      })
      .catch((err) => toast.error((err as Error).message))
      .finally(() => setBrowseLoading(false));
  }, []);

  function selectTaskKind(kind: TaskKind) {
    setTaskKind(kind);
    const meta = TASK_KIND_META[kind];
    if (!coverageTouched) {
      setCoverageEnabled(meta.defaultCoverageEnabled);
    }
    if (meta.highlightWorkspace && workspaceMode === "auto" && !sourceDir.trim()) {
      setWorkspaceMode("new");
      setSourceDir(defaultWorkspaceDirForName(name || kind));
      setSourceDirTouched(false);
    } else if (workspaceMode === "new" && !sourceDirTouched && !uploadedToSourceDir) {
      setSourceDir(defaultWorkspaceDirForName(name || kind));
    }
  }

  function addConstraint() {
    const trimmed = constraintText.trim();
    if (!trimmed) return;
    setConstraints((prev) => [
      ...prev,
      { id: `${Date.now().toString(36)}-${prev.length}`, kind: constraintKind, text: trimmed },
    ]);
    setConstraintText("");
  }

  async function pickFiles(files: FileList | null) {
    if (!files || files.length === 0) return;
    const picked = Array.from(files);
    setUploading(true);
    try {
      const targetFolder = workspaceMode === "auto" ? "" : sourceDir.trim().replace(/^\/+|\/+$/g, "");
      if (targetFolder) {
        await api.workspaceMkdir(targetFolder).catch(() => undefined);
        const res = await api.workspaceUpload(targetFolder, picked);
        setUploadedToSourceDir(true);
        const atts: ChatAttachment[] = picked.map((f) => ({
          name: f.name,
          path: `${targetFolder}/${f.name}`,
          size: f.size,
        }));
        setDescription((prev) => appendUploads(prev, atts));
        setUploadCount((n) => n + (res.uploaded || picked.length));
        setUploadedNames((prev) => [...prev, ...picked.map((f) => `${targetFolder}/${f.name}`)]);
      } else {
        if (!draftIdRef.current) {
          draftIdRef.current =
            globalThis.crypto?.randomUUID?.() ??
            `d${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`;
        }
        const r = await api.chatUpload("staging", draftIdRef.current, picked);
        setDescription((prev) => appendUploads(prev, r.attachments));
        setUploadCount((n) => n + r.attachments.length);
        setUploadedNames((prev) => [...prev, ...r.attachments.map((a) => a.name)]);
      }
    } catch (e) {
      toast.error(swt("interface.m0079") + (e as Error).message);
    } finally {
      setUploading(false);
      if (fileInputRef.current) fileInputRef.current.value = "";
    }
  }

  async function createTask() {
    if (!description.trim() || !goal.trim()) {
      toast.error(swt("interface.m1024"));
      return;
    }
    if (sourceTaskIDs.length > MAX_SOURCE_TASKS) {
      toast.error(swt("interface.m1025", { p0: MAX_SOURCE_TASKS }));
      return;
    }
    setCreating(true);
    try {
      const resolvedSourceDir =
        workspaceMode === "auto"
          ? ""
          : (sourceDir.trim() || defaultWorkspaceDirForName(name || taskKind)).replace(/^\/+|\/+$/g, "");
      if (workspaceMode === "new" && resolvedSourceDir) {
        await api.workspaceMkdir(resolvedSourceDir).catch(() => undefined);
      }
      const timeoutSec = Math.max(0, Math.floor(Number(timeoutMin) || 0)) * 60;
      const heartbeatSec = Math.max(10, Math.floor(Number(heartbeatMin) || 10)) * 60;
      const created = await api.createTask({
        name: name.trim(),
        categoryId: categoryID,
        description: description.trim(),
        goal: goal.trim(),
        taskKind,
        sourceDir: resolvedSourceDir || undefined,
        constraints: constraints.map((c) => ({ kind: c.kind, text: c.text })),
        destructiveAllowed,
        scannersAllowed,
        reviewPolicy: reviewPolicy.trim() || undefined,
        llmProfileIds: llmProfileIDs.map(Number),
        sourceTaskIds: sourceTaskIDs,
        companyIds: companyIDs,
        timeoutSeconds: timeoutSec,
        seedFirstIntent,
        planHeartbeatSeconds: heartbeatSec,
        coverageEnabled,
        interceptRules: interceptRules
          .map((r) => ({ ...r, pattern: r.pattern.trim() }))
          .filter((r) => r.pattern !== ""),
      });
      toast.success(swt("interface.m1026"));
      setName("");
      setCategoryID(undefined);
      setDescription("");
      setGoal("");
      setSelectedTemplateID(null);
      setSourceTaskIDs([]);
      setCompanyIDs([]);
      setLLMProfileIDs([]);
      setConstraints([]);
      setConstraintKind("deny");
      setConstraintText("");
      setDestructiveAllowed(false);
      setScannersAllowed(true);
      setReviewPolicy("");
      setTimeoutMin("");
      setHeartbeatMin("10");
      setSeedFirstIntent(false);
      setCoverageTouched(false);
      setCoverageEnabled(TASK_KIND_META.pentest.defaultCoverageEnabled);
      setTaskKind("pentest");
      setWorkspaceMode("auto");
      setSourceDir("");
      setSourceDirTouched(false);
      setUploadedToSourceDir(false);
      appliedDeepLinkRef.current = false;
      setInterceptRules([]);
      setUploadCount(0);
      setUploadedNames([]);
      draftIdRef.current = "";
      setOpen(false);
      onCreated(created);
    } catch (e) {
      toast.error(swt("interface.m1027") + (e as Error).message);
    } finally {
      setCreating(false);
    }
  }

  const kindMeta = TASK_KIND_META[taskKind];
  const hideScopeNoiseByDefault = taskKind === "reverse_engineering" || taskKind === "general";

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      {renderTrigger && (
        <SheetTrigger asChild>
          <Button size="sm" className="order-first sm:order-none">
            <PlusIcon /> {swt("interface.m1028")}
          </Button>
        </SheetTrigger>
      )}
      <SheetContent
        ref={sheetContentRef}
        side="right"
        className="w-full! max-w-none! gap-0 p-0 sm:w-[48vw]! sm:max-w-[52rem]!"
      >
        <SheetHeader className="border-b p-6">
          <SheetTitle>{swt("interface.m1028")}</SheetTitle>
          <SheetDescription>{swt("interface.m1029")}</SheetDescription>
        </SheetHeader>

        <div className="flex-1 overflow-y-auto p-6">
          <div className="grid gap-5">
            {modelMissing ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertTitle>{swt("app.noModelTitle")}</AlertTitle>
                <AlertDescription>
                  {swt("app.noModelHelp")}{" "}
                  <Link href="/system/llm" className="font-medium text-foreground underline underline-offset-4">
                    {swt("app.setupModelAction")}
                  </Link>
                </AlertDescription>
              </Alert>
            ) : null}

            {vpnStatus?.enabled ? (
              <div
                className={cn(
                  "flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs",
                  vpnStatus.ready
                    ? "border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300"
                    : "border-red-500/40 bg-red-500/10 text-red-700 dark:text-red-300",
                )}
              >
                <div className="flex items-center gap-2">
                  {vpnStatus.ready ? (
                    <ShieldCheckIcon className="size-4 shrink-0" />
                  ) : (
                    <ShieldAlertIcon className="size-4 shrink-0" />
                  )}
                  <span>
                    {vpnStatus.ready
                      ? `${swt("app.vpnProtected")} (${vpnStatus.interface || "auto"})`
                      : vpnStatus.error || swt("app.vpnDegraded")}
                  </span>
                </div>
                <Link href="/system/settings#vpn" className="font-mono text-[11px] underline underline-offset-4">
                  {swt("app.vpnConfigure")}
                </Link>
              </div>
            ) : null}

            {/* Task Kind Selector */}
            <Field>
              <FieldLabel>{swt("app.taskKindLabel")}</FieldLabel>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                {TASK_KIND_ORDER.map((kind) => {
                  const meta = TASK_KIND_META[kind];
                  const Icon = kindIcon(kind);
                  const active = taskKind === kind;
                  return (
                    <button
                      key={kind}
                      type="button"
                      onClick={() => selectTaskKind(kind)}
                      className={cn(
                        "flex items-start gap-2.5 rounded-lg border p-3 text-left transition-colors",
                        active
                          ? "border-cyan-500/60 bg-cyan-500/10 shadow-xs"
                          : "border-border/80 bg-card/40 hover:bg-muted/50",
                      )}
                    >
                      <Icon
                        className={cn(
                          "mt-0.5 size-4 shrink-0",
                          active ? "text-cyan-600 dark:text-cyan-400" : "text-muted-foreground",
                        )}
                      />
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-2">
                          <span className="font-medium text-sm">{meta.label}</span>
                        </div>
                        <p className="mt-0.5 line-clamp-2 text-muted-foreground text-xs leading-snug">
                          {meta.description}
                        </p>
                      </div>
                    </button>
                  );
                })}
              </div>
            </Field>

            <TaskTemplateControls
              description={description}
              goal={goal}
              categoryID={categoryID}
              interceptRules={interceptRules}
              selectedTemplateID={selectedTemplateID}
              onSelectedTemplateIDChange={setSelectedTemplateID}
              onApply={(template) => {
                setDescription(template.description);
                setGoal(template.goal);
                setCategoryID(template.category_id ?? undefined);
                setInterceptRules(template.intercept_rules ?? []);
                setUploadCount(0);
              }}
              portalContainer={sheetContentRef}
            />

            <div className="grid gap-4 sm:grid-cols-2">
              <div className="grid gap-2">
                <Label htmlFor="name">{swt("interface.m1030")}</Label>
                <Input
                  id="name"
                  placeholder={swt("interface.m1031")}
                  value={name}
                  onChange={(e) => {
                    const nextName = e.target.value;
                    setName(nextName);
                    if (workspaceMode === "new" && !sourceDirTouched && !uploadedToSourceDir) {
                      setSourceDir(defaultWorkspaceDirForName(nextName || taskKind));
                    }
                  }}
                />
              </div>
              <Field>
                <FieldLabel htmlFor="task-category">{swt("interface.m0860")}</FieldLabel>
                <CategoryPicker
                  categories={categories}
                  value={categoryID}
                  onValueChange={setCategoryID}
                  onCategoryCreated={() => onCategoriesChanged?.()}
                  portalContainer={sheetContentRef}
                />
              </Field>
            </div>

            {/* Workspace Folder Selector & Direct Binary/Artifact Upload */}
            <div
              className={cn(
                "grid gap-3 rounded-lg border p-3.5",
                kindMeta.highlightWorkspace ? "border-cyan-500/40 bg-cyan-500/5" : "border-border/80 bg-muted/20",
              )}
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <Label className="flex items-center gap-1.5 font-medium text-sm">
                  <FolderIcon className="size-4 text-cyan-600 dark:text-cyan-400" />
                  {swt("app.taskWorkspaceFolder")}
                </Label>
                <div className="flex flex-wrap gap-1.5">
                  {(
                    [
                      { id: "auto", label: swt("app.taskWorkspaceAuto") },
                      { id: "new", label: swt("app.taskWorkspaceCreateNew") },
                      { id: "existing", label: swt("app.taskWorkspacePickExisting") },
                    ] as const
                  ).map((mode) => (
                    <Button
                      key={mode.id}
                      type="button"
                      size="sm"
                      variant={workspaceMode === mode.id ? "default" : "outline"}
                      className="h-7 text-xs"
                      onClick={() => {
                        setWorkspaceMode(mode.id);
                        if (mode.id === "new" && !sourceDir.trim()) {
                          setSourceDir(defaultWorkspaceDirForName(name || taskKind));
                          setSourceDirTouched(false);
                        } else if (mode.id === "existing") {
                          setBrowseOpen(true);
                          loadWorkspaceDirs("");
                        }
                      }}
                    >
                      {mode.label}
                    </Button>
                  ))}
                </div>
              </div>

              {workspaceMode !== "auto" && (
                <div className="grid gap-2">
                  <div className="flex items-center gap-2">
                    <Input
                      value={sourceDir}
                      onChange={(e) => {
                        setSourceDirTouched(true);
                        setSourceDir(e.target.value);
                      }}
                      placeholder="workspaces/crackme-01"
                      className="font-mono text-xs"
                    />
                    {workspaceMode === "existing" ? (
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        onClick={() => {
                          setBrowseOpen((prev) => !prev);
                          if (!browseOpen) loadWorkspaceDirs(sourceDirBrowsePath);
                        }}
                      >
                        <FolderIcon className="size-3.5" />
                        {swt("app.taskWorkspaceBrowseFolders")}
                      </Button>
                    ) : (
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        onClick={() => {
                          const target = (sourceDir.trim() || defaultWorkspaceDirForName(name || taskKind)).replace(
                            /^\/+|\/+$/g,
                            "",
                          );
                          setSourceDirTouched(true);
                          setSourceDir(target);
                          api
                            .workspaceMkdir(target)
                            .then(() => toast.success(swt("interface.m1120")))
                            .catch((err) => toast.error((err as Error).message));
                        }}
                      >
                        <FolderPlusIcon className="size-3.5" />
                        {swt("app.taskWorkspaceCreateFolderBtn")}
                      </Button>
                    )}
                  </div>

                  {workspaceMode === "existing" && browseOpen && (
                    <div className="rounded-md border border-border/80 bg-background p-2">
                      <div className="mb-2 flex items-center justify-between gap-2 text-xs">
                        <span className="truncate font-mono text-muted-foreground">
                          /{sourceDirBrowsePath || "(root)"}
                        </span>
                        <div className="flex gap-1">
                          {sourceDirBrowsePath && (
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              className="h-6 px-2 text-xs"
                              onClick={() => {
                                const parts = sourceDirBrowsePath.split("/").filter(Boolean);
                                parts.pop();
                                loadWorkspaceDirs(parts.join("/"));
                              }}
                            >
                              ..
                            </Button>
                          )}
                          {sourceDirBrowsePath && (
                            <Button
                              type="button"
                              size="sm"
                              variant="secondary"
                              className="h-6 px-2 text-xs"
                              onClick={() => {
                                setSourceDirTouched(true);
                                setSourceDir(sourceDirBrowsePath);
                                setBrowseOpen(false);
                              }}
                            >
                              Use /{sourceDirBrowsePath}
                            </Button>
                          )}
                        </div>
                      </div>
                      {browseLoading ? (
                        <p className="py-2 text-center text-muted-foreground text-xs">{swt("interface.m0260")}</p>
                      ) : browseEntries.length === 0 ? (
                        <p className="py-2 text-center text-muted-foreground text-xs">{swt("interface.m1125")}</p>
                      ) : (
                        <div className="flex max-h-36 flex-col gap-1 overflow-y-auto">
                          {browseEntries.map((entry) => (
                            <div
                              key={entry.path}
                              className="flex items-center justify-between gap-2 rounded px-2 py-1 hover:bg-muted/60"
                            >
                              <button
                                type="button"
                                className="flex min-w-0 flex-1 items-center gap-1.5 text-left font-mono text-xs hover:underline"
                                onClick={() => loadWorkspaceDirs(entry.path)}
                              >
                                <FolderIcon className="size-3.5 shrink-0 text-blue-500" />
                                <span className="truncate">{entry.name}</span>
                              </button>
                              <Button
                                type="button"
                                size="sm"
                                variant="ghost"
                                className="h-6 px-2 text-xs"
                                onClick={() => {
                                  setSourceDirTouched(true);
                                  setSourceDir(entry.path);
                                  setBrowseOpen(false);
                                }}
                              >
                                Select
                              </Button>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              )}

              {/* Direct File/Binary Upload */}
              <div className="flex flex-wrap items-center gap-2 pt-1">
                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="hidden"
                  onChange={(e) => void pickFiles(e.target.files)}
                />
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => fileInputRef.current?.click()}
                  disabled={uploading}
                >
                  {uploading ? <Loader2Icon className="animate-spin" /> : <PaperclipIcon />}
                  {swt("interface.m0070")}
                </Button>
                <span className="text-muted-foreground text-xs">
                  {uploadCount > 0 ? swt("interface.m1034", { p0: uploadCount }) : swt("interface.m1035")}
                </span>
              </div>
              {uploadedNames.length > 0 && (
                <div className="flex flex-wrap gap-1">
                  {uploadedNames.map((fileName) => (
                    <Badge key={fileName} variant="outline" className="font-mono text-[10px]">
                      {fileName}
                    </Badge>
                  ))}
                </div>
              )}
            </div>

            <div className="grid gap-2">
              <Label htmlFor="description">{swt("interface.m0605")}</Label>
              <Textarea
                id="description"
                className="min-h-28"
                placeholder={swt("interface.m1033")}
                value={description}
                onChange={(e) => setDescription(e.target.value)}
              />
            </div>

            <div className="grid gap-2">
              <Label htmlFor="goal">{swt("interface.m0523")}</Label>
              <Textarea
                id="goal"
                className="min-h-28"
                placeholder={swt("interface.m1036")}
                value={goal}
                onChange={(e) => setGoal(e.target.value)}
              />
            </div>

            {/* Initial Constraints */}
            <Field>
              <FieldLabel>{swt("app.taskConstraintsLabel")}</FieldLabel>
              <div className="grid gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <Select value={constraintKind} onValueChange={(v) => setConstraintKind(v as "allow" | "deny")}>
                    <SelectTrigger className="w-28">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="deny">Deny</SelectItem>
                      <SelectItem value="allow">Allow</SelectItem>
                    </SelectContent>
                  </Select>
                  <Input
                    value={constraintText}
                    onChange={(e) => setConstraintText(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        addConstraint();
                      }
                    }}
                    placeholder={swt("app.taskConstraintsPlaceholder")}
                    className="min-w-0 flex-1 text-xs"
                  />
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={addConstraint}
                    disabled={!constraintText.trim()}
                  >
                    <PlusIcon className="size-3.5" />
                    {swt("app.taskConstraintsAdd")}
                  </Button>
                </div>
                {constraints.length > 0 && (
                  <div className="flex flex-col gap-1.5">
                    {constraints.map((c) => (
                      <div
                        key={c.id}
                        className="flex items-center justify-between gap-2 rounded-md border border-border/80 bg-muted/25 px-2.5 py-1.5 text-xs"
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <Badge
                            variant="outline"
                            className={cn(
                              "shrink-0 font-mono text-[10px] uppercase",
                              c.kind === "deny"
                                ? "border-red-500/40 bg-red-500/10 text-red-700 dark:text-red-300"
                                : "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300",
                            )}
                          >
                            {c.kind}
                          </Badge>
                          <span className="min-w-0 truncate">{c.text}</span>
                        </div>
                        <Button
                          type="button"
                          size="icon"
                          variant="ghost"
                          className="size-6 shrink-0 text-muted-foreground hover:text-destructive"
                          onClick={() => setConstraints((prev) => prev.filter((item) => item.id !== c.id))}
                        >
                          <Trash2Icon className="size-3.5" />
                        </Button>
                      </div>
                    ))}
                  </div>
                )}
              </div>
              <FieldDescription>{swt("app.taskConstraintsHelp")}</FieldDescription>
            </Field>

            {!hideScopeNoiseByDefault && (
              <>
                <Field>
                  <FieldLabel htmlFor="task-companies">{swt("interface.m1040")}</FieldLabel>
                  <CompanyPicker
                    companies={companies}
                    value={companyIDs}
                    onValueChange={setCompanyIDs}
                    portalContainer={sheetContentRef}
                  />
                  <FieldDescription>{swt("interface.m1041")}</FieldDescription>
                </Field>
                <Field>
                  <FieldLabel htmlFor="task-intercept-rules">{swt("interface.m1042")}</FieldLabel>
                  <AssetInterceptRulesEditor value={interceptRules} onChange={setInterceptRules} />
                  <FieldDescription>{swt("interface.m1043")}</FieldDescription>
                </Field>
              </>
            )}

            <Field>
              <FieldLabel htmlFor="source-tasks">{swt("interface.m1037")}</FieldLabel>
              <SourceTaskPicker
                tasks={tasks}
                value={sourceTaskIDs}
                onValueChange={setSourceTaskIDs}
                portalContainer={sheetContentRef}
              />
              <FieldDescription>
                {swt("interface.m1038")} {MAX_SOURCE_TASKS} {swt("interface.m1039")}
              </FieldDescription>
            </Field>

            <Field>
              <FieldLabel htmlFor="llm-profiles">{swt("interface.m1044")}</FieldLabel>
              <TaskLLMProfileChain
                profiles={profiles}
                value={llmProfileIDs}
                onValueChange={setLLMProfileIDs}
                inputId="llm-profiles"
                portalContainer={sheetContentRef}
              />
              <FieldDescription>{swt("interface.m1045")}</FieldDescription>
            </Field>

            <Collapsible>
              <CollapsibleTrigger className="group flex w-full items-center gap-2 border-t pt-4 font-medium text-sm">
                <ChevronRightIcon className="size-4 text-muted-foreground transition-transform group-data-[state=open]:rotate-90" />
                {swt("interface.m1046")}
                <span className="ml-auto font-normal text-muted-foreground text-xs">{swt("interface.m1047")}</span>
              </CollapsibleTrigger>
              <CollapsibleContent className="grid gap-5 pt-5">
                {hideScopeNoiseByDefault && (
                  <>
                    <Field>
                      <FieldLabel htmlFor="task-companies">{swt("interface.m1040")}</FieldLabel>
                      <CompanyPicker
                        companies={companies}
                        value={companyIDs}
                        onValueChange={setCompanyIDs}
                        portalContainer={sheetContentRef}
                      />
                      <FieldDescription>{swt("interface.m1041")}</FieldDescription>
                    </Field>
                    <Field>
                      <FieldLabel htmlFor="task-intercept-rules">{swt("interface.m1042")}</FieldLabel>
                      <AssetInterceptRulesEditor value={interceptRules} onChange={setInterceptRules} />
                      <FieldDescription>{swt("interface.m1043")}</FieldDescription>
                    </Field>
                  </>
                )}
                <div className="grid gap-4 sm:grid-cols-2">
                  <div className="grid gap-2">
                    <Label htmlFor="timeout-min">{swt("interface.m1048")}</Label>
                    <Input
                      id="timeout-min"
                      type="number"
                      min={0}
                      placeholder={swt("interface.m1049")}
                      value={timeoutMin}
                      onChange={(e) => setTimeoutMin(e.target.value)}
                    />
                    <p className="text-muted-foreground text-xs">{swt("interface.m1050")}</p>
                  </div>
                  <div className="grid gap-2">
                    <Label htmlFor="heartbeat-min">{swt("interface.m1051")}</Label>
                    <Input
                      id="heartbeat-min"
                      type="number"
                      min={10}
                      placeholder={swt("interface.m1052")}
                      value={heartbeatMin}
                      onChange={(e) => setHeartbeatMin(e.target.value)}
                    />
                    <p className="text-muted-foreground text-xs">{swt("interface.m1053")}</p>
                  </div>
                </div>
                <div className="grid gap-2">
                  <label htmlFor="seed-first-intent" className="flex items-center gap-2 text-sm">
                    <Checkbox
                      id="seed-first-intent"
                      checked={seedFirstIntent}
                      onCheckedChange={(v) => setSeedFirstIntent(!!v)}
                    />
                    {swt("interface.m1054")}
                  </label>
                  <p className="text-muted-foreground text-xs">{swt("interface.m1055")}</p>
                </div>
                <div className="grid gap-2">
                  <label htmlFor="coverage-enabled" className="flex items-center gap-2 text-sm">
                    <Checkbox
                      id="coverage-enabled"
                      checked={coverageEnabled}
                      onCheckedChange={(v) => {
                        setCoverageTouched(true);
                        setCoverageEnabled(!!v);
                      }}
                    />
                    {swt("interface.m1056")}
                  </label>
                  <p className="text-muted-foreground text-xs">{swt("interface.m1057")}</p>
                </div>
                <div className="grid gap-3 border-t pt-3">
                  <label htmlFor="destructive-allowed" className="flex items-center gap-2 text-sm">
                    <Checkbox
                      id="destructive-allowed"
                      checked={destructiveAllowed}
                      onCheckedChange={(v) => setDestructiveAllowed(!!v)}
                    />
                    {swt("app.taskPolicyDestructive")}
                  </label>
                  <label htmlFor="scanners-allowed" className="flex items-center gap-2 text-sm">
                    <Checkbox
                      id="scanners-allowed"
                      checked={scannersAllowed}
                      onCheckedChange={(v) => setScannersAllowed(!!v)}
                    />
                    {swt("app.taskPolicyScanners")}
                  </label>
                  <div className="grid gap-1.5">
                    <Label htmlFor="review-policy" className="text-xs">
                      {swt("app.taskPolicyReview")}
                    </Label>
                    <Input
                      id="review-policy"
                      value={reviewPolicy}
                      onChange={(e) => setReviewPolicy(e.target.value)}
                      placeholder="e.g. ask before exploitation, auto-allow read-only"
                      className="text-xs"
                    />
                  </div>
                </div>
              </CollapsibleContent>
            </Collapsible>
          </div>
        </div>

        <SheetFooter className="flex-row justify-end gap-2 border-t p-4">
          <SheetClose asChild>
            <Button variant="outline">{swt("interface.m0063")}</Button>
          </SheetClose>
          <Button onClick={() => void createTask()} disabled={creating || uploading}>
            {creating && <Spinner data-icon="inline-start" />}
            {creating ? swt("interface.m1058") : swt("interface.m0995")}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
