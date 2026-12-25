# Interface Messages

LatticeOps operates exclusively in English (`en`). All user-facing UI strings live in the English message catalogs under `web/src/i18n/messages/` (`app.ts`, `common.ts`, `english.ts`, `interface.ts`, `providers.ts`, and `settings.ts`).

## Usage

- Use `useI18n().t` in React components and `translate` in non-React helpers.
- Pass dynamic values as interpolation parameters rather than concatenating untrusted text.
- Use `getIntlLocale()` or `fmt` from `useI18n()` for date and number formatting (`en-US`).
- `localizedFetch` and `sseUrl` carry `Accept-Language: en` and `lang=en` while preserving caller overrides and authentication.

## Verification

Run from `web/`:
- `npm test` (verifies English catalog integrity, placeholder/tag validity, formatting, and zero CJK/Hangul/Kana/fullwidth literals anywhere in `web/src/`)
- `npx tsc --noEmit`
- `npm run build:static`
