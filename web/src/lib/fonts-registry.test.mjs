import { BUNDLED_FONT_KEYS, PREFERENCE_DEFAULTS, resolveFontKey } from "./preferences/preferences-config.ts";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const fontsDir = path.join(here, "fonts");

test("preference defaults use dark mode and Inter font with default preset", () => {
  assert.equal(PREFERENCE_DEFAULTS.theme_mode, "dark");
  assert.equal(PREFERENCE_DEFAULTS.theme_preset, "default");
  assert.equal(PREFERENCE_DEFAULTS.font, "inter");
});

test("resolveFontKey preserves bundled fonts and falls back to inter for legacy cookies", () => {
  for (const key of BUNDLED_FONT_KEYS) {
    assert.equal(resolveFontKey(key), key);
  }
  for (const legacy of ["notoSans", "roboto", "playfairDisplay", "lora", "", null, undefined]) {
    assert.equal(resolveFontKey(legacy), "inter");
  }
});

test("font registry references only real bundled font files and removes temporary fallback", () => {
  const registrySource = fs.readFileSync(path.join(fontsDir, "registry.ts"), "utf8");
  assert.equal(registrySource.includes("TEMPORARY"), false);
  assert.equal(registrySource.includes("notoSans"), false);
  assert.equal(registrySource.includes("playfairDisplay"), false);

  const fontPaths = [...registrySource.matchAll(/path:\s*"([^"]+\.woff2)"|src:\s*"([^"]+\.woff2)"/g)]
    .map((m) => m[1] || m[2])
    .filter(Boolean);
  assert.equal(fontPaths.length, 10);
  for (const rel of fontPaths) {
    const abs = path.resolve(fontsDir, rel);
    assert.ok(fs.existsSync(abs), `missing bundled font file: ${abs}`);
  }
});
