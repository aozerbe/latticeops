/**
 * Boot script that enforces dark theme and reads layout/font preference values
 * (font, content layout, navbar style, sidebar variant, sidebar collapsible)
 * from cookies or localStorage based on the configured persistence mode.
 *
 * Runs early in <head> to apply the correct data attributes before hydration,
 * preventing layout or theme flicker and keeping RootLayout fully static.
 */
import {
  CONTENT_LAYOUT_VALUES,
  NAVBAR_STYLE_VALUES,
  SIDEBAR_COLLAPSIBLE_VALUES,
  SIDEBAR_VARIANT_VALUES,
} from "@/lib/preferences/layout";
import { BUNDLED_FONT_KEYS, PREFERENCE_DEFAULTS, PREFERENCE_PERSISTENCE } from "@/lib/preferences/preferences-config";

export function buildThemeBootCode(): string {
  const persistence = JSON.stringify({
    font: PREFERENCE_PERSISTENCE.font,
    content_layout: PREFERENCE_PERSISTENCE.content_layout,
    navbar_style: PREFERENCE_PERSISTENCE.navbar_style,
    sidebar_variant: PREFERENCE_PERSISTENCE.sidebar_variant,
    sidebar_collapsible: PREFERENCE_PERSISTENCE.sidebar_collapsible,
  });

  const defaults = JSON.stringify({
    font: PREFERENCE_DEFAULTS.font,
    content_layout: PREFERENCE_DEFAULTS.content_layout,
    navbar_style: PREFERENCE_DEFAULTS.navbar_style,
    sidebar_variant: PREFERENCE_DEFAULTS.sidebar_variant,
    sidebar_collapsible: PREFERENCE_DEFAULTS.sidebar_collapsible,
  });

  const valid = JSON.stringify({
    font: BUNDLED_FONT_KEYS,
    content_layout: CONTENT_LAYOUT_VALUES,
    navbar_style: NAVBAR_STYLE_VALUES,
    sidebar_variant: SIDEBAR_VARIANT_VALUES,
    sidebar_collapsible: SIDEBAR_COLLAPSIBLE_VALUES,
  });

  return `
    (function () {
      try {
        var root = document.documentElement;
        var PERSISTENCE = ${persistence};
        var DEFAULTS = ${defaults};
        var VALID = ${valid};

        function readCookie(name) {
          var prefix = name + "=";
          var parts = document.cookie.split("; ");
          for (var i = 0; i < parts.length; i++) {
            var c = parts[i];
            if (c.indexOf(prefix) === 0) {
              var raw = c.slice(prefix.length);
              try {
                return decodeURIComponent(raw);
              } catch (e) {
                return null;
              }
            }
          }
          return null;
        }

        function readLocal(name) {
          try {
            return window.localStorage.getItem(name);
          } catch (e) {
            return null;
          }
        }

        function readPreference(key, fallback) {
          var mode = PERSISTENCE[key];
          var value = null;

          if (mode === "localStorage") {
            value = readLocal(key);
          }

          if (!value && (mode === "client-cookie" || mode === "server-cookie")) {
            value = readCookie(key);
          }

          if (!value || typeof value !== "string") {
            return fallback;
          }

          return value;
        }

        function pickValid(raw, allowed, fallback) {
          return allowed.indexOf(raw) !== -1 ? raw : fallback;
        }

        var font = pickValid(readPreference("font", DEFAULTS.font), VALID.font, DEFAULTS.font);
        var contentLayout = pickValid(readPreference("content_layout", DEFAULTS.content_layout), VALID.content_layout, DEFAULTS.content_layout);
        var navbarStyle = pickValid(readPreference("navbar_style", DEFAULTS.navbar_style), VALID.navbar_style, DEFAULTS.navbar_style);
        var sidebarVariant = pickValid(readPreference("sidebar_variant", DEFAULTS.sidebar_variant), VALID.sidebar_variant, DEFAULTS.sidebar_variant);
        var sidebarCollapsible = pickValid(readPreference("sidebar_collapsible", DEFAULTS.sidebar_collapsible), VALID.sidebar_collapsible, DEFAULTS.sidebar_collapsible);

        root.classList.add("dark");
        root.setAttribute("data-font", font);
        root.setAttribute("data-content-layout", contentLayout);
        root.setAttribute("data-navbar-style", navbarStyle);
        root.setAttribute("data-sidebar-variant", sidebarVariant);
        root.setAttribute("data-sidebar-collapsible", sidebarCollapsible);

        root.style.colorScheme = "dark";

      } catch (e) {
        console.warn("ThemeBootScript error:", e);
      }
    })();
  `;
}

export function ThemeBootScript() {
  /* biome-ignore lint/security/noDangerouslySetInnerHtml: required for pre-hydration boot script */
  return <script dangerouslySetInnerHTML={{ __html: buildThemeBootCode() }} />;
}
