// Settings messages (English only).
export const en = {
  judgeUsageTitle: "Approval token usage",
  judgeUsageHelp: "Totals for fallback approvals, counted separately from planner and worker calls.",
  judgeUsageCalls: "Approval calls",
  judgeUsageInput: "Input tokens",
  judgeUsageOutput: "Output tokens",
  judgeUsageCacheRead: "Cache read",
  judgeUsageCacheWrite: "Cache write",
  thinkingAdaptive: "Adaptive",
  judgeUsageRecent: "Daily input and output tokens over the past 30 days",
  judgeUsageDay: "{date} · {calls} calls · {tokens} tokens",

  setupUnavailableTitle: "Cannot confirm setup status",
  setupUnavailableHelp:
    "The backend or database is temporarily unavailable. Setup is disabled to protect any existing password. Restore the service and retry.",
  captureDisabled:
    "When disabled (the default), no traffic is recorded. Agents receive <b>neither proxy settings nor traffic tools</b>, and their prompts contain <b>no proxy instructions</b>. Switching rebuilds Agents immediately to apply the change.",
  binding:
    "Off by default. When enabled, the report Agent triggered on vulnerability creation reviews existing HTTP requests and responses, links the relevant traffic, then writes the report. <b>Inspecting packets and making extra tool calls increases token usage.</b>",
  proxy:
    "All Agents’ <b>target traffic</b> uses this outbound proxy to hide the source IP or use a jump host. Supports <b>HTTP, HTTPS, and SOCKS5</b>, optionally with <code>user:pass</code> authentication. Leave blank for a direct connection.",
  proxyCapture:
    "With <b>traffic capture enabled</b>, this is the recording proxy’s <b>upstream</b>: traffic is recorded before forwarding. With capture disabled, the proxy is injected directly into Agent Bash/WebFetch. It is independent of web search and LLM proxies.",
  proxySocks:
    "<b>SOCKS5 note:</b> With capture disabled, each command-line tool must support <code>ALL_PROXY</code>. curl does; some tools may ignore it. For SOCKS5, enabling capture is recommended: the MITM proxy establishes the connection directly, without requiring tool support.",
  constraints:
    "When enabled, each task’s <b>operational constraints</b>—the allow/deny entries in Task overview—are included in the Agent’s system prompt to define exploration boundaries, such as testing only the current port or prohibiting brute force.",
  constraintTargets:
    "Control injection separately for the <b>planner</b> and <b>worker</b>; both are enabled by default. Changes apply on the next read without rebuilding Agents. When injection is disabled, that Agent no longer sees the constraints.",
  compression:
    "<b>noa context compression</b> uses the model to compress long conversation histories (norma v0.4.0). When enabled, <b>planner, worker, main-Agent, and chat</b> contexts use noa instead of built-in compression. Original content is archived in the task working directory for review. Changes affect subsequent runs without rebuilding Agents; disabling immediately restores built-in compression.",
  webSearch:
    "This is the web search <b>master switch and source configuration</b>. Enable it first, then enable <b>web_search in each Agent’s settings</b>. Search returns titles, links, and snippets; WebFetch retrieves full content. Web search <b>does not use the recording proxy</b> and is independent of traffic capture.",
  searchSources:
    "Available sources are <b>DuckDuckGo (ddgs)</b> without an API key, <b>Brave’s free tier</b> with a Brave API key, <b>Tavily</b> with a Tavily API key, or <b>DeepSeek</b> using the current LLM profile. The master switch must be on before Agents can enable web search.",
  deepseekRequirements:
    "This source reuses the <b>currently active LLM profile</b>. It supports <b>only official DeepSeek models</b>, and the profile <b>must use the Anthropic protocol</b>. DeepSeek’s OpenAI endpoint does not support server-side search. Switching LLM profiles may make this source unavailable.",
  deepseekBehavior:
    "Unlike other sources, search runs <b>on DeepSeek’s servers</b>. Each search adds a model call and token cost. Search requests <b>bypass the outbound proxy above</b> and <b>are not recorded as traffic</b>. Results contain <b>only titles and links</b>, without snippets; use WebFetch for full content.",
  python:
    "Custom <b>script</b> tools use this Python interpreter. It is detected at startup, preferring python3. Enter an absolute path to a virtual environment or specific version, or leave blank for automatic runtime detection.",
  workers:
    "Number of Worker Agents running concurrently per task (default: 3). More Workers increase parallel exploration and cost. Changes <b>apply to tasks started afterward</b>; running tasks are unaffected.",
  sendPreference:
    "This preference is stored <b>only in this browser</b> and does not sync with your account. Set it again after changing browsers or clearing site data.",
  maxConcurrentTitle: "Max concurrent LLM requests",
  maxConcurrentDesc:
    "Caps simultaneous in-flight LLM requests per profile (default: 0 = unlimited). Each profile's provider gets its own semaphore, shared across all agents on that profile. Use this when your backend enforces a hard per-access concurrency limit (e.g. <code>at most 2 concurrent requests per access</code>) — the per-second/per-minute rate limit only smooths rate and still lets bursts overlap. Changes rebuild providers and take effect on the next request.",
  updateLauncher:
    "One-click updates rely on the supervisor script to restart the application. Start with <code>start.sh</code> (Windows: <code>start.bat</code>). Running the binary directly does not restart it automatically after exit.",
  pagination: "{from}–{to} / {total} records",
  localOnlyTitle: "Local-only LLM network (zero egress)",
  localOnlyDesc:
    "Off by default, so cloud providers keep working. When on, every <b>LLM HTTP connection</b> (conversations, model lists, connection tests, warm-up and the approval judge) may reach only <b>loopback</b> addresses and the trusted CIDRs below. <b>LAN, Docker and other private addresses need an explicit CIDR</b>; names such as host.docker.internal or ollama are allowed only through the address they resolve to. Link-local, multicast and unspecified addresses are always refused, even when listed. The resolved IP is checked when each connection opens, and <b>redirects and LLM profile proxies are refused</b>. <b>Agent web search (every backend) and update checks and downloads are also blocked</b>; the current version and rollback stay available. Target traffic, target tools and the global proxy are not affected, so this does not take the whole host offline. Ollama can still forward requests to its cloud models: also set <code>OLLAMA_NO_CLOUD=1</code> on the Ollama server.",
  localOnlyToggle: "Enforce local-only LLM connections",
  localOnlyEnv:
    "LATTICEOPS_LOCAL_LLM_ONLY=true in the server environment cannot be switched off here. CIDRs from LATTICEOPS_LOCAL_LLM_ALLOWED_CIDRS also apply but cannot be edited here.",
  allowlistLabel: "Additional trusted CIDRs",
  allowlistHelp:
    "One per line or comma-separated. Allow only the inference server, for example 192.168.1.20/32 for a LAN or Docker host address or fd00::20/128 for IPv6. Use the address the LatticeOps server actually connects to (for Docker, the host gateway or the Ollama container's IP). Every server in a trusted range is treated as a local LLM server.",
  localOnlyOn: "Local-only LLM networking enabled",
  localOnlyOff: "Local-only LLM networking disabled",
  allowlistSaved: "Trusted CIDRs saved",
  updateLocalOnly:
    "Update checks and downloads are off because local-only LLM networking is on. This is deliberate, not a connection problem. The current version and rollback remain available; turn local-only mode off to check for updates.",
  judgeLoadFailed:
    "The saved approval settings could not be loaded, so saving is disabled to avoid overwriting them with defaults.",
  vpnTitle: "VPN-Only Work Mode",
  vpnDesc:
    "Fail-closed OPSEC mode for external targets. When enabled, non-loopback task launches, scope/asset updates, and external agent tools verify that the VPN tunnel interface is up before sending traffic.",
  vpnToggle: "Enforce VPN-only mode for external targets",
  vpnEnabledToast: "VPN-only work mode enabled",
  vpnDisabledToast: "VPN-only work mode disabled",
  vpnInterfaceLabel: "Tunnel interface",
  vpnInterfaceHelp:
    'Use "auto" to detect an active WireGuard/OpenVPN interface (wg0-mullvad, wg*, tun*, mullvad*), or specify an exact interface name.',
  vpnRequireGate: "Require OS egress gate (pentest-egress-gate)",
  vpnExemptCidrsLabel: "Exempt CIDRs",
  vpnExemptCidrsHelp:
    "One CIDR per line or comma-separated (default: 127.0.0.0/8, ::1/128). Local lab or Docker subnets can be listed here.",
  vpnSaved: "VPN settings saved",
  vpnVerifyBtn: "Verify Tunnel",
  vpnVerifySuccess: "VPN tunnel verified",
  vpnVerifyFailed: "VPN verification failed",
  vpnVerifyDisabledNoTunnel: "VPN-only mode is disabled (no active tunnel detected)",
};
