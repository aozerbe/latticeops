"use client";

import * as React from "react";

import { BinaryIcon, DownloadIcon, FileCode2Icon, RotateCcwIcon, SaveIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { useI18n } from "@/i18n";
import type { WorkspaceFile } from "@/lib/types";
import { formatWorkspaceBytes } from "@/lib/workspace-helpers";

const LARGE_FILE_PREVIEW_THRESHOLD_BYTES = 256 * 1024;
const LARGE_FILE_PREVIEW_INITIAL_CHARS = 64 * 1024;
const LARGE_FILE_PREVIEW_STEP_CHARS = 128 * 1024;

export interface WorkspaceFileInspectorProps {
  file: WorkspaceFile | null;
  content: string;
  dirty: boolean;
  saving: boolean;
  loading?: boolean;
  onContentChange: (next: string) => void;
  onSave: () => void;
  onRevert: () => void;
  onDownload: (path: string) => void;
}

export function WorkspaceFileInspector({
  file,
  content,
  dirty,
  saving,
  loading,
  onContentChange,
  onSave,
  onRevert,
  onDownload,
}: WorkspaceFileInspectorProps) {
  "use no memo";
  const { t: swt } = useI18n();
  const [previewState, setPreviewState] = React.useState<{ path: string; limit: number }>({
    path: "",
    limit: LARGE_FILE_PREVIEW_INITIAL_CHARS,
  });

  if (loading) {
    return (
      <div className="flex h-full min-h-60 items-center justify-center p-6 text-muted-foreground text-sm">
        {swt("interface.m0260")}
      </div>
    );
  }

  if (!file) {
    return (
      <div className="flex h-full min-h-60 flex-col items-center justify-center gap-2 p-8 text-center">
        <FileCode2Icon className="size-8 text-muted-foreground/50" />
        <p className="text-muted-foreground text-sm">{swt("app.workspaceSelectFile")}</p>
      </div>
    );
  }

  const isBinaryOrLarge = file.binary || Boolean(file.too_large);
  const isLargeTextPreview =
    !isBinaryOrLarge &&
    (file.size > LARGE_FILE_PREVIEW_THRESHOLD_BYTES || content.length > LARGE_FILE_PREVIEW_THRESHOLD_BYTES);
  const meta = file.binary_meta;
  const lineCount = isBinaryOrLarge || isLargeTextPreview ? 0 : content.split("\n").length;
  const previewLimit = previewState.path === file.path ? previewState.limit : LARGE_FILE_PREVIEW_INITIAL_CHARS;
  const previewSlice = isLargeTextPreview ? content.slice(0, previewLimit) : "";
  const previewTruncated = isLargeTextPreview && content.length > previewLimit;

  return (
    <div className="flex h-full min-h-0 flex-col overflow-hidden">
      {/* Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/80 bg-muted/20 px-3 py-2 dark:bg-slate-950/40">
        <div className="flex min-w-0 items-center gap-2">
          {isBinaryOrLarge ? (
            <BinaryIcon className="size-4 shrink-0 text-violet-600 dark:text-violet-400" />
          ) : (
            <FileCode2Icon className="size-4 shrink-0 text-cyan-600 dark:text-cyan-400" />
          )}
          <span className="min-w-0 truncate font-mono text-xs font-medium" title={file.path}>
            {file.path}
          </span>
          <Badge variant="outline" className="shrink-0 font-mono text-[10px]">
            {formatWorkspaceBytes(file.size)}
          </Badge>
          {meta?.format && (
            <Badge
              variant="outline"
              className="shrink-0 border-violet-500/35 bg-violet-500/10 font-mono text-[10px] text-violet-700 dark:text-violet-300"
            >
              {meta.format}
            </Badge>
          )}
          {!isBinaryOrLarge && !isLargeTextPreview && dirty && (
            <Badge
              variant="outline"
              className="shrink-0 border-amber-500/35 bg-amber-500/10 font-mono text-[10px] text-amber-700 dark:text-amber-300"
            >
              {swt("interface.m1131")}
            </Badge>
          )}
          {isLargeTextPreview && (
            <Badge
              variant="outline"
              className="shrink-0 border-amber-500/35 bg-amber-500/10 font-mono text-[10px] text-amber-700 dark:text-amber-300"
            >
              Read-only preview
            </Badge>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          {!isBinaryOrLarge && !isLargeTextPreview && (
            <>
              <span className="hidden font-mono text-[11px] text-muted-foreground sm:inline">{lineCount} ln</span>
              <Button type="button" size="sm" variant="ghost" onClick={onRevert} disabled={!dirty || saving}>
                <RotateCcwIcon className="size-3.5" />
                <span className="hidden sm:inline">{swt("app.workspaceRevert")}</span>
              </Button>
              <Button type="button" size="sm" onClick={onSave} disabled={!dirty || saving}>
                <SaveIcon className="size-3.5" />
                {saving ? swt("interface.m0272") : swt("interface.m0273")}
              </Button>
            </>
          )}
          <Button type="button" size="sm" variant="outline" onClick={() => onDownload(file.path)}>
            <DownloadIcon className="size-3.5" />
            <span className="hidden sm:inline">{swt("interface.m1126")}</span>
          </Button>
        </div>
      </div>

      {/* Body */}
      {isBinaryOrLarge ? (
        <div className="min-h-0 flex-1 overflow-y-auto p-4">
          <div className="flex flex-col gap-4">
            <div className="rounded-lg border border-border/80 bg-muted/25 p-3 text-xs text-muted-foreground">
              {file.too_large ? swt("interface.m1128") : swt("interface.m1129")}
            </div>

            {meta && (
              <div className="rounded-lg border border-border/80 bg-card/60 p-3">
                <p className="mb-2 font-mono text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">
                  {swt("app.workspaceBinaryMeta")}
                </p>
                <div className="grid grid-cols-1 gap-2 font-mono text-xs sm:grid-cols-2">
                  {meta.format && (
                    <div className="flex items-center justify-between gap-2 rounded border border-border/60 bg-background/60 px-2.5 py-1.5">
                      <span className="text-muted-foreground">{swt("app.workspaceFormat")}</span>
                      <span className="truncate font-semibold text-foreground">{meta.format}</span>
                    </div>
                  )}
                  {(meta.arch || meta.bits || meta.endian) && (
                    <div className="flex items-center justify-between gap-2 rounded border border-border/60 bg-background/60 px-2.5 py-1.5">
                      <span className="text-muted-foreground">{swt("app.workspaceArch")}</span>
                      <span className="truncate font-semibold text-foreground">
                        {[meta.arch, meta.bits ? `${meta.bits}-bit` : "", meta.endian].filter(Boolean).join(" · ")}
                      </span>
                    </div>
                  )}
                  {meta.entry && (
                    <div className="flex items-center justify-between gap-2 rounded border border-border/60 bg-background/60 px-2.5 py-1.5">
                      <span className="text-muted-foreground">{swt("app.workspaceEntry")}</span>
                      <span className="truncate text-cyan-700 dark:text-cyan-400">{meta.entry}</span>
                    </div>
                  )}
                  {meta.magic && (
                    <div className="flex items-center justify-between gap-2 rounded border border-border/60 bg-background/60 px-2.5 py-1.5">
                      <span className="text-muted-foreground">{swt("app.workspaceMagic")}</span>
                      <span className="truncate text-foreground">{meta.magic}</span>
                    </div>
                  )}
                </div>

                {meta.sections && meta.sections.length > 0 && (
                  <div className="mt-3">
                    <p className="mb-1.5 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                      {swt("app.workspaceSections")} ({meta.sections.length})
                    </p>
                    <div className="flex flex-wrap gap-1.5">
                      {meta.sections.map((sec, idx) => {
                        const label =
                          typeof sec === "string"
                            ? sec
                            : `${sec.name}${sec.size ? ` (${formatWorkspaceBytes(sec.size)})` : ""}`;
                        const key = typeof sec === "string" ? `${sec}-${idx}` : `${sec.name}-${idx}`;
                        return (
                          <Badge key={key} variant="outline" className="font-mono text-[10px]">
                            {label}
                          </Badge>
                        );
                      })}
                    </div>
                  </div>
                )}

                {meta.notes && <p className="mt-2 text-xs text-muted-foreground">{meta.notes}</p>}
              </div>
            )}

            {file.hex_preview && (
              <div className="rounded-lg border border-border/80 bg-card/60 p-3">
                <p className="mb-2 font-mono text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">
                  {swt("app.workspaceHexPreview")}
                </p>
                <pre className="max-h-72 overflow-auto rounded-md border border-border/80 bg-muted/50 p-3 font-mono text-[11px] leading-relaxed text-foreground dark:bg-slate-950/80">
                  {file.hex_preview}
                </pre>
              </div>
            )}

            <div>
              <Button type="button" variant="outline" onClick={() => onDownload(file.path)}>
                <DownloadIcon className="size-4" />
                {swt("interface.m1130")}
              </Button>
            </div>
          </div>
        </div>
      ) : isLargeTextPreview ? (
        <div className="flex min-h-0 flex-1 flex-col gap-2 overflow-hidden p-3">
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-500/35 bg-amber-500/8 px-3 py-2 text-xs text-muted-foreground">
            <span>
              Large file ({formatWorkspaceBytes(file.size)}) — showing read-only preview of{" "}
              {previewSlice.length.toLocaleString()} / {content.length.toLocaleString()} chars
              {previewTruncated ? " (truncated)" : ""}.
            </span>
            <div className="flex items-center gap-2">
              {previewTruncated && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-7 px-2 text-xs"
                  onClick={() =>
                    setPreviewState({
                      path: file.path,
                      limit: Math.min(content.length, previewLimit + LARGE_FILE_PREVIEW_STEP_CHARS),
                    })
                  }
                >
                  Load more (+128 KiB)
                </Button>
              )}
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-7 px-2 text-xs"
                onClick={() => onDownload(file.path)}
              >
                <DownloadIcon className="size-3.5" />
                {swt("interface.m1126")}
              </Button>
            </div>
          </div>
          <pre className="min-h-0 flex-1 overflow-auto rounded-md border border-border/80 bg-muted/30 p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap break-words dark:bg-slate-950/60">
            <code>{previewSlice}</code>
          </pre>
        </div>
      ) : (
        <div className="min-h-0 flex-1 p-3">
          <Textarea
            value={content}
            onChange={(ev) => onContentChange(ev.target.value)}
            onKeyDown={(ev) => {
              if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "s") {
                ev.preventDefault();
                if (dirty && !saving) onSave();
              }
            }}
            spellCheck={false}
            className="h-full min-h-[20rem] resize-none font-mono text-xs leading-relaxed"
          />
        </div>
      )}
    </div>
  );
}
