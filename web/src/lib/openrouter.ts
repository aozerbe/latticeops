import type {
  Agent,
  EffectiveLLM,
  LLMModelDetail,
  LLMProfile,
  LLMProviderRouting,
  OpenRouterEndpointMetric,
  OpenRouterOverride,
  OpenRouterProviderMaxPrice,
} from "./types.ts";

export const OPENROUTER_BASE_URL = "https://openrouter.ai/api/v1";

export const OPENROUTER_QUANTIZATIONS = ["fp8", "bf16", "fp16", "int8", "int4", "unknown"] as const;

export const OPENROUTER_BUILTIN_AGENT_KEYS = [
  "master",
  "mainagent",
  "planner",
  "worker",
  "pentest",
  "goals",
  "auto",
  "reporter",
  "retester",
] as const;

export type OpenRouterModelFilterMode = "tools" | "all" | "free" | "reasoning";
export type OpenRouterModelSortMode = "default" | "cheapest" | "context";

export function isOpenRouterProfile(p: Pick<LLMProfile, "base_url">): boolean {
  const raw = (p.base_url ?? "").trim();
  if (!raw) return false;
  try {
    const hasSchemeWithAuthority = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(raw);
    if (!hasSchemeWithAuthority && /^[a-zA-Z][a-zA-Z0-9+.-]*:(?!\d)/.test(raw)) {
      return false;
    }
    const normalized = hasSchemeWithAuthority ? raw : `https://${raw.replace(/^\/+/, "")}`;
    const parsed = new URL(normalized);
    if (parsed.protocol !== "https:" && parsed.protocol !== "http:") return false;
    const host = parsed.hostname.toLowerCase().replace(/\.+$/, "");
    return host === "openrouter.ai" || host.endsWith(".openrouter.ai");
  } catch {
    return false;
  }
}

export function formatContextLength(n?: number): string {
  if (!n || n <= 0) return "";
  if (n >= 1_000_000) {
    const m = n / 1_000_000;
    return `${Number.isInteger(m) ? m : m.toFixed(1)}M`;
  }
  return `${Math.round(n / 1000)}K`;
}

export function parseOpenRouterMaxTokens(raw: string | number | null | undefined, fallback = 16384): number {
  if (raw === null || raw === undefined) return fallback;
  if (typeof raw === "number") {
    return Number.isFinite(raw) ? Math.max(0, Math.floor(raw)) : fallback;
  }
  const trimmed = raw.trim();
  if (trimmed === "") return fallback;
  const n = Number(trimmed);
  return Number.isFinite(n) ? Math.max(0, Math.floor(n)) : fallback;
}

export function formatPerMillionUsd(perToken: number): string {
  if (!Number.isFinite(perToken) || perToken < 0) return "";
  const perM = perToken * 1_000_000;
  if (perM === 0) return "$0";
  if (perM < 0.01) return `$${perM.toFixed(4)}`;
  return `$${perM.toFixed(2)}`;
}

export function formatOpenRouterPricing(
  pricing?: { prompt?: string; completion?: string; request?: string; image?: string },
  isFree?: boolean,
): string {
  if (isFree) return "FREE";
  if (!pricing) return "";
  const p = Number(pricing.prompt);
  const c = Number(pricing.completion);
  if (!Number.isFinite(p) || !Number.isFinite(c)) return "";
  if (p === 0 && c === 0) return "FREE";
  return `${formatPerMillionUsd(p)} / ${formatPerMillionUsd(c)} per 1M`;
}

export function formatEndpointMetric(metric: OpenRouterEndpointMetric | undefined, unit: "ms" | "tok/s"): string {
  if (metric == null) return "";
  if (typeof metric === "number") {
    if (!Number.isFinite(metric) || metric <= 0) return "";
    return `${Math.round(metric)}${unit === "ms" ? "ms" : " tok/s"}`;
  }
  if (typeof metric === "object") {
    const p50 = typeof metric.p50 === "number" && Number.isFinite(metric.p50) ? Math.round(metric.p50) : null;
    const p95 = typeof metric.p95 === "number" && Number.isFinite(metric.p95) ? Math.round(metric.p95) : null;
    if (p50 != null && p95 != null) {
      return unit === "ms" ? `${p50}/${p95}ms` : `${p50} tok/s`;
    }
    if (p50 != null) return unit === "ms" ? `${p50}ms` : `${p50} tok/s`;
    if (p95 != null) return unit === "ms" ? `${p95}ms` : `${p95} tok/s`;
  }
  return "";
}

export function parseProviderList(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of raw.split(",")) {
    const trimmed = part.trim();
    if (!trimmed) continue;
    const key = trimmed.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(trimmed);
  }
  return out;
}

function cleanUniqueStrings(items?: string[], lowercase = false): string[] | undefined {
  if (!items || items.length === 0) return undefined;
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of items) {
    let val = raw.trim();
    if (!val) continue;
    if (lowercase) val = val.toLowerCase();
    const key = val.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(val);
  }
  return out.length > 0 ? out : undefined;
}

function normalizeMaxPrice(mp?: OpenRouterProviderMaxPrice | null): OpenRouterProviderMaxPrice | undefined {
  if (!mp) return undefined;
  const clean = (v?: number) => (typeof v === "number" && Number.isFinite(v) && v >= 0 ? v : undefined);
  const prompt = clean(mp.prompt);
  const completion = clean(mp.completion);
  const request = clean(mp.request);
  const image = clean(mp.image);
  if (prompt === undefined && completion === undefined && request === undefined && image === undefined) {
    return undefined;
  }
  return {
    ...(prompt !== undefined ? { prompt } : {}),
    ...(completion !== undefined ? { completion } : {}),
    ...(request !== undefined ? { request } : {}),
    ...(image !== undefined ? { image } : {}),
  };
}

export function normalizeProviderRouting(r?: LLMProviderRouting | null): LLMProviderRouting | undefined {
  if (!r) return undefined;
  const order = cleanUniqueStrings(r.order);
  const only = cleanUniqueStrings(r.only);
  const ignore = cleanUniqueStrings(r.ignore);
  const quantizations = cleanUniqueStrings(r.quantizations, true);
  const sort = r.sort === "price" || r.sort === "throughput" || r.sort === "latency" ? r.sort : undefined;
  const partition = r.partition === "model" || r.partition === "none" ? r.partition : undefined;
  const dataCollection = r.data_collection === "allow" || r.data_collection === "deny" ? r.data_collection : undefined;
  const maxPrice = normalizeMaxPrice(r.max_price);

  const out: LLMProviderRouting = {
    ...(order ? { order } : {}),
    ...(only ? { only } : {}),
    ...(ignore ? { ignore } : {}),
    ...(sort ? { sort } : {}),
    ...(partition ? { partition } : {}),
    ...(r.allow_fallbacks !== undefined ? { allow_fallbacks: r.allow_fallbacks } : {}),
    ...(r.require_parameters !== undefined ? { require_parameters: r.require_parameters } : {}),
    ...(dataCollection ? { data_collection: dataCollection } : {}),
    ...(r.zdr !== undefined ? { zdr: r.zdr } : {}),
    ...(quantizations ? { quantizations } : {}),
    ...(maxPrice ? { max_price: maxPrice } : {}),
  };

  return Object.keys(out).length > 0 ? out : undefined;
}

export function normalizeOpenRouterOverride(o?: OpenRouterOverride | null): OpenRouterOverride | undefined {
  if (!o) return undefined;
  const model = (o.model ?? "").trim();
  const routing = normalizeProviderRouting(o.provider_routing);
  const models = cleanUniqueStrings(o.provider_models);
  const transforms = cleanUniqueStrings(o.transforms);
  const reasoningEffort = (o.reasoning_effort ?? "").trim().toLowerCase();
  const thinkingType = (o.thinking_type ?? "").trim().toLowerCase();
  const maxTokens =
    typeof o.reasoning_max_tokens === "number" && Number.isFinite(o.reasoning_max_tokens) && o.reasoning_max_tokens > 0
      ? Math.floor(o.reasoning_max_tokens)
      : undefined;
  const exclude = o.reasoning_exclude;

  const out: OpenRouterOverride = {
    ...(model ? { model } : {}),
    ...(routing ? { provider_routing: routing } : {}),
    ...(models ? { provider_models: models } : {}),
    ...(transforms ? { transforms } : {}),
    ...(reasoningEffort ? { reasoning_effort: reasoningEffort } : {}),
    ...(thinkingType ? { thinking_type: thinkingType } : {}),
    ...(maxTokens !== undefined ? { reasoning_max_tokens: maxTokens } : {}),
    ...(exclude !== undefined ? { reasoning_exclude: exclude } : {}),
  };

  return Object.keys(out).length > 0 ? out : undefined;
}

export function hasOpenRouterOverride(o?: OpenRouterOverride | null): boolean {
  return normalizeOpenRouterOverride(o) !== undefined;
}

export function summarizeProviderRouting(r?: LLMProviderRouting | null): string {
  if (!r) return "";
  const parts: string[] = [];
  if (r.only && r.only.length > 0) {
    parts.push(`only: ${r.only.join(", ")}`);
  } else if (r.order && r.order.length > 0) {
    parts.push(`prefer: ${r.order.join(", ")}`);
  }
  if (r.ignore && r.ignore.length > 0) {
    parts.push(`ignore: ${r.ignore.join(", ")}`);
  }
  if (r.sort === "price") parts.push("cheapest");
  else if (r.sort === "throughput") parts.push("fastest");
  else if (r.sort === "latency") parts.push("low-latency");
  if (r.partition === "none") parts.push("partition: none");
  else if (r.partition === "model") parts.push("partition: model");
  if (r.zdr) parts.push("ZDR");
  if (r.data_collection === "deny") parts.push("no data retention");
  if (r.require_parameters) parts.push("require params");
  if (r.quantizations && r.quantizations.length > 0) {
    parts.push(`quant: ${r.quantizations.join("/")}`);
  }
  if (r.max_price?.prompt != null || r.max_price?.completion != null) {
    const p = r.max_price.prompt != null ? `$${r.max_price.prompt}` : "*";
    const c = r.max_price.completion != null ? `$${r.max_price.completion}` : "*";
    parts.push(`max: ${p}/${c}`);
  }
  return parts.join(" · ");
}

export function modelPromptPricePerMillion(d?: LLMModelDetail): number | null {
  if (!d) return null;
  if (d.is_free) return 0;
  const p = Number(d.pricing?.prompt);
  if (!Number.isFinite(p) || p < 0) return null;
  return p * 1_000_000;
}

export function modelSortPrice(d?: LLMModelDetail): number {
  if (!d) return Number.POSITIVE_INFINITY;
  if (d.is_free) return 0;
  const p = Number(d.pricing?.prompt);
  const c = Number(d.pricing?.completion);
  if (!Number.isFinite(p) || !Number.isFinite(c)) return Number.POSITIVE_INFINITY;
  return p + c;
}

export function filterAndSortOpenRouterModels(
  models: string[],
  detailMap: Map<string, LLMModelDetail>,
  opts: {
    search?: string;
    filterMode?: OpenRouterModelFilterMode;
    sortMode?: OpenRouterModelSortMode;
    maxPromptPricePerMillion?: number | null;
  },
): string[] {
  const q = (opts.search ?? "").trim().toLowerCase();
  const filterMode = opts.filterMode ?? "all";
  const sortMode = opts.sortMode ?? "default";
  const maxPrompt = opts.maxPromptPricePerMillion;

  const out: string[] = [];
  for (const id of models) {
    const d = detailMap.get(id);
    if (filterMode === "tools" && d?.capabilities && !d.capabilities.includes("tools")) {
      continue;
    }
    if (filterMode === "free" && !d?.is_free && !id.toLowerCase().endsWith(":free")) {
      continue;
    }
    if (filterMode === "reasoning" && !d?.capabilities?.includes("thinking")) {
      continue;
    }
    if (typeof maxPrompt === "number" && Number.isFinite(maxPrompt) && maxPrompt >= 0) {
      const promptPerM = modelPromptPricePerMillion(d);
      if (promptPerM === null || promptPerM > maxPrompt) continue;
    }
    if (q) {
      const hay = `${id} ${d?.display_name ?? ""}`.toLowerCase();
      if (!hay.includes(q)) continue;
    }
    out.push(id);
  }

  if (sortMode === "cheapest") {
    out.sort((a, b) => modelSortPrice(detailMap.get(a)) - modelSortPrice(detailMap.get(b)));
  } else if (sortMode === "context") {
    out.sort((a, b) => (detailMap.get(b)?.context_length ?? 0) - (detailMap.get(a)?.context_length ?? 0));
  }
  return out;
}

export function countPinnedBuiltinAgents(agents: Agent[], targetProfileId?: string | number | null): number {
  const target = targetProfileId != null && targetProfileId !== "" ? Number(targetProfileId) : null;
  let count = 0;
  for (const a of agents) {
    if (!a.builtin || a.llm_profile_id == null) continue;
    if (target != null && Number.isFinite(target) && a.llm_profile_id === target) continue;
    count += 1;
  }
  return count;
}

export function formatOpenRouterError(raw?: string): { title: string; detail: string; hint?: string } | null {
  const msg = (raw ?? "").trim();
  if (!msg) return null;
  const lower = msg.toLowerCase();
  if (lower.includes("no upstream providers match") || lower.includes("no allowed providers")) {
    return {
      title: "Routing Filter Conflict",
      detail: msg,
      hint: "Relax provider.only / ignore / quantizations / zdr / require_parameters or enable allow_fallbacks.",
    };
  }
  if (lower.includes("401") || lower.includes("403") || lower.includes("invalid api key") || lower.includes("auth")) {
    return {
      title: "OpenRouter Authentication Error",
      detail: msg,
      hint: "Verify your sk-or-v1- API key and account permissions.",
    };
  }
  if (lower.includes("402") || lower.includes("insufficient credits") || lower.includes("quota")) {
    return {
      title: "OpenRouter Credits / Quota Exhausted",
      detail: msg,
      hint: "Add credits on OpenRouter or switch to a :free model / lower max_tokens.",
    };
  }
  if (lower.includes("429") || lower.includes("rate limit")) {
    return {
      title: "Upstream Rate Limited",
      detail: msg,
      hint: "Allow fallback providers or adjust rate limits / routing order.",
    };
  }
  return {
    title: "OpenRouter Diagnostic Error",
    detail: msg,
  };
}

export interface ChatEffectiveDisplay {
  model: string;
  profileName: string;
  overrideSource: string;
  differsFromGlobal: boolean;
  routingSummary: string;
  badgeLabel: string;
}

export function resolveChatEffectiveDisplay(opts: {
  profiles: LLMProfile[];
  agent?: Agent;
  convProfileId: number | null;
  contextEffectiveLLM?: EffectiveLLM | null;
}): ChatEffectiveDisplay {
  const { profiles, agent, convProfileId, contextEffectiveLLM } = opts;
  const globalDefault = profiles.find((p) => p.is_default) ?? null;

  const badgeForSource = (source: string): string => {
    switch (source) {
      case "agent_override":
        return "Agent override";
      case "task_override":
        return "Task override";
      case "agent_binding":
        return "Agent pin";
      case "conversation_pin":
        return "Chat pin";
      case "task_chain":
        return "Task profile";
      default:
        return "";
    }
  };

  if (contextEffectiveLLM?.effective_model) {
    const src = contextEffectiveLLM.override_source || "global_profile";
    const differs =
      src === "agent_override" ||
      src === "task_override" ||
      src === "agent_binding" ||
      src === "conversation_pin" ||
      src === "task_chain" ||
      (globalDefault != null &&
        contextEffectiveLLM.effective_profile_id != null &&
        String(contextEffectiveLLM.effective_profile_id) !== globalDefault.id) ||
      (globalDefault != null && contextEffectiveLLM.effective_model !== globalDefault.model);
    return {
      model: contextEffectiveLLM.effective_model,
      profileName: contextEffectiveLLM.effective_profile_name || contextEffectiveLLM.effective_model,
      overrideSource: src,
      differsFromGlobal: differs,
      routingSummary: summarizeProviderRouting(contextEffectiveLLM.effective_provider_routing),
      badgeLabel: badgeForSource(src),
    };
  }

  // Fallback resolution matching backend precedence:
  // 1) agent binding (unless overridden by agent.effective_llm)
  // 2) conversation pin (if agent is not bound)
  // 3) agent.effective_llm
  // 4) global default
  if (agent?.llm_profile_id == null && convProfileId != null) {
    const pinned = profiles.find((p) => Number(p.id) === convProfileId);
    if (pinned) {
      const ov = normalizeOpenRouterOverride(agent?.openrouter_override);
      const effectiveModel = ov?.model || pinned.model;
      const effectiveRouting = ov?.provider_routing ?? pinned.provider_routing;
      const source = ov ? "agent_override" : "conversation_pin";
      return {
        model: effectiveModel,
        profileName: pinned.name,
        overrideSource: source,
        differsFromGlobal: !pinned.is_default || Boolean(ov),
        routingSummary: summarizeProviderRouting(effectiveRouting),
        badgeLabel: badgeForSource(source),
      };
    }
  }

  if (agent?.effective_llm?.effective_model) {
    const eff = agent.effective_llm;
    const src = eff.override_source || (agent.llm_profile_id != null ? "agent_binding" : "global_profile");
    const differs =
      src !== "global_profile" && src !== "environment" && src !== "none"
        ? true
        : globalDefault != null && eff.effective_model !== globalDefault.model;
    return {
      model: eff.effective_model,
      profileName: eff.effective_profile_name || eff.effective_model,
      overrideSource: src,
      differsFromGlobal: differs,
      routingSummary: summarizeProviderRouting(eff.effective_provider_routing),
      badgeLabel: badgeForSource(src),
    };
  }

  if (agent?.llm_profile_id != null) {
    const bound = profiles.find((p) => Number(p.id) === agent.llm_profile_id);
    if (bound) {
      const ov = normalizeOpenRouterOverride(agent.openrouter_override);
      const effectiveModel = ov?.model || bound.model;
      const source = ov ? "agent_override" : "agent_binding";
      return {
        model: effectiveModel,
        profileName: bound.name,
        overrideSource: source,
        differsFromGlobal: !bound.is_default || Boolean(ov),
        routingSummary: summarizeProviderRouting(ov?.provider_routing ?? bound.provider_routing),
        badgeLabel: badgeForSource(source),
      };
    }
  }

  if (globalDefault) {
    const ov = normalizeOpenRouterOverride(agent?.openrouter_override);
    const effectiveModel = ov?.model || globalDefault.model;
    const source = ov ? "agent_override" : "global_profile";
    return {
      model: effectiveModel,
      profileName: globalDefault.name,
      overrideSource: source,
      differsFromGlobal: Boolean(ov),
      routingSummary: summarizeProviderRouting(ov?.provider_routing ?? globalDefault.provider_routing),
      badgeLabel: badgeForSource(source),
    };
  }

  return {
    model: "",
    profileName: "",
    overrideSource: "none",
    differsFromGlobal: false,
    routingSummary: "",
    badgeLabel: "",
  };
}

export function formatAutoOpenRouterProfileName(modelId: string, displayName?: string | null): string {
  const label = (displayName ?? "").trim() || modelId.trim();
  if (!label) return "OpenRouter";
  return `OpenRouter · ${label}`.slice(0, 80);
}

export function isAutoOpenRouterProfileName(name: string | null | undefined, prevModel?: string | null): boolean {
  const trimmed = (name ?? "").trim();
  if (!trimmed) return true;
  if (trimmed.toLowerCase() === "openrouter") return true;
  if (/^openrouter\s*·\s*.+$/i.test(trimmed)) return true;
  const prev = (prevModel ?? "").trim();
  if (prev && trimmed === prev) return true;
  return false;
}

export interface OpenRouterModelRoutingState {
  preferredText: string;
  ignoredText: string;
  strictOnly: boolean;
  allowFallbacks: boolean;
  fallbackModelsText: string;
}

export function hydrateProviderRoutingState(
  r?: LLMProviderRouting | null,
  hasExistingProfile = true,
): {
  routingSort: string;
  partition: string;
  preferredText: string;
  ignoredText: string;
  strictOnly: boolean;
  allowFallbacks: boolean;
  requireParameters: boolean;
  dataCollection: string;
  zdr: boolean;
  quantizations: string[];
  maxPricePrompt: string;
  maxPriceCompletion: string;
  maxPriceRequest: string;
  maxPriceImage: string;
} {
  const routingSort = r?.sort || (hasExistingProfile ? "" : "price");
  const partition = r?.partition || "";
  let preferredText = "";
  let strictOnly = false;
  let allowFallbacks = r?.allow_fallbacks ?? true;
  if (r?.only?.length) {
    preferredText = r.only.join(", ");
    strictOnly = true;
    allowFallbacks = r.allow_fallbacks ?? false;
  } else if (r?.order?.length) {
    preferredText = r.order.join(", ");
    // Never coerce `order` + `allow_fallbacks: false` into `strictOnly` (`only`).
    strictOnly = false;
    allowFallbacks = r.allow_fallbacks ?? true;
  }
  return {
    routingSort,
    partition,
    preferredText,
    ignoredText: r?.ignore?.join(", ") ?? "",
    strictOnly,
    allowFallbacks,
    requireParameters: Boolean(r?.require_parameters),
    dataCollection: r?.data_collection ?? "",
    zdr: Boolean(r?.zdr),
    quantizations: r?.quantizations ?? [],
    maxPricePrompt: r?.max_price?.prompt != null ? String(r.max_price.prompt) : "",
    maxPriceCompletion: r?.max_price?.completion != null ? String(r.max_price.completion) : "",
    maxPriceRequest: r?.max_price?.request != null ? String(r.max_price.request) : "",
    maxPriceImage: r?.max_price?.image != null ? String(r.max_price.image) : "",
  };
}

export function resetModelSpecificRouting(
  prevModel: string | null | undefined,
  nextModel: string | null | undefined,
  current: OpenRouterModelRoutingState,
): { changed: boolean; routing: OpenRouterModelRoutingState } {
  if ((prevModel ?? "").trim() === (nextModel ?? "").trim()) {
    return { changed: false, routing: current };
  }
  return {
    changed: true,
    routing: {
      preferredText: "",
      ignoredText: "",
      strictOnly: false,
      allowFallbacks: true,
      fallbackModelsText: "",
    },
  };
}

export interface ActiveLLMDisplayInput {
  model?: string | null;
  profileName?: string | null;
  overrideSource?: string | null;
  providerRouting?: LLMProviderRouting | null;
  hasFailover?: boolean;
}

export interface ActiveLLMDisplayResult {
  primaryLabel: string;
  customProfileName: string;
  overrideBadge: string;
  routingSummary: string;
  hasOverride: boolean;
  tooltip: string;
}

const OVERRIDE_BADGE_MAP: Record<string, string> = {
  agent_override: "Agent override",
  task_override: "Task override",
  agent_binding: "Agent pin",
  conversation_pin: "Chat pin",
  task_chain: "Task profile",
};

export function formatActiveLLMDisplay(input: ActiveLLMDisplayInput): ActiveLLMDisplayResult {
  const model = (input.model ?? "").trim();
  const rawProfile = (input.profileName ?? "").trim();
  const source = (input.overrideSource ?? "").trim();
  const routingSummary = summarizeProviderRouting(input.providerRouting);
  const hasFailover = Boolean(input.hasFailover);

  const isOverrideSource =
    source !== "" && source !== "none" && source !== "global_profile" && source !== "environment";
  const hasOverride = isOverrideSource || hasFailover;

  const isRedundantProfile = !rawProfile || rawProfile === model || isAutoOpenRouterProfileName(rawProfile, model);
  const customProfileName = isRedundantProfile ? "" : rawProfile;
  const primaryLabel = model || rawProfile;

  const overrideBadge = OVERRIDE_BADGE_MAP[source] ?? (hasFailover ? "Failover" : "");

  const tooltip = [
    customProfileName,
    primaryLabel,
    hasOverride && source && source !== "none" ? source : "",
    routingSummary,
  ]
    .filter(Boolean)
    .join(" · ");

  return {
    primaryLabel,
    customProfileName,
    overrideBadge,
    routingSummary,
    hasOverride,
    tooltip,
  };
}
