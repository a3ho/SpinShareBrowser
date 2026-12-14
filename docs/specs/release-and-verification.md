# Release, Versioning & Verification Policy

## Semantic Versioning & Single-Release Retention

- Increment **PATCH** for compatible bug fixes, **MINOR** for compatible features, and **MAJOR** for architectural or breaking transitions (e.g. `v3.0.0` for the Go + Wails v3 + TypeScript release).
- Pure documentation or internal repo hygiene changes do not require a version bump.
- Never reuse a previously published version number or overwrite published release assets.
- **Single stable release policy**: GitHub Releases retains only the latest stable release, its downloadable assets, and its version tag. After verifying an upgrade from the currently published release and validating the new release's SHA-256 checksums, delete older releases, assets, and tags while preserving full Git commit history.

## Version Single-Source Checklist

Before tagging any release, verify all version surfaces match (in v3, these will be generated from a single `VERSION` file):
- Application version constant (`scripts/build.py`, `src/spinshare_portable.py`, `src/installer.py` User-Agent, `web/src/js/status.js`, `web/src/js/settings.js`)
- Installer & PE version metadata (`scripts/windows.iss` `#define AppVersion`, `assets/windows-version.txt` **both** `filevers`/`prodvers` binary tuples and `FileVersion`/`ProductVersion` strings)
- User documentation (`README.md`, `README.zh-CN.md`, `CHANGELOG.md`, `docs/build.md`, `docs/build.zh-CN.md`) and isolated-data screenshots/GIFs if UI changed.

## Verification Gates

### Local Baseline (v2.4.x)
1. `python scripts/build_web.py --check` — verify `web/app.js` and `web/interface.css` match `web/src/`.
2. `python -m unittest discover -s tests -p "test_*.py"` — full Python offline regression suite.
3. `node tests/test_*.cjs` — all Node JS regression suites.
4. Headless Edge smoke check (`node scripts/browser_smoke.cjs` with Playwright installed in `build/browser-tools`).
5. QA packaging (`python scripts/build.py --qa`, writes exclusively to `build/qa/`).

### CI Strategy (`.github/workflows/verify.yml`)
- **Everyday pushes / PRs (non-docs)**: fast, 1×-cost `ubuntu-latest` job running `build_web.py --check` and Node suites (with `concurrency` cancel-in-progress).
- **Release tags (`v*`) & manual `workflow_dispatch`**: full `windows-2022` verification (Python suite, Playwright Edge smoke, cached Inno/WebView2 build, private-desktop `installer_cancel_smoke.py`, and optional fresh-runner `windows_smoke.py` install/upgrade/uninstall verification).
