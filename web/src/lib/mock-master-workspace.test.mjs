import assert from "node:assert/strict";
import fs from "node:fs";
import { registerHooks } from "node:module";
import test from "node:test";

const hooks = registerHooks({
  resolve(specifier, context, nextResolve) {
    const url = specifier.startsWith("@/")
      ? new URL(`../${specifier.slice(2)}`, import.meta.url)
      : specifier.startsWith(".")
        ? new URL(specifier, context.parentURL)
        : null;
    if (url && !/\.[a-z]+$/i.test(url.pathname)) {
      for (const suffix of [".ts", "/index.ts"]) {
        const candidate = new URL(url.href + suffix);
        if (fs.existsSync(candidate)) return nextResolve(candidate.href, context);
      }
    }
    return nextResolve(specifier, context);
  },
});
const { mockHandle } = await import("./mock/handler.ts");
hooks.deregister();

test("mock handler supports master capabilities and sessions with workspace_path", async () => {
  const caps = await mockHandle("GET", "/master/capabilities");
  assert.equal(caps.agent.key, "master");
  assert.ok(Array.isArray(caps.tools) && caps.tools.includes("manage_task"));
  assert.ok(Array.isArray(caps.catalog) && caps.catalog.length > 0);

  const created = await mockHandle(
    "POST",
    "/master/sessions",
    JSON.stringify({ title: "Audit bin", context_task_id: 2, workspace_path: "workspaces/bin-01" }),
  );
  assert.ok(created.session.id > 0);
  assert.equal(created.session.workspace_path, "workspaces/bin-01");
  assert.equal(created.session.context_task_id, 2);

  const list = await mockHandle("GET", "/master/sessions");
  assert.ok(list.sessions.some((s) => s.id === created.session.id));

  const msgResp = await mockHandle(
    "POST",
    `/master/sessions/${created.session.id}/messages`,
    JSON.stringify({ content: "Inspect ELF headers", workspace_path: "workspaces/bin-02", context_task_id: 3 }),
  );
  assert.equal(msgResp.status, "done");

  const detail = await mockHandle("GET", `/master/sessions/${created.session.id}`);
  assert.equal(detail.session.workspace_path, "workspaces/bin-02");
  assert.equal(detail.session.context_task_id, 3);
  assert.equal(detail.activities.length, 2);

  const stopped = await mockHandle("POST", `/master/sessions/${created.session.id}/stop`, "{}");
  assert.equal(stopped.ok, true);

  const deleted = await mockHandle("DELETE", `/master/sessions/${created.session.id}`);
  assert.equal(deleted.deleted, true);
});

test("mock handler supports task constraints, scope, conversation workspace_path, and workspace context", async () => {
  const task = await mockHandle(
    "POST",
    "/tasks",
    JSON.stringify({
      name: "RE Lab",
      description: "Analyze sample",
      goal: "Find flag",
      task_kind: "reverse_engineering",
      source_dir: "workspaces/re-lab",
      constraints: [{ kind: "deny", text: "Do not execute untrusted binary" }],
      scope: ["127.0.0.1"],
      destructive_allowed: false,
      scanners_allowed: false,
      review_policy: "ask before patching",
    }),
  );

  const constraints = await mockHandle("GET", `/tasks/${task.id}/constraints`);
  assert.ok(constraints.constraints.some((c) => c.text === "Do not execute untrusted binary"));
  assert.ok(constraints.constraints.some((c) => c.text.includes("Active network scanners prohibited")));
  assert.ok(constraints.constraints.some((c) => c.text.includes("ask before patching")));

  const scope = await mockHandle("GET", `/tasks/${task.id}/scope`);
  assert.equal(scope.scope.length, 1);

  const conv = await mockHandle(
    "POST",
    "/conversations",
    JSON.stringify({ agent_key: "auto", title: "RE Helper", workspace_path: "workspaces/re-lab", context_task_id: 99 }),
  );
  assert.equal(conv.workspace_path, "workspaces/re-lab");
  assert.equal(conv.context_task_id, 99);

  const ctx = await mockHandle("GET", "/workspace/context?path=workspaces/re-lab");
  assert.ok(ctx.tasks.some((t) => t.id === task.id));
  assert.ok(ctx.conversations.some((c) => c.id === conv.id));
  assert.equal(typeof ctx.stats.binary_count, "number");

  const tw = await mockHandle("GET", `/tasks/${task.id}/workspace`);
  assert.equal(tw.workspace_root, "workspaces/re-lab");
  assert.ok(tw.conversations.some((c) => c.id === conv.id));
  assert.equal(typeof tw.stats.binary_count, "number");
});

test("mock handler persists vpn_only_mode across /settings and /vpn/status", async () => {
  const initial = await mockHandle("GET", "/vpn/status");
  assert.equal(initial.enabled, false);

  await mockHandle("PUT", "/settings", JSON.stringify({ vpn_only_mode: true }));
  const enabledStatus = await mockHandle("GET", "/vpn/status");
  assert.equal(enabledStatus.enabled, true);

  await mockHandle("PUT", "/settings", JSON.stringify({ vpn_only_mode: false }));
  const disabledStatus = await mockHandle("GET", "/vpn/status");
  assert.equal(disabledStatus.enabled, false);
});
