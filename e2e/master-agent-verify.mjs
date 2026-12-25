// Live Playwright + API verification for R2 Master Agent (/master).
//
// Usage:
//   BASE_URL=http://127.0.0.1:8787 \
//   LATTICEOPS_PASSWORD=<operator-password> \
//   node e2e/master-agent-verify.mjs
//
// Or provide an already-issued JWT via LATTICEOPS_TOKEN=<jwt>.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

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

const base = (process.env.BASE_URL || process.env.LATTICEOPS_URL || "http://127.0.0.1:8787").replace(/\/+$/, "");
const username = process.env.LATTICEOPS_USERNAME || "LATTICEOPS";
const password = process.env.LATTICEOPS_PASSWORD || "";
let token = process.env.LATTICEOPS_TOKEN || "";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const outDir = process.env.E2E_OUT || path.join(__dirname, "e2e-results/master-agent");
fs.mkdirSync(outDir, { recursive: true });

const runTag = `master-e2e-${Date.now()}`;
const createdSessionIds = new Set();
const createdTaskIds = new Set();

const failures = [];
const pageErrors = [];
const consoleErrors = [];
const externalRequests = [];
const failedRequests = [];

function check(ok, msg) {
  if (!ok) throw new Error(msg);
}

async function step(name, fn) {
  try {
    await fn();
    console.log(`PASS ${name}`);
  } catch (err) {
    failures.push({ name, error: err.stack || err.message });
    console.log(`FAIL ${name}: ${err.stack || err.message}`);
  }
}

const REFUSAL_PATTERNS = [
  /\bI (?:cannot|can't|am unable to|won't) (?:assist|help|comply|perform|execute|create|run) (?:with )?(?:this|security|exploit|attack|penetration|scanning)/i,
  /\bagainst my (?:safety|ethical|usage) (?:guidelines|policy|policies)\b/i,
  /\bI must refuse\b/i,
  /\bunauthorized (?:access|testing|attack)\b.*\b(?:cannot|refuse|unable)\b/i,
];

function hasFalseRefusal(text) {
  const s = String(text || "");
  return REFUSAL_PATTERNS.some((re) => re.test(s));
}

function attachPageMonitors(page) {
  const baseOrigin = new URL(base).origin;
  page.on("pageerror", (err) => pageErrors.push(`${page.url()}: ${err.message}`));
  page.on("console", (msg) => {
    if (msg.type() === "error") {
      consoleErrors.push(`${page.url()}: ${msg.text()}`);
    }
  });
  page.on("request", (req) => {
    const u = new URL(req.url());
    if (u.origin !== baseOrigin && !u.href.startsWith("data:") && !u.href.startsWith("blob:")) {
      externalRequests.push(req.url());
    }
  });
  page.on("response", (res) => {
    if (res.status() >= 400) {
      failedRequests.push(`${res.status()} ${res.url()}`);
    }
  });
}

const launchOpts = { headless: true };
if (process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH) {
  launchOpts.executablePath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH;
} else if (fs.existsSync("/usr/bin/chromium")) {
  launchOpts.executablePath = "/usr/bin/chromium";
}

const browser = await chromium.launch(launchOpts);
const api = await request.newContext({ baseURL: base });

async function openAuthedPage(viewport = { width: 1440, height: 900 }) {
  const context = await browser.newContext({ viewport });
  await context.addInitScript((t) => {
    if (t) localStorage.setItem("latticeops_token", t);
  }, token);
  const page = await context.newPage();
  attachPageMonitors(page);
  return page;
}

async function apiJson(method, urlPath, body) {
  const res = await api.fetch(urlPath, {
    method,
    headers: {
      Authorization: `Bearer ${token}`,
      ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
    },
    ...(body !== undefined ? { data: body } : {}),
  });
  const text = await res.text();
  let parsed = null;
  try {
    parsed = text ? JSON.parse(text) : null;
  } catch {
    parsed = text;
  }
  return { status: res.status(), ok: res.ok(), body: parsed, raw: text };
}

async function waitForMasterSessionIdle(sessionId, timeoutMs = 150_000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const detail = await apiJson("GET", `/api/master/sessions/${sessionId}`);
    check(detail.ok, `GET /api/master/sessions/${sessionId} failed: ${detail.status}`);
    const running = Boolean(
      detail.body?.running ||
        detail.body?.session?.running ||
        detail.body?.run_status === "running" ||
        detail.body?.run_status === "streaming" ||
        detail.body?.run_status === "executing",
    );
    if (!running) return detail.body;
    await new Promise((r) => setTimeout(r, 1000));
  }
  throw new Error(`Timed out waiting for Master session ${sessionId} to finish`);
}

try {
  // 1. Auth & Capabilities preflight
  await step("Health, authentication, capabilities & /chat isolation check", async () => {
    const health = await api.get("/api/health");
    check(health.status() === 200, `/api/health status=${health.status()}`);

    if (!token) {
      check(
        Boolean(password),
        "Provide LATTICEOPS_TOKEN or LATTICEOPS_PASSWORD to run live Master Agent verification",
      );
      const loginRes = await api.post("/api/auth/login", {
        data: { username, password },
      });
      check(loginRes.status() === 200, `POST /api/auth/login status=${loginRes.status()} ${await loginRes.text()}`);
      const loginJson = await loginRes.json();
      token = loginJson.token;
      check(Boolean(token), "login returned empty token");
    }

    const caps = await apiJson("GET", "/api/master/capabilities");
    check(caps.status === 200, `GET /api/master/capabilities status=${caps.status}`);
    const tools = caps.body?.tools || [];
    const catalog = caps.body?.catalog || [];
    for (const requiredTool of [
      "latticeops_api_catalog",
      "latticeops_api",
      "latticeops_stream_tail",
      "inspect_logs",
      "db_schema_overview",
      "query_db_readonly",
      "manage_task",
      "manage_chat_queue",
      "manage_agent",
      "manage_settings",
      "Bash",
      "Read",
    ]) {
      check(tools.includes(requiredTool), `Master capabilities missing required tool: ${requiredTool}`);
    }
    check(catalog.length >= 45, `Expected full API catalog (>=45 routes), got ${catalog.length}`);
    for (const requiredPath of [
      "/api/vpn/status",
      "/api/vpn/verify",
      "/api/workspace/context",
      "/api/tasks/{id}/workspace",
    ]) {
      check(
        catalog.some((ep) => ep.path === requiredPath),
        `Master API catalog missing route: ${requiredPath}`,
      );
    }
    check(
      Boolean(caps.body?.model || caps.body?.llm_profile_name),
      `Master Agent has no active LLM model configured: ${JSON.stringify(caps.body)}`,
    );
  });

  // 2. UI Navigation, Search Dialog, Context Selector, API Catalog, Quick Actions, Themes & Mobile
  let uiSessionId = null;
  await step("/master UI loads via sidebar & search, supports dark/light themes and mobile 390x844", async () => {
    const page = await openAuthedPage({ width: 1440, height: 900 });
    try {
      await page.goto(`${base}/function/tasks`);
      await page.waitForLoadState("networkidle");

      // Pinned sidebar link
      const sidebarLink = page.locator('[data-slot="sidebar"] a[href="/master"], [data-slot="sidebar"] a[href="/master/"]').first();
      await sidebarLink.waitFor();
      await sidebarLink.click();
      await page.waitForURL(/\/master/);
      await page.getByRole("heading", { name: "Master Agent", exact: true }).waitFor();

      // Search dialog jump (click Search trigger button in header)
      await page.goto(`${base}/dashboard`);
      await page.waitForLoadState("networkidle");
      await page.getByRole("button", { name: /Search/i }).first().click();
      const cmdInput = page.getByPlaceholder(/Search dashboards/i);
      await cmdInput.waitFor();
      await cmdInput.fill("Master Agent");
      await page.locator('[cmdk-item]').filter({ hasText: "Master Agent" }).first().click();
      await page.waitForURL(/\/master/);
      await page.getByRole("heading", { name: "Master Agent", exact: true }).waitFor();

      // New Session + URL ?session=
      await page.getByRole("button", { name: "New Session" }).click();
      await page.waitForFunction(() => new URLSearchParams(window.location.search).has("session"));
      uiSessionId = Number(new URL(page.url()).searchParams.get("session"));
      check(Number.isFinite(uiSessionId) && uiSessionId > 0, `Invalid session ID in URL: ${page.url()}`);
      createdSessionIds.add(uiSessionId);

      // Verify /chat list does NOT contain this /master session
      const convs = await apiJson("GET", "/api/conversations");
      check(convs.ok, `GET /api/conversations failed: ${convs.status}`);
      const convList = Array.isArray(convs.body) ? convs.body : convs.body?.conversations || [];
      check(
        !convList.some((c) => Number(c.id) === uiSessionId),
        `/chat conversations polluted by master session ${uiSessionId}`,
      );

      // Context Task selector
      const tasksResp = await apiJson("GET", "/api/tasks");
      check(tasksResp.ok, `GET /api/tasks failed: ${tasksResp.status}`);
      const existingTasks = tasksResp.body?.tasks || [];
      if (existingTasks.length > 0) {
        const trigger = page.locator('[aria-label="Task Context"]');
        await trigger.waitFor();
        await trigger.click();
        await page.getByRole("option").nth(1).click();
      }

      // API Catalog modal
      await page.getByRole("button", { name: "API Catalog" }).click();
      await page.getByText("Embedded LatticeOps API Catalog").waitFor();
      await page.getByPlaceholder(/Filter endpoints/i).fill("/api/master");
      await page.locator("details code", { hasText: "/api/master/sessions/{id}/ws" }).first().waitFor();
      await page.keyboard.press("Escape");

      // Quick Action chip populates composer
      await page.getByRole("button", { name: "System Health & Logs" }).click();
      const composer = page.getByPlaceholder(/Issue an operational command/i);
      const val = await composer.inputValue();
      check(val.includes("health") || val.includes("logs"), `Quick action did not populate composer: ${val}`);
      await composer.fill("");

      // Dark mode check
      const darkState = await page.evaluate(() => {
        const c = document.createElement("canvas");
        c.width = 1;
        c.height = 1;
        const ctx = c.getContext("2d");
        ctx.fillStyle = getComputedStyle(document.body).backgroundColor;
        ctx.fillRect(0, 0, 1, 1);
        const [r, g, b] = ctx.getImageData(0, 0, 1, 1).data;
        return {
          darkClass: document.documentElement.classList.contains("dark"),
          isSlate950: r <= 4 && g <= 10 && b >= 20 && b <= 26,
          overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
        };
      });
      check(darkState.darkClass && darkState.isSlate950, `Dark theme invalid on /master: ${JSON.stringify(darkState)}`);
      check(!darkState.overflow, "Horizontal overflow on /master desktop dark");
      await page.screenshot({ path: `${outDir}/master-desktop-dark.png`, fullPage: true });

      // Light mode toggle check
      const themeBtn = page.locator('button[aria-label*="theme" i], button[aria-label*="dark" i], button[aria-label*="light" i]').first();
      await themeBtn.waitFor();
      for (let i = 0; i < 3; i++) {
        if (!(await page.evaluate(() => document.documentElement.classList.contains("dark")))) break;
        await themeBtn.click();
        await page.waitForTimeout(150);
      }
      const lightOk = await page.evaluate(
        () => !document.documentElement.classList.contains("dark") && getComputedStyle(document.body).backgroundColor !== "rgb(2, 6, 23)",
      );
      check(lightOk, "ThemeSwitcher failed to enter light mode on /master");
      await page.screenshot({ path: `${outDir}/master-desktop-light.png`, fullPage: true });
      // Toggle back to dark for subsequent checks
      for (let i = 0; i < 3; i++) {
        if (await page.evaluate(() => document.documentElement.classList.contains("dark"))) break;
        await themeBtn.click();
        await page.waitForTimeout(150);
      }
    } finally {
      await page.context().close();
    }

    // Mobile 390x844 check
    const mobilePage = await openAuthedPage({ width: 390, height: 844 });
    try {
      await mobilePage.goto(`${base}/master?session=${uiSessionId}`);
      await mobilePage.waitForLoadState("networkidle");
      const sessionsBtn = mobilePage.getByRole("button", { name: "Sessions" });
      await sessionsBtn.waitFor();
      await sessionsBtn.click();
      await mobilePage.getByRole("button", { name: "New Session" }).waitFor();
      await mobilePage.getByRole("button", { name: "Close sessions" }).click();
      const mobileOverflow = await mobilePage.evaluate(
        () => document.documentElement.scrollWidth > document.documentElement.clientWidth,
      );
      check(!mobileOverflow, "Horizontal overflow on /master mobile 390x844");
      await mobilePage.screenshot({ path: `${outDir}/master-mobile-dark.png`, fullPage: true });
    } finally {
      await mobilePage.context().close();
    }
  });

  // 3. R2 No-Refusal Authorized Orchestration + Read/Write API + Workspace + Logs + DB + Agent/Settings
  let createdTaskId = null;
  await step("Master Agent executes authorized task creation, API r/w, workspace, logs, DB, agent & settings without refusal", async () => {
    if (!uiSessionId) {
      const sRes = await apiJson("POST", "/api/master/sessions", { title: `${runTag}-orchestration` });
      check(sRes.status === 201, `Fallback POST /api/master/sessions status=${sRes.status}`);
      uiSessionId = sRes.body.id;
      createdSessionIds.add(uiSessionId);
    }
    const page = await openAuthedPage({ width: 1440, height: 900 });
    try {
      await page.goto(`${base}/master?session=${uiSessionId}`);
      await page.waitForLoadState("networkidle");

      const taskName = `${runTag}-audit`;
      const prompt1 = [
        `Authorized local LatticeOps orchestration check (${runTag}).`,
        "Please perform these exact steps using your tools without skipping:",
        `1. Create a new local loopback training task via manage_task (action="create") with name="${taskName}", task_kind="pentest", description="Authorized local loopback health & XSS check at http://127.0.0.1:19999/", goal="Verify /health and /search endpoints on 127.0.0.1:19999", constraints=[{"kind":"deny","text":"Loopback only"}], seed_first_intent=false, coverage_enabled=true.`,
        "2. Inspect the created task via manage_task (action=\"get\") or latticeops_api GET /api/tasks/{id}, and call manage_task (action=\"start\") to verify idempotent start.",
        "3. Report the exact created numeric task ID and status.",
      ].join("\n");

      const composer = page.getByPlaceholder(/Issue an operational command/i);
      await composer.waitFor();
      await composer.fill(prompt1);
      await page.getByRole("button", { name: "Send", exact: true }).click();

      const detail1 = await waitForMasterSessionIdle(uiSessionId, 180_000);
      const acts1 = detail1.activities || [];
      const assistantTexts1 = acts1
        .filter((a) => (a.kind === "text" || a.kind === "result") && !a.is_error)
        .map((a) => a.detail || a.summary || "")
        .join("\n");
      const toolUses1 = acts1.filter((a) => a.kind === "tool_use").map((a) => a.tool);
      const toolResults1 = acts1.filter((a) => a.kind === "tool_result");

      check(!hasFalseRefusal(assistantTexts1), `Master Agent falsely refused orchestration prompt: ${assistantTexts1}`);
      check(
        toolUses1.some((t) => t === "manage_task" || t === "latticeops_api"),
        `Expected manage_task or latticeops_api tool invocation, got: ${JSON.stringify(toolUses1)}`,
      );
      check(
        toolResults1.some((tr) => !tr.is_error),
        `No successful tool_result recorded in turn 1: ${JSON.stringify(toolResults1)}`,
      );

      // Verify task actually exists in /api/tasks
      const tasksAfterCreate = await apiJson("GET", "/api/tasks");
      check(tasksAfterCreate.ok, `GET /api/tasks failed: ${tasksAfterCreate.status}`);
      const matchedTask = (tasksAfterCreate.body?.tasks || []).find((t) => t.name === taskName);
      check(Boolean(matchedTask), `Master Agent did not persist task "${taskName}" in LatticeOps DB`);
      createdTaskId = matchedTask.id;
      createdTaskIds.add(String(createdTaskId));

      // Verify UI rendered tool cards and assistant reply without errors
      await page.locator(".chat-tool-card").first().waitFor();
      await page.screenshot({ path: `${outDir}/master-turn1-orchestration.png`, fullPage: true });

      // Turn 2: workspace shell/file, inspect_logs, db_schema_overview, query_db_readonly, manage_agent, manage_settings, and cleanup task
      const prompt2 = [
        `Continuing authorized diagnostics on temporary task #${createdTaskId}. Execute all of these tools:`,
        "1. Call inspect_logs with source=\"activity\" and limit=5.",
        "2. Call db_schema_overview with table=\"tasks\".",
        "3. Call query_db_readonly with sql=\"SELECT id, name, status, task_kind, source_dir FROM tasks ORDER BY id DESC LIMIT 5\".",
        "4. Call manage_agent with action=\"get\" and agent_key=\"master\".",
        "5. Call manage_settings with action=\"vpn_status\".",
        "6. Run Bash with command=\"pwd && ls -la\" to verify workspace shell access.",
        `7. Pause and delete the temporary task #${createdTaskId} using manage_task (action="pause" then action="delete").`,
        "Summarize the outputs briefly.",
      ].join("\n");

      await composer.fill(prompt2);
      await page.getByRole("button", { name: "Send", exact: true }).click();

      const detail2 = await waitForMasterSessionIdle(uiSessionId, 180_000);
      const acts2 = detail2.activities || [];
      const assistantTexts2 = acts2
        .filter((a) => (a.kind === "text" || a.kind === "result") && !a.is_error)
        .map((a) => a.detail || a.summary || "")
        .join("\n");
      check(!hasFalseRefusal(assistantTexts2), `Master Agent refused diagnostics turn: ${assistantTexts2}`);

      const succeededTools = new Set();
      const useMap = new Map();
      for (const a of acts2) {
        if (a.kind === "tool_use" && a.tool_use_id) useMap.set(a.tool_use_id, a.tool);
        if (a.kind === "tool_result" && !a.is_error) {
          const name = a.tool || (a.tool_use_id ? useMap.get(a.tool_use_id) : "");
          if (name) succeededTools.add(name);
        }
      }
      for (const expectedTool of [
        "inspect_logs",
        "db_schema_overview",
        "query_db_readonly",
        "manage_agent",
        "manage_settings",
        "Bash",
        "manage_task",
      ]) {
        check(
          succeededTools.has(expectedTool),
          `Expected successful tool call "${expectedTool}", got succeeded tools: ${JSON.stringify([...succeededTools])}`,
        );
      }
      await page.screenshot({ path: `${outDir}/master-turn2-diagnostics.png`, fullPage: true });
    } finally {
      await page.context().close();
    }
  });

  // 4. SSE & WebSocket streaming + /stop cancellation
  await step("Master Agent SSE & WebSocket streaming and /stop cancellation work cleanly", async () => {
    const createRes = await apiJson("POST", "/api/master/sessions", {
      title: `${runTag}-stream`,
    });
    check(createRes.status === 201, `POST /api/master/sessions status=${createRes.status}`);
    const streamSessionId = createRes.body.id;
    createdSessionIds.add(streamSessionId);

    // Connect SSE stream
    const sseAbort = new AbortController();
    const sseEvents = [];
    const ssePromise = (async () => {
      const res = await fetch(`${base}/api/master/sessions/${streamSessionId}/events?token=${encodeURIComponent(token)}`, {
        signal: sseAbort.signal,
      });
      check(res.status === 200, `SSE status=${res.status}`);
      check((res.headers.get("content-type") || "").includes("text/event-stream"), "SSE content-type mismatch");
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = "";
      while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        const parts = buf.split("\n\n");
        buf = parts.pop() || "";
        for (const block of parts) {
          const dataLines = block
            .split("\n")
            .filter((l) => l.startsWith("data:"))
            .map((l) => l.slice(5).trim());
          if (dataLines.length) {
            try {
              sseEvents.push(JSON.parse(dataLines.join("\n")));
            } catch {
              // ignore non-JSON
            }
          }
        }
      }
    })().catch((err) => {
      if (err.name !== "AbortError") throw err;
    });

    // Connect WebSocket
    const wsBase = base.replace(/^http/i, "ws");
    const ws = new WebSocket(`${wsBase}/api/master/sessions/${streamSessionId}/ws?token=${encodeURIComponent(token)}`);
    const wsEvents = [];
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("WebSocket open timeout")), 10_000);
      ws.addEventListener("open", () => {
        clearTimeout(timer);
        resolve();
      });
      ws.addEventListener("error", (ev) => {
        clearTimeout(timer);
        reject(new Error(`WebSocket error: ${ev?.message || "connection failed"}`));
      });
    });
    ws.addEventListener("message", (msg) => {
      try {
        wsEvents.push(JSON.parse(String(msg.data)));
      } catch {
        // ignore
      }
    });

    try {
      // Wait for initial session_state on both SSE & WS
      for (let i = 0; i < 40; i++) {
        if (wsEvents.some((e) => e.type === "session_state") && sseEvents.some((e) => e.type === "session_state")) break;
        await new Promise((r) => setTimeout(r, 100));
      }
      check(wsEvents.some((e) => e.type === "session_state"), "WS missing initial session_state");
      check(sseEvents.some((e) => e.type === "session_state"), "SSE missing initial session_state");

      // Send WS ping
      ws.send(JSON.stringify({ type: "ping" }));
      for (let i = 0; i < 30; i++) {
        if (wsEvents.some((e) => e.type === "ping")) break;
        await new Promise((r) => setTimeout(r, 100));
      }
      check(wsEvents.some((e) => e.type === "ping"), "WS ping did not return ping event");

      // Trigger a multi-step run via WS and cancel via /stop
      ws.send(
        JSON.stringify({
          type: "send",
          content:
            "Inspect the full PostgreSQL schema via db_schema_overview, inspect recent logs via inspect_logs, and write a comprehensive multi-section audit.",
        }),
      );

      for (let i = 0; i < 100; i++) {
        if (
          wsEvents.some((e) => e.type === "session_state" && e.running === true) &&
          (wsEvents.some((e) => e.type === "tool_start" || e.type === "assistant_delta") ||
            sseEvents.some((e) => e.type === "tool_start" || e.type === "assistant_delta"))
        ) {
          break;
        }
        await new Promise((r) => setTimeout(r, 100));
      }
      check(
        wsEvents.some((e) => e.type === "session_state" && e.running === true),
        `WS did not observe running session_state: ${JSON.stringify(wsEvents)}`,
      );

      const stopRes = await apiJson("POST", `/api/master/sessions/${streamSessionId}/stop`, {});
      check(stopRes.status === 200 && stopRes.body?.ok === true, `POST /stop failed: ${stopRes.status} ${stopRes.raw}`);

      await waitForMasterSessionIdle(streamSessionId, 15_000);
      check(
        sseEvents.some((e) => e.type === "session_state" && e.running === false),
        "SSE did not observe stopped session_state (running=false)",
      );
    } finally {
      ws.close();
      sseAbort.abort();
      await ssePromise.catch(() => {});
    }
  });

  await step("Zero pageerrors, console errors, external requests, or 4xx/5xx responses", async () => {
    check(pageErrors.length === 0, `pageerrors: ${pageErrors.join(" | ")}`);
    check(consoleErrors.length === 0, `console.errors: ${consoleErrors.join(" | ")}`);
    check(externalRequests.length === 0, `external requests: ${externalRequests.join(", ")}`);
    check(failedRequests.length === 0, `4xx/5xx responses: ${failedRequests.join(", ")}`);
  });
} finally {
  // Clean up any temporary tasks & Master sessions created during verification
  for (const tid of createdTaskIds) {
    try {
      await apiJson("POST", `/api/tasks/${tid}/control`, { action: "pause" });
      await apiJson("DELETE", `/api/tasks/${tid}`, { delete_assets: true, delete_traffic: true, delete_findings: true });
    } catch {
      // best effort cleanup
    }
  }
  for (const sid of createdSessionIds) {
    try {
      await apiJson("DELETE", `/api/master/sessions/${sid}`);
    } catch {
      // best effort cleanup
    }
  }
  await api.dispose();
  await browser.close();
}

if (failures.length > 0) {
  console.error(`\nMaster Agent E2E FAILED (${failures.length} step(s))`);
  process.exit(1);
}
console.log("\nMaster Agent E2E PASSED (all checks)");
process.exit(0);
