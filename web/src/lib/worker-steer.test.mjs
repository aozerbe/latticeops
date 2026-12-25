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

test("mock worker steer supports live running workers, idempotent retries, and rejects invalid states", async () => {
  const intents = await mockHandle("GET", "/exploration/intents");
  const worker = intents.find((intent) => !intent.inherited);
  assert.ok(worker, "non-inherited worker fixture exists");
  const original = { ...worker };

  try {
    Object.assign(worker, original, { state: "running", inherited: false });
    const reqId = `steer-test-${Date.now()}`;
    const res1 = await mockHandle(
      "POST",
      `/tasks/test/intents/${worker.id}/steer`,
      JSON.stringify({ message: "focus on /admin", request_id: reqId }),
    );
    assert.equal(res1.accepted, true);
    assert.equal(res1.mode, "steer");
    assert.equal(res1.state, "running");
    assert.equal(res1.request_id, reqId);

    const activitiesBefore = await mockHandle("GET", "/exploration/activity");
    const steerCountBefore = activitiesBefore.items.filter(
      (a) => a.intent_id === worker.id && a.kind === "steer" && a.summary === "focus on /admin",
    ).length;
    assert.equal(steerCountBefore, 1);

    // Idempotent retry must not append a duplicate steer activity.
    const res2 = await mockHandle(
      "POST",
      `/tasks/test/intents/${worker.id}/steer`,
      JSON.stringify({ message: "focus on /admin", request_id: reqId }),
    );
    assert.equal(res2.accepted, true);
    assert.equal(res2.request_id, reqId);

    const activitiesAfter = await mockHandle("GET", "/exploration/activity");
    const steerCountAfter = activitiesAfter.items.filter(
      (a) => a.intent_id === worker.id && a.kind === "steer" && a.summary === "focus on /admin",
    ).length;
    assert.equal(steerCountAfter, 1);

    // Reusing request_id with a different message must fail.
    await assert.rejects(
      mockHandle(
        "POST",
        `/tasks/test/intents/${worker.id}/steer`,
        JSON.stringify({ message: "other message", request_id: reqId }),
      ),
    );

    // Paused, finished, and inherited workers must be rejected.
    for (const [state, inherited] of [
      ["paused", false],
      ["done", false],
      ["blocked", false],
      ["running", true],
    ]) {
      Object.assign(worker, original, { state, inherited });
      await assert.rejects(
        mockHandle(
          "POST",
          `/tasks/test/intents/${worker.id}/steer`,
          JSON.stringify({ message: "blocked steer", request_id: `${reqId}-${state}-${inherited}` }),
        ),
      );
    }
  } finally {
    Object.assign(worker, original);
    if (original.inherited === undefined) delete worker.inherited;
  }
});

test("transcript renders kind='steer' as a user-bubble variant with Steer badge", () => {
  const transcriptSource = fs.readFileSync(new URL("../components/transcript.tsx", import.meta.url), "utf8");
  assert.match(transcriptSource, /s\.kind === "user" \|\| s\.kind === "intent" \|\| s\.kind === "steer"/);
  assert.match(transcriptSource, /steer: s\.kind === "steer"/);
  assert.match(transcriptSource, /Steer/);
});
