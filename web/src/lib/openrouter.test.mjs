import { catalogs } from "../i18n/catalog.ts";
import {
  countPinnedBuiltinAgents,
  filterAndSortOpenRouterModels,
  formatActiveLLMDisplay,
  formatAutoOpenRouterProfileName,
  formatEndpointMetric,
  formatOpenRouterError,
  formatOpenRouterPricing,
  hydrateProviderRoutingState,
  isAutoOpenRouterProfileName,
  isOpenRouterProfile,
  normalizeOpenRouterOverride,
  normalizeProviderRouting,
  parseOpenRouterMaxTokens,
  resetModelSpecificRouting,
  resolveChatEffectiveDisplay,
  summarizeProviderRouting,
} from "./openrouter.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("isOpenRouterProfile detects openrouter.ai hosts only", () => {
  assert.equal(isOpenRouterProfile({ base_url: "https://openrouter.ai/api/v1" }), true);
  assert.equal(isOpenRouterProfile({ base_url: "https://api.openrouter.ai/v1" }), true);
  assert.equal(isOpenRouterProfile({ base_url: "https://api.openai.com/v1" }), false);
  assert.equal(isOpenRouterProfile({ base_url: "http://evilopenrouter.ai/v1" }), false);
  assert.equal(isOpenRouterProfile({ base_url: "https://openrouter.ai.evil.com/v1" }), false);
  assert.equal(isOpenRouterProfile({ base_url: "evilopenrouter.ai/v1" }), false);
  assert.equal(isOpenRouterProfile({ base_url: "openrouter.ai.evil.com/v1" }), false);
  assert.equal(isOpenRouterProfile({ base_url: "openrouter.ai/api/v1" }), true);
  assert.equal(isOpenRouterProfile({ base_url: "https://evil.com/openrouter.ai" }), false);
  assert.equal(isOpenRouterProfile({ base_url: "mailto:user@openrouter.ai" }), false);
  assert.equal(isOpenRouterProfile({ base_url: "" }), false);
});

test("normalizeProviderRouting and normalizeOpenRouterOverride normalize full policy fields", () => {
  const routing = normalizeProviderRouting({
    order: ["Relace", "relace", "DeepInfra "],
    ignore: ["Together", "together"],
    sort: "latency",
    partition: "model",
    allow_fallbacks: false,
    require_parameters: true,
    data_collection: "deny",
    zdr: true,
    quantizations: ["FP8", "bf16", "fp8"],
    max_price: { prompt: 1.5, completion: -1, request: 0.01 },
  });
  assert.deepEqual(routing, {
    order: ["Relace", "DeepInfra"],
    ignore: ["Together"],
    sort: "latency",
    partition: "model",
    allow_fallbacks: false,
    require_parameters: true,
    data_collection: "deny",
    zdr: true,
    quantizations: ["fp8", "bf16"],
    max_price: { prompt: 1.5, request: 0.01 },
  });

  const ov = normalizeOpenRouterOverride({
    model: "  deepseek/deepseek-v3.2 ",
    provider_routing: routing,
    provider_models: ["qwen/qwen3-coder", "qwen/qwen3-coder"],
    transforms: ["middle-out"],
    reasoning_effort: "HIGH",
    thinking_type: "enabled",
    reasoning_max_tokens: 4096,
    reasoning_exclude: true,
  });
  assert.equal(ov?.model, "deepseek/deepseek-v3.2");
  assert.deepEqual(ov?.provider_models, ["qwen/qwen3-coder"]);
  assert.deepEqual(ov?.transforms, ["middle-out"]);
  assert.equal(ov?.reasoning_effort, "high");
  assert.equal(ov?.reasoning_max_tokens, 4096);
  assert.equal(ov?.reasoning_exclude, true);

  assert.equal(normalizeOpenRouterOverride({ model: "   " }), undefined);
});

test("filterAndSortOpenRouterModels handles filters, max prompt price, and sorting", () => {
  const details = new Map([
    [
      "deepseek/deepseek-v3.2",
      {
        model: "deepseek/deepseek-v3.2",
        display_name: "DeepSeek V3.2",
        context_length: 131072,
        pricing: { prompt: "0.00000028", completion: "0.00000042" }, // $0.28 / 1M
        capabilities: ["tools", "thinking"],
      },
    ],
    [
      "anthropic/claude-sonnet-4.5",
      {
        model: "anthropic/claude-sonnet-4.5",
        display_name: "Claude Sonnet 4.5",
        context_length: 200000,
        pricing: { prompt: "0.000003", completion: "0.000015" }, // $3.00 / 1M
        capabilities: ["tools", "thinking", "vision"],
      },
    ],
    [
      "meta-llama/llama-3.3-70b-instruct:free",
      {
        model: "meta-llama/llama-3.3-70b-instruct:free",
        display_name: "Llama 3.3 Free",
        context_length: 65536,
        pricing: { prompt: "0", completion: "0" },
        is_free: true,
        capabilities: ["tools"],
      },
    ],
  ]);
  const ids = [...details.keys()];

  assert.deepEqual(filterAndSortOpenRouterModels(ids, details, { filterMode: "free" }), [
    "meta-llama/llama-3.3-70b-instruct:free",
  ]);
  assert.deepEqual(
    filterAndSortOpenRouterModels(ids, details, { filterMode: "reasoning", maxPromptPricePerMillion: 1 }),
    ["deepseek/deepseek-v3.2"],
  );
  assert.deepEqual(filterAndSortOpenRouterModels(ids, details, { filterMode: "all", sortMode: "cheapest" }), [
    "meta-llama/llama-3.3-70b-instruct:free",
    "deepseek/deepseek-v3.2",
    "anthropic/claude-sonnet-4.5",
  ]);
  assert.deepEqual(filterAndSortOpenRouterModels(ids, details, { filterMode: "all", sortMode: "context" }), [
    "anthropic/claude-sonnet-4.5",
    "deepseek/deepseek-v3.2",
    "meta-llama/llama-3.3-70b-instruct:free",
  ]);
});

test("countPinnedBuiltinAgents counts only built-in agents pinned elsewhere", () => {
  const agents = [
    { id: "1", key: "master", name: "Master", role: "master", builtin: true, enabled: true, llm_profile_id: 1 },
    { id: "2", key: "worker", name: "Worker", role: "worker", builtin: true, enabled: true, llm_profile_id: 5 },
    { id: "3", key: "auto", name: "Auto", role: "assistant", builtin: true, enabled: true, llm_profile_id: null },
    { id: "4", key: "custom_x", name: "Custom", role: "assistant", builtin: false, enabled: true, llm_profile_id: 1 },
  ];
  assert.equal(countPinnedBuiltinAgents(agents, "5"), 1);
  assert.equal(countPinnedBuiltinAgents(agents, null), 2);
});

test("formatOpenRouterError surfaces actionable hints for routing, auth, and quota errors", () => {
  const routingErr = formatOpenRouterError("No upstream providers match routing filters (zdr/only)");
  assert.equal(routingErr?.title, "Routing Filter Conflict");
  assert.match(routingErr?.hint ?? "", /allow_fallbacks/);

  const authErr = formatOpenRouterError("API returned 401: Invalid API key");
  assert.equal(authErr?.title, "OpenRouter Authentication Error");

  const quotaErr = formatOpenRouterError("OpenRouter [Relace] 402: Insufficient credits");
  assert.equal(quotaErr?.title, "OpenRouter Credits / Quota Exhausted");
});

test("resolveChatEffectiveDisplay reflects agent pin, override, conversation pin, and global default honestly", () => {
  const profiles = [
    {
      id: "1",
      name: "Legacy Profile",
      format: "openai",
      model: "legacy-model",
      rate_per_second: 0,
      rate_per_minute: 0,
      is_default: false,
    },
    {
      id: "5",
      name: "OpenRouter DeepSeek",
      format: "openai",
      base_url: "https://openrouter.ai/api/v1",
      model: "deepseek/deepseek-v3.2",
      rate_per_second: 0,
      rate_per_minute: 0,
      is_default: true,
    },
  ];

  // 1. Conversation context effective_llm takes ground-truth precedence
  const fromContext = resolveChatEffectiveDisplay({
    profiles,
    convProfileId: null,
    contextEffectiveLLM: {
      effective_profile_id: 5,
      effective_profile_name: "OpenRouter DeepSeek",
      effective_model: "qwen/qwen3-coder",
      effective_provider: "openai",
      effective_provider_routing: { only: ["Relace"], zdr: true },
      override_source: "agent_override",
    },
  });
  assert.equal(fromContext.model, "qwen/qwen3-coder");
  assert.equal(fromContext.differsFromGlobal, true);
  assert.equal(fromContext.badgeLabel, "Agent override");
  assert.match(fromContext.routingSummary, /only: Relace/);
  assert.match(fromContext.routingSummary, /ZDR/);

  // 2. DraftChat with pinned agent shows agent's bound profile, not global default
  const pinnedAgent = {
    id: "10",
    key: "auto",
    name: "Auto",
    role: "assistant",
    builtin: true,
    enabled: true,
    llm_profile_id: 1,
    effective_llm: {
      effective_profile_id: 1,
      effective_profile_name: "Legacy Profile",
      effective_model: "legacy-model",
      effective_provider: "openai",
      override_source: "agent_binding",
    },
  };
  const fromDraftPinned = resolveChatEffectiveDisplay({
    profiles,
    agent: pinnedAgent,
    convProfileId: null,
  });
  assert.equal(fromDraftPinned.model, "legacy-model");
  assert.equal(fromDraftPinned.profileName, "Legacy Profile");
  assert.equal(fromDraftPinned.differsFromGlobal, true);
  assert.equal(fromDraftPinned.badgeLabel, "Agent pin");

  // 3. Unbound agent inherits global OpenRouter default
  const unboundAgent = { ...pinnedAgent, llm_profile_id: null, effective_llm: undefined };
  const fromGlobal = resolveChatEffectiveDisplay({
    profiles,
    agent: unboundAgent,
    convProfileId: null,
  });
  assert.equal(fromGlobal.model, "deepseek/deepseek-v3.2");
  assert.equal(fromGlobal.differsFromGlobal, false);
  assert.equal(fromGlobal.badgeLabel, "");
});

test("endpoint metric and routing summary formatters handle object and scalar inputs", () => {
  assert.equal(formatEndpointMetric({ p50: 240, p95: 510 }, "ms"), "240/510ms");
  assert.equal(formatEndpointMetric(82.4, "tok/s"), "82 tok/s");
  assert.equal(formatOpenRouterPricing({ prompt: "0.00000028", completion: "0.00000042" }), "$0.28 / $0.42 per 1M");
  assert.equal(
    summarizeProviderRouting({ ignore: ["BadHost"], partition: "none", data_collection: "deny", zdr: true }),
    "ignore: BadHost · partition: none · ZDR · no data retention",
  );
});

test("openrouterActivateHelp accurately warns about pinned agents and unbinding", () => {
  assert.match(catalogs.en["providers.openrouterActivateHelp"], /unbound roles|pinned agents/i);
  assert.match(catalogs.en["providers.openrouterUnbindAgentsLabel"], /Unbind pinned agents/i);
});

test("parseOpenRouterMaxTokens preserves explicit 0 and falls back on blank or invalid values", () => {
  assert.equal(parseOpenRouterMaxTokens("0"), 0);
  assert.equal(parseOpenRouterMaxTokens(0), 0);
  assert.equal(parseOpenRouterMaxTokens("8192"), 8192);
  assert.equal(parseOpenRouterMaxTokens("8192.9"), 8192);
  assert.equal(parseOpenRouterMaxTokens("-5"), 0);
  assert.equal(parseOpenRouterMaxTokens(""), 16384);
  assert.equal(parseOpenRouterMaxTokens("   "), 16384);
  assert.equal(parseOpenRouterMaxTokens("not-a-number"), 16384);
  assert.equal(parseOpenRouterMaxTokens(undefined), 16384);
  assert.equal(parseOpenRouterMaxTokens(null), 16384);
});

test("isAutoOpenRouterProfileName detects auto-generated OpenRouter names and preserves custom names", () => {
  assert.equal(isAutoOpenRouterProfileName("", "deepseek/deepseek-v3.2"), true);
  assert.equal(isAutoOpenRouterProfileName("OpenRouter", "deepseek/deepseek-v3.2"), true);
  assert.equal(isAutoOpenRouterProfileName("openrouter", "deepseek/deepseek-v3.2"), true);
  assert.equal(
    isAutoOpenRouterProfileName("OpenRouter · mistralai/mistral-5-flash", "deepseek/deepseek-v4.1-flash-1214"),
    true,
  );
  assert.equal(isAutoOpenRouterProfileName("OpenRouter · Claude Sonnet 4.5", "anthropic/claude-sonnet-4.5"), true);
  assert.equal(isAutoOpenRouterProfileName("deepseek/deepseek-v3.2", "deepseek/deepseek-v3.2"), true);

  assert.equal(isAutoOpenRouterProfileName("My Custom OpenRouter", "deepseek/deepseek-v3.2"), false);
  assert.equal(isAutoOpenRouterProfileName("OpenRouter Production", "deepseek/deepseek-v3.2"), false);
  assert.equal(isAutoOpenRouterProfileName("Prod DeepSeek", "deepseek/deepseek-v3.2"), false);

  assert.equal(
    formatAutoOpenRouterProfileName("deepseek/deepseek-v4.1-flash-1214", "DeepSeek V4.1 Flash"),
    "OpenRouter · DeepSeek V4.1 Flash",
  );
  assert.equal(
    formatAutoOpenRouterProfileName("deepseek/deepseek-v4.1-flash-1214", ""),
    "OpenRouter · deepseek/deepseek-v4.1-flash-1214",
  );
});

test("hydrateProviderRoutingState preserves order vs only semantics when allow_fallbacks is false", () => {
  const orderNoFallback = hydrateProviderRoutingState({
    order: ["venice"],
    sort: "price",
    allow_fallbacks: false,
    zdr: true,
  });
  assert.equal(orderNoFallback.preferredText, "venice");
  assert.equal(orderNoFallback.strictOnly, false);
  assert.equal(orderNoFallback.allowFallbacks, false);
  assert.equal(orderNoFallback.routingSort, "price");
  assert.equal(orderNoFallback.zdr, true);

  const strictOnlyState = hydrateProviderRoutingState({
    only: ["Relace"],
    allow_fallbacks: false,
  });
  assert.equal(strictOnlyState.preferredText, "Relace");
  assert.equal(strictOnlyState.strictOnly, true);
  assert.equal(strictOnlyState.allowFallbacks, false);
});

test("resetModelSpecificRouting clears provider pins when switching models and retains them when unchanged", () => {
  const initial = {
    preferredText: "venice",
    ignoredText: "together",
    strictOnly: true,
    allowFallbacks: false,
    fallbackModelsText: "qwen/qwen3-coder",
  };
  const same = resetModelSpecificRouting(
    "deepseek/deepseek-v4.1-flash-1214",
    " deepseek/deepseek-v4.1-flash-1214 ",
    initial,
  );
  assert.equal(same.changed, false);
  assert.deepEqual(same.routing, initial);

  const switched = resetModelSpecificRouting("mistralai/mistral-5-flash", "deepseek/deepseek-v4.1-flash-1214", initial);
  assert.equal(switched.changed, true);
  assert.deepEqual(switched.routing, {
    preferredText: "",
    ignoredText: "",
    strictOnly: false,
    allowFallbacks: true,
    fallbackModelsText: "",
  });
});

test("formatActiveLLMDisplay strips redundant auto OpenRouter names and global_profile noise", () => {
  const singleGlobal = formatActiveLLMDisplay({
    model: "deepseek/deepseek-v4.1-flash-1214",
    profileName: "OpenRouter · mistralai/mistral-5-flash",
    overrideSource: "global_profile",
    providerRouting: { sort: "price", zdr: true },
  });
  assert.equal(singleGlobal.primaryLabel, "deepseek/deepseek-v4.1-flash-1214");
  assert.equal(singleGlobal.customProfileName, "");
  assert.equal(singleGlobal.hasOverride, false);
  assert.equal(singleGlobal.overrideBadge, "");
  assert.equal(singleGlobal.routingSummary, "cheapest · ZDR");
  assert.equal(singleGlobal.tooltip, "deepseek/deepseek-v4.1-flash-1214 · cheapest · ZDR");

  const customGlobal = formatActiveLLMDisplay({
    model: "claude-sonnet-4-5",
    profileName: "Prod Anthropic",
    overrideSource: "global_profile",
  });
  assert.equal(customGlobal.primaryLabel, "claude-sonnet-4-5");
  assert.equal(customGlobal.customProfileName, "Prod Anthropic");
  assert.equal(customGlobal.hasOverride, false);
  assert.equal(customGlobal.tooltip, "Prod Anthropic · claude-sonnet-4-5");

  const agentOverride = formatActiveLLMDisplay({
    model: "qwen/qwen3-coder",
    profileName: "OpenRouter · deepseek/deepseek-v4.1-flash-1214",
    overrideSource: "agent_override",
    providerRouting: { only: ["Relace"], zdr: true },
  });
  assert.equal(agentOverride.primaryLabel, "qwen/qwen3-coder");
  assert.equal(agentOverride.customProfileName, "");
  assert.equal(agentOverride.hasOverride, true);
  assert.equal(agentOverride.overrideBadge, "Agent override");
  assert.equal(agentOverride.tooltip, "qwen/qwen3-coder · agent_override · only: Relace · ZDR");
});
