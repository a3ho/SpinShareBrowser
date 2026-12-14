# SpinShare Browser — Project Instructions

SpinShare Browser is a third-party Windows desktop client for browsing, previewing, installing, and managing custom [SpinShare](https://spinsha.re/) charts for *Spin Rhythm XD*.

## Architecture (`v3.x`)

- **Backend & Native Host (`main.go`, `internal/**`)**: Native **Go 1.27+ + Wails v3 (WebView2)** zero-CGO single binary (`SpinShareBrowser.exe`).
  - Strongly-typed `BackendService` bindings (`wails3 generate bindings -ts -d frontend/src/bindings`).
  - Isolated SpinShare sign-in child process (`--login-helper`) with ephemeral WebView2 profile and Windows DPAPI-encrypted `session.dat`.
  - Read-only `/media/preview/<48-hex>` HTTP Range streaming served via `AssetOptions.Middleware` with strict CSP (no `script-src 'unsafe-inline'`).
  - Loopback maintenance control server (`runtime.json` `schemaVersion: 2`, ephemeral `controlToken` only; zero persistent plaintext API keys in `config.json`).
- **Frontend (`frontend/`)**: **React 19 + TypeScript (`strict: true`) + Vite 6 + Zustand + Radix UI Primitives + `@tanstack/react-virtual`** + CSS Modules with `@layer` tokens and compile-time 1:1 bilingual dictionaries (`en` / `zh-CN`).
- **Packaging (`packaging/`)**: Single `VERSION` file, `packaging/build` (embeds PE version, icon, and DPI manifest via `tc-hib/winres`), and `packaging/windows.iss` (zero `.NET` dependency, cleans legacy `_internal\` on upgrades from v2.x).

## Domain Invariants (Non-Negotiable)

Full specifications live in `docs/specs/`:
- `docs/specs/domain-invariants.md` — catalog cache & cooldown booking protocol, 2PC atomic install/recovery, exact-match deletion, read-only local Steam audio streaming, zero-force-kill installer maintenance contract, UI/a11y/i18n invariants.
- `docs/specs/spinshare-protocol.md` — verified `spinsha.re` Open API, Connect API, and explicit user-session web endpoints.
- `docs/specs/release-and-verification.md` — SemVer versioning, single-latest-release policy, and verification commands.

Core red lines:
1. **No scraping / no count inflation**: browsing, filtering, searching, sorting, and paging always read the local catalog cache (`POST /api/searchCharts`); never use `/api/song/{id}` as a catalog data source; chart downloads (`/api/song/{id}/download`) only run on explicit user action (or explicit opt-in auto-update of unmodified installed charts).
2. **Preserve safety & recovery invariants**: cooldown/backoff booking order, ZIP whitelist + bomb limits, two-phase install transactions + crash recovery, exact-hash deletion, and anti-reparse-point Windows path guards must never be bypassed.
3. **Never force-kill active installs/downloads**: installer maintenance waits for idle exit confirmed by process handle (`SYNCHRONIZE`) and falls back to Retry/Cancel while jobs are active.
4. **Frontend quality & bilingual parity**: zero native `title` tooltips, accessible names on all icon controls, real-browser visual/interaction verification on isolated state, and synchronized English / Simplified Chinese UI & user docs.

## Local Verification

Run offline checks locally before committing:
- Go suite: `go test -count=1 ./...` (and `CGO_ENABLED=1 go test -race -count=1 ./...` when gcc/MinGW is available)
- Frontend checks: `cd frontend && npm run typecheck && npm test && npm run build`
- Headless Edge E2E: `node e2e/verify_ui.mjs`
- QA packaging (writes to `build/qa/`, never `dist/`): `go run ./packaging/build --qa`
- Private-desktop installer Cancel/Retry check: `python scripts/installer_cancel_smoke.py --compiler build/tools/inno-7.1.0/ISCC.exe --prove-regression`

## Release Documentation & Versioning

- Treat `README.md` and `README.zh-CN.md` as concise, task-oriented user guides (no internal hashing, queue, cache, rollback, or process-lifecycle details — put those in `CHANGELOG.md` or `docs/`).
- Update English and Simplified Chinese READMEs and refresh stale media from isolated example data before every formal release.
- Follow Semantic Versioning (`PATCH` / `MINOR` / `MAJOR`). Never reuse a published version number or overwrite published artifacts.
- Keep only the latest stable GitHub release, its assets, and its version tag: verify upgrade from the current published release, publish and verify the replacement, then remove older releases and tags (preserving Git commit history).
