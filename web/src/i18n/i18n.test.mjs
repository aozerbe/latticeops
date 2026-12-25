import { mentionKinds, mentionSearch, mentionToken, selectedMentions } from "../lib/chat-mentions.ts";
import { calendarLocale, DATE_FNS_LOCALES, formatRangeDate } from "./calendar.ts";
import { catalogLocales, catalogs, namespaceNames } from "./catalog.ts";
import {
  DEFAULT_LOCALE,
  intlLocale,
  isLocale,
  LOCALE_NATIVE_NAMES,
  LOCALES,
  normalizeLocale,
  readCookieLocale,
  SUPPORTED_LOCALES,
  withLocaleHeaders,
  withLocaleQuery,
} from "./config.ts";
import { cloneDemoFixture } from "./demo-fixture.ts";
import { createFormatters, interpolate, placeholders, tags } from "./format.ts";
import { localizedFetch } from "./request.ts";
import {
  __resetLocaleForTests,
  getIntlLocale,
  getLocale,
  hasMessage,
  initializeLocale,
  localeHeaders,
  localizedUrl,
  setLocale,
  translate,
  translateIn,
} from "./runtime.ts";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";

const SRC_ROOT = path.resolve(new URL("..", import.meta.url).pathname);
function codePointRange(start, end) {
  return `${String.fromCodePoint(start)}-${String.fromCodePoint(end)}`;
}
const NON_ENGLISH_CHAR_RE = new RegExp(
  `[${codePointRange(0x3000, 0x303f)}${codePointRange(0x3040, 0x30ff)}${codePointRange(0x4e00, 0x9fff)}${codePointRange(0xac00, 0xd7af)}${codePointRange(0xff00, 0xffef)}]`,
  "u",
);
const NON_ENGLISH_ESCAPE_RE =
  /\\u(?:30[0-9a-fA-F]{2}|4[eE][0-9a-fA-F]{2}|[5-9][0-9a-fA-F]{3}|[aA][c-fC-F][0-9a-fA-F]{2}|[b-cB-C][0-9a-fA-F]{3}|[dD][0-7][0-9a-fA-F]{2}|[fF][fF][0-9a-fA-F]{2})/;
const TEXT_EXTENSIONS = new Set([".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".css", ".md", ".json"]);

function walkSourceFiles(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      walkSourceFiles(full, out);
    } else if (entry.isFile() && TEXT_EXTENSIONS.has(path.extname(entry.name))) {
      out.push(full);
    }
  }
  return out;
}

function browser(stored = null, cookie = "") {
  const values = new Map(stored ? [["latticeops.locale", stored]] : []);
  globalThis.window = {
    localStorage: {
      getItem: (key) => values.get(key) ?? null,
      setItem: (key, value) => values.set(key, value),
      removeItem: (key) => values.delete(key),
    },
  };
  globalThis.document = { cookie, documentElement: { lang: "en" } };
  return values;
}

function reset() {
  delete globalThis.window;
  delete globalThis.document;
  __resetLocaleForTests();
}

test("English-only locale configuration locks SUPPORTED_LOCALES to en", () => {
  reset();
  assert.deepEqual(SUPPORTED_LOCALES, ["en"]);
  assert.deepEqual(LOCALES, ["en"]);
  assert.equal(DEFAULT_LOCALE, "en");
  assert.deepEqual(LOCALE_NATIVE_NAMES, { en: "English" });
  assert.equal(isLocale("en"), true);
  assert.equal(isLocale("ko"), false);
  assert.equal(intlLocale("en"), "en-US");
  assert.equal(getLocale(), "en");
  assert.equal(getIntlLocale(), "en-US");

  assert.equal(normalizeLocale("en"), "en");
  assert.equal(normalizeLocale("en-US"), "en");
  assert.equal(normalizeLocale("en_GB"), "en");
  for (const rejected of ["ko", "ko-KR", "zh-CN", "zh-Hans", "zh-Hant", "ja", "es", "fr", "", "en;x"]) {
    assert.equal(normalizeLocale(rejected), null, rejected);
  }
  assert.equal(readCookieLocale("latticeops_locale=%E0%A4%A"), null);
  assert.equal(readCookieLocale("latticeops_locale=ko"), null);
  assert.equal(readCookieLocale("latticeops_locale=en-US"), "en");

  browser("ko", "latticeops_locale=zh-Hans");
  initializeLocale();
  assert.equal(getLocale(), "en");
  assert.equal(window.localStorage.getItem("latticeops.locale"), "en");
  assert.match(document.cookie, /latticeops_locale=en; Path=\//);
  assert.equal(document.documentElement.lang, "en");
  reset();
});

function checkCatalog(catalog) {
  assert.ok(Object.keys(catalog).length > 3000);
  for (const [key, value] of Object.entries(catalog)) {
    assert.equal(typeof value, "string", key);
    assert.ok(value.trim().length > 0, `${key}: empty`);
    assert.doesNotMatch(value, /\bUntranslated\b/u, key);
    assert.doesNotMatch(value, NON_ENGLISH_CHAR_RE, key);
    // Validate paired rich tags by checking that open and close tags balance.
    const rawTags = [...value.matchAll(/<(\/?)([A-Za-z][A-Za-z0-9]*)>/g)];
    const pairedNames = new Set(rawTags.filter((m) => m[1] === "/").map((m) => m[2]));
    const stack = [];
    for (const m of rawTags) {
      if (!pairedNames.has(m[2])) continue;
      if (!m[1]) stack.push(m[2]);
      else assert.equal(stack.pop(), m[2], `${key}: mismatched tag </${m[2]}>`);
    }
    assert.deepEqual(stack, [], `${key}: unclosed tags`);
  }
}

test("English catalog is complete across all namespaces and has valid placeholders and tags", () => {
  assert.deepEqual(catalogLocales, ["en"]);
  assert.deepEqual(Object.keys(catalogs), ["en"]);
  assert.deepEqual(namespaceNames.sort(), ["app", "common", "english", "interface", "providers", "settings"]);
  checkCatalog(catalogs.en);
  assert.equal(hasMessage("common.save"), true);
  assert.equal(translate("common.save"), "Save");
  assert.equal(translateIn("en", "app.metricValue", { label: "Critical", value: 2 }), "Critical 2");
  assert.equal(
    translateIn("en", "app.tokenSummary", { input: "2.7M", cache: "1.7M", output: "211.7k" }),
    "In 2.7M (including cache 1.7M) · Out 211.7k",
  );
  assert.equal(translateIn("en", "settings.pagination", { from: 1, to: 4, total: 4 }), "1–4 / 4 records");
  assert.equal(interpolate("Task {id}: {name}", { id: 7, name: "alpha" }), "Task 7: alpha");
  assert.equal(interpolate("{missing}", {}), "{missing}");
});

test("integrity helpers detect placeholder and tag mismatches", () => {
  const source = "<b>Task {id}</b>";
  assert.deepEqual(placeholders(source), ["id"]);
  assert.deepEqual(tags(source), ["/b", "b"]);
  assert.deepEqual(placeholders("<b>Task</b>"), []);
  assert.deepEqual(tags("<code>Task {id}</code>"), ["/code", "code"]);
});

test("English scope labels preserve the exact /24 CIDR boundary", () => {
  for (const key of ["interface.m0237", "interface.m2538"]) {
    assert.match(catalogs.en[key], /\/24\b/, `${key}: preserve the exact CIDR boundary`);
  }
});

test("SDK bridge guidance preserves runtime, credential and model boundaries", () => {
  for (const version of ["2.3.0", "1.19.4", "Windows"]) {
    assert.ok(catalogs.en["providers.sdkHelp"].includes(version), `runtime boundary ${version}`);
  }
  assert.ok(catalogs.en["providers.sdkTokenHelp"].includes("LATTICEOPS_OPENCODE_TOKEN"));
  assert.ok(catalogs.en["providers.sdkModelHelp"].includes("providerID/modelID"));
});

test("output-limit help states what 0 actually sends on each call path", () => {
  const text = catalogs.en["interface.m1411"];
  assert.match(text, /32,?768/);
  assert.match(text, /agent/i);
  assert.match(text, /Anthropic/);
  assert.match(text, /Ollama/);
  assert.match(text, /8,?192/);
  assert.doesNotMatch(text, /server default|provider default/i);

  const glm = catalogs.en["providers.modelHelp"];
  assert.match(glm, /16,?384/);
  assert.match(glm, /\blow\b/);
  assert.doesNotMatch(glm, /server default|provider default/i);
});

test("locale transport preserves caller headers, queries, and fragments", async () => {
  assert.equal(withLocaleQuery("/api/report?task=3#section", "en"), "/api/report?task=3&lang=en#section");
  assert.equal(withLocaleQuery("/api/report?lang=en", "en"), "/api/report?lang=en");
  assert.deepEqual(withLocaleHeaders("en", { Authorization: "Bearer demo", "Content-Type": "application/json" }), {
    "Accept-Language": "en",
    Authorization: "Bearer demo",
    "Content-Type": "application/json",
  });
  reset();
  browser();
  setLocale("en");
  const original = globalThis.fetch;
  let observed;
  globalThis.fetch = async (input, init) => {
    observed = { input, init };
    return new Response("ok");
  };
  try {
    await localizedFetch("/api/report?task=1", { headers: { Authorization: "Bearer example" } });
    assert.equal(observed.input, "/api/report?task=1&lang=en");
    assert.equal(new Headers(observed.init.headers).get("accept-language"), "en");
    assert.equal(new Headers(observed.init.headers).get("authorization"), "Bearer example");
    assert.equal(localeHeaders()["Accept-Language"], "en");
    assert.equal(localizedUrl("/api/events?cursor=7#tail"), "/api/events?cursor=7&lang=en#tail");
  } finally {
    globalThis.fetch = original;
    reset();
  }
});

test("authored demo data resolves English catalog entries and preserves edits", () => {
  reset();
  browser();
  const fixture = cloneDemoFixture({ title: "Dashboard", nested: [{ name: "Save" }] }, true);
  assert.equal(fixture.title, "Dashboard");
  assert.equal(fixture.nested[0].name, "Save");
  fixture.title = "Custom dashboard";
  const runtimeCopy = cloneDemoFixture(fixture);
  assert.equal(runtimeCopy.title, "Custom dashboard");
  reset();
});

test("English mention labels and wire tokens roundtrip cleanly", () => {
  assert.equal(mentionKinds[0].label, "Vulnerability");
  assert.equal(mentionKinds[0].wire, "finding");
  assert.equal(mentionSearch("finding login").kind, "finding");
  const token = mentionToken({ kind: "finding", id: 12, label: "User report", description: "" });
  assert.equal(token, "@[finding#12 User report]");
  assert.equal(selectedMentions(token)[0].label, "Vulnerability #12 · User report");
});

test("date, number, and calendar formatters use English (en-US)", () => {
  const date = new Date("2026-10-02T00:00:00Z");
  const fmt = createFormatters("en");
  assert.equal(fmt.date(date, { timeZone: "UTC" }), date.toLocaleDateString("en-US", { timeZone: "UTC" }));
  assert.equal(fmt.number(12345.6), "12,345.6");
  assert.deepEqual(Object.keys(DATE_FNS_LOCALES), ["en"]);
  assert.equal(calendarLocale("en").code, "en-US");
  assert.equal(formatRangeDate("en", new Date(2026, 9, 2)), "2 Oct 2026");
});

test("web/src contains zero CJK, Hangul, Kana, or fullwidth characters or escapes", () => {
  const failures = [];
  for (const file of [...walkSourceFiles(SRC_ROOT), path.resolve(SRC_ROOT, "../next.config.mjs")]) {
    const rel = path.relative(SRC_ROOT, file);
    const lines = fs.readFileSync(file, "utf8").split(/\r?\n/);
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      if (NON_ENGLISH_CHAR_RE.test(line) || NON_ENGLISH_ESCAPE_RE.test(line)) {
        failures.push(`${rel}:${i + 1}: ${line.trim().slice(0, 120)}`);
      }
    }
  }
  assert.deepEqual(failures, []);
});

test("Turbopack's explicit repository root resolves cleanly", async () => {
  const { default: nextConfig } = await import("../../next.config.mjs");
  const repository = fs.realpathSync(new URL("../../../", import.meta.url));
  assert.equal(
    fs.realpathSync(nextConfig.turbopack.root),
    repository,
    "keep root explicit and bounded to this repository",
  );
});
