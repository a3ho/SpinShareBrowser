# Release, Versioning & Verification Policy

## Semantic Versioning & Single-Release Retention

- Increment **PATCH** for compatible bug fixes, **MINOR** for compatible features, and **MAJOR** for architectural or breaking transitions (e.g. `v3.0.0` for the Go + Wails v3 + React/TypeScript release).
- Pure documentation or internal repo hygiene changes do not require a version bump.
- Never reuse a previously published version number or overwrite published release assets.
- **Single stable release policy**: GitHub Releases retains only the latest stable release, its downloadable assets, and its version tag. After verifying an upgrade from the currently published release and validating the new release's SHA-256 checksums, delete older releases, assets, and tags while preserving full Git commit history.

## Version Single-Source Checklist

All binary, PE, and installer version surfaces derive from the root `VERSION` file (verified by `internal/version/version_test.go`):
- Root `VERSION` file (embedded into Go binary via `//go:embed VERSION`, injected into `packaging/build` PE metadata and Inno Setup `/DAppVersion=...`)
- `frontend/package.json` `version` field
- User documentation (`README.md`, `README.zh-CN.md`, `CHANGELOG.md`, `docs/build.md`, `docs/build.zh-CN.md`) and isolated-data screenshots if UI changed.

## Verification Gates

### Local Verification
1. `go test -count=1 ./...` (and `CGO_ENABLED=1 go test -race -count=1 ./...` in CI / MinGW environments) — full Go core engine & maintenance regression suite.
2. `cd frontend && npm run typecheck && npm test && npm run build` — strict TypeScript check, Vitest unit/integration tests (including bilingual key parity and zero-`title` / accessible-name assertions), and Vite production build.
3. `node e2e/verify_ui.mjs` — headless Microsoft Edge verification across 4 viewports (`1920px`, `1280px`, `1000px`, `680px`) × both locales (`en`, `zh-CN`) and interactive workflows.
4. `go run ./packaging/build --qa` — zero-CGO single-binary + Inno Setup QA build (writes exclusively to `build/qa/`).
5. `python scripts/installer_cancel_smoke.py --compiler build/tools/inno-7.1.0/ISCC.exe --prove-regression` — real Inno Setup Cancel/Retry verification on a private non-input desktop.

### CI Strategy (`.github/workflows/verify.yml`)
- **Everyday pushes / PRs (non-docs)**: `fast-checks` (`ubuntu-latest`) for frontend typecheck, Vitest, and Vite build, plus `verify-windows` (`windows-2022`) running Go `-race` tests, headless Edge E2E, QA packaging, and private-desktop installer Cancel/Retry checks.
- **Release validation (`workflow_dispatch` with `installer_smoke=true`)**: builds formal release artifacts into `dist/`, downloads the currently published stable release, and runs `scripts/windows_smoke.py` on fresh hosted `windows-2022` runners to verify in-place upgrade, legacy `_internal\` cleanup, settings retention, native WebView2 window controls, and clean uninstall preserving user charts.
