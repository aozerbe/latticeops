export const en = {
  template: "Configuration template (new profile only)",
  chooseTemplate: "Choose a template…",
  general: "Z.ai GLM-5.3 · General API (recommended)",
  coding: "Z.ai GLM-5.3 · Coding Plan (reference)",
  introduction:
    "Templates fill a new profile without saving or activating it. Cloud templates keep an entered key; Ollama and SDK templates clear it. Ollama reads installed models automatically; SDK model discovery requires Load models. SDK also clears proxy and session header settings. Other preferences remain editable.",
  generalHelp:
    "Uses the General API endpoint and API billing, separate from Coding Plan subscription quota. Confirm model access and billing for your Z.ai account.",
  codingHelp:
    "Reference only: Coding Plan uses a separate endpoint and subscription quota. Z.ai restricts it to officially supported tools; LatticeOps is not listed. Obtain Z.ai authorization before using this endpoint with LatticeOps.",
  modelHelp:
    "GLM-5.3 is text-only with a 1M-token context. Reasoning must stay enabled; supported effort levels are low, high, and max. This template selects low effort, an output limit of 16,384 tokens and context window 0 (200K default). In LatticeOps's measurement of one small task, low used under half the tokens of max with the same finding. Raise effort for harder tasks, and review these settings if you change the model.",
  deepseek: "DeepSeek · deepseek-flash (economy)",
  claude: "Anthropic Claude · Haiku 5.5 (economy)",
  openai: "OpenAI · GPT-6 Luna, Responses API (economy)",
  qwen: "Alibaba Qwen · qwen3.8-flash, international (economy)",
  kimi: "Moonshot Kimi · kimi-k3 (economy)",
  openrouter: "OpenRouter · DeepSeek Flash (economy)",
  opencodeGo: "OpenCode Go · glm-5.3-flash",
  cheaperInference: "Cheaper Inference · gpt-5.4-mini",
  deepseekHelp:
    "Opt-in economy defaults: reasoning effort low, output limit 16,384 tokens sent as max_tokens, context window 0 (200K default). Thinking stays at the DeepSeek default. Savings are not measured; raise effort or the limit if results are cut off or too shallow.",
  claudeHelp:
    "Opt-in economy defaults: thinking disabled, effort low, output limit 16,384 tokens, context window 0 (200K default). Thinking is off to save output tokens; choose Adaptive or Do not send for harder tasks (Sonnet and Opus 5.5 need one of these). Savings are not measured.",
  openaiHelp:
    "Opt-in economy defaults on the Responses API: reasoning effort low, output limit 16,384 tokens sent as max_output_tokens, context window 0 (200K default). Savings are not measured; raise effort if results are too shallow.",
  qwenHelp:
    "Opt-in economy defaults on the international compatible endpoint: reasoning effort low, output limit 16,384 tokens sent as max_completion_tokens, context window 0 (200K default). Use your region's endpoint if it differs. Savings are not measured.",
  kimiHelp:
    "Opt-in economy defaults: reasoning effort low, output limit 16,384 tokens sent as max_completion_tokens, context window 0 (200K default). Savings are not measured; raise effort if results are too shallow.",
  openrouterHelp:
    "DeepSeek V4.1 Flash through OpenRouter. Low effort, output limit 16,384 tokens sent as max_tokens, context window 0 (200K default). OpenRouter caches repeated prefixes automatically. Savings are not measured.",
  opencodeGoHelp:
    "The OpenCode Go subscription gateway (https://opencode.ai/zen/go/v1, OpenAI-compatible). Reasoning effort max, output limit 16,384 tokens sent as max_tokens, context window 0 (200K default). The gateway rejects requests without the x-opencode-session header, so this template fills the Session header field for you. Uses your OpenCode subscription key (OPENCODE_API_KEY in opencode); the key is tied to opencode's own subscription terms — confirm that using it from LatticeOps is permitted before saving.",
  cheaperInferenceHelp:
    "Cheaper Inference, an OpenAI-compatible gateway (https://api.cheaperinference.com/v1). Reasoning effort omitted (model default), output limit 16,384 tokens sent as max_completion_tokens, context window 0 (200K default). Load models lists the other model ids available to your key. Choosing this template, or changing the Base URL to or from the gateway, clears a key entered for another endpoint; enter your Cheaper Inference API key explicitly.",
  opencodeSdk: "OpenCode SDK · bridge",
  sdkGroup: "SDK bridge",
  sdkHelp:
    "Bridge runtimes: native CLI/client 2.3.0 (default; preserves raw tool arguments) or legacy SDK 1.19.4 (safe structural JSON; original bytes are not preserved). Both are unsupported on Windows. LatticeOps retains host tool execution and approvals.",
  sdkSecurity:
    "A loopback bridge can still call cloud providers. This format cannot be used with local-only LLM mode. Free model IDs reflect current availability, not subscription entitlement or unlimited use.",
  sdkToken: "Bridge token",
  sdkTokenPlaceholder: "Required bridge token",
  sdkTokenHelp:
    "Enter the separate LATTICEOPS_OPENCODE_TOKEN configured on the bridge, not a cloud API key. A blank field keeps a saved token only for the same SDK endpoint. Changing its URL clears an entered token; changing its endpoint or format does not retain the saved token. Saved provider credentials are never imported.",
  sdkModelHelp:
    "Use providerID/modelID. Load models explicitly reads the bridge catalog without inference; choosing this template does not load models, save or activate the profile.",
  sdkOptionsHelp:
    "Output is capped at the native model's declared limit. Use reasoning options supported by the selected model; unsupported settings can fail at the provider. This output-field selector does not apply.",
  sdkSessionHelp:
    "Custom session headers are not supported by this bridge. LatticeOps supplies the conversation history for each request.",
  sdkEndpoint: "Bridge URL",
  sdkProxyHelp:
    "Bridge proxies are not supported. Use a loopback URL and configure any downstream provider connection on the bridge.",
  officialModel: "GLM-5.3 model guide",
  officialPolicy: "Coding Plan usage policy",
  groupCloud: "Cloud providers",
  groupLocal: "Local inference (Ollama)",
  ollamaFormat: "Ollama (native /api/chat)",
  ollamaHost: "Ollama · same machine (127.0.0.1)",
  ollamaDockerHost: "Ollama · host from Docker (host.docker.internal)",
  ollamaCompose: "Ollama · bundled Compose service (ollama)",
  ollamaHostHelp: "For LatticeOps running directly on the machine where Ollama listens on its default address.",
  ollamaDockerHostHelp:
    "For LatticeOps in Docker reaching Ollama installed on the host. Inside a container, 127.0.0.1 is the container itself. The bundled Compose file maps host.docker.internal to the host gateway. On Linux, the host Ollama must also listen beyond loopback (OLLAMA_HOST=0.0.0.0:11434), which exposes it to your network; restrict port 11434 with a firewall.",
  ollamaComposeHelp:
    "For the optional Ollama container started with docker compose --profile local-llm. That service sets OLLAMA_NO_CLOUD=1. On macOS, containers cannot use the Apple GPU, so it runs on CPU only and large models are slow; run Ollama natively and use the host template instead.",
  ollamaDefaultsHelp:
    "Template values: native Ollama API, no API key, context window 32 K (num_ctx 32,768), one request at a time, keep-alive 30m, output limit 4,096 tokens and thinking left to the model. Selects an installed model from this server, preferring declared tool support. If discovery fails or the list is empty, the model stays blank: check the server and use Load models, or type a model tag. No model is downloaded or run automatically.",
  ollamaCloudWarning:
    "Ollama can forward requests to Ollama cloud models. LatticeOps cannot disable that on your server: set OLLAMA_NO_CLOUD=1 on every Ollama server used for work that must not leave your network.",
  officialOllama: "Ollama API documentation",
  keyOptional: "Optional for Ollama",
  ollamaKeyHelp:
    "Leave blank for a local Ollama. Enter a token only when a reverse proxy in front of Ollama requires one; it is sent as a Bearer header. When editing a native Ollama profile, a blank field keeps the saved token; switching a cloud profile to Ollama with a blank field deletes the old cloud key.",
  keyless: "No key needed",
  keepAlive: "Keep-alive",
  keepAliveHelp:
    "How long Ollama keeps the model loaded after each request, for example 30m, 2h or -1 (stay loaded). Blank uses 30m.",
  maxConcurrent: "Max concurrent requests",
  maxConcurrentHelp:
    "Caps this profile's in-flight requests. 0 means: Anthropic and OpenAI formats inherit the global setting in System settings; native Ollama always uses 1 per endpoint and ignores the global setting. Raise it only when the Ollama server sets OLLAMA_NUM_PARALLEL above 1 and has memory for that many contexts.",
  contextOllama:
    "Ollama: the value is binary K and is sent as options.num_ctx (32 = 32,768 tokens). 0 uses 32. Larger windows need more GPU memory.",
  maxTokensFieldOllama:
    "Ollama sends the output limit as options.num_predict; 0 uses 4,096. This selection does not apply.",
  noTools:
    "Warning: This model does not declare native tool-calling support. LatticeOps agents require tool calling to update the asset and exploration graphs.",
  noToolsBadge: "no tools",
  capabilitiesUnknown: "Capabilities unavailable: {error}",
  diagnostics: "Ollama diagnostics",
  diagContext: "Context allocation",
  diagContextOk: "Verified: {actual} tokens (requested {requested})",
  diagContextLow: "Not verified: runner reports {actual} tokens, requested {requested}",
  diagContextUnknown: "Not reported by /api/ps (requested {requested})",
  diagTools: "Tool-call smoke test",
  diagToolsOk: "Passed",
  diagToolsFail: "No tool call returned",
  diagLoad: "Cold load",
  diagLoadValue: "{ms} ms",
  diagSpeed: "Generation speed",
  diagSpeedValue: "{tps} tokens/s",
  diagGpu: "GPU memory share",
  diagGpuValue: "{percent} in GPU memory ({vram} of {total})",
  diagGpuUnknown: "Not reported by /api/ps",
  diagGpuNote:
    "Share of the /api/ps memory estimate for this loaded model. It is not an exact weight split or a measure of GPU capacity.",
  diagWarnOffload:
    "The GPU holds 80% or less of the reported model memory. CPU work may make generation slower. Try a smaller model or context window.",
  diagWarnOtherModels:
    "Other models are also loaded on this Ollama server: {models}. They share memory, so models can be offloaded to the CPU or unloaded and reloaded.",
  diagWarnJudge:
    "The approval judge is set to a different model or context window on this Ollama server, so each judgement can force a model reload.",
  missingModel: "The model is not available on this Ollama server. Run this on the server, then test again:",
};
