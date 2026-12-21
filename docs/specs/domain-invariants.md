# Domain Invariants & Safety Contracts

These invariants represent hard-won production requirements for SpinShare Browser and **must be preserved verbatim** across both the v2.4.x baseline and the v3 Go + Wails + TypeScript rewrite.

## 1. Catalog Cache & Dual-Channel Cooldown Protocol

- **Single catalog source**: `POST https://spinsha.re/api/searchCharts` (empty query, all difficulties, explicit included). 90s deadline, 32 MiB ceiling, streaming reads. Never call `/api/song/{id}` to populate catalog listings.
- **Persistence**: store catalog data and sync state in the app state directory (`%LOCALAPPDATA%\SpinShareBrowser`), isolated from the install directory and game chart directory. In v3, split lightweight sync metadata from the large catalog payload to avoid write amplification.
- **Manual 10-minute cooldown (booking protocol)**:
  1. Perform a local writability check before connecting.
  2. Establish DNS + TCP + TLS first; immediately **before** sending HTTP request bytes, atomically persist `lastAttemptAt = now` (with an in-process monotonic clock mirror so system clock rollback cannot shorten cooldown).
  3. Only connection-stage failures (bytes never sent) and explicit `401`/`403` rejections (rolled back safely) release cooldown. Rate limits (`429`), `5xx`, timeouts, truncated bodies, oversized/invalid payloads, and final disk write failures **retain** the 10-minute cooldown across restarts.
  4. New catalog rows are atomically written to disk before being published to memory.
- **Automatic 12-hour sync channel**:
  - Triggers when local catalog is absent or `fetchedAt` is older than 12 hours.
  - Uses independent persistent exponential backoff (`5m`, `15m`, `1h`, `6h`), and never bypasses an active manual cooldown.
  - Post-install hash mismatch reconciliation (`afterInstall`) coalesces behind `max(backoff, fetchedAt + 10m)`.

## 2. Two-Phase Atomic Chart Installation & Crash Recovery

- **Bounded queue**: max 128 active jobs, max 256 retained results, 2 concurrent download workers, 1 serial install worker, 15-minute per-job download deadline, idempotent `requestId`.
- **Download transport**: `GET https://spinsha.re/api/song/{id}/download` with strict HTTPS redirect allowlist (`spinsha.re`, `spinshare.b-cdn.net`, max 3 hops), ZIP content-type check, 512 MiB ceiling, fsync + atomic replace.
- **Strict ZIP whitelist & bomb defense**:
  - Allowed members only: exactly one root `spinshare_<ref>.srtb`, optional `AlbumArt/<ref>.png`, optional `AudioClips/<ref>_<n>.(ogg|mp3)`.
  - Reject path traversal, Windows reserved names, control chars, casefold collisions, encrypted entries, symlinks/special files, >512 MiB single file, >2 GiB total unpacked, >4096 entries; enforce actual decompressed byte counts during streaming extraction.
- **Two-phase commit (2PC)**:
  1. Extract members to `.spinshare-stage-<rand>.tmp` with fsync; record 5-tuple identity `[dev, ino, size, mtime_ns, sha256]` of existing targets and new staged files.
  2. Persist `.spinshare-install-transaction.json` (`phase: "installing"`) via write-through replace before modifying any existing game file.
  3. Re-verify each target identity, move original to `.spinshare-rollback-<rand>.tmp` (fail if destination exists), move staged file into target, then mark `phase: "committed"` and clean up backups/staging/archive/transaction.
- **Crash recovery**: runs on startup and before any install/check/delete/index operation. Pre-checks all 5-tuple identities first; restores `.srtb` first on `installing` phase; only cleans leftovers on `committed` phase; refuses to overwrite externally modified files and preserves backups with an explicit recovery error.

## 3. Exact-Match Local Deletion & Auto-Update Baseline

- **Installation status states**: distinguish exact match (`true`), locally modified (`"different"`), confirmed missing (`false`), and unconfirmed/failed check. Never disguise read/lock errors as "not installed".
- **Exact-hash deletion**: one-click deletion (no confirmation) is allowed **only** for confirmed exact catalog hash matches (`installed`). Locally modified or outdated charts (`different`) require explicit user confirmation and still pass the observed `localHash` to the backend for exact-hash verification. Deletion stages `.srtb` first, re-verifies MD5 while staged (closing TOCTOU race), stages cover and matching audio clips, and removes backups with `.srtb` backup removed last. Mutually exclusive with active installations. Never touches ZIPs, unrelated files, or Steam DLC files.
- **Opt-in installed-chart auto-update**: default OFF. When enabled by the user, compares local `.srtb` hash against the recorded baseline (`update-baseline.json`) and catalog `updateHash`. Only reinstalls unmodified charts (`local_hash == baseline_hash != catalog_hash`) via the standard 2PC queue; **never overwrites locally edited charts** and never deletes charts removed upstream.

## 4. Read-Only Local Game Audio Preview

- **Three-tier fallback**:
  1. Direct CDN `https://spinshare.b-cdn.net/uploads/audio/<ref>_0.ogg` (15s watchdog).
  2. Single fallback to `_0.mp3`.
  3. Local game audio resolution: fetch static CDN `.srtb` (no redirects, 32 MiB / 12s limit), extract `SO_ClipInfo_ClipInfo_0` -> `clipAssetReference.m_guid` (skip `CUSTOM`), locate Steam `Spin Rhythm XD` (`AppID 1058830`) via install path parents / Steam registry / `libraryfolders.vdf` / `appmanifest_1058830.acf`, validate `OggS` + Vorbis/Opus header, and stream read-only with HTTP Range support via a random short-lived token URL. Never copy, transcode, or expose filesystem paths.

## 5. Windows Path Safety & Zero-Force-Kill Maintenance

- **Path guards**: reject reparse points/junctions (`FILE_ATTRIBUTE_REPARSE_POINT`), hard links (`nlink != 1`), network/optical drives, and overlapping state / program / game directories. Pin parent directories during sensitive writes/deletes.
- **Installer maintenance contract (`--maintenance prepare|prepare-uninstall|cleanup`)**:
  - Coordinates with Inno Setup via a shared Windows mutex (`Local\SpinShareBrowserMaintenance-<sha256(LCMapStringEx-folded-state-dir)>`).
  - Checks active job count via `/v1/health`; if busy, returns exit code `10` so Setup shows Retry/Cancel — **never force-kills active downloads or installs**.
  - When idle, requests graceful shutdown and waits on the original process handle (`SYNCHRONIZE`, ≤5s).
  - Uninstall cleanup removes **all** app-owned state files (including `config.json`, `runtime.json`, `charts-cache.json`, `charts-meta.json`, `charts-data.json`, `session.dat`, `credentials.dat`, `update-baseline.json`, and inode-verified `WebView2/` and `Temp/` directories) while preserving any unrecognized user files and installed game charts.

## 6. UI, Accessibility & Bilingual Contracts

- Zero native HTML `title` tooltips; every icon control must carry an accessible name (`aria-label`).
- Unknown review counts or installation states must never display as `0` or "Not installed".
- Floating disclosures/popovers/overlays must never shift page layout or steal DOM nodes from underlying cards; closing resets internal scroll position.
- Every UI string and user guide update must ship in both English and Simplified Chinese with consistent terminology.
