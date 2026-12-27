import ts from "typescript";

import { translate } from "../i18n/runtime.ts";
import { BUNDLED_FONT_KEYS, PREFERENCE_DEFAULTS, PREFERENCE_PERSISTENCE } from "./preferences/preferences-config.ts";
import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import vm from "node:vm";

function loadTranspiledModule(relPath, mocks = {}) {
  const source = fs.readFileSync(new URL(relPath, import.meta.url), "utf8");
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.ReactJSX,
    },
  });
  const exports = {};
  const context = {
    exports,
    require(id) {
      if (id in mocks) return mocks[id];
      throw new Error(`Unexpected import: ${id}`);
    },
  };
  vm.runInNewContext(outputText, context);
  return exports;
}

const layoutMod = loadTranspiledModule("./preferences/layout.ts", {
  "@/i18n/runtime": { translate },
});
const { CONTENT_LAYOUT_VALUES, NAVBAR_STYLE_VALUES, SIDEBAR_COLLAPSIBLE_VALUES, SIDEBAR_VARIANT_VALUES } = layoutMod;

function loadThemeBootBuilder() {
  return loadTranspiledModule("../scripts/theme-boot.tsx", {
    "react/jsx-runtime": { jsx: () => null },
    "@/lib/preferences/preferences-config": {
      BUNDLED_FONT_KEYS,
      PREFERENCE_DEFAULTS,
      PREFERENCE_PERSISTENCE,
    },
    "@/lib/preferences/layout": {
      CONTENT_LAYOUT_VALUES,
      NAVBAR_STYLE_VALUES,
      SIDEBAR_COLLAPSIBLE_VALUES,
      SIDEBAR_VARIANT_VALUES,
    },
  }).buildThemeBootCode;
}

function runBootScript(cookie) {
  const buildThemeBootCode = loadThemeBootBuilder();
  const code = buildThemeBootCode();
  const attrs = new Map();
  const classes = new Set();
  const root = {
    style: {},
    classList: {
      add(name) {
        classes.add(name);
      },
      toggle(name, force) {
        if (force) classes.add(name);
        else classes.delete(name);
      },
      contains(name) {
        return classes.has(name);
      },
    },
    setAttribute(k, v) {
      attrs.set(k, v);
    },
    getAttribute(k) {
      return attrs.get(k) ?? null;
    },
  };
  const context = {
    console,
    document: { cookie, documentElement: root },
    window: {},
  };
  vm.runInNewContext(code, context);
  return { attrs, classes, style: root.style };
}

test("ThemeBootScript survives malformed URIError cookie, enforces dark mode, and applies valid cookies", () => {
  const { attrs, classes, style } = runBootScript(
    "broken=%E0%A4%A; content_layout=%E0%A4%A; theme_mode=light; font=jetBrainsMono; navbar_style=scroll",
  );
  assert.equal(classes.has("dark"), true);
  assert.equal(style.colorScheme, "dark");
  assert.equal(attrs.get("data-font"), "jetBrainsMono");
  assert.equal(attrs.get("data-content-layout"), PREFERENCE_DEFAULTS.content_layout);
  assert.equal(attrs.get("data-navbar-style"), "scroll");
});

test("ThemeBootScript validates layout, sidebar, and font cookies against allowed values", () => {
  const { attrs, classes, style } = runBootScript(
    "font=notoSans; content_layout=full; navbar_style=floating; sidebar_variant=wide; sidebar_collapsible=drawer",
  );
  assert.equal(classes.has("dark"), true);
  assert.equal(style.colorScheme, "dark");
  assert.equal(attrs.get("data-font"), PREFERENCE_DEFAULTS.font);
  assert.equal(attrs.get("data-content-layout"), PREFERENCE_DEFAULTS.content_layout);
  assert.equal(attrs.get("data-navbar-style"), PREFERENCE_DEFAULTS.navbar_style);
  assert.equal(attrs.get("data-sidebar-variant"), PREFERENCE_DEFAULTS.sidebar_variant);
  assert.equal(attrs.get("data-sidebar-collapsible"), PREFERENCE_DEFAULTS.sidebar_collapsible);
});

test("PreferencesStoreProvider readDomState omits undefined attributes so invalid DOM values preserve defaults", () => {
  const source = fs.readFileSync(new URL("../stores/preferences/preferences-provider.tsx", import.meta.url), "utf8");
  assert.ok(source.includes("filterDefinedDomState"));
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.ReactJSX,
    },
  });
  let state = {
    font: "inter",
    contentLayout: "full-width",
    navbarStyle: "sticky",
    sidebarVariant: "floating",
    sidebarCollapsible: "icon",
    isSynced: false,
  };
  const fakeStore = {
    getState: () => state,
    setState: (updater) => {
      state = typeof updater === "function" ? updater(state) : { ...state, ...updater };
    },
    subscribe: () => () => {
      /* noop */
    },
  };
  const rootAttrs = new Map([
    ["data-font", "legacyFont"],
    ["data-content-layout", "invalid-layout"],
    ["data-navbar-style", "scroll"],
  ]);
  const rootClasses = new Set();
  const rootStyle = {};
  const context = {
    exports: {},
    document: {
      documentElement: {
        style: rootStyle,
        classList: {
          add: (c) => rootClasses.add(c),
          contains: (c) => rootClasses.has(c),
        },
        getAttribute: (k) => rootAttrs.get(k) ?? null,
      },
    },
    require(id) {
      if (id === "react/jsx-runtime") return { jsx: () => null };
      if (id === "react") {
        return {
          createContext: () => ({ Provider: () => null }),
          useContext: () => null,
          useEffect: (fn) => fn(),
          useRef: (v) => ({ current: v }),
          useState: (fn) => [typeof fn === "function" ? fn() : fn],
        };
      }
      if (id === "zustand") return { useStore: () => null };
      if (id === "@/i18n") return { useI18n: () => ({ locale: "en", t: translate }) };
      if (id === "@/lib/fonts/registry") {
        return { fontRegistry: { inter: {}, jetBrainsMono: {}, geist: {}, geistMono: {}, geistPixelSquare: {} } };
      }
      if (id === "@/lib/preferences/layout") {
        return { CONTENT_LAYOUT_VALUES, NAVBAR_STYLE_VALUES, SIDEBAR_COLLAPSIBLE_VALUES, SIDEBAR_VARIANT_VALUES };
      }
      if (id === "./preferences-store") return { createPreferencesStore: () => fakeStore };
      throw new Error(`Unexpected import: ${id}`);
    },
  };
  vm.runInNewContext(outputText, context);
  context.exports.PreferencesStoreProvider({
    children: null,
    font: "inter",
    contentLayout: "full-width",
    navbarStyle: "sticky",
  });
  assert.equal(rootClasses.has("dark"), true);
  assert.equal(rootStyle.colorScheme, "dark");
  assert.equal(state.font, "inter");
  assert.equal(state.contentLayout, "full-width");
  assert.equal(state.navbarStyle, "scroll");
  assert.equal(state.isSynced, true);
});
