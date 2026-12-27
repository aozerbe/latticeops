"use client";

import * as React from "react";

import {
  AlertCircleIcon,
  BanIcon,
  BotIcon,
  CheckCircle2Icon,
  CheckIcon,
  ChevronDownIcon,
  ChevronUpIcon,
  CoinsIcon,
  GaugeIcon,
  KeyRoundIcon,
  Loader2Icon,
  PinIcon,
  PlugZapIcon,
  RefreshCwIcon,
  RouteIcon,
  SaveIcon,
  SearchIcon,
  ShieldCheckIcon,
  SlidersHorizontalIcon,
  SparklesIcon,
  Trash2Icon,
  UnlinkIcon,
} from "lucide-react";
import { toast } from "sonner";

import { OpenRouterOverrideFields } from "@/components/openrouter-override-editor";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Switch } from "@/components/ui/switch";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import {
  countPinnedBuiltinAgents,
  filterAndSortOpenRouterModels,
  formatActiveLLMDisplay,
  formatAutoOpenRouterProfileName,
  formatContextLength,
  formatEndpointMetric,
  formatOpenRouterError,
  formatOpenRouterPricing,
  hasOpenRouterOverride,
  hydrateProviderRoutingState,
  isAutoOpenRouterProfileName,
  isOpenRouterProfile,
  normalizeOpenRouterOverride,
  normalizeProviderRouting,
  OPENROUTER_BASE_URL,
  OPENROUTER_BUILTIN_AGENT_KEYS,
  OPENROUTER_QUANTIZATIONS,
  type OpenRouterModelFilterMode,
  type OpenRouterModelSortMode,
  parseOpenRouterMaxTokens,
  parseProviderList,
  resetModelSpecificRouting,
} from "@/lib/openrouter";
import type {
  Agent,
  LLMModelDetail,
  LLMProfile,
  LLMProviderRouting,
  OpenRouterEndpoint,
  OpenRouterKeyInfo,
  OpenRouterOverride,
} from "@/lib/types";
import { cn } from "@/lib/utils";

const NEW_PROFILE = "__new__";
const UNSET = "__unset__";
const INHERIT_GLOBAL = "__inherit__";

function parseOptFloat(raw: string): number | undefined {
  const t = raw.trim();
  if (!t) return undefined;
  const n = Number(t);
  return Number.isFinite(n) && n >= 0 ? n : undefined;
}

function sortAgentsForMatrix(agents: Agent[]): Agent[] {
  const order = new Map<string, number>(OPENROUTER_BUILTIN_AGENT_KEYS.map((k, i) => [k, i]));
  return [...agents].sort((a, b) => {
    const ai = order.get(a.key);
    const bi = order.get(b.key);
    if (ai !== undefined && bi !== undefined) return ai - bi;
    if (ai !== undefined) return -1;
    if (bi !== undefined) return 1;
    return a.name.localeCompare(b.name);
  });
}

export interface OpenRouterWorkspaceTargetRequest {
  profileId: string | null;
  nonce: number;
}

export function OpenRouterWorkspace({
  profiles,
  agents,
  onReload,
  targetRequest,
}: {
  profiles: LLMProfile[];
  agents: Agent[];
  onReload: () => Promise<void>;
  targetRequest?: OpenRouterWorkspaceTargetRequest | null;
}) {
  "use no memo";
  const { t: swt } = useI18n();

  const openRouterProfiles = React.useMemo(() => profiles.filter(isOpenRouterProfile), [profiles]);
  const defaultOrProfile = React.useMemo(
    () => openRouterProfiles.find((p) => p.is_default) ?? openRouterProfiles[0] ?? null,
    [openRouterProfiles],
  );

  // Selected profile ID (or NEW_PROFILE)
  const [selectedProfileId, setSelectedProfileId] = React.useState<string>(() => defaultOrProfile?.id ?? NEW_PROFILE);
  const [hydrateNonce, setHydrateNonce] = React.useState(0);

  // Keep selectedProfileId synced when profiles first arrive if we were on NEW_PROFILE without edits
  const userTouchedProfileSelect = React.useRef(false);
  React.useEffect(() => {
    if (!userTouchedProfileSelect.current && selectedProfileId === NEW_PROFILE && defaultOrProfile) {
      setSelectedProfileId(defaultOrProfile.id);
    }
  }, [defaultOrProfile, selectedProfileId]);

  React.useEffect(() => {
    if (!targetRequest) return;
    userTouchedProfileSelect.current = true;
    hydratedProfileRef.current = null;
    setSelectedProfileId(targetRequest.profileId ?? NEW_PROFILE);
    setHydrateNonce(targetRequest.nonce);
  }, [targetRequest]);

  const activeEditingProfile = React.useMemo(
    () =>
      selectedProfileId !== NEW_PROFILE ? (openRouterProfiles.find((p) => p.id === selectedProfileId) ?? null) : null,
    [openRouterProfiles, selectedProfileId],
  );

  // ── 1. Connection & Diagnostics State ──
  const [apiKey, setApiKey] = React.useState("");
  const apiKeyRef = React.useRef("");
  apiKeyRef.current = apiKey;

  const [proxy, setProxy] = React.useState("");
  const [name, setName] = React.useState("");
  const [nameTouched, setNameTouched] = React.useState(false);
  const [model, setModel] = React.useState("");
  const [streaming, setStreaming] = React.useState(true);
  const [maxTokens, setMaxTokens] = React.useState("16384");

  const [keyChecking, setKeyChecking] = React.useState(false);
  const [keyStatus, setKeyStatus] = React.useState<OpenRouterKeyInfo | null>(null);
  const [diagnosticError, setDiagnosticError] = React.useState("");
  const [testing, setTesting] = React.useState(false);
  const [lastTestInfo, setLastTestInfo] = React.useState<{
    ok: boolean;
    latency_ms?: number;
    model?: string;
    reply?: string;
    error?: string;
  } | null>(null);
  const [saving, setSaving] = React.useState(false);

  // ── 2. Model & Endpoint Explorer State ──
  const [models, setModels] = React.useState<string[]>([]);
  const [details, setDetails] = React.useState<LLMModelDetail[]>([]);
  const [loadingModels, setLoadingModels] = React.useState(false);
  const [search, setSearch] = React.useState("");
  const [filterMode, setFilterMode] = React.useState<OpenRouterModelFilterMode>("tools");
  const [sortMode, setSortMode] = React.useState<OpenRouterModelSortMode>("default");
  const [maxPromptPrice, setMaxPromptPrice] = React.useState("");

  const [endpoints, setEndpoints] = React.useState<OpenRouterEndpoint[]>([]);
  const [loadingEndpoints, setLoadingEndpoints] = React.useState(false);
  const [endpointsError, setEndpointsError] = React.useState("");

  // ── 3. Full Routing & Request Policy State ──
  const [routingSort, setRoutingSort] = React.useState<string>("price");
  const [partition, setPartition] = React.useState<string>("");
  const [preferredText, setPreferredText] = React.useState("");
  const [ignoredText, setIgnoredText] = React.useState("");
  const [strictOnly, setStrictOnly] = React.useState(false);
  const [allowFallbacks, setAllowFallbacks] = React.useState(true);
  const [requireParameters, setRequireParameters] = React.useState(false);
  const [dataCollection, setDataCollection] = React.useState<string>("");
  const [zdr, setZdr] = React.useState(false);
  const [quantizations, setQuantizations] = React.useState<string[]>([]);
  const [maxPricePrompt, setMaxPricePrompt] = React.useState("");
  const [maxPriceCompletion, setMaxPriceCompletion] = React.useState("");
  const [maxPriceRequest, setMaxPriceRequest] = React.useState("");
  const [maxPriceImage, setMaxPriceImage] = React.useState("");
  const [middleOut, setMiddleOut] = React.useState(false);
  const [fallbackModelsText, setFallbackModelsText] = React.useState("");
  const [thinkingType, setThinkingType] = React.useState<string>("");
  const [reasoningEffort, setReasoningEffort] = React.useState<string>("");
  const [reasoningMaxTokens, setReasoningMaxTokens] = React.useState<string>("");
  const [reasoningExclude, setReasoningExclude] = React.useState(false);

  // ── 4. Activation & Per-Agent Matrix State ──
  const [unbindAgentsOnActivate, setUnbindAgentsOnActivate] = React.useState(true);
  const [expandedAgentKey, setExpandedAgentKey] = React.useState<string | null>(null);
  const [agentOverrideDrafts, setAgentOverrideDrafts] = React.useState<Record<string, OpenRouterOverride | null>>({});
  const [busyAgentKey, setBusyAgentKey] = React.useState<string | null>(null);

  const catalogSeq = React.useRef(0);
  const keyCheckSeq = React.useRef(0);
  const endpointsSeq = React.useRef(0);
  const modelsCountRef = React.useRef(0);
  modelsCountRef.current = models.length;

  const detailMap = React.useMemo(() => {
    const m = new Map<string, LLMModelDetail>();
    for (const d of details) {
      const k = d.model || d.name || "";
      if (k) m.set(k, d);
    }
    return m;
  }, [details]);

  const numericProfileId = activeEditingProfile ? Number(activeEditingProfile.id) : undefined;

  const loadCatalog = React.useCallback(
    async (keyOverride?: string) => {
      const seq = ++catalogSeq.current;
      setLoadingModels(true);
      try {
        const res = await api.fetchLLMModels(
          "openrouter",
          OPENROUTER_BASE_URL,
          (keyOverride ?? apiKeyRef.current).trim(),
          proxy.trim(),
          numericProfileId,
        );
        if (seq !== catalogSeq.current) return;
        if (res.ok && res.models && res.models.length > 0) {
          setModels(res.models);
          setDetails(res.model_details ?? []);
          setDiagnosticError((prev) => (prev.startsWith("Catalog:") ? "" : prev));
        } else {
          setDiagnosticError(`Catalog: ${res.error ?? swt("interface.m1372")}`);
        }
      } catch (err) {
        if (seq !== catalogSeq.current) return;
        setDiagnosticError(`Catalog: ${(err as Error).message}`);
      } finally {
        if (seq === catalogSeq.current) setLoadingModels(false);
      }
    },
    [numericProfileId, proxy, swt],
  );

  const verifyKey = React.useCallback(
    async (keyOverride?: string) => {
      const candidate = (keyOverride ?? apiKeyRef.current).trim();
      if (!candidate && !activeEditingProfile?.api_key_hint) {
        setKeyStatus(null);
        return;
      }
      const seq = ++keyCheckSeq.current;
      setKeyChecking(true);
      try {
        const info = await api.openRouterKeyInfo(candidate, proxy.trim(), numericProfileId, OPENROUTER_BASE_URL);
        if (seq !== keyCheckSeq.current) return;
        setKeyStatus(info);
        if (!info.ok && info.error) {
          setDiagnosticError(info.error);
        } else if (info.ok) {
          setDiagnosticError("");
        }
      } catch (err) {
        if (seq !== keyCheckSeq.current) return;
        const msg = (err as Error).message;
        setKeyStatus({ ok: false, error: msg });
        setDiagnosticError(msg);
      } finally {
        if (seq === keyCheckSeq.current) setKeyChecking(false);
      }
    },
    [activeEditingProfile?.api_key_hint, numericProfileId, proxy],
  );

  // Hydrate form ONLY when switching which profile we're editing (never on keystrokes!).
  const hydratedProfileRef = React.useRef<string | null>(null);
  React.useEffect(() => {
    const key = activeEditingProfile ? activeEditingProfile.id : NEW_PROFILE;
    const hydrateKey = `${key}:${hydrateNonce}`;
    if (hydratedProfileRef.current === hydrateKey) return;
    hydratedProfileRef.current = hydrateKey;

    setApiKey("");
    apiKeyRef.current = "";
    setKeyStatus(null);
    setDiagnosticError("");
    setLastTestInfo(null);

    const p = activeEditingProfile;
    setProxy(p?.proxy ?? "");
    setModel(p?.model ?? "");
    setName(p?.name ?? "");
    setNameTouched(Boolean(p?.name) && !isAutoOpenRouterProfileName(p?.name, p?.model));
    setStreaming(p?.streaming ?? true);
    setMaxTokens(String(p?.max_tokens ?? 16384));

    const rState = hydrateProviderRoutingState(p?.provider_routing, Boolean(p));
    setRoutingSort(rState.routingSort);
    setPartition(rState.partition);
    setPreferredText(rState.preferredText);
    setStrictOnly(rState.strictOnly);
    setAllowFallbacks(rState.allowFallbacks);
    setIgnoredText(rState.ignoredText);
    setRequireParameters(rState.requireParameters);
    setDataCollection(rState.dataCollection);
    setZdr(rState.zdr);
    setQuantizations(rState.quantizations);
    setMaxPricePrompt(rState.maxPricePrompt);
    setMaxPriceCompletion(rState.maxPriceCompletion);
    setMaxPriceRequest(rState.maxPriceRequest);
    setMaxPriceImage(rState.maxPriceImage);
    setMiddleOut(Boolean(p?.transforms?.some((t) => t.toLowerCase() === "middle-out")));
    setFallbackModelsText(p?.provider_models?.join(", ") ?? "");
    setThinkingType(p?.thinking_type ?? "");
    setReasoningEffort(p?.reasoning_effort ?? "");
    setReasoningMaxTokens(p?.reasoning_max_tokens != null ? String(p.reasoning_max_tokens) : "");
    setReasoningExclude(Boolean(p?.reasoning_exclude));

    void loadCatalog("");
    if (p?.api_key_hint) {
      void verifyKey("");
    }
  }, [activeEditingProfile, hydrateNonce, loadCatalog, verifyKey]);

  // Debounced auto-verify when pasting/entering an API key
  React.useEffect(() => {
    const trimmed = apiKey.trim();
    if (trimmed.length < 16) {
      if (!trimmed && !activeEditingProfile?.api_key_hint) setKeyStatus(null);
      return;
    }
    const timer = setTimeout(() => {
      void verifyKey(trimmed);
      if (modelsCountRef.current === 0) void loadCatalog(trimmed);
    }, 450);
    return () => clearTimeout(timer);
  }, [apiKey, activeEditingProfile?.api_key_hint, verifyKey, loadCatalog]);

  // Load live endpoints whenever an author/slug model is selected
  React.useEffect(() => {
    const trimmed = model.trim();
    const baseModel = trimmed.includes(":") ? trimmed.slice(0, trimmed.indexOf(":")) : trimmed;
    const parts = baseModel.split("/");
    if (parts.length !== 2 || !parts[0] || !parts[1]) {
      setEndpoints([]);
      setEndpointsError("");
      setLoadingEndpoints(false);
      return;
    }
    const seq = ++endpointsSeq.current;
    const timer = setTimeout(async () => {
      setLoadingEndpoints(true);
      setEndpointsError("");
      try {
        const res = await api.openRouterEndpoints(
          trimmed,
          apiKeyRef.current.trim(),
          proxy.trim(),
          numericProfileId,
          OPENROUTER_BASE_URL,
        );
        if (seq !== endpointsSeq.current) return;
        if (res.ok && Array.isArray(res.endpoints)) {
          setEndpoints(res.endpoints);
        } else {
          setEndpoints([]);
          setEndpointsError(res.error ?? "");
        }
      } catch (err) {
        if (seq !== endpointsSeq.current) return;
        setEndpoints([]);
        setEndpointsError((err as Error).message);
      } finally {
        if (seq === endpointsSeq.current) setLoadingEndpoints(false);
      }
    }, 250);
    return () => clearTimeout(timer);
  }, [model, proxy, numericProfileId]);

  const preferredProviders = React.useMemo(() => parseProviderList(preferredText), [preferredText]);
  const ignoredProviders = React.useMemo(() => parseProviderList(ignoredText), [ignoredText]);

  const togglePinProvider = (providerName: string) => {
    const key = providerName.toLowerCase();
    const exists = preferredProviders.some((p) => p.toLowerCase() === key);
    const nextPref = exists
      ? preferredProviders.filter((p) => p.toLowerCase() !== key)
      : [...preferredProviders, providerName];
    setPreferredText(nextPref.join(", "));
    if (!exists) {
      // Remove from ignore list if pinning
      setIgnoredText(ignoredProviders.filter((p) => p.toLowerCase() !== key).join(", "));
    }
  };

  const toggleExcludeProvider = (providerName: string) => {
    const key = providerName.toLowerCase();
    const exists = ignoredProviders.some((p) => p.toLowerCase() === key);
    const nextIgn = exists
      ? ignoredProviders.filter((p) => p.toLowerCase() !== key)
      : [...ignoredProviders, providerName];
    setIgnoredText(nextIgn.join(", "));
    if (!exists) {
      // Remove from preferred list if excluding
      setPreferredText(preferredProviders.filter((p) => p.toLowerCase() !== key).join(", "));
    }
  };

  const toggleQuantization = (q: string) => {
    setQuantizations((prev) => (prev.includes(q) ? prev.filter((x) => x !== q) : [...prev, q]));
  };

  const buildProviderRouting = (): LLMProviderRouting | undefined => {
    const pref = parseProviderList(preferredText);
    const ign = parseProviderList(ignoredText);
    const maxPrice = {
      prompt: parseOptFloat(maxPricePrompt),
      completion: parseOptFloat(maxPriceCompletion),
      request: parseOptFloat(maxPriceRequest),
      image: parseOptFloat(maxPriceImage),
    };
    return normalizeProviderRouting({
      ...(pref.length > 0 ? (strictOnly ? { only: pref } : { order: pref }) : {}),
      ...(ign.length > 0 ? { ignore: ign } : {}),
      sort: (routingSort || "") as LLMProviderRouting["sort"],
      partition: (partition || "") as LLMProviderRouting["partition"],
      ...(pref.length > 0 || !allowFallbacks ? { allow_fallbacks: strictOnly ? false : allowFallbacks } : {}),
      ...(requireParameters ? { require_parameters: true } : {}),
      data_collection: (dataCollection || "") as LLMProviderRouting["data_collection"],
      ...(zdr ? { zdr: true } : {}),
      ...(quantizations.length > 0 ? { quantizations } : {}),
      max_price: maxPrice,
    });
  };

  const selectModel = (modelId: string) => {
    const prevModel = model;
    setModel(modelId);
    if (!nameTouched || isAutoOpenRouterProfileName(name, prevModel)) {
      const d = detailMap.get(modelId);
      setName(formatAutoOpenRouterProfileName(modelId, d?.display_name));
    }
    const reset = resetModelSpecificRouting(prevModel, modelId, {
      preferredText,
      ignoredText,
      strictOnly,
      allowFallbacks,
      fallbackModelsText,
    });
    if (reset.changed) {
      setPreferredText(reset.routing.preferredText);
      setIgnoredText(reset.routing.ignoredText);
      setStrictOnly(reset.routing.strictOnly);
      setAllowFallbacks(reset.routing.allowFallbacks);
      setFallbackModelsText(reset.routing.fallbackModelsText);
      setEndpoints([]);
      setEndpointsError("");
    }
  };

  const filteredModels = React.useMemo(
    () =>
      filterAndSortOpenRouterModels(models, detailMap, {
        search,
        filterMode,
        sortMode,
        maxPromptPricePerMillion: parseOptFloat(maxPromptPrice) ?? null,
      }),
    [models, detailMap, search, filterMode, sortMode, maxPromptPrice],
  );
  const visibleModels = filteredModels.slice(0, 80);
  const selectedDetail = detailMap.get(model.trim());
  const derivedContextK = React.useMemo(() => {
    if (selectedDetail?.context_length && selectedDetail.context_length >= 1000) {
      return Math.min(2000, Math.round(selectedDetail.context_length / 1000));
    }
    return activeEditingProfile?.context_window_k ?? 0;
  }, [selectedDetail, activeEditingProfile?.context_window_k]);

  async function handleTestConnection() {
    const trimmedModel = model.trim();
    if (!trimmedModel) {
      toast.error(swt("providers.openrouterSelectModelFirst"));
      return;
    }
    if (!apiKey.trim() && !activeEditingProfile?.api_key_hint) {
      toast.error(swt("providers.openrouterKeyRequired"));
      return;
    }
    setTesting(true);
    setDiagnosticError("");
    setLastTestInfo(null);
    try {
      const routing = buildProviderRouting();
      const fallbackModels = parseProviderList(fallbackModelsText).slice(0, 5);
      const rMaxTokens = Number(reasoningMaxTokens);
      const r = await api.testLLM(
        "openai",
        trimmedModel,
        OPENROUTER_BASE_URL,
        apiKey.trim(),
        proxy.trim(),
        thinkingType,
        reasoningEffort,
        numericProfileId,
        streaming,
        activeEditingProfile?.session_header_key ?? "",
        {
          context_window_k: derivedContextK,
          max_tokens: parseOpenRouterMaxTokens(maxTokens),
          llm_max_concurrent: activeEditingProfile?.llm_max_concurrent ?? 0,
          provider_routing: routing,
          provider_models: fallbackModels,
          transforms: middleOut ? ["middle-out"] : [],
          reasoning_max_tokens: Number.isFinite(rMaxTokens) && rMaxTokens > 0 ? Math.floor(rMaxTokens) : undefined,
          reasoning_exclude: reasoningExclude ? true : undefined,
        },
      );
      setLastTestInfo(r);
      if (r.ok) {
        toast.success(swt("interface.m1374", { p0: r.latency_ms ?? "?", p1: r.model ?? trimmedModel }), {
          description: r.reply ? swt("interface.m1375", { p0: r.reply }) : undefined,
        });
      } else {
        const err = r.error ?? swt("interface.m1377");
        setDiagnosticError(err);
        toast.error(swt("interface.m1376", { p0: err }));
      }
    } catch (err) {
      const msg = (err as Error).message;
      setDiagnosticError(msg);
      toast.error(swt("interface.m1378", { p0: msg }));
    } finally {
      setTesting(false);
    }
  }

  async function handleSave(activateNow: boolean) {
    const trimmedModel = model.trim();
    const trimmedName = (name.trim() || `OpenRouter · ${trimmedModel}`).slice(0, 80);
    if (!trimmedModel) {
      toast.error(swt("providers.openrouterSelectModelFirst"));
      return;
    }
    if (!apiKey.trim() && !activeEditingProfile?.api_key_hint) {
      toast.error(swt("providers.openrouterKeyRequired"));
      return;
    }
    setSaving(true);
    setDiagnosticError("");
    try {
      const routing = buildProviderRouting();
      const fallbackModels = parseProviderList(fallbackModelsText).slice(0, 5);
      const rMaxTokens = Number(reasoningMaxTokens);
      const { id } = await api.saveLLMProfile({
        ...(activeEditingProfile ? { id: Number(activeEditingProfile.id) } : {}),
        name: trimmedName,
        format: "openai",
        model: trimmedModel,
        base_url: OPENROUTER_BASE_URL,
        proxy: proxy.trim(),
        api_key: apiKey.trim(),
        rate_per_second: activeEditingProfile?.rate_per_second ?? 0,
        rate_per_minute: activeEditingProfile?.rate_per_minute ?? 0,
        context_window_k: derivedContextK,
        thinking_type: thinkingType,
        reasoning_effort: reasoningEffort,
        priority: activeEditingProfile?.priority ?? 0,
        pool_exclude: activeEditingProfile?.pool_exclude ?? false,
        streaming,
        max_tokens: parseOpenRouterMaxTokens(maxTokens),
        max_tokens_field: activeEditingProfile?.max_tokens_field ?? "",
        session_header_key: activeEditingProfile?.session_header_key ?? "",
        retry: activeEditingProfile?.retry,
        llm_max_concurrent: activeEditingProfile?.llm_max_concurrent ?? 0,
        provider_routing: routing,
        provider_models: fallbackModels,
        transforms: middleOut ? ["middle-out"] : [],
        reasoning_max_tokens: Number.isFinite(rMaxTokens) && rMaxTokens > 0 ? Math.floor(rMaxTokens) : null,
        reasoning_exclude: reasoningExclude ? true : null,
      });

      userTouchedProfileSelect.current = true;
      hydratedProfileRef.current = `${id}:${hydrateNonce}`;
      setSelectedProfileId(String(id));

      if (activateNow) {
        const res = await api.activateLLMProfile(String(id), { unbind_agents: unbindAgentsOnActivate });
        if (unbindAgentsOnActivate && (res.unbound_agents ?? 0) > 0) {
          toast.success(swt("providers.openrouterUnboundSuccess", { count: res.unbound_agents ?? 0 }));
        } else {
          toast.success(swt("providers.openrouterSavedActive", { p0: trimmedModel }));
        }
      } else {
        toast.success(swt("interface.m1380", { p0: trimmedName }));
      }
      await onReload();
    } catch (err) {
      const msg = (err as Error).message;
      setDiagnosticError(msg);
      toast.error(swt("interface.m0267", { p0: msg }));
    } finally {
      setSaving(false);
    }
  }

  // ── Per-Agent / Role Matrix Handlers ──
  const sortedAgents = React.useMemo(() => sortAgentsForMatrix(agents), [agents]);
  const pinnedBuiltinCount = React.useMemo(
    () => countPinnedBuiltinAgents(agents, activeEditingProfile?.id ?? null),
    [agents, activeEditingProfile?.id],
  );

  async function updateAgentBinding(agentKey: string, profileValue: string) {
    setBusyAgentKey(agentKey);
    try {
      const nextId = profileValue === INHERIT_GLOBAL ? null : Number(profileValue);
      await api.saveAgentConfig(agentKey, { llm_profile_id: nextId });
      toast.success(`Updated ${agentKey} profile binding`);
      await onReload();
    } catch (err) {
      toast.error((err as Error).message);
    } finally {
      setBusyAgentKey(null);
    }
  }

  async function saveAgentOverride(agentKey: string, overrideVal: OpenRouterOverride | null) {
    setBusyAgentKey(agentKey);
    try {
      const norm = normalizeOpenRouterOverride(overrideVal) ?? null;
      await api.saveAgentConfig(agentKey, { openrouter_override: norm });
      toast.success(norm ? `Saved OpenRouter override for ${agentKey}` : `Cleared OpenRouter override for ${agentKey}`);
      setExpandedAgentKey(null);
      await onReload();
    } catch (err) {
      toast.error((err as Error).message);
    } finally {
      setBusyAgentKey(null);
    }
  }

  const parsedError = formatOpenRouterError(diagnosticError);
  const remainingCredits =
    keyStatus?.credits?.remaining_credits ??
    (typeof keyStatus?.limit_remaining === "number" ? keyStatus.limit_remaining : null);
  const totalCredits = keyStatus?.credits?.total_credits ?? keyStatus?.limit ?? null;

  return (
    <div className="flex flex-col gap-5">
      {/* ── Section 1: Connection & Live Diagnostics Bar ── */}
      <Card className="border-cyan-500/30 bg-card/95">
        <CardHeader className="pb-3">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div>
              <CardTitle className="flex items-center gap-2 text-base">
                <SparklesIcon className="size-4 text-cyan-500" />
                {swt("providers.openrouterWorkspaceTitle")}
              </CardTitle>
              <CardDescription className="mt-1">{swt("providers.openrouterWorkspaceDesc")}</CardDescription>
            </div>
            <div className="flex items-center gap-2">
              <Select
                value={selectedProfileId}
                onValueChange={(v) => {
                  userTouchedProfileSelect.current = true;
                  hydratedProfileRef.current = null;
                  setSelectedProfileId(v);
                }}
              >
                <SelectTrigger
                  className="h-8 w-64 font-mono text-xs"
                  aria-label={swt("providers.openrouterProfileSelector")}
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={NEW_PROFILE}>{swt("providers.openrouterNewProfileOption")}</SelectItem>
                  {openRouterProfiles.map((p) => (
                    <SelectItem key={p.id} value={p.id}>
                      {p.name} {p.is_default ? "★" : ""}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
        </CardHeader>

        <CardContent className="grid gap-4">
          <div className="grid gap-3 lg:grid-cols-12">
            {/* API Key */}
            <div className="grid gap-1.5 lg:col-span-5">
              <Label htmlFor="or-ws-api-key" className="flex items-center gap-1.5 text-xs">
                <KeyRoundIcon className="size-3.5 text-cyan-500" />
                {swt("providers.openrouterApiKeyLabel")}
              </Label>
              <div className="flex gap-2">
                <Input
                  id="or-ws-api-key"
                  type="password"
                  className="h-9 font-mono text-xs"
                  placeholder={
                    activeEditingProfile?.api_key_hint
                      ? swt("interface.m1399", { p0: activeEditingProfile.api_key_hint })
                      : "sk-or-v1-…"
                  }
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                />
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-9 shrink-0"
                  disabled={keyChecking || (!apiKey.trim() && !activeEditingProfile?.api_key_hint)}
                  onClick={() => void verifyKey()}
                >
                  {keyChecking ? (
                    <Loader2Icon className="size-3.5 animate-spin" />
                  ) : (
                    <CheckCircle2Icon className="size-3.5" />
                  )}
                  {swt("providers.openrouterVerifyKey")}
                </Button>
              </div>
              <p className="text-[11px] text-muted-foreground">{swt("providers.openrouterApiKeyHelp")}</p>
            </div>

            {/* Profile Name & Selected Model */}
            <div className="grid gap-1.5 lg:col-span-4">
              <Label htmlFor="or-ws-model" className="text-xs">
                {swt("interface.m0627")}
              </Label>
              <Input
                id="or-ws-model"
                className="h-9 font-mono text-xs"
                placeholder="deepseek/deepseek-v3.2"
                value={model}
                onChange={(e) => setModel(e.target.value)}
              />
              <div className="flex items-center gap-2 text-[11px] text-muted-foreground">
                {selectedDetail?.context_length ? (
                  <span>Ctx: {formatContextLength(selectedDetail.context_length)}</span>
                ) : null}
                {selectedDetail?.pricing ? (
                  <span>{formatOpenRouterPricing(selectedDetail.pricing, selectedDetail.is_free)}</span>
                ) : null}
              </div>
            </div>

            <div className="grid gap-1.5 lg:col-span-3">
              <Label htmlFor="or-ws-name" className="text-xs">
                {swt("interface.m0868")}
              </Label>
              <Input
                id="or-ws-name"
                className="h-9 text-xs"
                placeholder="OpenRouter · DeepSeek"
                value={name}
                onChange={(e) => {
                  const nextVal = e.target.value;
                  setName(nextVal);
                  setNameTouched(Boolean(nextVal.trim()));
                }}
              />
              <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
                <div className="flex items-center gap-1.5">
                  <Switch
                    id="or-ws-stream-sw"
                    checked={streaming}
                    onCheckedChange={setStreaming}
                    className="scale-75"
                  />
                  <Label htmlFor="or-ws-stream-sw" className="font-normal text-[11px] text-muted-foreground">
                    Stream
                  </Label>
                </div>
                <div className="flex items-center gap-1">
                  <span>Max tok:</span>
                  <Input
                    type="number"
                    min={0}
                    className="h-6 w-20 px-1.5 font-mono text-[11px]"
                    value={maxTokens}
                    onChange={(e) => setMaxTokens(e.target.value)}
                  />
                </div>
              </div>
            </div>
          </div>

          {/* Live Key Diagnostics Strip */}
          {keyStatus?.ok && (
            <div className="grid grid-cols-2 gap-2 rounded-lg border border-emerald-500/35 bg-emerald-500/8 p-3 text-xs sm:grid-cols-4">
              <div className="flex flex-col gap-0.5">
                <span className="font-mono text-[10px] text-muted-foreground uppercase">
                  {swt("providers.openrouterKeyVerified")}
                </span>
                <div className="flex flex-wrap items-center gap-1.5">
                  <CheckCircle2Icon className="size-3.5 text-emerald-500" />
                  <span className="truncate font-mono font-medium">{keyStatus.label || "Active Key"}</span>
                  {keyStatus.is_free_tier && (
                    <Badge variant="outline" className="h-4 border-emerald-500/40 px-1 text-[10px]">
                      {swt("providers.openrouterKeyFreeTier")}
                    </Badge>
                  )}
                  {keyStatus.is_provisioning_key && (
                    <Badge variant="outline" className="h-4 px-1 text-[10px]">
                      Provisioning
                    </Badge>
                  )}
                </div>
              </div>

              <div className="flex flex-col gap-0.5">
                <span className="font-mono text-[10px] text-muted-foreground uppercase">
                  {swt("providers.openrouterCreditsLabel")}
                </span>
                <span className="flex items-center gap-1 font-mono font-semibold tabular-nums">
                  <CoinsIcon className="size-3.5 text-amber-500" />
                  {remainingCredits != null
                    ? totalCredits != null
                      ? `$${remainingCredits.toFixed(2)} / $${totalCredits.toFixed(2)}`
                      : `$${remainingCredits.toFixed(2)}`
                    : swt("providers.openrouterKeyUnlimited")}
                </span>
              </div>

              <div className="flex flex-col gap-0.5">
                <span className="font-mono text-[10px] text-muted-foreground uppercase">
                  {swt("providers.openrouterUsageLabel")}
                </span>
                <span className="font-mono tabular-nums">
                  {keyStatus.usage_daily != null || keyStatus.usage_weekly != null || keyStatus.usage_monthly != null
                    ? `$${(keyStatus.usage_daily ?? 0).toFixed(2)} / $${(keyStatus.usage_weekly ?? 0).toFixed(2)} / $${(keyStatus.usage_monthly ?? 0).toFixed(2)}`
                    : `$${(keyStatus.usage ?? 0).toFixed(3)} total`}
                </span>
              </div>

              <div className="flex flex-col gap-0.5">
                <span className="font-mono text-[10px] text-muted-foreground uppercase">
                  {swt("providers.openrouterRateLimitLabel")}
                </span>
                <span className="flex items-center gap-1 font-mono tabular-nums">
                  <GaugeIcon className="size-3.5 text-cyan-500" />
                  {keyStatus.rate_limit
                    ? `${keyStatus.rate_limit.requests} req / ${keyStatus.rate_limit.interval}`
                    : "Standard"}
                </span>
              </div>
            </div>
          )}

          {/* Actionable OpenRouter Error Banner */}
          {parsedError && (
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-lg border border-destructive/50 bg-destructive/10 px-3 py-2.5 text-destructive text-xs"
            >
              <AlertCircleIcon className="mt-0.5 size-4 shrink-0" />
              <div className="min-w-0 flex-1 space-y-0.5">
                <div className="font-semibold">{parsedError.title}</div>
                <div className="break-words font-mono text-[11px]">{parsedError.detail}</div>
                {parsedError.hint && <div className="text-[11px] opacity-90">{parsedError.hint}</div>}
              </div>
            </div>
          )}

          {/* Live Test Reply Banner */}
          {lastTestInfo?.ok && (
            <div className="flex flex-wrap items-center gap-2 rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-800 dark:text-emerald-300">
              <CheckCircle2Icon className="size-4 shrink-0" />
              <span className="font-medium">
                {lastTestInfo.model} · {lastTestInfo.latency_ms ?? "?"}ms
              </span>
              {lastTestInfo.reply && (
                <code className="rounded bg-background/60 px-1.5 py-0.5 font-mono text-[11px]">
                  {lastTestInfo.reply}
                </code>
              )}
            </div>
          )}
        </CardContent>
      </Card>

      {/* ── Section 2: Searchable Model & Live Endpoint Explorer ── */}
      <div className="grid gap-4 xl:grid-cols-12">
        {/* Left: Model Catalog */}
        <Card className="xl:col-span-5">
          <CardHeader className="pb-2">
            <div className="flex items-center justify-between gap-2">
              <CardTitle className="text-sm">{swt("providers.openrouterModelCatalog")}</CardTitle>
              <Button
                type="button"
                size="sm"
                variant="ghost"
                className="h-7 px-2 font-mono text-xs"
                disabled={loadingModels}
                onClick={() => void loadCatalog()}
              >
                {loadingModels ? (
                  <Loader2Icon className="size-3.5 animate-spin" />
                ) : (
                  <RefreshCwIcon className="size-3.5" />
                )}
                {models.length > 0 ? `${models.length}` : swt("providers.openrouterRefreshModels")}
              </Button>
            </div>
          </CardHeader>
          <CardContent className="grid gap-2.5">
            <div className="grid gap-2 sm:grid-cols-[1fr_7.5rem]">
              <div className="relative">
                <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  className="h-8 pl-8 font-mono text-xs"
                  placeholder={swt("providers.openrouterSearchPlaceholder")}
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                />
              </div>
              <Input
                type="number"
                min={0}
                step="0.1"
                className="h-8 font-mono text-xs"
                aria-label={swt("providers.openrouterMaxPromptPriceLabel")}
                placeholder={`${swt("providers.openrouterMaxPromptPriceLabel")} (${swt("providers.openrouterMaxPromptPricePlaceholder")})`}
                value={maxPromptPrice}
                onChange={(e) => setMaxPromptPrice(e.target.value)}
              />
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              {(
                [
                  { id: "tools", label: swt("providers.openrouterFilterTools") },
                  { id: "all", label: swt("providers.openrouterFilterAll") },
                  { id: "free", label: swt("providers.openrouterFilterFree") },
                  { id: "reasoning", label: swt("providers.openrouterFilterReasoning") },
                ] as const
              ).map((chip) => (
                <button
                  key={chip.id}
                  type="button"
                  onClick={() => setFilterMode(chip.id)}
                  className={cn(
                    "rounded-md border px-2 py-0.5 font-mono text-[11px] transition-colors",
                    filterMode === chip.id
                      ? "border-cyan-500/60 bg-cyan-500/15 font-semibold text-foreground"
                      : "border-border/70 bg-muted/30 text-muted-foreground hover:text-foreground",
                  )}
                >
                  {chip.label}
                </button>
              ))}

              <div className="ml-auto flex items-center gap-1">
                {(
                  [
                    { id: "default", label: swt("providers.openrouterSortDefault") },
                    { id: "cheapest", label: swt("providers.openrouterSortCheapest") },
                    { id: "context", label: swt("providers.openrouterSortContext") },
                  ] as const
                ).map((s) => (
                  <button
                    key={s.id}
                    type="button"
                    onClick={() => setSortMode(s.id)}
                    className={cn(
                      "rounded border px-1.5 py-0.5 font-mono text-[10px] transition-colors",
                      sortMode === s.id
                        ? "border-emerald-500/60 bg-emerald-500/15 font-semibold text-emerald-700 dark:text-emerald-300"
                        : "border-border/60 text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {s.label}
                  </button>
                ))}
              </div>
            </div>

            <div className="max-h-96 overflow-y-auto rounded-lg border border-border/80 bg-muted/15 p-1">
              {loadingModels && models.length === 0 ? (
                <div className="flex items-center justify-center gap-2 py-12 text-muted-foreground text-xs">
                  <Loader2Icon className="size-4 animate-spin" />
                  {swt("providers.openrouterLoadingCatalog")}
                </div>
              ) : visibleModels.length === 0 ? (
                <p className="py-10 text-center text-muted-foreground text-xs">
                  {swt("providers.openrouterNoMatchingModels")}
                </p>
              ) : (
                <div className="flex flex-col gap-0.5">
                  {visibleModels.map((id) => {
                    const d = detailMap.get(id);
                    const selected = model.trim() === id;
                    const ctxLabel = formatContextLength(d?.context_length);
                    const priceLabel = formatOpenRouterPricing(d?.pricing, d?.is_free);
                    return (
                      <button
                        key={id}
                        type="button"
                        onClick={() => selectModel(id)}
                        className={cn(
                          "flex w-full flex-col gap-1 rounded-md border px-2.5 py-1.5 text-left transition-colors",
                          selected
                            ? "border-cyan-500/60 bg-cyan-500/12 text-foreground"
                            : "border-transparent hover:bg-accent/70",
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="truncate font-medium text-xs">{d?.display_name || id}</span>
                          {selected && <CheckIcon className="size-3.5 shrink-0 text-cyan-500" />}
                        </div>
                        <div className="flex flex-wrap items-center gap-1">
                          <code className="truncate font-mono text-[10px] text-muted-foreground">{id}</code>
                          {ctxLabel && (
                            <Badge variant="outline" className="h-4 px-1 font-mono text-[10px]">
                              {ctxLabel}
                            </Badge>
                          )}
                          {priceLabel && (
                            <Badge
                              variant="outline"
                              className={cn(
                                "h-4 px-1 font-mono text-[10px]",
                                priceLabel === "FREE" &&
                                  "border-emerald-500/50 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300",
                              )}
                            >
                              {priceLabel}
                            </Badge>
                          )}
                          {(["tools", "thinking", "vision"] as const)
                            .filter((c) => d?.capabilities?.includes(c))
                            .map((c) => (
                              <Badge key={c} variant="outline" className="h-4 px-1 font-mono text-[10px]">
                                {c}
                              </Badge>
                            ))}
                        </div>
                      </button>
                    );
                  })}
                  {filteredModels.length > visibleModels.length && (
                    <p className="py-1.5 text-center font-mono text-[10px] text-muted-foreground">
                      {swt("providers.openrouterMoreModelsHint", {
                        shown: visibleModels.length,
                        total: filteredModels.length,
                      })}
                    </p>
                  )}
                </div>
              )}
            </div>
          </CardContent>
        </Card>

        {/* Right: Live Endpoint Explorer Table */}
        <Card className="xl:col-span-7">
          <CardHeader className="pb-2">
            <div className="flex items-center justify-between gap-2">
              <CardTitle className="flex items-center gap-2 text-sm">
                <RouteIcon className="size-4 text-cyan-500" />
                {swt("providers.openrouterEndpointsTitle")}
              </CardTitle>
              {model.trim() && <code className="font-mono text-[11px] text-muted-foreground">{model.trim()}</code>}
            </div>
          </CardHeader>
          <CardContent>
            {loadingEndpoints ? (
              <div className="flex items-center justify-center gap-2 py-12 text-muted-foreground text-xs">
                <Loader2Icon className="size-4 animate-spin" />
                {swt("providers.openrouterLoadingProviders")}
              </div>
            ) : endpoints.length > 0 ? (
              <div className="max-h-[26rem] overflow-auto rounded-lg border">
                <table className="w-full text-left text-xs">
                  <thead className="sticky top-0 border-b bg-muted/70 font-mono text-[10px] uppercase text-muted-foreground backdrop-blur-xs">
                    <tr>
                      <th className="px-2.5 py-2">{swt("providers.openrouterEndpointProvider")}</th>
                      <th className="px-2 py-2">{swt("providers.openrouterEndpointQuant")}</th>
                      <th className="px-2 py-2">{swt("providers.openrouterEndpointContext")}</th>
                      <th className="px-2 py-2">{swt("providers.openrouterEndpointPricing")}</th>
                      <th className="px-2 py-2">{swt("providers.openrouterEndpointUptime")}</th>
                      <th className="px-2 py-2">{swt("providers.openrouterEndpointLatency")}</th>
                      <th className="px-2 py-2">{swt("providers.openrouterEndpointThroughput")}</th>
                      <th className="px-2 py-2">{swt("providers.openrouterEndpointPrivacy")}</th>
                      <th className="px-2.5 py-2 text-right">{swt("providers.openrouterEndpointActions")}</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y">
                    {endpoints.map((ep) => {
                      const pinned = preferredProviders.some((p) => p.toLowerCase() === ep.provider_name.toLowerCase());
                      const excluded = ignoredProviders.some((p) => p.toLowerCase() === ep.provider_name.toLowerCase());
                      const price = formatOpenRouterPricing(ep.pricing, ep.is_free);
                      const lat = formatEndpointMetric(ep.latency_last_30m, "ms");
                      const tput = formatEndpointMetric(ep.throughput_last_30m, "tok/s");
                      return (
                        <tr
                          key={`${ep.provider_name}:${ep.tag ?? ep.name ?? ""}`}
                          className={cn(
                            "transition-colors hover:bg-muted/30",
                            pinned && "bg-cyan-500/8",
                            excluded && "bg-destructive/5 opacity-65",
                          )}
                        >
                          <td className="px-2.5 py-2">
                            <div className="font-medium">{ep.provider_name}</div>
                            <div className="flex flex-wrap items-center gap-1 text-[10px] text-muted-foreground">
                              {ep.tag && <code className="font-mono">{ep.tag}</code>}
                              {ep.supports_tools && (
                                <Badge variant="outline" className="h-3.5 px-1 font-mono text-[9px]">
                                  tools
                                </Badge>
                              )}
                            </div>
                          </td>
                          <td className="px-2 py-2 font-mono text-[11px]">{ep.quantization || "—"}</td>
                          <td className="px-2 py-2 font-mono text-[11px]">
                            {formatContextLength(ep.context_length) || "—"}
                          </td>
                          <td className="px-2 py-2 font-mono text-[11px]">{price || "—"}</td>
                          <td className="px-2 py-2 font-mono text-[11px] tabular-nums">
                            {ep.uptime_last_30m != null ? `${ep.uptime_last_30m.toFixed(1)}%` : "—"}
                          </td>
                          <td className="px-2 py-2 font-mono text-[11px] tabular-nums">{lat || "—"}</td>
                          <td className="px-2 py-2 font-mono text-[11px] tabular-nums">{tput || "—"}</td>
                          <td className="px-2 py-2 text-[10px]">
                            {ep.zdr ? (
                              <Badge
                                variant="outline"
                                className="border-emerald-500/40 bg-emerald-500/10 font-mono text-[9px] text-emerald-700 dark:text-emerald-300"
                              >
                                ZDR
                              </Badge>
                            ) : ep.data_retention ? (
                              <span className="font-mono text-muted-foreground">{ep.data_retention}</span>
                            ) : (
                              "—"
                            )}
                          </td>
                          <td className="px-2.5 py-2 text-right">
                            <div className="inline-flex items-center gap-1">
                              <Button
                                type="button"
                                size="sm"
                                variant={pinned ? "default" : "outline"}
                                className="h-6 gap-1 px-2 text-[10px]"
                                onClick={() => togglePinProvider(ep.provider_name)}
                              >
                                <PinIcon className="size-3" />
                                {pinned
                                  ? swt("providers.openrouterPinnedAction")
                                  : swt("providers.openrouterPinAction")}
                              </Button>
                              <Button
                                type="button"
                                size="sm"
                                variant={excluded ? "destructive" : "outline"}
                                className="h-6 gap-1 px-2 text-[10px]"
                                onClick={() => toggleExcludeProvider(ep.provider_name)}
                              >
                                <BanIcon className="size-3" />
                                {excluded
                                  ? swt("providers.openrouterExcludedAction")
                                  : swt("providers.openrouterExcludeAction")}
                              </Button>
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            ) : (
              <div className="rounded-lg border border-dashed py-12 text-center text-xs text-muted-foreground">
                {endpointsError || swt("providers.openrouterNoProviders")}
              </div>
            )}
          </CardContent>
        </Card>
      </div>

      {/* ── Section 3: Full Routing & Request Policy Controls ── */}
      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-sm">
            <SlidersHorizontalIcon className="size-4 text-cyan-500" />
            {swt("providers.openrouterPolicyTitle")}
          </CardTitle>
        </CardHeader>
        <CardContent className="grid gap-4">
          <div className="grid gap-3 md:grid-cols-2">
            <div className="grid gap-1.5">
              <Label htmlFor="or-ws-preferred" className="text-xs">
                {swt("providers.openrouterCustomProvidersLabel")}
              </Label>
              <Input
                id="or-ws-preferred"
                className="h-8 font-mono text-xs"
                placeholder={swt("providers.openrouterCustomProvidersPlaceholder")}
                value={preferredText}
                onChange={(e) => setPreferredText(e.target.value)}
              />
            </div>

            <div className="grid gap-1.5">
              <Label htmlFor="or-ws-ignored" className="text-xs">
                {swt("providers.openrouterExcludedProvidersLabel")}
              </Label>
              <Input
                id="or-ws-ignored"
                className="h-8 font-mono text-xs"
                placeholder={swt("providers.openrouterExcludedProvidersPlaceholder")}
                value={ignoredText}
                onChange={(e) => setIgnoredText(e.target.value)}
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-3">
            <div className="grid gap-1.5">
              <Label className="text-xs">{swt("providers.openrouterRoutingStrategy")}</Label>
              <Select value={routingSort || UNSET} onValueChange={(v) => setRoutingSort(v === UNSET ? "" : v)}>
                <SelectTrigger className="h-8 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="price">{swt("providers.openrouterStrategyPrice")}</SelectItem>
                  <SelectItem value="throughput">{swt("providers.openrouterStrategyThroughput")}</SelectItem>
                  <SelectItem value="latency">{swt("providers.openrouterStrategyLatency")}</SelectItem>
                  <SelectItem value={UNSET}>{swt("providers.openrouterStrategyDefault")}</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className="grid gap-1.5">
              <Label className="text-xs">{swt("providers.openrouterPartitionLabel")}</Label>
              <Select value={partition || UNSET} onValueChange={(v) => setPartition(v === UNSET ? "" : v)}>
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

            <div className="grid gap-1.5">
              <Label className="text-xs">{swt("providers.openrouterDataCollectionLabel")}</Label>
              <Select value={dataCollection || UNSET} onValueChange={(v) => setDataCollection(v === UNSET ? "" : v)}>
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

          <div className="flex flex-wrap items-center gap-x-6 gap-y-2 rounded-lg border border-border/70 bg-muted/15 px-3 py-2.5">
            <div className="flex items-center gap-2 text-xs">
              <Switch
                id="or-ws-strict-only-sw"
                checked={strictOnly}
                disabled={preferredProviders.length === 0}
                onCheckedChange={(v) => {
                  setStrictOnly(v);
                  if (v) setAllowFallbacks(false);
                }}
              />
              <Label htmlFor="or-ws-strict-only-sw" className="font-normal text-xs">
                {swt("providers.openrouterStrictOnlyLabel")}
              </Label>
            </div>

            <div className="flex items-center gap-2 text-xs">
              <Switch
                id="or-ws-allow-fallbacks-sw"
                checked={strictOnly ? false : allowFallbacks}
                disabled={strictOnly}
                onCheckedChange={setAllowFallbacks}
              />
              <Label htmlFor="or-ws-allow-fallbacks-sw" className="font-normal text-xs">
                {swt("providers.openrouterAllowFallbacksLabel")}
              </Label>
            </div>

            <div className="flex items-center gap-2 text-xs">
              <Switch id="or-ws-req-params-sw" checked={requireParameters} onCheckedChange={setRequireParameters} />
              <Label htmlFor="or-ws-req-params-sw" className="font-normal text-xs">
                {swt("providers.openrouterRequireParamsLabel")}
              </Label>
            </div>

            <div className="flex items-center gap-2 text-xs">
              <Switch id="or-ws-zdr-sw" checked={zdr} onCheckedChange={setZdr} />
              <Label htmlFor="or-ws-zdr-sw" className="flex items-center gap-1 font-normal text-xs">
                <ShieldCheckIcon className="size-3.5 text-emerald-500" />
                {swt("providers.openrouterZdrLabel")}
              </Label>
            </div>

            <div className="flex items-center gap-2 text-xs">
              <Switch id="or-ws-middleout-sw" checked={middleOut} onCheckedChange={setMiddleOut} />
              <Label htmlFor="or-ws-middleout-sw" className="font-normal text-xs">
                {swt("providers.openrouterTransformsLabel")}
              </Label>
            </div>
          </div>

          <div className="grid gap-3 md:grid-cols-2">
            <div className="grid gap-1.5">
              <Label className="text-xs">{swt("providers.openrouterQuantizationsLabel")}</Label>
              <div className="flex flex-wrap gap-1.5">
                {OPENROUTER_QUANTIZATIONS.map((q) => {
                  const active = quantizations.includes(q);
                  return (
                    <button
                      key={q}
                      type="button"
                      onClick={() => toggleQuantization(q)}
                      className={cn(
                        "rounded-md border px-2.5 py-1 font-mono text-[11px] transition-colors",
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
              <Label htmlFor="or-ws-fallback-models" className="text-xs">
                {swt("providers.openrouterFallbackModelsLabel")}
              </Label>
              <Input
                id="or-ws-fallback-models"
                className="h-8 font-mono text-xs"
                placeholder={swt("providers.openrouterFallbackModelsPlaceholder")}
                value={fallbackModelsText}
                onChange={(e) => setFallbackModelsText(e.target.value)}
              />
            </div>
          </div>

          <div className="grid gap-1.5">
            <Label className="text-xs">{swt("providers.openrouterMaxPriceTitle")}</Label>
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
              <Input
                type="number"
                min={0}
                step="0.01"
                className="h-8 font-mono text-xs"
                placeholder="Prompt $/1M"
                value={maxPricePrompt}
                onChange={(e) => setMaxPricePrompt(e.target.value)}
              />
              <Input
                type="number"
                min={0}
                step="0.01"
                className="h-8 font-mono text-xs"
                placeholder="Completion $/1M"
                value={maxPriceCompletion}
                onChange={(e) => setMaxPriceCompletion(e.target.value)}
              />
              <Input
                type="number"
                min={0}
                step="0.001"
                className="h-8 font-mono text-xs"
                placeholder="Request $"
                value={maxPriceRequest}
                onChange={(e) => setMaxPriceRequest(e.target.value)}
              />
              <Input
                type="number"
                min={0}
                step="0.001"
                className="h-8 font-mono text-xs"
                placeholder="Image $"
                value={maxPriceImage}
                onChange={(e) => setMaxPriceImage(e.target.value)}
              />
            </div>
          </div>

          <Separator />

          <div className="grid gap-2">
            <Label className="text-xs font-medium">{swt("providers.openrouterReasoningTitle")}</Label>
            <div className="grid gap-3 sm:grid-cols-4">
              <div className="grid gap-1">
                <Label className="text-[11px]">{swt("interface.m1413")}</Label>
                <Select value={thinkingType || UNSET} onValueChange={(v) => setThinkingType(v === UNSET ? "" : v)}>
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value={UNSET}>{swt("interface.m1329")}</SelectItem>
                    <SelectItem value="enabled">{swt("interface.m0210")}</SelectItem>
                    <SelectItem value="disabled">{swt("interface.m0211")}</SelectItem>
                    <SelectItem value="adaptive">{swt("settings.thinkingAdaptive")}</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="grid gap-1">
                <Label className="text-[11px]">{swt("interface.m1415")}</Label>
                <Select
                  value={reasoningEffort || UNSET}
                  onValueChange={(v) => setReasoningEffort(v === UNSET ? "" : v)}
                >
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value={UNSET}>{swt("interface.m1329")}</SelectItem>
                    <SelectItem value="low">low</SelectItem>
                    <SelectItem value="medium">medium</SelectItem>
                    <SelectItem value="high">high</SelectItem>
                    <SelectItem value="xhigh">xhigh</SelectItem>
                    <SelectItem value="max">max</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="grid gap-1">
                <Label htmlFor="or-ws-rmax" className="text-[11px]">
                  {swt("providers.openrouterReasoningMaxTokensLabel")}
                </Label>
                <Input
                  id="or-ws-rmax"
                  type="number"
                  min={0}
                  className="h-8 font-mono text-xs"
                  placeholder="0 (unset)"
                  value={reasoningMaxTokens}
                  onChange={(e) => setReasoningMaxTokens(e.target.value)}
                />
              </div>

              <div className="flex items-end pb-1.5">
                <div className="flex items-center gap-2 text-xs">
                  <Switch id="or-ws-rexclude-sw" checked={reasoningExclude} onCheckedChange={setReasoningExclude} />
                  <Label htmlFor="or-ws-rexclude-sw" className="font-normal text-xs">
                    {swt("providers.openrouterReasoningExcludeLabel")}
                  </Label>
                </div>
              </div>
            </div>
          </div>
        </CardContent>
      </Card>

      {/* ── Section 4: Global Activation & Per-Agent / Role Override Matrix ── */}
      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-sm">
            <BotIcon className="size-4 text-cyan-500" />
            {swt("providers.openrouterOverridesTitle")}
          </CardTitle>
          <CardDescription>{swt("providers.openrouterOverridesDesc")}</CardDescription>
        </CardHeader>
        <CardContent className="grid gap-4">
          {/* Save & Activate Bar */}
          <div className="flex flex-col gap-3 rounded-lg border border-cyan-500/30 bg-cyan-500/6 p-3.5">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="flex items-start gap-2">
                <UnlinkIcon className="mt-0.5 size-3.5 shrink-0 text-cyan-600 dark:text-cyan-400" />
                <div className="space-y-0.5">
                  <Label htmlFor="or-ws-unbind" className="font-medium text-xs">
                    {swt("providers.openrouterUnbindAgentsLabel")}
                  </Label>
                  <p className="font-mono text-[11px] text-muted-foreground">
                    {pinnedBuiltinCount > 0
                      ? swt("providers.openrouterUnbindAgentsCount", { count: pinnedBuiltinCount })
                      : swt("providers.openrouterUnbindAgentsNone")}
                  </p>
                  <p className="text-[11px] text-muted-foreground">{swt("providers.openrouterActivateHelp")}</p>
                </div>
              </div>
              <Switch id="or-ws-unbind" checked={unbindAgentsOnActivate} onCheckedChange={setUnbindAgentsOnActivate} />
            </div>

            <div className="flex flex-wrap items-center justify-end gap-2 border-t border-cyan-500/20 pt-2.5">
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={testing || saving}
                onClick={() => void handleTestConnection()}
              >
                {testing ? <Loader2Icon className="size-3.5 animate-spin" /> : <PlugZapIcon className="size-3.5" />}
                {swt("interface.m1418")}
              </Button>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={saving || testing}
                onClick={() => void handleSave(false)}
              >
                {saving ? <Loader2Icon className="size-3.5 animate-spin" /> : <SaveIcon className="size-3.5" />}
                {swt("providers.openrouterSaveProfile")}
              </Button>
              <Button type="button" size="sm" disabled={saving || testing} onClick={() => void handleSave(true)}>
                {saving ? <Loader2Icon className="size-3.5 animate-spin" /> : <SparklesIcon className="size-3.5" />}
                {swt("providers.openrouterSaveActivate")}
              </Button>
            </div>
          </div>

          {/* Inline Per-Agent / Role Override Matrix */}
          <div className="overflow-x-auto rounded-lg border">
            <table className="w-full text-left text-xs">
              <thead className="border-b bg-muted/50 font-mono text-[10px] uppercase text-muted-foreground">
                <tr>
                  <th className="px-3 py-2">{swt("providers.openrouterAgentColAgent")}</th>
                  <th className="px-3 py-2">{swt("providers.openrouterAgentColBinding")}</th>
                  <th className="px-3 py-2">{swt("providers.openrouterAgentColEffective")}</th>
                  <th className="px-3 py-2 text-right">{swt("providers.openrouterAgentColOverride")}</th>
                </tr>
              </thead>
              <tbody className="divide-y">
                {sortedAgents.map((agent) => {
                  const isExpanded = expandedAgentKey === agent.key;
                  const isBusy = busyAgentKey === agent.key;
                  const hasOv = hasOpenRouterOverride(agent.openrouter_override);
                  const draft =
                    agent.key in agentOverrideDrafts
                      ? agentOverrideDrafts[agent.key]
                      : (agent.openrouter_override ?? null);
                  const eff = agent.effective_llm;
                  const effDisplay = formatActiveLLMDisplay({
                    model: eff?.effective_model,
                    profileName: eff?.effective_profile_name,
                    overrideSource: eff?.override_source,
                    providerRouting: eff?.effective_provider_routing,
                  });

                  return (
                    <React.Fragment key={agent.key}>
                      <tr className={cn("hover:bg-muted/20", hasOv && "bg-cyan-500/5")}>
                        <td className="px-3 py-2.5">
                          <div className="flex items-center gap-1.5">
                            <span className="font-medium">{agent.name}</span>
                            <code className="rounded bg-muted px-1 py-0.5 font-mono text-[10px] text-muted-foreground">
                              {agent.key}
                            </code>
                            {!agent.builtin && (
                              <Badge variant="outline" className="h-4 px-1 text-[9px]">
                                custom
                              </Badge>
                            )}
                          </div>
                        </td>

                        <td className="px-3 py-2.5">
                          <Select
                            value={agent.llm_profile_id != null ? String(agent.llm_profile_id) : INHERIT_GLOBAL}
                            disabled={isBusy}
                            onValueChange={(v) => void updateAgentBinding(agent.key, v)}
                          >
                            <SelectTrigger className="h-7 w-56 font-mono text-[11px]">
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value={INHERIT_GLOBAL}>{swt("providers.openrouterInheritGlobal")}</SelectItem>
                              {profiles.map((p) => (
                                <SelectItem key={p.id} value={p.id}>
                                  {p.name} ({p.model})
                                </SelectItem>
                              ))}
                            </SelectContent>
                          </Select>
                        </td>

                        <td className="px-3 py-2.5">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <code className="font-mono text-[11px]">{effDisplay.primaryLabel || "—"}</code>
                            {effDisplay.hasOverride && effDisplay.overrideBadge && (
                              <Badge
                                variant="outline"
                                className={cn(
                                  "h-4 px-1 font-mono text-[9px]",
                                  eff?.override_source === "agent_override" &&
                                    "border-cyan-500/50 bg-cyan-500/10 text-cyan-700 dark:text-cyan-300",
                                  eff?.override_source === "agent_binding" &&
                                    "border-amber-500/50 bg-amber-500/10 text-amber-700 dark:text-amber-300",
                                )}
                              >
                                {effDisplay.overrideBadge}
                              </Badge>
                            )}
                          </div>
                          {(effDisplay.customProfileName || effDisplay.routingSummary) && (
                            <div className="mt-0.5 truncate text-[10px] text-muted-foreground">
                              {[effDisplay.customProfileName, effDisplay.routingSummary].filter(Boolean).join(" · ")}
                            </div>
                          )}
                        </td>

                        <td className="px-3 py-2.5 text-right">
                          <div className="inline-flex items-center gap-1">
                            {hasOv && (
                              <Button
                                type="button"
                                size="sm"
                                variant="ghost"
                                className="h-7 px-2 text-[11px] text-destructive hover:text-destructive"
                                disabled={isBusy}
                                onClick={() => void saveAgentOverride(agent.key, null)}
                              >
                                <Trash2Icon className="size-3" />
                                {swt("providers.openrouterClearOverride")}
                              </Button>
                            )}
                            <Button
                              type="button"
                              size="sm"
                              variant={isExpanded || hasOv ? "secondary" : "outline"}
                              className="h-7 gap-1 px-2 text-[11px]"
                              disabled={isBusy}
                              onClick={() => {
                                if (!isExpanded) {
                                  setAgentOverrideDrafts((prev) => ({
                                    ...prev,
                                    [agent.key]: agent.openrouter_override ?? null,
                                  }));
                                  setExpandedAgentKey(agent.key);
                                } else {
                                  setExpandedAgentKey(null);
                                }
                              }}
                            >
                              {isExpanded ? (
                                <ChevronUpIcon className="size-3" />
                              ) : (
                                <ChevronDownIcon className="size-3" />
                              )}
                              {swt("providers.openrouterEditOverride")}
                            </Button>
                          </div>
                        </td>
                      </tr>

                      {isExpanded && (
                        <tr className="bg-muted/20">
                          <td colSpan={4} className="p-3">
                            <div className="grid gap-3 rounded-lg border bg-background p-3">
                              <OpenRouterOverrideFields
                                idPrefix={`or-agent-${agent.key}`}
                                value={draft}
                                disabled={isBusy}
                                onChange={(next) =>
                                  setAgentOverrideDrafts((prev) => ({
                                    ...prev,
                                    [agent.key]: next,
                                  }))
                                }
                              />
                              <div className="flex justify-end gap-2 border-t pt-2">
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="ghost"
                                  disabled={isBusy}
                                  onClick={() => setExpandedAgentKey(null)}
                                >
                                  {swt("interface.m0211")}
                                </Button>
                                <Button
                                  type="button"
                                  size="sm"
                                  disabled={isBusy}
                                  onClick={() => void saveAgentOverride(agent.key, draft)}
                                >
                                  {isBusy ? (
                                    <Loader2Icon className="size-3.5 animate-spin" />
                                  ) : (
                                    <SaveIcon className="size-3.5" />
                                  )}
                                  {swt("providers.openrouterSaveOverride")}
                                </Button>
                              </div>
                            </div>
                          </td>
                        </tr>
                      )}
                    </React.Fragment>
                  );
                })}
              </tbody>
            </table>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}
