# Building SpinShare Browser

**English** | [简体中文](build.zh-CN.md) · [README](../README.md)

Requires **Go 1.27+** and **Node.js 24+** on Windows x64. Run these commands from the repository root:

```powershell
cd frontend
npm ci
npm run typecheck
npm test
npm run build
cd ..
go test -count=1 ./...
go run ./packaging/build --qa --preflight
go run ./packaging/build --qa
```

The first packaging run downloads and Authenticode-verifies Inno Setup 7.1.0 and the Microsoft Edge WebView2 Bootstrapper into `build/tools`. `packaging/build` embeds the PE version/icon/manifest resources, compiles a zero-CGO single-binary `SpinShareBrowser.exe` with the built React frontend embedded, and builds the Windows installer.

## Outputs

The single source of truth for the version is the root `VERSION` file (`3.0.2`). Repeatable verification builds write to `build/qa` (or `--qa --output-dir .qa/my-build`) and never overwrite `dist`. Running without `--qa` writes formal release artifacts to `dist` and requires a clean Git checkout, no existing same-version local/remote tags, and no existing artifacts of the same version.

| File | Contents |
| --- | --- |
| `SpinShareBrowser-3.0.2-windows-x64-setup.exe` | Windows installer |
| `SpinShareBrowser-3.0.2-windows-x64-setup.exe.sha256` | Installer SHA-256 checksum |
| `SpinShareBrowser-3.0.2-source.zip` | Deterministic source archive |
| `SpinShareBrowser-3.0.2-build.json` | Source, toolchain, tool, and artifact hashes |

Unpacked QA files stay in `build/qa-work/windows/SpinShareBrowser`; formal builds use `build/windows/SpinShareBrowser`.

## Source layout

| Directory | Contents |
| --- | --- |
| `main.go`, `internal/` | Go 1.27 core engine, Wails v3 native host, isolated `--login-helper`, and `--maintenance` |
| `frontend/` | React 19 + TypeScript (strict) + Vite 6 UI, Zustand stores, Radix UI components, Vitest tests |
| `e2e/` | Headless Microsoft Edge Playwright end-to-end UI & accessibility verifier |
| `packaging/` | Go packaging tool (`packaging/build`) and Inno Setup script (`packaging/windows.iss`) |
| `scripts/` | Private-desktop installer Cancel/Retry regression and hosted-runner smoke tests |
| `assets/` | Application icons and artwork attribution |
| `licenses/` | Third-party notices and WebView2 Runtime license |
| `docs/` | Architecture specifications, build docs, and isolated-data screenshots |

## Verification checks

All offline checks use isolated directories and mocked responses with zero external requests to SpinShare:

```powershell
# Go unit tests (add CGO_ENABLED=1 and -race when MinGW gcc is available)
go test -count=1 ./...

# Frontend typecheck, Vitest suite, and production build
Set-Location frontend; npm run typecheck; npm test; npm run build; Set-Location ..

# Headless Edge E2E (4 viewports x en/zh-CN + full interactive workflows)
node e2e/verify_ui.mjs

# Private-desktop Inno Setup Cancel/Retry regression (after QA build)
python scripts/installer_cancel_smoke.py --compiler build/tools/inno-7.1.0/ISCC.exe --prove-regression
```

## Release verification (CI)

Before publishing a release, dispatch `.github/workflows/verify.yml` with `installer_smoke` enabled. Dedicated fresh `windows-2022` runners build the candidate, verify Go `-race` tests, Vitest, headless Edge E2E, private-desktop Cancel/Retry, and run `scripts/windows_smoke.py` for both a fresh install and an in-place upgrade from the currently published stable release (verifying legacy `_internal\` cleanup, settings retention, native WebView2 window controls, and clean uninstall preserving local charts).

Publish the verified `windows-candidate` artifacts from that completed run, verify the public Release asset SHA-256 hashes, and then remove older Releases and version tags while preserving full Git history.
