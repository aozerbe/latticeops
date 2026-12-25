// Comprehensive Gate 1 acceptance test against the live built LatticeOps binary and a
// fresh disposable PostgreSQL database (latticeops_test_*).
//
// Usage:
//   LATTICEOPS_URL=http://127.0.0.1:18787 \
//   LATTICEOPS_PG_DSN=postgres://postgres@127.0.0.1:15432/latticeops_test_e2e?sslmode=disable \
//   node e2e/acceptance-verify.mjs
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const require = createRequire(import.meta.url);
async function loadPlaywright() {
  try {
    return await import("playwright");
  } catch {
    const fallback = "/usr/lib/node_modules/@playwright/cli/node_modules/playwright/index.mjs";
    if (fs.existsSync(fallback)) return await import(fallback);
    throw new Error("playwright package not found");
  }
}

const { chromium, request } = await loadPlaywright();

const base = process.env.LATTICEOPS_URL || "http://127.0.0.1:18787";
const rawDsn = process.env.LATTICEOPS_PG_DSN;
assert.ok(rawDsn, "LATTICEOPS_PG_DSN is required");
const dsn = new URL(rawDsn.replace("@/", "@localhost/"));
const dbName = dsn.pathname.slice(1);
assert.match(dbName, /^latticeops_test_/, `refusing to touch non-test database "${dbName}"`);

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const outDir = process.env.E2E_OUT || path.join(__dirname, "e2e-results/acceptance");
fs.mkdirSync(outDir, { recursive: true });

const PASSWORD = "acceptance-pass-1234";
const CJK_RE = /[\u3040-\u30ff\u3400-\u4dbf\u4e00-\u9fff\uac00-\ud7af]/;
const LEGACY_BRAND_RE = /\b(artex|scopeweaver)\b/i;

function sql(query) {
  return execFileSync("psql", [dsn.href, "-X", "-v", "ON_ERROR_STOP=1", "-qtAc", query], { encoding: "utf8" }).trim();
}

function check(ok, msg) {
  if (!ok) throw new Error(msg);
}

// Local loopback Ollama-compatible LLM fixture for real Go Engine / Worker / Main Chat E2E.
function startMockOllama() {
  const TOOL_MODEL = "fixture-installed-tools:7b";
  const chats = [];
  const state = {
    holdWorkerChat: false,
    heldWorkerResolutions: [],
    holdMainChat: false,
    heldMainResolutions: [],
    workerCallCount: 0,
    mainChatCallCount: 0,
  };

  function resolveAll(list) {
    for (const fn of list.splice(0)) fn();
  }

  const server = http.createServer((req, res) => {
    let raw = "";
    req.on("data", (c) => { raw += c; });
    req.on("end", () => {
      const body = raw ? JSON.parse(raw) : {};
      const pathname = req.url.startsWith("http") ? new URL(req.url).pathname : req.url;
      const send = (code, value) => {
        res.writeHead(code, { "content-type": "application/json" });
        res.end(JSON.stringify(value));
      };

      if (req.method === "GET" && pathname === "/api/tags") {
        return send(200, {
          models: [{
            name: TOOL_MODEL,
            model: TOOL_MODEL,
            details: { parameter_size: "7.0B", quantization_level: "Q4_K_M" },
          }],
        });
      }
      if (req.method === "POST" && pathname === "/api/show") {
        return send(200, {
          capabilities: ["completion", "tools"],
          details: { parameter_size: "7.0B", quantization_level: "Q4_K_M" },
        });
      }
      if (req.method === "GET" && pathname === "/api/ps") {
        return send(200, {
          models: [{
            name: TOOL_MODEL,
            model: TOOL_MODEL,
            context_length: 32768,
            size: 4_000_000_000,
            size_vram: 4_000_000_000,
          }],
        });
      }
      if (req.method === "POST" && pathname === "/api/chat") {
        const toolNames = (body.tools || []).map((t) => t.function?.name).filter(Boolean);
        const sysPrompt = body.messages?.[0]?.content || "";
        const isPlanner = toolNames.includes("add_intent") && !toolNames.includes("graph_overview");
        const isWorker = !isPlanner && (toolNames.includes("record_fact") || toolNames.includes("add_finding"));
        const isMaster = !isPlanner && !isWorker && toolNames.includes("latticeops_api");
        const isGoalDecomp = !isPlanner && !isWorker && !isMaster && toolNames.length === 0 && (sysPrompt.includes("JSON") || sysPrompt.toLowerCase().includes("decompos"));
        const isMainChat = !isPlanner && !isWorker && !isMaster && !isGoalDecomp;

        chats.push({ isPlanner, isWorker, isMaster, isMainChat, toolNames, messages: body.messages });

        const reply = (content, toolCalls = []) => send(200, {
          model: body.model || TOOL_MODEL,
          message: { role: "assistant", content, tool_calls: toolCalls },
          done: true,
          load_duration: 100_000_000,
          eval_count: 25,
          eval_duration: 100_000_000,
        });

        if (isGoalDecomp) {
          return reply(JSON.stringify([{ text: "Verify health endpoint", vuln_class: "recon" }]));
        }
        if (isPlanner) {
          return reply("Planner pass complete.");
        }
        if (isWorker) {
          const callNum = ++state.workerCallCount;
          if (state.holdWorkerChat) {
            return state.heldWorkerResolutions.push(() => {
              reply(`Worker turn ${callNum} acknowledged.`);
            });
          }
          return reply(`Worker turn ${callNum} finished.`);
        }
        if (isMaster) {
          const hasToolResult = (body.messages || []).some((m) => m.role === "tool");
          if (!hasToolResult) {
            return reply("", [
              {
                id: "master_call_1",
                type: "function",
                function: {
                  name: "latticeops_api",
                  arguments: { method: "GET", path: "/api/tasks" },
                },
              },
            ]);
          }
          return reply("Master Agent verified tasks via latticeops_api on local loopback.");
        }

        // Main chat / title summary
        const hasTitleMarker = body.messages?.some((m) => String(m.content || "").includes("title"));
        if (hasTitleMarker && body.messages?.length <= 2) {
          return reply("Main Chat Verification");
        }
        const chatNum = ++state.mainChatCallCount;
        if (state.holdMainChat) {
          return state.heldMainResolutions.push(() => {
            reply(`Main chat reply ${chatNum}`);
          });
        }
        return reply(`Main chat reply ${chatNum}`);
      }
      send(404, { error: "not found" });
    });
  });

  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const port = server.address().port;
      resolve({
        url: `http://127.0.0.1:${port}`,
        model: TOOL_MODEL,
        chats,
        state,
        releaseWorker: () => resolveAll(state.heldWorkerResolutions),
        releaseMainChat: () => resolveAll(state.heldMainResolutions),
        waitForWorkerHold: async (minCount = 1) => {
          for (let i = 0; i < 150; i++) {
            if (state.heldWorkerResolutions.length >= minCount) return;
            await new Promise((r) => setTimeout(r, 100));
          }
          throw new Error("Timed out waiting for worker LLM request to be held");
        },
        waitForMainHold: async (minCount = 1) => {
          for (let i = 0; i < 150; i++) {
            if (state.heldMainResolutions.length >= minCount) return;
            await new Promise((r) => setTimeout(r, 100));
          }
          throw new Error("Timed out waiting for main chat LLM request to be held");
        },
        close: () => new Promise((r) => {
          server.closeAllConnections?.();
          server.close(r);
        }),
      });
    });
  });
}

// Local loopback Streamable HTTP MCP server fixture for /system/mcp diagnostics & discovery E2E.
function startMockMCP() {
  let sessionCounter = 0;
  const server = http.createServer((req, res) => {
    let raw = "";
    req.on("data", (c) => { raw += c; });
    req.on("end", () => {
      const body = raw ? JSON.parse(raw) : {};
      const method = body.method || "";
      if (method === "initialize") {
        sessionCounter += 1;
        res.writeHead(200, {
          "content-type": "application/json",
          "mcp-session-id": `e2e-mcp-session-${sessionCounter}`,
        });
        return res.end(JSON.stringify({
          jsonrpc: "2.0",
          id: body.id ?? 1,
          result: { protocolVersion: "2025-03-26", capabilities: { tools: {} }, serverInfo: { name: "e2e-mcp", version: "1.0.0" } },
        }));
      }
      if (method === "notifications/initialized") {
        res.writeHead(202);
        return res.end();
      }
      if (method === "tools/list") {
        res.writeHead(200, { "content-type": "application/json" });
        return res.end(JSON.stringify({
          jsonrpc: "2.0",
          id: body.id ?? 2,
          result: {
            tools: [
              {
                name: "echo_diag",
                description: "Loopback MCP diagnostic tool. Usage: pass msg string.",
                inputSchema: { type: "object", properties: { msg: { type: "string" } }, required: ["msg"] },
              },
            ],
          },
        }));
      }
      if (method === "tools/call") {
        res.writeHead(200, { "content-type": "application/json" });
        return res.end(JSON.stringify({
          jsonrpc: "2.0",
          id: body.id ?? 3,
          result: { content: [{ type: "text", text: "mcp-diag-ok" }] },
        }));
      }
      res.writeHead(400, { "content-type": "application/json" });
      res.end(JSON.stringify({ error: `unsupported method ${method}` }));
    });
  });

  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const port = server.address().port;
      resolve({
        url: `http://127.0.0.1:${port}/mcp`,
        close: () => new Promise((r) => {
          server.closeAllConnections?.();
          server.close(r);
        }),
      });
    });
  });
}

function buildSyntheticELF64() {
  const buf = Buffer.alloc(128, 0);
  // e_ident: \x7fELF, ELFCLASS64(2), ELFDATA2LSB(1), EV_CURRENT(1)
  buf[0] = 0x7f;
  buf[1] = 0x45;
  buf[2] = 0x4c;
  buf[3] = 0x46;
  buf[4] = 2;
  buf[5] = 1;
  buf[6] = 1;
  // e_type = ET_EXEC (2), e_machine = EM_X86_64 (62), e_version = 1
  buf.writeUInt16LE(2, 16);
  buf.writeUInt16LE(62, 18);
  buf.writeUInt32LE(1, 20);
  // e_entry = 0x401000
  buf.writeBigUInt64LE(0x401000n, 24);
  // e_ehsize = 64
  buf.writeUInt16LE(64, 52);
  return buf;
}

async function inspectLayoutHealth(page, label) {
  const report = await page.evaluate(() => {
    const isVisible = (el) => {
      if (!el) return false;
      const st = getComputedStyle(el);
      if (st.display === "none" || st.visibility === "hidden" || Number(st.opacity) === 0) return false;
      const r = el.getBoundingClientRect();
      return r.width > 0.5 && r.height > 0.5;
    };
    const rectsOverlap = (a, b, pad = 1) => !(
      a.right <= b.left + pad ||
      b.right <= a.left + pad ||
      a.bottom <= b.top + pad ||
      b.bottom <= a.top + pad
    );
    const findOverlaps = (elements) => {
      const visible = elements.filter(isVisible);
      const topLevel = visible.filter((el) => !visible.some((other) => other !== el && other.contains(el)));
      const hits = [];
      for (let i = 0; i < topLevel.length; i++) {
        const ra = topLevel[i].getBoundingClientRect();
        for (let j = i + 1; j < topLevel.length; j++) {
          const rb = topLevel[j].getBoundingClientRect();
          if (rectsOverlap(ra, rb)) {
            hits.push(`${topLevel[i].tagName}.${(topLevel[i].textContent || "").trim().slice(0, 20)} <-> ${topLevel[j].tagName}.${(topLevel[j].textContent || "").trim().slice(0, 20)}`);
          }
        }
      }
      return hits;
    };

    const headerControls = [...document.querySelectorAll("header button, header a[href], header [role='button']")];
    const headerOverlaps = findOverlaps(headerControls);
    const tabControls = [...document.querySelectorAll('[role="tablist"] [role="tab"]')];
    const tabOverlaps = findOverlaps(tabControls);
    const splitPanels = [...document.querySelectorAll("[data-panel]")].filter(isVisible);
    const panelOverlaps = [];
    for (let i = 0; i < splitPanels.length; i++) {
      const ra = splitPanels[i].getBoundingClientRect();
      for (let j = i + 1; j < splitPanels.length; j++) {
        const rb = splitPanels[j].getBoundingClientRect();
        if (rectsOverlap(ra, rb, 2)) {
          panelOverlaps.push(`panel-${i} <-> panel-${j}`);
        }
      }
    }

    const brokenImgs = [...document.querySelectorAll("img")].filter((i) => !i.complete || i.naturalWidth === 0).length;
    const brokenLinks = [...document.querySelectorAll("a[href]")].filter((a) => {
      const href = (a.getAttribute("href") || "").trim();
      return !href || href.includes("undefined") || href.includes("NaN");
    }).map((a) => a.getAttribute("href"));

    return {
      overflow: document.documentElement.scrollWidth > window.innerWidth + 2,
      scrollWidth: document.documentElement.scrollWidth,
      innerWidth: window.innerWidth,
      brokenImgs,
      brokenLinks,
      headerOverlaps,
      tabOverlaps,
      panelOverlaps,
      splitPanelCount: splitPanels.length,
    };
  });
  check(!report.overflow, `${label}: horizontal overflow (${report.scrollWidth} > ${report.innerWidth})`);
  check(report.brokenImgs === 0, `${label}: broken images=${report.brokenImgs}`);
  check(report.brokenLinks.length === 0, `${label}: broken links=${JSON.stringify(report.brokenLinks)}`);
  check(report.headerOverlaps.length === 0, `${label}: overlapping header controls: ${JSON.stringify(report.headerOverlaps)}`);
  check(report.tabOverlaps.length === 0, `${label}: overlapping tab triggers: ${JSON.stringify(report.tabOverlaps)}`);
  check(report.panelOverlaps.length === 0, `${label}: overlapping split panels: ${JSON.stringify(report.panelOverlaps)}`);
  return report;
}

const failures = [];
const pageErrors = [];
const consoleErrors = [];
const externalRequests = [];
const failedAssets = [];

async function step(name, fn) {
  try {
    await fn();
    console.log(`PASS ${name}`);
  } catch (err) {
    failures.push({ name, error: err.stack || err.message });
    console.log(`FAIL ${name}: ${err.stack || err.message}`);
  }
}

const launchOpts = { headless: true };
if (process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH) {
  launchOpts.executablePath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH;
} else if (fs.existsSync("/usr/bin/chromium")) {
  launchOpts.executablePath = "/usr/bin/chromium";
}

const browser = await chromium.launch(launchOpts);
const api = await request.newContext({ baseURL: base });
const ollama = await startMockOllama();
const mockMcp = await startMockMCP();

function attachPageMonitors(page, { allowPaths = [] } = {}) {
  const baseOrigin = new URL(base).origin;
  page.on("pageerror", (err) => pageErrors.push(`${page.url()}: ${err.message}`));
  page.on("console", (msg) => {
    if (msg.type() === "error") {
      const txt = msg.text();
      if (!allowPaths.some((p) => txt.includes(p))) consoleErrors.push(`${page.url()}: ${txt}`);
    }
  });
  page.on("request", (req) => {
    const u = new URL(req.url());
    if (u.origin !== baseOrigin && !u.href.startsWith("data:") && !u.href.startsWith("blob:")) {
      externalRequests.push(req.url());
    }
  });
  page.on("response", (res) => {
    const status = res.status();
    const u = new URL(res.url());
    if (status >= 400 && !allowPaths.some((p) => u.pathname.includes(p))) {
      failedAssets.push(`${status} ${res.url()}`);
    }
  });
}

async function openAuthedPage(token, viewport = { width: 1440, height: 900 }) {
  const context = await browser.newContext({ viewport });
  await context.addInitScript((t) => {
    if (t) localStorage.setItem("latticeops_token", t);
  }, token);
  const page = await context.newPage();
  attachPageMonitors(page);
  return page;
}

let token = "";

try {
  // 1. Health + Setup / Login workflow
  await step("Health & setup/login workflow runs cleanly", async () => {
    const healthRes = await api.get("/api/health");
    check(healthRes.status() === 200, `/api/health status=${healthRes.status()}`);
    const health = await healthRes.json();
    check(typeof health === "object" && health !== null, "health not JSON object");

    const statusRes = await api.get("/api/auth/status");
    check(statusRes.status() === 200, `/api/auth/status=${statusRes.status()}`);
    const { initialized } = await statusRes.json();

    const page = await openAuthedPage("");
    try {
      if (!initialized) {
        await page.goto(`${base}/setup`);
        await page.locator("#password").waitFor();
        check((await page.locator("select").count()) === 0, "unexpected <select> language switcher on /setup");
        await page.fill("#password", PASSWORD);
        await page.fill("#confirm", PASSWORD);
        await page.locator('button[type="submit"]').click();
        await page.waitForURL(/\/function\/tasks/);
        await page.evaluate(() => localStorage.removeItem("latticeops_token"));
      }
      await page.goto(`${base}/login`);
      await page.locator("#password").waitFor();
      check((await page.locator("select").count()) === 0, "unexpected <select> language switcher on /login");
      const loginText = await page.evaluate(() => document.body.innerText);
      check(!CJK_RE.test(loginText), `CJK/Hangul/Kana found on /login: ${loginText}`);
      check(!LEGACY_BRAND_RE.test(loginText), `Legacy branding found on /login: ${loginText}`);

      await page.fill("#password", PASSWORD);
      await page.locator('button[type="submit"]').click();
      await page.waitForURL(/\/function\/tasks/);
      token = await page.evaluate(() => localStorage.getItem("latticeops_token"));
      check(Boolean(token), "login did not store latticeops_token");
    } finally {
      await page.context().close();
    }
  });

  // 2. English-only API contract
  await step("English-only settings API rejects non-en and defaults to en", async () => {
    const authHeaders = { Authorization: `Bearer ${token}` };
    const getRes = await api.get("/api/settings", { headers: authHeaders });
    check(getRes.status() === 200, `GET /api/settings=${getRes.status()}`);
    const settings = await getRes.json();
    check(settings.language === "en", `expected language=en, got ${settings.language}`);

    for (const bad of ["ko", "ja", "es", "zh-Hans"]) {
      const putBad = await api.put("/api/settings", { headers: authHeaders, data: { language: bad } });
      check(putBad.status() === 400, `PUT /api/settings language=${bad} returned ${putBad.status()}, want 400`);
    }
    const putOk = await api.put("/api/settings", { headers: authHeaders, data: { language: "en" } });
    check(putOk.status() === 200, `PUT /api/settings language=en returned ${putOk.status()}`);
  });

  // 3. Dashboard Setup Guide (visible before LLM profile & task are created)
  await step("Dashboard Setup Guide renders on fresh unconfigured instance", async () => {
    const page = await openAuthedPage(token);
    try {
      await page.goto(`${base}/dashboard`);
      await page.getByText("// QUICKSTART").waitFor();
      await page.getByText("Get your console ready").waitFor();
      await page.getByText("Connect a model").waitFor();
      await page.getByText("Create your first task").waitFor();
      await page.getByText("0 of 3 steps done").waitFor();
    } finally {
      await page.context().close();
    }
  });

  // 4. Upstream features: Tasks, Findings, Approvals search + /api/intercept/export CSV/JSON
  await step("Approvals search and GET /api/intercept/export CSV/JSON work", async () => {
    const authHeaders = { Authorization: `Bearer ${token}` };
    const convRes = await api.post("/api/conversations", {
      headers: authHeaders,
      data: { agent_key: "auto", title: "Approval Export Fixture" },
    });
    check(convRes.ok(), "failed to create conversation fixture");
    const conv = await convRes.json();
    sql(`INSERT INTO intercept_pending (conversation_id, tool_name, tool_input, status, reason, decision_source, decided_at)
         VALUES (${conv.id}, 'bash', '{"command":"nmap -sV 127.0.0.1"}'::jsonb, 'allowed', 'Approved recon check', 'rule', now())`);

    const csvRes = await api.get("/api/intercept/export?format=csv&q=nmap", { headers: authHeaders });
    check(csvRes.status() === 200, `export csv status=${csvRes.status()}`);
    check((csvRes.headers()["content-type"] || "").includes("text/csv"), "export csv content-type mismatch");
    const csvText = await csvRes.text();
    check(csvText.includes("Requested at,Decided at,Status,Decision source,Tool,Parameters"), `missing English CSV headers: ${csvText.slice(0, 160)}`);
    check(csvText.includes("nmap -sV 127.0.0.1"), "CSV export missing filtered row");

    const jsonRes = await api.get("/api/intercept/export?format=json&q=nmap", { headers: authHeaders });
    check(jsonRes.status() === 200, `export json status=${jsonRes.status()}`);
    const jsonRows = await jsonRes.json();
    check(Array.isArray(jsonRows) && jsonRows.some((r) => JSON.stringify(r.tool_input || "").includes("nmap")), "JSON export missing filtered row");

    const badFmt = await api.get("/api/intercept/export?format=xml", { headers: authHeaders });
    check(badFmt.status() === 400, `invalid format returned ${badFmt.status()}, want 400`);

    const page = await openAuthedPage(token);
    try {
      await page.goto(`${base}/system/intercept/approvals`);
      await page.getByRole("searchbox").fill("nmap");
      await page.locator("code", { hasText: "nmap -sV 127.0.0.1" }).locator("visible=true").first().waitFor();
      await page.goto(`${base}/function/findings`);
      await page.getByRole("heading").first().waitFor();
      await page.goto(`${base}/function/tasks`);
      await page.getByRole("heading").first().waitFor();
    } finally {
      await page.context().close();
    }
  });

  // 5. Configure loopback mock Ollama profile for real Engine/Worker/Chat E2E
  await step("Configure loopback Ollama profile on live server", async () => {
    const authHeaders = { Authorization: `Bearer ${token}` };
    const createProfile = await api.post("/api/llm/profiles", {
      headers: authHeaders,
      data: {
        name: "e2e-mock-ollama",
        format: "ollama",
        base_url: ollama.url,
        model: ollama.model,
        context_window: 32768,
        max_tokens: 2048,
        max_concurrent: 4,
      },
    });
    check(createProfile.ok(), `create profile failed: ${createProfile.status()} ${await createProfile.text()}`);
    const profile = await createProfile.json();
    const activate = await api.post("/api/llm/profiles/active", {
      headers: authHeaders,
      data: { id: profile.id },
    });
    check(activate.ok(), `activate profile failed: ${activate.status()} ${await activate.text()}`);
  });

  // 6. Worker Steering & Chatting E2E (real Go engine + DB + UI)
  await step("Worker steering, draft persistence, idempotency, 409 guards, pause & resume E2E", async () => {
    const authHeaders = { Authorization: `Bearer ${token}` };
    ollama.state.holdWorkerChat = true;

    const taskRes = await api.post("/api/tasks", {
      headers: authHeaders,
      data: {
        name: "Worker Steer E2E",
        description: "Verify 127.0.0.1 health",
        goal: "Verify live worker steering and pause/resume",
        seed_first_intent: true,
      },
    });
    check(taskRes.status() === 201, `create task failed: ${taskRes.status()} ${await taskRes.text()}`);
    const task = await taskRes.json();

    // Wait for the real Go Engine worker to reach Ollama /api/chat and hold
    await ollama.waitForWorkerHold(1);

    // Find the running intent ID
    const intentsRes = await api.get(`/api/exploration/intents?task=${task.id}`, { headers: authHeaders });
    const intentsData = await intentsRes.json();
    const intentsList = Array.isArray(intentsData) ? intentsData : (intentsData.intents || []);
    const runningIntent = intentsList.find((i) => i.state === "running" || i.status === "running");
    check(Boolean(runningIntent), `expected a running intent, got ${JSON.stringify(intentsData)}`);

    const page = await openAuthedPage(token);
    try {
      await page.goto(`${base}/function/tasks/detail?id=${task.id}`);
      // Click the worker session item in the session list
      const workerRow = page.locator("#session-list-panel button").filter({ hasText: `#${runningIntent.id}` }).first();
      await workerRow.waitFor();
      await workerRow.click();

      // Verify running worker banner + Steer + Pause buttons
      await page.getByText("Worker running — send steers before its next tool call, or pause to redirect").waitFor();
      const steerBtn = page.getByRole("button", { name: "Steer", exact: true });
      const pauseBtn = page.getByRole("button", { name: "Pause worker", exact: true }).or(page.locator('button[aria-label*="Pause"]'));
      await steerBtn.waitFor();
      await pauseBtn.first().waitFor();

      // Draft persistence across session switches
      const composer = page.locator(`textarea[data-chat-draft="worker:${task.id}:${runningIntent.id}"]`);
      await composer.waitFor();
      await composer.fill("Focus on /api/health");

      const mainRow = page.locator("#session-list-panel button").filter({ hasText: /Main Agent/i }).first();
      await mainRow.click();
      await workerRow.click();
      check((await composer.inputValue()) === "Focus on /api/health", "worker draft lost across session switch");

      // Submit live steer via UI button
      const steerReqPromise = page.waitForResponse((r) =>
        r.url().includes(`/api/tasks/${task.id}/intents/${runningIntent.id}/steer`) && r.request().method() === "POST",
      );
      await steerBtn.click();
      const steerRes = await steerReqPromise;
      check(steerRes.status() === 200, `UI steer returned ${steerRes.status()}`);
      const steerBody = await steerRes.json();
      check(steerBody.accepted === true && steerBody.mode === "steer", `unexpected steer payload: ${JSON.stringify(steerBody)}`);

      // Transcript renders "Steer" badge inside the user steer bubble
      await page.locator('[data-slot="badge"]', { hasText: /^Steer$/ }).first().waitFor();
      await page.getByText("Focus on /api/health").first().waitFor();

      // Verify unified chat effect classes on Task Detail Sessions tab & /btw SideQuestionWorkspace
      const sessionEffects = await page.evaluate(() => ({
        terminalPanel: document.querySelectorAll(".terminal-panel").length,
        chatReveal: document.querySelectorAll(".chat-reveal").length,
        streamingRing: document.querySelectorAll(".chat-streaming-ring").length,
        overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
      }));
      check(sessionEffects.terminalPanel > 0, "Sessions tab missing .terminal-panel");
      check(sessionEffects.chatReveal > 0, "Sessions tab missing .chat-reveal");
      check(sessionEffects.streamingRing > 0, "Running worker session missing .chat-streaming-ring");
      check(!sessionEffects.overflow, "Sessions tab horizontal overflow");

      // Open /btw SideQuestionWorkspace and check unified framing without clipping
      const sideBtn = page.getByRole("button", { name: "Side question" });
      if ((await sideBtn.count()) > 0 && (await sideBtn.first().isVisible())) {
        await sideBtn.first().click();
        const sidePanel = page.locator('section[aria-label="Side-question panel"]');
        await sidePanel.waitFor();
        const sideInfo = await sidePanel.evaluate((el) => {
          const r = el.getBoundingClientRect();
          return {
            hasTerminal: el.classList.contains("terminal-panel"),
            hasComposerGlow: Boolean(el.querySelector(".chat-composer-glow")),
            hasBtwTag: (el.textContent || "").includes("/btw"),
            clipped: r.right > window.innerWidth + 1 || r.width <= 0,
            overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
          };
        });
        check(sideInfo.hasTerminal, "/btw SidePanel missing .terminal-panel");
        check(sideInfo.hasComposerGlow, "/btw SidePanel missing .chat-composer-glow");
        check(sideInfo.hasBtwTag, "/btw SidePanel missing /btw tag");
        check(!sideInfo.clipped && !sideInfo.overflow, `/btw SidePanel clipped or overflowed: ${JSON.stringify(sideInfo)}`);
        await page.getByRole("button", { name: "Close side-question panel" }).click();
      }

      // API idempotency check with explicit request_id
      const idemPayload = { message: "Check response headers", request_id: "e2e-idem-1" };
      const r1 = await api.post(`/api/tasks/${task.id}/intents/${runningIntent.id}/steer`, { headers: authHeaders, data: idemPayload });
      const r2 = await api.post(`/api/tasks/${task.id}/intents/${runningIntent.id}/steer`, { headers: authHeaders, data: idemPayload });
      check(r1.status() === 200 && r2.status() === 200, `idempotent steer statuses: ${r1.status()}, ${r2.status()}`);
      const rConflict = await api.post(`/api/tasks/${task.id}/intents/${runningIntent.id}/steer`, {
        headers: authHeaders,
        data: { message: "Different message", request_id: "e2e-idem-1" },
      });
      check(rConflict.status() === 409, `reused request_id with changed message returned ${rConflict.status()}, want 409`);

      // Release worker turn 1 -> steerHooks.Stop drains steerBox and triggers turn 2 with [Live operator steer]
      ollama.releaseWorker();
      await ollama.waitForWorkerHold(1);

      const workerTurn2 = ollama.chats.filter((c) => c.isWorker).at(-1);
      const turn2Text = JSON.stringify(workerTurn2?.messages || []);
      check(turn2Text.includes("[Live operator steer] Focus on /api/health"), `worker turn 2 missing live operator steer: ${turn2Text}`);

      // Pause worker while turn 2 is running -> UI switches to paused composer
      await pauseBtn.first().click();
      await page.getByText("Worker paused — send a message to continue with guidance, or click Resume").waitFor();
      await page.getByRole("button", { name: "Continue execution directly", exact: true }).waitFor();
      const sendContinueBtn = page.getByRole("button", { name: "Send & Continue", exact: true });
      await sendContinueBtn.waitFor();

      // Steer while paused returns 409 Conflict
      const pausedSteer = await api.post(`/api/tasks/${task.id}/intents/${runningIntent.id}/steer`, {
        headers: authHeaders,
        data: { message: "Should reject while paused", request_id: "e2e-paused-409" },
      });
      check(pausedSteer.status() === 409, `steer while paused returned ${pausedSteer.status()}, want 409`);

      // Send & Continue resumes worker and delivers guidance
      ollama.state.holdWorkerChat = false;
      ollama.releaseWorker();
      await composer.fill("Continue checking /metrics");
      await sendContinueBtn.click();

      for (let i = 0; i < 60; i++) {
        const done = ollama.chats.some((c) => c.isWorker && JSON.stringify(c.messages).includes("Continue checking /metrics"));
        if (done) break;
        await new Promise((r) => setTimeout(r, 150));
      }
      check(
        ollama.chats.some((c) => c.isWorker && JSON.stringify(c.messages).includes("Continue checking /metrics")),
        "resumed worker did not receive Send & Continue message",
      );
    } finally {
      ollama.state.holdWorkerChat = false;
      ollama.releaseWorker();
      await page.context().close();
    }
  });

  // 7. Main Chat Steer & Queue E2E
  await step("Main chat Steer, Queue, attachment hint, and ChatQueue E2E", async () => {
    ollama.state.holdMainChat = true;
    const page = await openAuthedPage(token);
    try {
      await page.goto(`${base}/chat`);
      const input = page.locator("textarea[data-chat-draft]").first();
      await input.waitFor();
      await input.fill("Initial chat prompt");
      await page.getByRole("button", { name: "Send message", exact: true }).click();
      await ollama.waitForMainHold(1);

      const steerBtn = page.getByRole("button", { name: "Steer", exact: true });
      const queueBtn = page.getByRole("button", { name: "Queue", exact: true });
      await steerBtn.waitFor();
      await queueBtn.waitFor();

      // Attachment disables Steer with explanatory hint
      await input.evaluate((el) => {
        const dt = new DataTransfer();
        dt.items.add(new File(["sample"], "note.txt", { type: "text/plain" }));
        el.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: dt }));
      });
      await page.getByRole("button", { name: "note.txt", exact: true }).waitFor();
      await page.waitForFunction(() => !document.querySelector("[data-attachment-id] .animate-spin"));
      await input.fill("With attachment");
      check(await steerBtn.isDisabled(), "Steer must be disabled when attachments are present");
      const wrapTitle = await steerBtn.locator("..").getAttribute("title");
      check(wrapTitle?.includes("Steering supports text only"), `unexpected steer disabled hint: ${wrapTitle}`);

      // Remove attachment, submit Steer and Queue
      await page.locator('[data-attachment-id] button').last().click();
      await input.fill("Live chat steer");
      await steerBtn.click();
      await page.locator("[data-steer-input]").first().waitFor();
      await page.getByText(/Active Steering \(1\)/).waitFor();

      await input.fill("Queued follow-up");
      await queueBtn.click();
      await page.locator("[data-queue-input]").first().waitFor();
      await page.getByText(/Pending Queue \(1\)/).waitFor();

      const chatEffects = await page.evaluate(() => ({
        terminalPanel: document.querySelectorAll(".terminal-panel").length,
        composerGlow: document.querySelectorAll(".chat-composer-glow").length,
        streamingRing: document.querySelectorAll(".chat-streaming-ring").length,
        chatReveal: document.querySelectorAll(".chat-reveal").length,
        overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
      }));
      check(chatEffects.terminalPanel > 0, "/chat missing .terminal-panel");
      check(chatEffects.composerGlow > 0, "/chat missing .chat-composer-glow");
      check(chatEffects.streamingRing > 0, "/chat active run missing .chat-streaming-ring");
      check(chatEffects.chatReveal > 0, "/chat missing .chat-reveal");
      check(!chatEffects.overflow, "/chat horizontal overflow");

      ollama.state.holdMainChat = false;
      ollama.releaseMainChat();
      await page.getByText(/Main chat reply \d+/).first().waitFor();
    } finally {
      ollama.state.holdMainChat = false;
      ollama.releaseMainChat();
      await page.context().close();
    }
  });

  // 8. Master Agent UI flow (/master) with mock Ollama tool call & chat effects
  await step("Master Agent (/master) renders, executes tool flow, and opens API Catalog", async () => {
    const page = await openAuthedPage(token);
    try {
      await page.goto(`${base}/function/tasks`);
      const masterNavLink = page.locator('[data-slot="sidebar"] a[href="/master"], [data-slot="sidebar"] a[href="/master/"]').first();
      await masterNavLink.waitFor();
      await masterNavLink.click();
      await page.waitForURL(/\/master/);
      await page.getByRole("heading", { name: "Master Agent", exact: true }).waitFor();

      // Open API Catalog modal and filter
      await page.getByRole("button", { name: "API Catalog" }).click();
      await page.getByText("Embedded LatticeOps API Catalog").waitFor();
      await page.getByPlaceholder(/Filter endpoints/i).fill("/api/master");
      await page.locator("details code", { hasText: "/api/master/sessions" }).first().waitFor();
      await page.keyboard.press("Escape");

      // Send a prompt and verify .chat-tool-card + .chat-reveal render cleanly
      const composer = page.getByPlaceholder(/Issue an operational command/i);
      await composer.waitFor();
      await composer.fill("List tasks via latticeops_api");
      await page.getByRole("button", { name: "Send", exact: true }).click();
      await page.getByText("Master Agent verified tasks via latticeops_api on local loopback.").waitFor();
      const masterEffects = await page.evaluate(() => ({
        terminalPanel: document.querySelectorAll(".terminal-panel").length,
        composerGlow: document.querySelectorAll(".chat-composer-glow").length,
        chatReveal: document.querySelectorAll(".chat-reveal").length,
        toolCard: document.querySelectorAll(".chat-tool-card").length,
        overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
      }));
      check(masterEffects.terminalPanel >= 2, `/master missing .terminal-panel (${masterEffects.terminalPanel})`);
      check(masterEffects.composerGlow > 0, "/master missing .chat-composer-glow");
      check(masterEffects.chatReveal > 0, "/master missing .chat-reveal");
      check(masterEffects.toolCard > 0, "/master missing .chat-tool-card");
      check(!masterEffects.overflow, "/master horizontal overflow after response");

      // Clean up temporary Master session created in this check
      const sessions = await api.get("/api/master/sessions", { headers: { Authorization: `Bearer ${token}` } });
      if (sessions.ok()) {
        const list = (await sessions.json()).sessions || [];
        for (const s of list) {
          await api.delete(`/api/master/sessions/${s.id}`, { headers: { Authorization: `Bearer ${token}` } });
        }
      }
    } finally {
      await page.context().close();
    }
  });

  // 9. Workspace & Binary RE Task Flow (R1/R4)
  let reTaskId = "";
  const reWorkspaceDir = "workspaces/e2e-crackme";
  await step("Workspace & Binary RE task flow links folder, ELF inspector, Task Detail Workspace tab, /chat & /master", async () => {
    const authHeaders = { Authorization: `Bearer ${token}` };
    const page = await openAuthedPage(token, { width: 1280, height: 800 });
    try {
      await page.goto(`${base}/function/tasks`);
      await page.waitForLoadState("networkidle");

      // Open TaskCreateSheet
      await page.getByRole("button", { name: "New task" }).click();
      await page.getByRole("button", { name: /Reverse Engineering \/ Binary/i }).click();
      await page.locator("#name").fill("E2E Crackme RE");

      // Configure dedicated workspace folder
      await page.getByRole("button", { name: "Create dedicated folder" }).click();
      const sourceDirInput = page.getByPlaceholder("workspaces/crackme-01");
      await sourceDirInput.fill(reWorkspaceDir);

      // Upload synthetic 64-bit ELF binary + notes.md directly into the task workspace
      const fileInput = page.locator('[data-slot="sheet-content"] input[type="file"]');
      await fileInput.setInputFiles([
        { name: "crackme.elf", mimeType: "application/octet-stream", buffer: buildSyntheticELF64() },
        { name: "notes.md", mimeType: "text/markdown", buffer: Buffer.from("# Binary Notes\nInspect ELF entry point 0x401000.\n", "utf8") },
      ]);
      await page.getByText(/Uploaded 2 files/i).waitFor();

      await page.locator("#description").fill("Reverse engineer synthetic ELF binary crackme.elf in local workspace");
      await page.locator("#goal").fill("Identify ELF entry point and document findings");

      // Add initial constraint before task creation
      const constraintInput = page.getByPlaceholder(/Analyze binary statically/i);
      await constraintInput.fill("Analyze binary statically before running");
      await page.getByRole("button", { name: "Add Rule" }).click();
      await page.getByText("Analyze binary statically before running").waitFor();

      const createReq = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/tasks" && r.request().method() === "POST");
      await page.locator('[data-slot="sheet-content"]').getByRole("button", { name: "Create", exact: true }).click();
      const createRes = await createReq;
      check(createRes.status() === 201, `UI RE create task returned ${createRes.status()}`);
      const reTask = await createRes.json();
      reTaskId = String(reTask.id);
      check(reTask.task_kind === "reverse_engineering", `expected task_kind=reverse_engineering, got ${reTask.task_kind}`);
      check(reTask.source_dir === reWorkspaceDir, `expected source_dir=${reWorkspaceDir}, got ${reTask.source_dir}`);

      // Verify persisted constraints & task workspace API
      const cRes = await api.get(`/api/tasks/${reTaskId}/constraints`, { headers: authHeaders });
      check(cRes.status() === 200, `GET /api/tasks/${reTaskId}/constraints=${cRes.status()}`);
      const cData = await cRes.json();
      const cList = Array.isArray(cData) ? cData : (cData.constraints || []);
      check(
        cList.some((c) => String(c.text || "").includes("Analyze binary statically before running")),
        `initial constraint missing on task ${reTaskId}: ${JSON.stringify(cData)}`,
      );

      const twRes = await api.get(`/api/tasks/${reTaskId}/workspace`, { headers: authHeaders });
      check(twRes.status() === 200, `GET /api/tasks/${reTaskId}/workspace=${twRes.status()}`);
      const tw = await twRes.json();
      check(tw.workspace_root === reWorkspaceDir, `expected workspace_root=${reWorkspaceDir}, got ${tw.workspace_root}`);
      check(
        (tw.entries || []).some((e) => e.name === "crackme.elf") && (tw.entries || []).some((e) => e.name === "notes.md"),
        `missing uploaded files in task workspace: ${JSON.stringify(tw.entries)}`,
      );

      // Navigate to Task Detail Workspace tab
      await page.goto(`${base}/function/tasks/detail?id=${reTaskId}`);
      await page.waitForLoadState("networkidle");
      const wsTab = page.getByRole("tab", { name: "Workspace", exact: true });
      await wsTab.waitFor();
      await wsTab.click();
      await page.getByText("crackme.elf").first().waitFor();
      await page.getByText("notes.md").first().waitFor();

      // Inspect synthetic ELF binary in Task Detail Workspace tab
      await page.getByRole("button", { name: /crackme\.elf/i }).first().click();
      await page.getByText("Binary Metadata").waitFor();
      await page.getByText("Header Hex Preview").waitFor();
      await page.getByText(/7f 45 4c 46/).waitFor();
      await page.getByText("0x401000").waitFor();

      // Inspect notes.md text preview
      await page.getByRole("button", { name: /notes\.md/i }).first().click();
      await page.waitForFunction(() => {
        const ta = document.querySelector("textarea");
        return Boolean(ta && ta.value.includes("Inspect ELF entry point"));
      });

      // Verify deep-links on Task Detail Workspace tab
      const masterLink = page.locator(`a[href*="/master"][href*="context_task_id=${reTaskId}"][href*="workspace="]`).first();
      const chatLink = page.locator(`a[href*="/chat"][href*="context_task_id=${reTaskId}"][href*="workspace="]`).first();
      await masterLink.waitFor();
      await chatLink.waitFor();

      // Open Split Workspace IDE via "Open in Workspace IDE"
      await page.getByRole("link", { name: "Open in Workspace IDE" }).click();
      await page.waitForURL(/\/function\/workspace\/?\?path=/);
      await page.waitForLoadState("networkidle");
      await page.getByRole("heading", { name: "Workspace IDE" }).waitFor();

      const splitLayout = await inspectLayoutHealth(page, "1280x800 /function/workspace");
      check(splitLayout.splitPanelCount >= 3, `expected >=3 visible split panels on /function/workspace, got ${splitLayout.splitPanelCount}`);

      await page.getByText(`#${reTaskId}`).first().waitFor();
      await page.getByText("BIN / RE").first().waitFor();
      await page.getByText("Bound Tasks (1)").locator("visible=true").first().waitFor();
      await page.getByRole("button", { name: /crackme\.elf/i }).locator("visible=true").first().click();
      await page.getByText("Binary Metadata").locator("visible=true").first().waitFor();
      await page.getByText("Header Hex Preview").locator("visible=true").first().waitFor();
      await page.screenshot({ path: `${outDir}/workspace-ide-desktop.png`, fullPage: true });

      // Click "New Chat Here" -> opens /chat with workspace_path & context_task_id preserved
      await page.getByRole("link", { name: "New Chat Here" }).locator("visible=true").first().click();
      await page.waitForURL(/\/chat\/?\?/);
      const chatUrl = new URL(page.url());
      check(chatUrl.searchParams.get("context_task_id") === reTaskId, `chat URL lost context_task_id: ${page.url()}`);
      check(chatUrl.searchParams.get("workspace") === reWorkspaceDir, `chat URL lost workspace: ${page.url()}`);

      const chatInput = page.locator("textarea[data-chat-draft]").first();
      await chatInput.waitFor();
      await chatInput.fill("Review notes.md in this workspace");
      await page.getByRole("button", { name: "Send message", exact: true }).click();
      await page.getByText(/Main chat reply \d+/).first().waitFor();
      await page.getByText(reWorkspaceDir).first().waitFor();

      // Verify persisted conversation carries workspace_path & context_task_id
      const convsRes = await api.get("/api/conversations", { headers: authHeaders });
      const convsBody = await convsRes.json();
      const convList = Array.isArray(convsBody) ? convsBody : (convsBody.conversations || []);
      check(
        convList.some((c) => c.workspace_path === reWorkspaceDir && Number(c.context_task_id) === Number(reTaskId)),
        `created /chat conversation missing workspace_path/context_task_id: ${JSON.stringify(convList)}`,
      );

      // Return to Workspace IDE and click "Ask Master"
      await page.goto(`${base}/function/workspace?path=${encodeURIComponent(reWorkspaceDir)}`);
      await page.waitForLoadState("networkidle");
      await page.getByText("Linked Chats & Master (1)").locator("visible=true").first().waitFor();
      await page.getByRole("link", { name: "Ask Master" }).locator("visible=true").first().click();
      await page.waitForURL(/\/master\/?\?/);
      const masterUrl = new URL(page.url());
      check(masterUrl.searchParams.get("context_task_id") === reTaskId, `master URL lost context_task_id: ${page.url()}`);
      check(masterUrl.searchParams.get("workspace") === reWorkspaceDir, `master URL lost workspace: ${page.url()}`);
      await page.getByText(reWorkspaceDir).first().waitFor();

      const masterComposer = page.getByPlaceholder(/Issue an operational command/i);
      await masterComposer.waitFor();
      await masterComposer.fill("Check bound RE task via latticeops_api");
      await page.getByRole("button", { name: "Send", exact: true }).click();
      await page.getByText("Master Agent verified tasks via latticeops_api on local loopback.").waitFor();

      // Verify both /chat and /master appear in Linked Chats & Master on Workspace IDE & Task Detail
      await page.goto(`${base}/function/workspace?path=${encodeURIComponent(reWorkspaceDir)}`);
      await page.waitForLoadState("networkidle");
      await page.getByText("Linked Chats & Master (2)").locator("visible=true").first().waitFor();

      await page.goto(`${base}/function/tasks/detail?id=${reTaskId}&tab=workspace`);
      await page.waitForLoadState("networkidle");
      await page.getByText("Continue in Chat or Master").waitFor();
      await page.getByText(/master · #/i).first().waitFor();
      await page.screenshot({ path: `${outDir}/task-detail-workspace-desktop.png`, fullPage: true });

      // Verify default tasks/<id> workspace deep-links ("New Chat Here" & "Ask Master") succeed without HTTP 400
      const defTaskRes = await api.post("/api/tasks", {
        headers: authHeaders,
        data: {
          name: "E2E Default Workspace Task",
          description: "Verify default tasks/<id> workspace deep links",
          goal: "Confirm chat and master deep-links work on default task workspace",
          task_kind: "general",
          seed_first_intent: false,
        },
      });
      check(defTaskRes.status() === 201, `default workspace task create returned ${defTaskRes.status()}`);
      const defTask = await defTaskRes.json();
      const defWsDir = `tasks/${defTask.id}`;
      try {
        await page.goto(`${base}/function/tasks/detail?id=${defTask.id}&tab=workspace`);
        await page.waitForLoadState("networkidle");
        await page.getByText("Continue in Chat or Master").waitFor();

        await page.getByRole("link", { name: "New Chat Here" }).click();
        await page.waitForURL(/\/chat\/?\?/);
        const defChatUrl = new URL(page.url());
        check(defChatUrl.searchParams.get("workspace") === defWsDir, `default chat URL workspace=${defChatUrl.searchParams.get("workspace")}, want ${defWsDir}`);
        const defChatInput = page.locator("textarea[data-chat-draft]").first();
        await defChatInput.waitFor();
        await defChatInput.fill("Verify default tasks/<id> workspace in chat");
        const convCreateReq = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/conversations" && r.request().method() === "POST");
        await page.getByRole("button", { name: "Send message", exact: true }).click();
        const convCreateRes = await convCreateReq;
        check(convCreateRes.status() === 200 || convCreateRes.status() === 201, `default workspace /chat create returned ${convCreateRes.status()}, want 200/201`);
        const defConv = await convCreateRes.json();
        check(defConv.workspace_path === defWsDir, `expected conv.workspace_path=${defWsDir}, got ${defConv.workspace_path}`);
        await page.getByText(/Main chat reply \d+/).first().waitFor();

        await page.goto(`${base}/function/tasks/detail?id=${defTask.id}&tab=workspace`);
        await page.waitForLoadState("networkidle");
        await page.getByRole("link", { name: "Ask Master" }).click();
        await page.waitForURL(/\/master\/?\?/);
        const defMasterUrl = new URL(page.url());
        check(defMasterUrl.searchParams.get("workspace") === defWsDir, `default master URL workspace=${defMasterUrl.searchParams.get("workspace")}, want ${defWsDir}`);
        const defMasterComposer = page.getByPlaceholder(/Issue an operational command/i);
        await defMasterComposer.waitFor();
        await defMasterComposer.fill("Verify default tasks/<id> workspace in master");
        const masterCreateReq = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/master/sessions" && r.request().method() === "POST");
        await page.getByRole("button", { name: "Send", exact: true }).click();
        const masterCreateRes = await masterCreateReq;
        check(masterCreateRes.status() === 201, `default workspace /master session create returned ${masterCreateRes.status()}, want 201`);
        const defMasterSession = await masterCreateRes.json();
        await page.getByText("Master Agent verified tasks via latticeops_api on local loopback.").first().waitFor();

        await api.delete(`/api/conversations/${defConv.id}`, { headers: authHeaders }).catch(() => {});
        await api.delete(`/api/master/sessions/${defMasterSession.id}`, { headers: authHeaders }).catch(() => {});
      } finally {
        await api.post(`/api/tasks/${defTask.id}/control`, { headers: authHeaders, data: { action: "pause" } }).catch(() => {});
        await api.delete(`/api/tasks/${defTask.id}`, { headers: authHeaders, data: { delete_files: true } }).catch(() => {});
      }
    } finally {
      await page.context().close();
    }
  });

  // 10. VPN-Only Work Mode (R3.C)
  await step("VPN-only work mode status, UI settings toggle, header pill, and fail-closed 409 enforcement work", async () => {
    const authHeaders = { Authorization: `Bearer ${token}` };

    const statusRes = await api.get("/api/vpn/status", { headers: authHeaders });
    check(statusRes.status() === 200, `GET /api/vpn/status=${statusRes.status()}`);
    const vpnInitial = await statusRes.json();
    check(typeof vpnInitial === "object" && vpnInitial !== null, "GET /api/vpn/status invalid JSON");

    const verifyRes = await api.post("/api/vpn/verify", { headers: authHeaders, data: { probe: false } });
    check(verifyRes.status() === 200, `POST /api/vpn/verify=${verifyRes.status()}`);
    const vpnVerified = await verifyRes.json();
    check(typeof vpnVerified === "object" && vpnVerified !== null, "POST /api/vpn/verify invalid JSON");

    const page = await openAuthedPage(token, { width: 1280, height: 800 });
    let originalVpnIface = "auto";
    try {
      await page.goto(`${base}/system/settings#vpn`);
      await page.waitForLoadState("networkidle");

      // Header VPN pill renders and opens popover cleanly without clipping
      const pill = page.locator('button[aria-label="VPN-Only Work Mode"]').first();
      await pill.waitFor();
      await pill.click();
      const cfgVpnLink = page.getByRole("link", { name: "Configure VPN Settings" });
      await page.locator('[data-slot="popover-content"]').getByRole("button", { name: "Verify Tunnel" }).waitFor();
      await cfgVpnLink.waitFor();
      await pill.click();
      await cfgVpnLink.waitFor({ state: "hidden" });

      // Toggle vpn_only_mode ON in /system/settings
      const vpnSwitch = page.locator("#vpn-only-mode");
      await vpnSwitch.waitFor();
      await page.waitForFunction(() => {
        const el = document.querySelector("#vpn-only-mode");
        return Boolean(el && !el.hasAttribute("disabled") && el.getAttribute("data-disabled") === null);
      });
      const enableReq = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/settings" && r.request().method() === "PUT");
      await vpnSwitch.click();
      const enableRes = await enableReq;
      check(enableRes.status() === 200, `PUT /api/settings vpn_only_mode=true returned ${enableRes.status()}`);
      const afterEnable = await (await api.get("/api/settings", { headers: authHeaders })).json();
      check(afterEnable.vpn_only_mode === true, `expected settings.vpn_only_mode=true, got ${afterEnable.vpn_only_mode}`);
      originalVpnIface = afterEnable.vpn_interface || "auto";

      const liveVpn = await (await api.get("/api/vpn/status", { headers: authHeaders })).json();
      const expectedBadgeText = liveVpn.ready ? "VPN Protected" : "VPN Down";
      await page.locator("#vpn").getByText(expectedBadgeText).first().waitFor();
      // Header VpnStatusPill must refresh immediately (well under the 30s poll interval)
      await pill.getByText(expectedBadgeText).waitFor({ timeout: 5000 });
      await page.screenshot({ path: `${outDir}/settings-vpn-desktop.png`, fullPage: true });

      // Deterministically force an unmet tunnel precondition (regardless of host VPN state) to verify fail-closed 409
      const forceDownRes = await api.put("/api/settings", {
        headers: authHeaders,
        data: { vpn_only_mode: true, vpn_interface: "wg-none2e" },
      });
      check(forceDownRes.status() === 200, `PUT /api/settings wg-none2e returned ${forceDownRes.status()} ${await forceDownRes.text()}`);
      const downVpn = await (await api.get("/api/vpn/status", { headers: authHeaders })).json();
      check(downVpn.ready === false, `expected ready=false for nonexistent interface wg-none2e, got ${JSON.stringify(downVpn)}`);

      const extTaskRes = await api.post("/api/tasks", {
        headers: authHeaders,
        data: {
          name: "VPN External Blocked",
          description: "Attempt external scan against https://example.org/app",
          goal: "Should fail closed while VPN tunnel is down",
          seed_first_intent: false,
        },
      });
      check(extTaskRes.status() === 409, `external task under vpn_only_mode without tunnel returned ${extTaskRes.status()}, want 409`);
      const extBody = await extTaskRes.text();
      check(extBody.includes("VPN-only work mode"), `unexpected 409 message: ${extBody}`);

      if (reTaskId) {
        const extScopeRes = await api.post(`/api/tasks/${reTaskId}/scope`, {
          headers: authHeaders,
          data: { kind: "root_domain", value: "example.org", reason: "vpn gate check" },
        });
        check(extScopeRes.status() === 409, `external scope add under vpn_only_mode returned ${extScopeRes.status()}, want 409`);
      }

      const localTaskRes = await api.post("/api/tasks", {
        headers: authHeaders,
        data: {
          name: "VPN Loopback Exempt",
          description: "Authorized loopback check against http://127.0.0.1:18787/api/health",
          goal: "Verify loopback remains allowed under vpn_only_mode",
          seed_first_intent: false,
        },
      });
      check(localTaskRes.status() === 201, `loopback task under vpn_only_mode returned ${localTaskRes.status()}, want 201`);
      const localTask = await localTaskRes.json();
      await api.post(`/api/tasks/${localTask.id}/control`, { headers: authHeaders, data: { action: "pause" } });
      await api.delete(`/api/tasks/${localTask.id}`, { headers: authHeaders, data: { delete_files: true } });

      // Restore vpn_interface and toggle vpn_only_mode back OFF via UI switch, confirming immediate header pill update
      const restoreIfaceRes = await api.put("/api/settings", {
        headers: authHeaders,
        data: { vpn_interface: originalVpnIface },
      });
      check(restoreIfaceRes.status() === 200, `restore vpn_interface returned ${restoreIfaceRes.status()}`);
      const disableReq = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/settings" && r.request().method() === "PUT");
      await vpnSwitch.click();
      const disableRes = await disableReq;
      check(disableRes.status() === 200, `PUT /api/settings vpn_only_mode=false returned ${disableRes.status()}`);
      const afterDisable = await (await api.get("/api/settings", { headers: authHeaders })).json();
      check(afterDisable.vpn_only_mode === false, `expected settings.vpn_only_mode=false, got ${afterDisable.vpn_only_mode}`);
      await pill.getByText("VPN Off").waitFor({ timeout: 5000 });
    } finally {
      await api.put("/api/settings", { headers: authHeaders, data: { vpn_only_mode: false, vpn_interface: originalVpnIface } }).catch(() => {});
      await page.context().close();
    }
  });

  // 11. MCP Diagnostics & Tooling Catalog Tutorials (R3.A / R3.B)
  await step("MCP system diagnostics (/system/mcp) and tool catalog tutorials (/api/tools) verify cleanly", async () => {
    const authHeaders = { Authorization: `Bearer ${token}` };

    const toolsRes = await api.get("/api/tools", { headers: authHeaders });
    check(toolsRes.status() === 200, `GET /api/tools=${toolsRes.status()}`);
    const toolsBody = await toolsRes.json();
    const toolsList = toolsBody.tools || [];
    check(toolsList.length >= 30, `expected >=30 tools in /api/tools, got ${toolsList.length}`);
    for (const key of ["graph_overview", "list_facts", "record_fact", "set_goals", "set_constraints", "insert_assets", "report_finding"]) {
      const entry = toolsList.find((t) => t.key === key);
      check(Boolean(entry), `missing built-in tool "${key}" in /api/tools`);
      check(String(entry.description || "").includes("Usage:"), `tool "${key}" missing Usage tutorial in description`);
      check(entry.schema && typeof entry.schema === "object", `tool "${key}" invalid schema`);
    }

    // Create loopback Streamable HTTP MCP server and inspect via /system/mcp
    const saveMcpRes = await api.post("/api/mcp", {
      headers: authHeaders,
      data: {
        name: "e2e-diag-mcp",
        transport: "http",
        url: mockMcp.url,
        enabled: true,
      },
    });
    check(saveMcpRes.status() === 200 || saveMcpRes.status() === 201, `POST /api/mcp=${saveMcpRes.status()} ${await saveMcpRes.text()}`);
    const savedMcp = await saveMcpRes.json();
    const mcpId = savedMcp.id;
    check(Boolean(mcpId), `POST /api/mcp did not return id: ${JSON.stringify(savedMcp)}`);

    try {
      const refreshRes = await api.post(`/api/mcp/${mcpId}/refresh`, { headers: authHeaders });
      check(refreshRes.status() === 200, `POST /api/mcp/${mcpId}/refresh=${refreshRes.status()}`);

      const listRes = await api.get("/api/mcp", { headers: authHeaders });
      check(listRes.status() === 200, `GET /api/mcp=${listRes.status()}`);
      const servers = (await listRes.json()).servers || [];
      const diagSrv = servers.find((s) => s.id === mcpId);
      check(Boolean(diagSrv), `GET /api/mcp missing server ${mcpId}`);
      check(diagSrv.healthy === true, `expected MCP server healthy=true, got ${JSON.stringify(diagSrv)}`);

      const page = await openAuthedPage(token, { width: 1280, height: 800 });
      try {
        await page.goto(`${base}/system/mcp`);
        await page.waitForLoadState("networkidle");
        await page.getByText("e2e-diag-mcp").first().waitFor();
        await page.getByText(/Healthy/).first().waitFor();
        await page.screenshot({ path: `${outDir}/mcp-desktop.png`, fullPage: true });

        // Open edit sheet and inspect Tool list tab
        await page.getByText("e2e-diag-mcp").first().click();
        await page.getByRole("tab", { name: /Tool list/i }).click();
        await page.getByText("echo_diag").first().waitFor();
        await page.keyboard.press("Escape");
      } finally {
        await page.context().close();
      }
    } finally {
      await api.delete(`/api/mcp/${mcpId}`, { headers: authHeaders }).catch(() => {});
    }
  });

  // 12. Headless Visual & Layout Inspection (Desktop 1280x800 + Mobile 375x812 + 1440x900/390x844 ozerol checks)
  await step("Headless layout inspection (1280x800 & 375x812) across all routes has zero overflow, broken links, or overlaps", async () => {
    const inspectViewports = [
      { name: "desktop-1280", width: 1280, height: 800 },
      { name: "mobile-375", width: 375, height: 812 },
    ];
    const inspectRoutes = [
      "/function/tasks",
      ...(reTaskId ? [`/function/tasks/detail?id=${reTaskId}&tab=workspace`] : []),
      `/function/workspace?path=${encodeURIComponent(reWorkspaceDir)}`,
      "/master",
      "/chat",
      "/system/settings",
      "/system/mcp",
    ];
    for (const vp of inspectViewports) {
      const page = await openAuthedPage(token, { width: vp.width, height: vp.height });
      try {
        for (const route of inspectRoutes) {
          await page.goto(`${base}${route}`);
          await page.waitForLoadState("networkidle");
          await page.evaluate(() => document.fonts.ready);
          await inspectLayoutHealth(page, `${vp.name} ${route}`);
        }
        await page.goto(`${base}/function/workspace?path=${encodeURIComponent(reWorkspaceDir)}`);
        await page.waitForLoadState("networkidle");
        await page.screenshot({ path: `${outDir}/workspace-ide-${vp.name}.png`, fullPage: true });
      } finally {
        await page.context().close();
      }
    }
  });

  // 13. Rendered ozerol.com UX/UI Verification (Desktop + Mobile, Dark + Light modes)
  await step("Rendered ozerol.com UX/UI, fonts, dark/light themes, and responsive layout verify cleanly", async () => {
    const viewports = [
      { name: "desktop", width: 1440, height: 900 },
      { name: "mobile", width: 390, height: 844 },
    ];
    const routes = ["/dashboard", "/function/tasks", "/chat", "/master", "/system/settings", "/system/intercept/approvals"];

    // Verify login page in dark mode first (unauthenticated context)
    {
      const page = await openAuthedPage("", { width: 1440, height: 900 });
      try {
        await page.goto(`${base}/login`);
        await page.locator("#password").waitFor();
        await page.evaluate(() => document.fonts.ready);
        const info = await page.evaluate(() => {
          const c = document.createElement("canvas");
          c.width = 1;
          c.height = 1;
          const ctx = c.getContext("2d");
          const rawBg = getComputedStyle(document.body).backgroundColor;
          ctx.fillStyle = rawBg;
          ctx.fillRect(0, 0, 1, 1);
          const [r, g, b] = ctx.getImageData(0, 0, 1, 1).data;
          return {
            darkClass: document.documentElement.classList.contains("dark"),
            bodyBg: `rgb(${r}, ${g}, ${b})`,
            isSlate950: r <= 4 && g <= 10 && b >= 20 && b <= 26,
            rawBodyBg: rawBg,
            bodyFont: getComputedStyle(document.body).fontFamily,
            interLoaded: document.fonts.check("16px Inter"),
            monoLoaded: document.fonts.check('14px "JetBrains Mono"'),
            overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
            brokenImgs: [...document.querySelectorAll("img")].filter((i) => !i.complete || i.naturalWidth === 0).length,
          };
        });
        check(info.darkClass, "login initial load missing .dark class");
        check(info.isSlate950, `dark body bg=${info.bodyBg} (raw=${info.rawBodyBg}), expected slate-950 (~#020617)`);
        check(info.bodyFont.toLowerCase().includes("inter"), `body font=${info.bodyFont}`);
        check(info.interLoaded, "Inter webfont not loaded");
        check(info.monoLoaded, "JetBrains Mono webfont not loaded");
        check(!info.overflow, "login page horizontal overflow");
        check(info.brokenImgs === 0, `login broken images=${info.brokenImgs}`);
        await page.screenshot({ path: `${outDir}/login-dark-desktop.png`, fullPage: true });
      } finally {
        await page.context().close();
      }
    }

    for (const vp of viewports) {
      const page = await openAuthedPage(token, { width: vp.width, height: vp.height });
      try {
        for (const route of routes) {
          await page.goto(`${base}${route}`);
          await page.waitForLoadState("networkidle");
          await page.evaluate(() => document.fonts.ready);
          const metrics = await page.evaluate(() => {
            const monoEl = document.querySelector("code, pre, .font-mono");
            const text = document.body.innerText || "";
            const c = document.createElement("canvas");
            c.width = 1;
            c.height = 1;
            const ctx = c.getContext("2d");
            const rawBg = getComputedStyle(document.body).backgroundColor;
            ctx.fillStyle = rawBg;
            ctx.fillRect(0, 0, 1, 1);
            const [r, g, b] = ctx.getImageData(0, 0, 1, 1).data;
            return {
              darkClass: document.documentElement.classList.contains("dark"),
              bodyBg: `rgb(${r}, ${g}, ${b})`,
              isSlate950: r <= 4 && g <= 10 && b >= 20 && b <= 26,
              rawBodyBg: rawBg,
              bodyFont: getComputedStyle(document.body).fontFamily,
              monoFont: monoEl ? getComputedStyle(monoEl).fontFamily : "JetBrains Mono",
              interLoaded: document.fonts.check("16px Inter"),
              overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
              scrollWidth: document.documentElement.scrollWidth,
              clientWidth: document.documentElement.clientWidth,
              brokenImgs: [...document.querySelectorAll("img")].filter((i) => !i.complete || i.naturalWidth === 0).length,
              hasSelect: document.querySelectorAll("aside select").length,
              hasCJK: /[\u3040-\u30ff\u3400-\u4dbf\u4e00-\u9fff\uac00-\ud7af]/.test(text),
              hasLegacyBrand: /\b(artex|scopeweaver)\b/i.test(text),
            };
          });
          check(metrics.darkClass, `${vp.name} ${route}: missing .dark class`);
          check(metrics.isSlate950, `${vp.name} ${route}: dark bodyBg=${metrics.bodyBg} (raw=${metrics.rawBodyBg})`);
          check(metrics.bodyFont.toLowerCase().includes("inter"), `${vp.name} ${route}: bodyFont=${metrics.bodyFont}`);
          check(metrics.monoFont.toLowerCase().includes("jetbrains"), `${vp.name} ${route}: monoFont=${metrics.monoFont}`);
          check(metrics.interLoaded, `${vp.name} ${route}: Inter font failed`);
          check(!metrics.overflow, `${vp.name} ${route}: horizontal overflow (${metrics.scrollWidth} > ${metrics.clientWidth})`);
          check(metrics.brokenImgs === 0, `${vp.name} ${route}: broken imgs=${metrics.brokenImgs}`);
          check(metrics.hasSelect === 0, `${vp.name} ${route}: sidebar <select> found`);
          check(!metrics.hasCJK, `${vp.name} ${route}: CJK text found`);
          check(!metrics.hasLegacyBrand, `${vp.name} ${route}: legacy brand found`);
        }

        await page.goto(`${base}/dashboard`);
        await page.waitForLoadState("networkidle");
        // Verify R1 ozerol primitives on /dashboard
        const dashOzerol = await page.evaluate(() => {
          const cards = [...document.querySelectorAll('[data-slot="card"]')];
          const clippedCards = cards.filter((c) => {
            const r = c.getBoundingClientRect();
            return r.width > 0 && r.right > window.innerWidth + 1;
          }).length;
          return {
            cardsCount: cards.length,
            spotOverlays: document.querySelectorAll(".ozerol-spotlight-overlay").length,
            reticles: document.querySelectorAll(".ozerol-reticle").length,
            clippedCards,
            dividers: document.querySelectorAll(".bg-gradient-to-r").length,
            pulseDots: document.querySelectorAll(".animate-pulse").length,
            text: document.body.innerText || "",
            hasMasterCta: Boolean(document.querySelector('a[href="/master"], a[href="/master/"]')),
          };
        });
        check(dashOzerol.cardsCount >= 5, `${vp.name} /dashboard expected >=5 [data-slot="card"], got ${dashOzerol.cardsCount}`);
        check(dashOzerol.spotOverlays === 0, `${vp.name} /dashboard expected 0 SpotlightCard overlays, got ${dashOzerol.spotOverlays}`);
        check(dashOzerol.reticles >= 5, `${vp.name} /dashboard missing reticle brackets`);
        check(dashOzerol.clippedCards === 0, `${vp.name} /dashboard has ${dashOzerol.clippedCards} clipped cards`);
        check(dashOzerol.dividers >= 3, `${vp.name} /dashboard missing SectionDivider gradient rules`);
        check(dashOzerol.pulseDots >= 1, `${vp.name} /dashboard missing live pulsing indicator`);
        check(dashOzerol.hasMasterCta, `${vp.name} /dashboard missing /master CTA`);
        for (const marker of ["SYSTEM ONLINE // CONTROL PLANE", "LIVE TELEMETRY", "// 01 TELEMETRY", "// 02 TOKEN & WORKER ACTIVITY", "// 03 ACTIVE TASKS & FINDINGS"]) {
          check(dashOzerol.text.includes(marker), `${vp.name} /dashboard missing ozerol marker "${marker}"`);
        }
        await page.screenshot({ path: `${outDir}/dashboard-dark-${vp.name}.png`, fullPage: true });

        // Verify R1 ozerol primitives on /function/tasks
        await page.goto(`${base}/function/tasks`);
        await page.waitForLoadState("networkidle");
        const tasksOzerol = await page.evaluate(() => ({
          cardsCount: document.querySelectorAll('[data-slot="card"]').length,
          spotOverlays: document.querySelectorAll(".ozerol-spotlight-overlay").length,
          reticles: document.querySelectorAll(".ozerol-reticle").length,
          dividers: document.querySelectorAll(".bg-gradient-to-r").length,
          text: document.body.innerText || "",
          hasMasterCta: Boolean(document.querySelector('a[href="/master"], a[href="/master/"]')),
        }));
        check(tasksOzerol.cardsCount >= 2, `${vp.name} /function/tasks missing [data-slot="card"]`);
        check(tasksOzerol.spotOverlays >= 1, `${vp.name} /function/tasks missing SpotlightCard overlay`);
        check(tasksOzerol.reticles >= 1, `${vp.name} /function/tasks missing SpotlightCard reticles`);
        check(tasksOzerol.dividers >= 1, `${vp.name} /function/tasks missing SectionDivider`);
        check(tasksOzerol.hasMasterCta, `${vp.name} /function/tasks missing /master CTA`);
        for (const marker of ["COMMAND QUEUE // OPERATIONS", "LIVE TELEMETRY", "// 02 TASK QUEUE & OPERATIONS"]) {
          check(tasksOzerol.text.includes(marker), `${vp.name} /function/tasks missing ozerol marker "${marker}"`);
        }
        await page.screenshot({ path: `${outDir}/tasks-dark-${vp.name}.png`, fullPage: true });

        // Verify /master responsive dark screenshot & mobile drawer toggle
        await page.goto(`${base}/master`);
        await page.waitForLoadState("networkidle");
        if (vp.name === "mobile") {
          const sessionsToggle = page.getByRole("button", { name: "Sessions" });
          await sessionsToggle.waitFor();
          await sessionsToggle.click();
          await page.getByRole("button", { name: "New Session" }).waitFor();
          await page.getByRole("button", { name: "Close sessions" }).click();
        }
        await page.screenshot({ path: `${outDir}/master-dark-${vp.name}.png`, fullPage: true });

        // Return to /dashboard and switch theme from Dark -> Light via ThemeSwitcher
        await page.goto(`${base}/dashboard`);
        await page.waitForLoadState("networkidle");
        const themeBtn = page.locator('button[aria-label*="theme" i], button[aria-label*="dark" i], button[aria-label*="light" i]').first();
        await themeBtn.waitFor();
        // Cycle until light mode is active (dark -> system -> light, or dark -> light depending on THEME_CYCLE)
        for (let i = 0; i < 3; i++) {
          const isDark = await page.evaluate(() => document.documentElement.classList.contains("dark"));
          if (!isDark) break;
          await themeBtn.click();
          await page.waitForTimeout(150);
        }
        const lightState = await page.evaluate(() => ({
          darkClass: document.documentElement.classList.contains("dark"),
          bodyBg: getComputedStyle(document.body).backgroundColor,
          overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
        }));
        check(!lightState.darkClass, `${vp.name} light mode did not remove .dark class`);
        check(lightState.bodyBg !== "rgb(2, 6, 23)", `${vp.name} light mode still has dark bg ${lightState.bodyBg}`);
        check(!lightState.overflow, `${vp.name} light mode overflow`);
        await page.screenshot({ path: `${outDir}/dashboard-light-${vp.name}.png`, fullPage: true });

        await page.goto(`${base}/master`);
        await page.waitForLoadState("networkidle");
        const masterLightOverflow = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth);
        check(!masterLightOverflow, `${vp.name} /master light mode overflow`);
        await page.screenshot({ path: `${outDir}/master-light-${vp.name}.png`, fullPage: true });
      } finally {
        await page.context().close();
      }
    }
  });

  await step("Zero external network requests, broken assets, pageerrors, or console errors", async () => {
    check(externalRequests.length === 0, `external requests: ${externalRequests.join(", ")}`);
    check(failedAssets.length === 0, `4xx/5xx asset/API failures: ${failedAssets.join(", ")}`);
    check(pageErrors.length === 0, `pageerrors: ${pageErrors.join(" | ")}`);
    check(consoleErrors.length === 0, `console.errors: ${consoleErrors.join(" | ")}`);
  });
} finally {
  await mockMcp.close();
  await ollama.close();
  await api.dispose();
  await browser.close();
}

if (failures.length > 0) {
  console.error(`\nAcceptance E2E FAILED (${failures.length} step(s))`);
  process.exit(1);
}
console.log("\nAcceptance E2E PASSED (all checks)");
process.exit(0);
