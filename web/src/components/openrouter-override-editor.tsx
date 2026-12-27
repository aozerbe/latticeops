"use client";

import * as React from "react";

import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { useI18n } from "@/i18n";
import { normalizeOpenRouterOverride, OPENROUTER_QUANTIZATIONS, parseProviderList } from "@/lib/openrouter";
import type { LLMProviderRouting, OpenRouterOverride } from "@/lib/types";
import { cn } from "@/lib/utils";

const UNSET = "__unset__";

function parseFloatInput(raw: string): number | undefined {
  const t = raw.trim();
  if (!t) return undefined;
  const n = Number(t);
  return Number.isFinite(n) && n >= 0 ? n : undefined;
}

export function OpenRouterOverrideFields({
  value,
  onChange,
  disabled = false,
  compact = false,
  idPrefix = "or-ov",
}: {
  value: OpenRouterOverride | null | undefined;
  onChange: (next: OpenRouterOverride | null) => void;
  disabled?: boolean;
  compact?: boolean;
  idPrefix?: string;
}) {
  "use no memo";
  const { t: swt } = useI18n();

  const cur = value ?? {};
  const routing: LLMProviderRouting = cur.provider_routing ?? {};

  // Local text drafts keep commas/spaces fluid while typing before blurring/updating
  const [preferredText, setPreferredText] = React.useState(
    (routing.only?.length ? routing.only : routing.order)?.join(", ") ?? "",
  );
  const [ignoredText, setIgnoredText] = React.useState(routing.ignore?.join(", ") ?? "");
  const [fallbackModelsText, setFallbackModelsText] = React.useState(cur.provider_models?.join(", ") ?? "");
  const [maxPromptText, setMaxPromptText] = React.useState(
    routing.max_price?.prompt != null ? String(routing.max_price.prompt) : "",
  );
  const [maxCompletionText, setMaxCompletionText] = React.useState(
    routing.max_price?.completion != null ? String(routing.max_price.completion) : "",
  );
  const [maxRequestText, setMaxRequestText] = React.useState(
    routing.max_price?.request != null ? String(routing.max_price.request) : "",
  );
  const [maxImageText, setMaxImageText] = React.useState(
    routing.max_price?.image != null ? String(routing.max_price.image) : "",
  );

  // Sync text inputs when value is cleared or replaced externally
  const serialized = JSON.stringify(value ?? null);
  const prevSerialized = React.useRef(serialized);
  React.useEffect(() => {
    if (serialized === prevSerialized.current) return;
    prevSerialized.current = serialized;
    const r = value?.provider_routing;
    setPreferredText((r?.only?.length ? r.only : r?.order)?.join(", ") ?? "");
    setIgnoredText(r?.ignore?.join(", ") ?? "");
    setFallbackModelsText(value?.provider_models?.join(", ") ?? "");
    setMaxPromptText(r?.max_price?.prompt != null ? String(r.max_price.prompt) : "");
    setMaxCompletionText(r?.max_price?.completion != null ? String(r.max_price.completion) : "");
    setMaxRequestText(r?.max_price?.request != null ? String(r.max_price.request) : "");
    setMaxImageText(r?.max_price?.image != null ? String(r.max_price.image) : "");
  }, [serialized, value]);

  const strictOnly = Boolean(routing.only?.length) || routing.allow_fallbacks === false;

  const commit = (patch: Partial<OpenRouterOverride>, routingPatch?: Partial<LLMProviderRouting>) => {
    const nextRouting: LLMProviderRouting = {
      ...routing,
      ...routingPatch,
    };
    const next: OpenRouterOverride = {
      ...cur,
      ...patch,
      provider_routing: nextRouting,
    };
    const norm = normalizeOpenRouterOverride(next) ?? null;
    prevSerialized.current = JSON.stringify(norm);
    onChange(norm);
  };

  const applyPreferred = (text: string, strict: boolean) => {
    setPreferredText(text);
    const list = parseProviderList(text);
    if (list.length === 0) {
      commit({}, { only: undefined, order: undefined });
    } else if (strict) {
      commit({}, { only: list, order: undefined, allow_fallbacks: false });
    } else {
      commit({}, { order: list, only: undefined });
    }
  };

  const toggleQuant = (q: string) => {
    const current = routing.quantizations ?? [];
    const exists = current.includes(q);
    const next = exists ? current.filter((x) => x !== q) : [...current, q];
    commit({}, { quantizations: next });
  };

  const middleOutEnabled = Boolean(cur.transforms?.some((t) => t.toLowerCase() === "middle-out"));

  return (
    <div className="grid gap-3">
      <div className={cn("grid gap-3", !compact && "sm:grid-cols-2")}>
        <div className="grid gap-1">
          <Label htmlFor={`${idPrefix}-model`} className="text-xs">
            {swt("interface.m0627")}
          </Label>
          <Input
            id={`${idPrefix}-model`}
            className="h-8 font-mono text-xs"
            placeholder="Inherit profile model (e.g. deepseek/deepseek-v3.2)"
            disabled={disabled}
            value={cur.model ?? ""}
            onChange={(e) => commit({ model: e.target.value })}
          />
        </div>

        <div className="grid gap-1">
          <Label htmlFor={`${idPrefix}-fallbacks`} className="text-xs">
            {swt("providers.openrouterFallbackModelsLabel")}
          </Label>
          <Input
            id={`${idPrefix}-fallbacks`}
            className="h-8 font-mono text-xs"
            placeholder={swt("providers.openrouterFallbackModelsPlaceholder")}
            disabled={disabled}
            value={fallbackModelsText}
            onChange={(e) => {
              setFallbackModelsText(e.target.value);
              commit({ provider_models: parseProviderList(e.target.value).slice(0, 5) });
            }}
          />
        </div>
      </div>

      <div className={cn("grid gap-3", !compact && "sm:grid-cols-2")}>
        <div className="grid gap-1">
          <Label htmlFor={`${idPrefix}-providers`} className="text-xs">
            {swt("providers.openrouterCustomProvidersLabel")}
          </Label>
          <Input
            id={`${idPrefix}-providers`}
            className="h-8 font-mono text-xs"
            placeholder={swt("providers.openrouterCustomProvidersPlaceholder")}
            disabled={disabled}
            value={preferredText}
            onChange={(e) => applyPreferred(e.target.value, strictOnly)}
          />
        </div>
        <div className="grid gap-1">
          <Label htmlFor={`${idPrefix}-ignore`} className="text-xs">
            {swt("providers.openrouterExcludedProvidersLabel")}
          </Label>
          <Input
            id={`${idPrefix}-ignore`}
            className="h-8 font-mono text-xs"
            placeholder={swt("providers.openrouterExcludedProvidersPlaceholder")}
            disabled={disabled}
            value={ignoredText}
            onChange={(e) => {
              setIgnoredText(e.target.value);
              commit({}, { ignore: parseProviderList(e.target.value) });
            }}
          />
        </div>
      </div>

      <div className="grid gap-2 sm:grid-cols-3">
        <div className="grid gap-1">
          <Label className="text-[11px]">{swt("providers.openrouterRoutingStrategy")}</Label>
          <Select
            value={routing.sort ? routing.sort : UNSET}
            disabled={disabled}
            onValueChange={(v) => commit({}, { sort: v === UNSET ? "" : (v as LLMProviderRouting["sort"]) })}
          >
            <SelectTrigger className="h-8 text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={UNSET}>{swt("providers.openrouterStrategyDefault")}</SelectItem>
              <SelectItem value="price">{swt("providers.openrouterStrategyPrice")}</SelectItem>
              <SelectItem value="throughput">{swt("providers.openrouterStrategyThroughput")}</SelectItem>
              <SelectItem value="latency">{swt("providers.openrouterStrategyLatency")}</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="grid gap-1">
          <Label className="text-[11px]">{swt("providers.openrouterPartitionLabel")}</Label>
          <Select
            value={routing.partition ? routing.partition : UNSET}
            disabled={disabled}
            onValueChange={(v) => commit({}, { partition: v === UNSET ? "" : (v as LLMProviderRouting["partition"]) })}
          >
            <SelectTrigger className="h-8 text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={UNSET}>{swt("providers.openrouterPartitionDefault")}</SelectItem>
              <SelectItem value="model">{swt("providers.openrouterPartitionModel")}</SelectItem>
              <SelectItem value="none">{swt("providers.openrouterPartitionNone")}</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="grid gap-1">
          <Label className="text-[11px]">{swt("providers.openrouterDataCollectionLabel")}</Label>
          <Select
            value={routing.data_collection ? routing.data_collection : UNSET}
            disabled={disabled}
            onValueChange={(v) =>
              commit({}, { data_collection: v === UNSET ? "" : (v as LLMProviderRouting["data_collection"]) })
            }
          >
            <SelectTrigger className="h-8 text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={UNSET}>{swt("providers.openrouterDataCollectionDefault")}</SelectItem>
              <SelectItem value="allow">{swt("providers.openrouterDataCollectionAllow")}</SelectItem>
              <SelectItem value="deny">{swt("providers.openrouterDataCollectionDeny")}</SelectItem>
            </SelectContent>
          </Select>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-x-5 gap-y-2 rounded-md border border-border/70 bg-muted/15 px-3 py-2">
        <div className="flex items-center gap-2 text-xs">
          <Switch
            id={`${idPrefix}-fallbacks-sw`}
            checked={routing.allow_fallbacks ?? true}
            disabled={disabled}
            onCheckedChange={(checked) => {
              const provs = parseProviderList(preferredText);
              if (!checked && provs.length > 0) {
                commit({}, { allow_fallbacks: false, only: provs, order: undefined });
              } else if (checked && provs.length > 0) {
                commit({}, { allow_fallbacks: true, order: provs, only: undefined });
              } else {
                commit({}, { allow_fallbacks: checked });
              }
            }}
          />
          <Label htmlFor={`${idPrefix}-fallbacks-sw`} className="font-normal text-xs">
            {swt("providers.openrouterAllowFallbacksLabel")}
          </Label>
        </div>

        <div className="flex items-center gap-2 text-xs">
          <Switch
            id={`${idPrefix}-req-params-sw`}
            checked={Boolean(routing.require_parameters)}
            disabled={disabled}
            onCheckedChange={(checked) => commit({}, { require_parameters: checked || undefined })}
          />
          <Label htmlFor={`${idPrefix}-req-params-sw`} className="font-normal text-xs">
            {swt("providers.openrouterRequireParamsLabel")}
          </Label>
        </div>

        <div className="flex items-center gap-2 text-xs">
          <Switch
            id={`${idPrefix}-zdr-sw`}
            checked={Boolean(routing.zdr)}
            disabled={disabled}
            onCheckedChange={(checked) => commit({}, { zdr: checked || undefined })}
          />
          <Label htmlFor={`${idPrefix}-zdr-sw`} className="font-normal text-xs">
            {swt("providers.openrouterZdrLabel")}
          </Label>
        </div>

        <div className="flex items-center gap-2 text-xs">
          <Switch
            id={`${idPrefix}-middleout-sw`}
            checked={middleOutEnabled}
            disabled={disabled}
            onCheckedChange={(checked) => commit({ transforms: checked ? ["middle-out"] : [] })}
          />
          <Label htmlFor={`${idPrefix}-middleout-sw`} className="font-normal text-xs">
            {swt("providers.openrouterTransformsLabel")}
          </Label>
        </div>
      </div>

      <div className="grid gap-1.5">
        <span className="text-[11px] text-muted-foreground">{swt("providers.openrouterQuantizationsLabel")}</span>
        <div className="flex flex-wrap gap-1.5">
          {OPENROUTER_QUANTIZATIONS.map((q) => {
            const active = routing.quantizations?.includes(q) ?? false;
            return (
              <button
                key={q}
                type="button"
                disabled={disabled}
                onClick={() => toggleQuant(q)}
                className={cn(
                  "rounded border px-2 py-0.5 font-mono text-[11px] transition-colors",
                  active
                    ? "border-cyan-500/70 bg-cyan-500/15 font-semibold text-foreground"
                    : "border-border/70 text-muted-foreground hover:text-foreground",
                )}
              >
                {q}
              </button>
            );
          })}
        </div>
      </div>

      <div className="grid gap-1.5">
        <span className="text-[11px] text-muted-foreground">{swt("providers.openrouterMaxPriceTitle")}</span>
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
          <Input
            type="number"
            min={0}
            step="0.01"
            className="h-7 font-mono text-xs"
            placeholder="Prompt $/1M"
            disabled={disabled}
            value={maxPromptText}
            onChange={(e) => {
              setMaxPromptText(e.target.value);
              commit({}, { max_price: { ...routing.max_price, prompt: parseFloatInput(e.target.value) } });
            }}
          />
          <Input
            type="number"
            min={0}
            step="0.01"
            className="h-7 font-mono text-xs"
            placeholder="Completion $/1M"
            disabled={disabled}
            value={maxCompletionText}
            onChange={(e) => {
              setMaxCompletionText(e.target.value);
              commit({}, { max_price: { ...routing.max_price, completion: parseFloatInput(e.target.value) } });
            }}
          />
          <Input
            type="number"
            min={0}
            step="0.001"
            className="h-7 font-mono text-xs"
            placeholder="Request $"
            disabled={disabled}
            value={maxRequestText}
            onChange={(e) => {
              setMaxRequestText(e.target.value);
              commit({}, { max_price: { ...routing.max_price, request: parseFloatInput(e.target.value) } });
            }}
          />
          <Input
            type="number"
            min={0}
            step="0.001"
            className="h-7 font-mono text-xs"
            placeholder="Image $"
            disabled={disabled}
            value={maxImageText}
            onChange={(e) => {
              setMaxImageText(e.target.value);
              commit({}, { max_price: { ...routing.max_price, image: parseFloatInput(e.target.value) } });
            }}
          />
        </div>
      </div>

      <div className="grid gap-2 sm:grid-cols-4">
        <div className="grid gap-1">
          <Label className="text-[11px]">{swt("interface.m1413")}</Label>
          <Select
            value={cur.thinking_type ? cur.thinking_type : UNSET}
            disabled={disabled}
            onValueChange={(v) => commit({ thinking_type: v === UNSET ? "" : v })}
          >
            <SelectTrigger className="h-8 text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={UNSET}>Inherit</SelectItem>
              <SelectItem value="enabled">Enabled</SelectItem>
              <SelectItem value="disabled">Disabled</SelectItem>
              <SelectItem value="adaptive">Adaptive</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="grid gap-1">
          <Label className="text-[11px]">{swt("interface.m1415")}</Label>
          <Select
            value={cur.reasoning_effort ? cur.reasoning_effort : UNSET}
            disabled={disabled}
            onValueChange={(v) => commit({ reasoning_effort: v === UNSET ? "" : v })}
          >
            <SelectTrigger className="h-8 text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={UNSET}>Inherit</SelectItem>
              <SelectItem value="low">low</SelectItem>
              <SelectItem value="medium">medium</SelectItem>
              <SelectItem value="high">high</SelectItem>
              <SelectItem value="xhigh">xhigh</SelectItem>
              <SelectItem value="max">max</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="grid gap-1">
          <Label htmlFor={`${idPrefix}-rmax`} className="text-[11px]">
            {swt("providers.openrouterReasoningMaxTokensLabel")}
          </Label>
          <Input
            id={`${idPrefix}-rmax`}
            type="number"
            min={0}
            className="h-8 font-mono text-xs"
            placeholder="0 (unset)"
            disabled={disabled}
            value={cur.reasoning_max_tokens != null ? String(cur.reasoning_max_tokens) : ""}
            onChange={(e) => {
              const n = Number(e.target.value);
              commit({ reasoning_max_tokens: Number.isFinite(n) && n > 0 ? Math.floor(n) : undefined });
            }}
          />
        </div>

        <div className="flex items-end pb-1">
          <div className="flex items-center gap-2 text-xs">
            <Switch
              id={`${idPrefix}-rexclude-sw`}
              checked={Boolean(cur.reasoning_exclude)}
              disabled={disabled}
              onCheckedChange={(checked) => commit({ reasoning_exclude: checked ? true : undefined })}
            />
            <Label htmlFor={`${idPrefix}-rexclude-sw`} className="font-normal text-xs">
              {swt("providers.openrouterReasoningExcludeLabel")}
            </Label>
          </div>
        </div>
      </div>

      {cur.model || cur.provider_routing || cur.provider_models?.length ? (
        <div className="flex flex-wrap items-center gap-1.5 text-[10px] text-muted-foreground">
          <Badge variant="outline" className="font-mono text-[10px]">
            Override active
          </Badge>
        </div>
      ) : null}
    </div>
  );
}
