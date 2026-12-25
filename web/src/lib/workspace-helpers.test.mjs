import {
  buildChatDeepLink,
  buildMasterDeepLink,
  buildTaskDetailWorkspaceLink,
  buildWorkspaceHubLink,
  defaultWorkspaceDirForName,
  formatWorkspaceBytes,
  inferTaskKindFromEntries,
  normalizeTaskKind,
  resolveTaskWorkspaceRoot,
  slugifyWorkspaceName,
  TASK_KIND_META,
} from "./workspace-helpers.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("task kind metadata and normalization provide safe defaults", () => {
  assert.equal(normalizeTaskKind(undefined), "pentest");
  assert.equal(normalizeTaskKind("unknown"), "pentest");
  assert.equal(normalizeTaskKind("reverse_engineering"), "reverse_engineering");
  assert.equal(normalizeTaskKind("source_audit"), "source_audit");
  assert.equal(TASK_KIND_META.reverse_engineering.defaultCoverageEnabled, false);
  assert.equal(TASK_KIND_META.pentest.defaultCoverageEnabled, true);
});

test("workspace folder slugification and root resolution behave cleanly", () => {
  assert.equal(slugifyWorkspaceName("CrackMe 01 / ELF!"), "crackme-01-elf");
  assert.equal(slugifyWorkspaceName("   ", "fallback"), "fallback");
  assert.equal(defaultWorkspaceDirForName("Firmware Image"), "workspaces/firmware-image");
  assert.equal(resolveTaskWorkspaceRoot({ id: "42", source_dir: "workspaces/bin-01/" }), "workspaces/bin-01");
  assert.equal(resolveTaskWorkspaceRoot({ id: "42", source_dir: "" }), "tasks/42");
});

test("deep links encode workspace and context_task_id cleanly", () => {
  assert.equal(
    buildMasterDeepLink({ contextTaskId: 15, workspace: "workspaces/crackme 01" }),
    "/master?context_task_id=15&workspace=workspaces%2Fcrackme+01",
  );
  assert.equal(
    buildChatDeepLink({ contextTaskId: "15", workspace: "tasks/15", conversationId: 9 }),
    "/chat?c=9&context_task_id=15&workspace=tasks%2F15",
  );
  assert.equal(buildTaskDetailWorkspaceLink("15"), "/function/tasks/detail?id=15&tab=workspace");
  assert.equal(buildWorkspaceHubLink("/workspaces/bin/"), "/function/workspace?path=workspaces%2Fbin");
  assert.equal(buildWorkspaceHubLink(""), "/function/workspace");
});

test("formatWorkspaceBytes and inferTaskKindFromEntries handle edge cases", () => {
  assert.equal(formatWorkspaceBytes(0), "0 B");
  assert.equal(formatWorkspaceBytes(1536), "1.5 KB");
  assert.equal(formatWorkspaceBytes(2 * 1024 * 1024), "2.0 MB");
  assert.equal(
    inferTaskKindFromEntries([
      { name: "README.md", dir: false },
      { name: "target.elf", dir: false },
    ]),
    "reverse_engineering",
  );
  assert.equal(
    inferTaskKindFromEntries([
      { name: "src", dir: true },
      { name: "main.go", dir: false },
    ]),
    "source_audit",
  );
  assert.equal(inferTaskKindFromEntries([{ name: "notes.txt", dir: false }]), "pentest");
});
