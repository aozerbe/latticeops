import localFont from "next/font/local";

import { GeistPixelSquare } from "geist/font/pixel";

const inter = localFont({
  src: [
    { path: "../../app/fonts/inter-400.woff2", weight: "400", style: "normal" },
    { path: "../../app/fonts/inter-500.woff2", weight: "500", style: "normal" },
    { path: "../../app/fonts/inter-600.woff2", weight: "600", style: "normal" },
    { path: "../../app/fonts/inter-700.woff2", weight: "700", style: "normal" },
  ],
  display: "swap",
  variable: "--font-inter",
  adjustFontFallback: "Arial",
});

const jetBrainsMono = localFont({
  src: [
    { path: "../../app/fonts/jetbrains-mono-400.woff2", weight: "400", style: "normal" },
    { path: "../../app/fonts/jetbrains-mono-500.woff2", weight: "500", style: "normal" },
    { path: "../../app/fonts/jetbrains-mono-600.woff2", weight: "600", style: "normal" },
    { path: "../../app/fonts/jetbrains-mono-700.woff2", weight: "700", style: "normal" },
  ],
  display: "swap",
  variable: "--font-jetbrains-mono",
  adjustFontFallback: "Arial",
});

const geist = localFont({
  src: "../../../node_modules/geist/dist/fonts/geist-sans/Geist-Variable.woff2",
  display: "swap",
  variable: "--font-geist",
});

const geistMono = localFont({
  src: "../../../node_modules/geist/dist/fonts/geist-mono/GeistMono-Variable.woff2",
  display: "swap",
  variable: "--font-geist-mono",
});

export const fontRegistry = {
  inter: { label: "Inter", font: inter },
  jetBrainsMono: { label: "JetBrains Mono", font: jetBrainsMono },
  geist: { label: "Geist", font: geist },
  geistMono: { label: "Geist Mono", font: geistMono },
  geistPixelSquare: { label: "Geist Pixel Square", font: GeistPixelSquare },
} as const;

export type FontKey = keyof typeof fontRegistry;

export const fontVars = (Object.values(fontRegistry) as Array<(typeof fontRegistry)[FontKey]>)
  .map((f) => f.font.variable)
  .join(" ");

export const fontOptions = (
  Object.entries(fontRegistry) as [FontKey, { label: string; font: { variable: string } }][]
).map(([key, f]) => ({
  key,
  label: f.label,
  variable: f.font.variable,
}));
