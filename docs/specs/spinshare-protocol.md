# SpinShare Upstream Protocol Reference

Verified against `SpinShare/server` (Symfony) source code and live endpoint behavior.

## 1. Public Open API (`/api/*`)

- **Envelope & CORS**: responses return HTTP 200 JSON `{ "version": 1, "status": <businessCode>, "data": ... }` with `Access-Control-Allow-Origin: *`.
- **Used endpoints**:
  - `POST /api/searchCharts` — full chart catalog query (no view-count side effect).
  - `GET /api/song/{id}/reviews` — public reviews for a chart (no view-count side effect).
  - `GET /api/song/{id}/download` — chart `.zip` download (increments download count; user-triggered only).
  - `GET /api/user/{id}` and `POST /api/searchUsers` — user lookup.
  - `GET /api/user/{id}/{charts|playlists|reviews|spinplays}` — public user profile tabs.
  - `GET /api/playlist/{id}` — single playlist details including full `songs` array (note: `/api/user/{id}/playlists` returns `songs` as an integer count and orders playlists newest-first).
- **Static CDN (`https://spinshare.b-cdn.net`)**:
  - Covers: `/uploads/thumbnail/<ref>.jpg` (or `.png`)
  - Audio: `/uploads/audio/<ref>_0.ogg` and `_0.mp3`
  - Chart data: `/uploads/srtb/<ref>.srtb`
- **No Favorites system**: `SpinShare/server` has no favorites/bookmarks entity; playlists serve as the platform's saved-chart collections and are always public.

## 2. Official Connect API (`/api/connect/*`)

- Requires a developer-issued `connectAppApiKey` registered in SpinShare's `ConnectApp` table (private approval via SpinShare Discord) to exchange a user's 6-digit `connectCode` for a persistent `connectToken` (passed via query parameter).
- Working endpoints (once approved): `profile`, `reviews/{songID}/get|add|remove` (note: server reads JSON field `recommended`, not `recommend`), `playlists` (read-only), `notifications`, `clearNotification`, `clearAllNotifications`.
- Known upstream gaps: `savePlaylists/{songID}` is non-functional in upstream server source (logic commented out, returns empty 200); creating/deleting playlists and uploading charts have no Connect API endpoints.

## 3. Explicit User-Session Web Endpoints (Optional Signed-In Mode)

When a user voluntarily signs in to `spinsha.re`, the local client stores session cookies encrypted via Windows DPAPI (`session.dat`, user-scoped, deleted on sign-out and uninstall) and serializes user-initiated web write actions through a spaced serial write queue (≥1.2s interval, no retries on write).

| Action | Upstream Endpoint & Verified Behavior |
|---|---|
| **Create playlist** | `GET /playlist/create` (extract Symfony `form[_token]`) → `POST /playlist/create` multipart with `form[title]`, `form[description]`, `form[coverPath]` (PNG required: server persists only inside `if ($coverFile)`, otherwise silent no-op), `form[save]`. New ID parsed from redirect `Location`. |
| **Delete playlist** | `GET /playlist/{id}/delete` (owner-checked, no CSRF). |
| **Add / replace playlist membership** | `POST /song/{id}` (`submitPlaylist`, hand-written form without CSRF). **Important quirks**: (1) accessing `/song/{id}` increments `views`; (2) replacement semantics (removes song from all user playlists then re-adds checked `playlist_{index}=on`); (3) checkbox order is oldest-first (opposite of `/api/user/{id}/playlists`), so map checkboxes by rendered playlist title/ID carefully and always fresh-read before writing. |
| **Remove chart from playlist** | `GET /playlist/{playlistId}/song/{songId}/delete` — **zero view-count side effect**; always prefer this route for pure removal instead of posting to `/song/{id}`. |
| **Publish / delete review** | `POST /song/{id}?tab=reviews&action=add` (no CSRF; self-review is silently ignored by server; verify against `/api/song/{id}/reviews`); delete via review deletion route and verify target `reviewId` removal (never assume user has at most one review). |
| **Notifications** | Read via `GET /` on sign-in / startup, throttled foreground resume (≥5 min), low-frequency visible-window checks (≥10 min), and user open (never polled while hidden/minimized); clear single / clear all via notification anchor routes (URL-encode `returnUrl`). |
| **Upload / manage own charts** | `GET /upload` (parse `<select>` options properly with HTML parser, not fragile regex) → `POST /upload` streaming multipart (never load full 512 MiB ZIP multiple times into RAM); update/delete own charts via user-confirmed routes. |

### Security Requirements for Embedded Sign-In Window
- Enforce strict WebView2 hardening identical to the main window (block `NewWindowRequested`, `LaunchingExternalUriScheme`, `PermissionRequested`, host objects, and devtools).
- Only inspect DOM / capture cookies when the navigated origin is strictly `https://spinsha.re`.
- Match cookie domains strictly (`spinsha.re` / `.spinsha.re`), never via substring match.
- Persist rotated `Set-Cookie` values back to `session.dat`; clear site cookies from the sign-in WebView profile immediately after capture, cancel, or failure.
