# SpinShare Browser — Project Instructions

SpinShare Browser is a third-party Windows desktop client for browsing, previewing, installing, and managing custom [SpinShare](https://spinsha.re/) charts for *Spin Rhythm XD*.

## Architecture & Evolution Direction

- **Current baseline (`v2.4.0`)**: Python local HTTP backend (`src/*.py`) + `pywebview`/WebView2 shell + concatenated vanilla JS/CSS (`web/src/` assembled into `web/app.js` and `web/interface.css` via `scripts/build_web.py`).
- **Approved v3 target**: Native **Go 1.27+ + Wails v3 (WebView2)** single-binary backend + **TypeScript (strict) + Vite** declarative frontend. See `docs/v3-architecture-blueprint.md` for the self-contained v3 migration blueprint. Do not pile new heavy features onto the legacy vanilla-JS monolith; keep changes aligned with the v3 target.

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

## Local Verification (Baseline v2.4.x)

Run offline checks locally before committing:
- `python scripts/build_web.py --check`
- `python -m unittest discover -s tests -p "test_*.py"`
- Run every `node tests/test_*.cjs`
- QA build (writes to `build/qa/`, never `dist/`): `python scripts/build.py --qa`

## Release Documentation & Versioning

- Treat `README.md` and `README.zh-CN.md` as concise, task-oriented user guides (no internal hashing, queue, cache, rollback, or process-lifecycle details — put those in `CHANGELOG.md` or `docs/`).
- Update English and Simplified Chinese READMEs and refresh stale media from isolated example data before every formal release.
- Follow Semantic Versioning (`PATCH` / `MINOR` / `MAJOR`). Never reuse a published version number or overwrite published artifacts.
- Keep only the latest stable GitHub release, its assets, and its version tag: verify upgrade from the current published release, publish and verify the replacement, then remove older releases and tags (preserving Git commit history).
