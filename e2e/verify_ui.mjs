import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createRequire } from 'node:module';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const repoRoot = path.resolve(__dirname, '..');
const distDir = path.join(repoRoot, 'frontend', 'dist');

const require = createRequire(path.join(repoRoot, 'frontend', 'package.json'));
const { chromium } = require('playwright-core');

function parseArgs(argv) {
  let screenshotDir = '';
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === '--screenshot-dir' && argv[i + 1]) {
      screenshotDir = path.resolve(argv[i + 1]);
      i++;
    }
  }
  return { screenshotDir };
}

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.png': 'image/png',
  '.svg': 'image/svg+xml',
  '.ico': 'image/x-icon',
  '.json': 'application/json; charset=utf-8',
};

function makeSilentWav(seconds = 2) {
  const sampleRate = 8000;
  const numSamples = sampleRate * seconds;
  const buf = Buffer.alloc(44 + numSamples);
  buf.write('RIFF', 0);
  buf.writeUInt32LE(36 + numSamples, 4);
  buf.write('WAVE', 8);
  buf.write('fmt ', 12);
  buf.writeUInt32LE(16, 16);
  buf.writeUInt16LE(1, 20); // PCM
  buf.writeUInt16LE(1, 22); // mono
  buf.writeUInt32LE(sampleRate, 24);
  buf.writeUInt32LE(sampleRate, 28);
  buf.writeUInt16LE(1, 32);
  buf.writeUInt16LE(8, 34); // 8-bit unsigned PCM
  buf.write('data', 36);
  buf.writeUInt32LE(numSamples, 40);
  buf.fill(128, 44); // silence in 8-bit unsigned PCM
  return buf;
}

const SILENT_WAV = makeSilentWav(4);

function startStaticServer(rootDir) {
  return new Promise((resolve, reject) => {
    const server = http.createServer((req, res) => {
      const urlPath = (req.url || '/').split('?')[0];
      if (urlPath.startsWith('/media/preview/')) {
        res.writeHead(404);
        res.end();
        return;
      }
      let rel = urlPath === '/' ? 'index.html' : urlPath.replace(/^\/+/, '');
      let filePath = path.join(rootDir, rel);
      if (!filePath.startsWith(rootDir) || !fs.existsSync(filePath) || fs.statSync(filePath).isDirectory()) {
        filePath = path.join(rootDir, 'index.html');
      }
      const ext = path.extname(filePath).toLowerCase();
      res.writeHead(200, {
        'Content-Type': MIME[ext] || 'application/octet-stream',
        'Cache-Control': ext === '.html' ? 'no-cache' : 'public, max-age=3600',
        'Content-Security-Policy':
          "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' https://spinshare.b-cdn.net https://spinsha.re https://i.ytimg.com data:; media-src 'self' https://spinshare.b-cdn.net; connect-src 'self' https://spinsha.re https://spinshare.b-cdn.net; font-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'",
      });
      fs.createReadStream(filePath).pipe(res);
    });
    server.on('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const addr = server.address();
      resolve({ server, url: `http://127.0.0.1:${addr.port}` });
    });
  });
}

function buildMockInitScript(initialLang, connected, loginPromptDismissed = true) {
  return `
  (() => {
    const listeners = new Map();
    function emit(name, data) {
      const list = listeners.get(name) || [];
      for (const fn of list) {
        try { fn(data); } catch {}
      }
    }
    function makeCover(c1, c2, label) {
      const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="240" height="240" viewBox="0 0 240 240">'
        + '<defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="' + c1 + '"/><stop offset="100%" stop-color="' + c2 + '"/></linearGradient></defs>'
        + '<rect width="240" height="240" fill="url(#g)"/>'
        + '<circle cx="120" cy="120" r="54" fill="none" stroke="rgba(255,255,255,0.3)" stroke-width="6"/>'
        + '<text x="120" y="130" text-anchor="middle" fill="#fff" font-family="Segoe UI,sans-serif" font-size="36" font-weight="700">' + label + '</text>'
        + '</svg>';
      return 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(svg);
    }

    let cfg = {
      schemaVersion: 2,
      language: ${JSON.stringify(initialLang)},
      closeBehavior: 'ask',
      customDirectory: '',
      installDirectoryConfirmed: false,
      playerVolume: 0.75,
      playerShortcutHintShown: true,
      autoUpdateCharts: true,
      trayNoticeShown: false,
      loginPromptDismissed: ${Boolean(loginPromptDismissed)},
      revision: 'e2e-rev-1',
    };

    const today = new Date().toISOString().slice(0, 10);
    const d1 = new Date(Date.now() - 86400000).toISOString().slice(0, 10);
    const d2 = new Date(Date.now() - 2 * 86400000).toISOString().slice(0, 10);
    const d3 = new Date(Date.now() - 3 * 86400000).toISOString().slice(0, 10);

    const sampleCharts = [
      {
        id: 1001,
        title: 'Hypernova Drift',
        subtitle: 'Extended Club Edit (Remastered 2026)',
        artist: 'Kinetix & Solar Pulse',
        charter: 'NovaChart',
        uploader: 42,
        fileReference: 'spinshare_0001aaaa',
        updateHash: 'hash1001',
        uploadDate: today + 'T09:30:00Z',
        views: 4280,
        downloads: 1640,
        hasEasyDifficulty: true, easyDifficulty: 10,
        hasNormalDifficulty: true, normalDifficulty: 18,
        hasHardDifficulty: true, hardDifficulty: 28,
        hasExtremeDifficulty: true, expertDifficulty: 39,
        hasXDDifficulty: true, XDDifficulty: 52,
        tags: ['Electronic', 'Synthwave', 'Tech', 'Stream', 'Featured', 'Dance'],
        description: 'Fast-paced neon synthwave chart featuring smooth spin transitions, rhythmic taps, and balanced crossover patterns across all five difficulties.',
      },
      {
        id: 1002,
        title: 'Velvet Midnight',
        subtitle: 'VIP Acoustic Session',
        artist: 'Luna Ensemble feat. Echo Strings',
        charter: 'Sora',
        uploader: 43,
        fileReference: 'spinshare_0002bbbb',
        updateHash: 'hash1002',
        uploadDate: d1 + 'T14:20:00Z',
        views: 2910,
        downloads: 1120,
        hasHardDifficulty: true, hardDifficulty: 24,
        hasExtremeDifficulty: true, expertDifficulty: 35,
        hasXDDifficulty: true, XDDifficulty: 44,
        tags: ['Jazz', 'Chill', 'Flow'],
        description: 'Warm nocturnal groove with laid-back wheel phrasing and crisp beats.',
      },
      {
        id: 1003,
        title: 'Chromatic Overclock',
        subtitle: '',
        artist: 'Bitshift',
        charter: 'Kaze',
        uploader: 44,
        fileReference: 'spinshare_0003cccc',
        updateHash: 'hash1003',
        uploadDate: d2 + 'T18:05:00Z',
        views: 6150,
        downloads: 2490,
        hasExtremeDifficulty: true, expertDifficulty: 45,
        hasXDDifficulty: true, XDDifficulty: 68,
        tags: ['Chiptune', 'Speed', 'Tech'],
        description: 'High-BPM arcade intensity designed for accuracy practice.',
      },
      {
        id: 1004,
        title: 'Monstercat Encore',
        subtitle: 'Festival Anthem',
        artist: 'Prism Collective',
        charter: 'Mira',
        uploader: 45,
        fileReference: 'spinshare_0004dddd',
        updateHash: 'hash1004',
        uploadDate: d3 + 'T11:00:00Z',
        views: 1890,
        downloads: 640,
        hasNormalDifficulty: true, normalDifficulty: 16,
        hasHardDifficulty: true, hardDifficulty: 26,
        hasXDDifficulty: true, XDDifficulty: 41,
        tags: ['EDM', 'Festival', 'Dance'],
        dlc: { title: 'Monstercat DLC', storeLink: 'https://store.steampowered.com/app/2743720' },
        description: 'Requires official DLC track audio.',
      },
      {
        id: 1005,
        title: 'Starlight Horizon',
        subtitle: 'Full Album Cut',
        artist: 'Aether Wave',
        charter: 'NovaChart',
        uploader: 42,
        fileReference: 'spinshare_0005eeee',
        updateHash: 'hash1005',
        uploadDate: d3 + 'T07:10:00Z',
        views: 980,
        downloads: 410,
        hasEasyDifficulty: true, easyDifficulty: 8,
        hasHardDifficulty: true, hardDifficulty: 22,
        hasXDDifficulty: true, XDDifficulty: 36,
        tags: ['Melodic', 'Synthwave'],
        description: 'Uplifting progressive track ideal for sightreading.',
      },
    ];

    const playlists = [
      { id: 501, title: 'Warmup Essentials', songs: 2, cover: '' },
      { id: 502, title: 'High Speed Tech', songs: 1, cover: '' },
    ];
    const playlistDetails = {
      501: { id: 501, title: 'Warmup Essentials', description: 'Daily favorites', cover: '', songIds: [1001, 1002] },
      502: { id: 502, title: 'High Speed Tech', description: 'Speed practice', cover: '', songIds: [1003] },
    };

    const reviews = {
      1001: {
        average: 100,
        reviews: [
          {
            id: 9001,
            userId: 43,
            username: 'Sora',
            avatar: '',
            recommended: true,
            comment: 'Super smooth spin transitions and crisp beat sync!',
            reviewDate: today + 'T11:00:00Z',
          },
        ],
      },
    };

    let sessionState = ${connected}
      ? { connected: true, userId: 42, username: 'NovaChart', loginActive: false, webLoginActive: false, autoRenewEnabled: true, autoRenewing: false, savedUsername: 'NovaChart', needsReauth: false }
      : { connected: false, userId: 0, username: '', loginActive: false, webLoginActive: false, autoRenewEnabled: false, autoRenewing: false, savedUsername: '', needsReauth: false };

    const activeJobs = [];

    window.__SPINSHARE_E2E_EMIT__ = emit;
    window.__SPINSHARE_MOCK__ = {
      getBootstrap: async () => ({
        version: '3.0.0',
        config: { ...cfg },
        targetDir: 'C:\\\\Users\\\\Player\\\\AppData\\\\LocalLow\\\\Super Spin Digital\\\\Spin Rhythm XD\\\\Custom',
        defaultGameDir: 'C:\\\\Users\\\\Player\\\\AppData\\\\LocalLow\\\\Super Spin Digital\\\\Spin Rhythm XD\\\\Custom',
        catalogStatus: {
          hasData: true,
          stale: false,
          chartCount: sampleCharts.length,
          retryAfterSeconds: 0,
          automaticRetryAfterSeconds: 0,
          progress: { inProgress: false, channel: '', phase: 'idle', bytesReceived: 0, contentLength: -1 },
        },
        session: { ...sessionState },
        activity: { activeJobs: activeJobs.length, exiting: false, jobs: [...activeJobs] },
        window: { customChrome: true, visible: true, maximized: false, minimized: false },
        pendingDialog: null,
      }),
      setLanguage: async (lang) => { cfg = { ...cfg, language: lang }; return { ...cfg }; },
      setCloseBehavior: async (b) => { cfg = { ...cfg, closeBehavior: b }; return { ...cfg }; },
      setPlayerVolume: async (v) => { cfg = { ...cfg, playerVolume: v }; return { ...cfg }; },
      setPlayerShortcutHintShown: async () => { cfg = { ...cfg, playerShortcutHintShown: true }; return { ...cfg }; },
      setAutoUpdateCharts: async (e) => { cfg = { ...cfg, autoUpdateCharts: e }; return { ...cfg }; },
      dismissLoginPrompt: async (d) => { cfg = { ...cfg, loginPromptDismissed: d }; return { ...cfg }; },
      chooseInstallDirectory: async () => ({ cancelled: true, config: { ...cfg }, targetDir: '' }),
      restoreDefaultDirectory: async () => ({ ...cfg }),
      confirmInstallDirectory: async () => { cfg = { ...cfg, installDirectoryConfirmed: true }; return { ...cfg }; },
      windowAction: async () => {},
      getWindowState: async () => ({ customChrome: true, visible: true, maximized: false, minimized: false }),
      resolveDialog: async () => {},
      openExternalURL: async () => {},
      getCatalog: async () => ({
        status: {
          hasData: true,
          stale: false,
          chartCount: sampleCharts.length,
          retryAfterSeconds: 0,
          automaticRetryAfterSeconds: 0,
          progress: { inProgress: false, channel: '', phase: 'idle', bytesReceived: 0, contentLength: -1 },
        },
        charts: sampleCharts,
      }),
      getCatalogStatus: async () => ({ hasData: true, stale: false, chartCount: sampleCharts.length, retryAfterSeconds: 0, automaticRetryAfterSeconds: 0 }),
      syncCatalogManual: async () => ({ outcome: 'unchanged', status: { hasData: true, stale: false, chartCount: sampleCharts.length, retryAfterSeconds: 600, automaticRetryAfterSeconds: 0 } }),
      syncCatalogAutomatic: async () => ({ outcome: 'fresh', status: { hasData: true, stale: false, chartCount: sampleCharts.length, retryAfterSeconds: 0, automaticRetryAfterSeconds: 0 } }),
      submitInstall: async (songId, title) => {
        const job = {
          id: 'job-' + songId,
          songId,
          title,
          state: 'downloading',
          downloadedBytes: 512000,
          totalBytes: 1024000,
          filesExtracted: 0,
          totalFiles: 3,
          createdAt: Date.now(),
          updatedAt: Date.now(),
        };
        activeJobs.push(job);
        return job;
      },
      getActivity: async () => ({ activeJobs: activeJobs.length, exiting: false, jobs: [...activeJobs] }),
      checkInstallations: async (_rev, reqs) => reqs.map((r) => ({ songId: r.songId, installed: 'installed', localHash: r.updateHash })),
      indexInstallations: async () => ({
        settingsRevision: cfg.revision,
        installations: [
          { fileReference: 'spinshare_0002bbbb', updateHash: 'hash1002' },
          { fileReference: 'spinshare_0003cccc', updateHash: 'modified_local_hash' },
        ],
      }),
      deleteChart: async (_rev, songId) => ({ settingsRevision: cfg.revision, songId, deleted: true, filesDeleted: 2 }),
      runAutoUpdate: async () => ({ checked: 2, queued: 0, skippedModified: 1 }),
      resolvePreviewAudio: async () => ({ url: '/media/preview/' + 'a'.repeat(48) }),
      getSessionStatus: async () => ({ ...sessionState }),
      loginWithPassword: async (u, p, keep) => {
        if (p === 'wrong') throw new Error('invalid_credentials');
        sessionState = {
          connected: true,
          userId: 42,
          username: u,
          loginActive: false,
          webLoginActive: false,
          autoRenewEnabled: keep,
          autoRenewing: false,
          savedUsername: keep ? u : '',
          needsReauth: false,
        };
        cfg = { ...cfg, loginPromptDismissed: true };
        emit('session:updated', { ...sessionState });
        return { ...sessionState };
      },
      cancelLogin: async () => {
        sessionState = { ...sessionState, loginActive: false, webLoginActive: false };
        emit('session:updated', { ...sessionState });
      },
      focusWebLogin: async () => {},
      startLogin: async () => {},
      logout: async () => {},
      getUser: async (uid) => JSON.stringify({
        id: uid,
        username: uid === 42 ? 'NovaChart' : 'Sora',
        pronouns: 'they/them',
        isVerified: true,
        isPatreon: true,
        avatar: '',
      }),
      searchUsers: async () => JSON.stringify([{ id: 42, username: 'NovaChart' }]),
      getUserTab: async (_uid, tab) => {
        if (tab === 'charts') return JSON.stringify([sampleCharts[0], sampleCharts[4]]);
        if (tab === 'playlists') return JSON.stringify(playlists);
        if (tab === 'reviews') return JSON.stringify([{ id: 9001, recommended: true, comment: 'Great groove!', reviewDate: { date: today + ' 11:00:00.000000', timezone_type: 3, timezone: 'UTC' }, song: { id: 1002, title: 'Velvet Midnight' } }]);
        if (tab === 'spinplays') return JSON.stringify([{ id: 4100, videoUrl: 'https://www.youtube.com/watch?v=dQw4w9WgXcQ', videoThumbnail: '', submitDate: { date: today + ' 10:00:00.000000', timezone_type: 3, timezone: 'UTC' } }]);
        return JSON.stringify([]);
      },
      getSongReviews: async (sid) => reviews[sid] || { average: null, reviews: [] },
      postReview: async (sid, recommended, comment) => {
        const item = { id: 9999, userId: 42, username: 'NovaChart', avatar: '', recommended, comment, reviewDate: today };
        reviews[sid] = { average: recommended ? 100 : 50, reviews: [item, ...(reviews[sid]?.reviews || [])] };
        return item;
      },
      deleteReview: async () => {},
      listMyPlaylists: async () => playlists,
      listUserPlaylists: async () => playlists,
      getPlaylistDetail: async (pid) => playlistDetails[pid] || { id: pid, title: 'Playlist', description: '', cover: '', songIds: [] },
      createPlaylist: async (title) => ({ id: 599, title, songs: 0, cover: '' }),
      deletePlaylist: async () => {},
      removeSongFromPlaylist: async () => {},
      setSongMembership: async () => {},
      fetchNotifications: async () => ({
        unread: 1,
        notifications: [{ id: 701, icon: null, text: 'Sora reviewed your chart Hypernova Drift' }],
      }),
      clearNotification: async () => 0,
      clearAllNotifications: async () => 0,
      getUploadOptions: async () => ({
        dlc: [{ value: 0, label: 'None' }, { value: 1, label: 'Monstercat DLC' }],
        publication: [{ value: 0, label: 'Public' }, { value: 1, label: 'Unlisted' }],
      }),
      pickUploadZip: async () => ({ cancelled: false, handle: { token: 'tok-1', fileName: 'chart-backup.zip', size: 1048576 } }),
      uploadChart: async () => 1999,
      updateChart: async () => {},
      deleteOwnChart: async () => {},
      onEvent: (name, handler) => {
        if (!listeners.has(name)) listeners.set(name, []);
        listeners.get(name).push(handler);
        return () => {
          const arr = listeners.get(name) || [];
          const idx = arr.indexOf(handler);
          if (idx >= 0) arr.splice(idx, 1);
        };
      },
    };
  })();
  `;
}

async function assertLayoutAndA11y(page, label) {
  const report = await page.evaluate(() => {
    const overflowX = document.documentElement.scrollWidth - window.innerWidth;
    const titled = Array.from(document.querySelectorAll('[title]')).map((el) => ({
      tag: el.tagName,
      title: el.getAttribute('title'),
    }));
    const missingNames = [];
    for (const btn of document.querySelectorAll('button')) {
      const style = window.getComputedStyle(btn);
      if (style.display === 'none' || style.visibility === 'hidden') continue;
      const name = (btn.getAttribute('aria-label') || btn.textContent || '').trim();
      if (!name) missingNames.push(btn.outerHTML.slice(0, 140));
    }
    return {
      overflowX,
      titledCount: titled.length,
      titledSample: titled.slice(0, 5),
      missingNames: missingNames.slice(0, 5),
    };
  });

  if (report.overflowX > 1) {
    throw new Error(`[${label}] horizontal overflow detected: +${report.overflowX}px`);
  }
  if (report.titledCount > 0) {
    throw new Error(`[${label}] native HTML title attributes found: ${JSON.stringify(report.titledSample)}`);
  }
  if (report.missingNames.length > 0) {
    throw new Error(`[${label}] buttons without accessible name: ${JSON.stringify(report.missingNames)}`);
  }
}

async function run() {
  const { screenshotDir } = parseArgs(process.argv.slice(2));
  if (!fs.existsSync(path.join(distDir, 'index.html'))) {
    throw new Error(`frontend/dist not found at ${distDir}. Run 'npm run build' in frontend/ first.`);
  }
  if (screenshotDir) {
    fs.mkdirSync(screenshotDir, { recursive: true });
  }

  const { server, url } = await startStaticServer(distDir);
  const browser = await chromium.launch({
    channel: 'msedge',
    headless: true,
    ignoreDefaultArgs: ['--hide-scrollbars'],
    args: ['--disable-gpu', '--no-first-run', '--disable-extensions'],
  });

  const errors = [];

  try {
    // 1. Multi-viewport bilingual sweep (en & zh-CN, signed-in & signed-out)
    const viewports = [
      { name: '1920x1080', width: 1920, height: 1080 },
      { name: '1280x800', width: 1280, height: 800 },
      { name: '1000x760', width: 1000, height: 760 },
      { name: '680x760', width: 680, height: 760 },
    ];

    for (const lang of ['en', 'zh-CN']) {
      const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, deviceScaleFactor: 1 });
      await ctx.addInitScript(buildMockInitScript(lang, true));
      const page = await ctx.newPage();
      page.on('pageerror', (e) => errors.push(`[${lang}] pageerror: ${e.message}`));
      page.on('console', (msg) => {
        if (msg.type() === 'error') errors.push(`[${lang}] console.error: ${msg.text()}`);
      });

      // Serve deterministic local SVG covers for isolated example charts (zero external network traffic).
      const coverColors = {
        spinshare_0001aaaa: ['#6d28d9', '#ec4899', 'HD'],
        spinshare_0002bbbb: ['#0f766e', '#38bdf8', 'VM'],
        spinshare_0003cccc: ['#b91c1c', '#f59e0b', 'CO'],
        spinshare_0004dddd: ['#4338ca', '#a855f7', 'ME'],
        spinshare_0005eeee: ['#1d4ed8', '#14b8a6', 'SH'],
      };
      await page.route('https://**/*', (route) => {
        const reqUrl = route.request().url();
        if (/\/uploads\/audio\/spinshare_[a-f0-9]+_0\.(ogg|mp3)$/i.test(reqUrl)) {
          return route.fulfill({
            status: 200,
            contentType: 'audio/wav',
            headers: { 'Accept-Ranges': 'bytes', 'Content-Length': String(SILENT_WAV.length) },
            body: SILENT_WAV,
          });
        }
        const match = reqUrl.match(/\/uploads\/thumbnail\/(spinshare_[a-f0-9]+)\.jpg$/i);
        if (match && coverColors[match[1]]) {
          const [c1, c2, lbl] = coverColors[match[1]];
          const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="240" height="240" viewBox="0 0 240 240"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="${c1}"/><stop offset="100%" stop-color="${c2}"/></linearGradient></defs><rect width="240" height="240" fill="url(#g)"/><circle cx="120" cy="120" r="56" fill="none" stroke="rgba(255,255,255,0.28)" stroke-width="6"/><text x="120" y="132" text-anchor="middle" fill="#ffffff" font-family="Segoe UI,sans-serif" font-size="38" font-weight="700">${lbl}</text></svg>`;
          return route.fulfill({ status: 200, contentType: 'image/svg+xml', body: svg });
        }
        return route.abort();
      });

      await page.goto(url, { waitUntil: 'networkidle' });
      await page.waitForSelector('text=Hypernova Drift', { timeout: 10000 });
      // Wait for installation index check & proactive notification preload to settle
      await page.waitForTimeout(250);

      // Proactive notifications: unread badge must appear automatically on startup without clicking the bell!
      await page.getByTestId('notifications-badge').waitFor({ state: 'visible', timeout: 5000 });
      const initialBadge = (await page.getByTestId('notifications-badge').textContent())?.trim();
      if (initialBadge !== '1') {
        throw new Error(`[${lang}@notifications] expected proactive unread badge "1", got ${JSON.stringify(initialBadge)}`);
      }

      for (const vp of viewports) {
        await page.setViewportSize({ width: vp.width, height: vp.height });
        await page.waitForTimeout(120);
        await assertLayoutAndA11y(page, `${lang}@${vp.name}`);
        if (screenshotDir && vp.name === '1280x800') {
          await page.screenshot({
            path: path.join(screenshotDir, `overview-${lang}.png`),
            fullPage: false,
          });
        }
        if (screenshotDir && lang === 'en' && vp.name === '680x760') {
          await page.screenshot({
            path: path.join(screenshotDir, `narrow-680-en.png`),
            fullPage: false,
          });
        }
      }

      // Interactive smoke on 1280x800
      await page.setViewportSize({ width: 1280, height: 800 });
      await page.waitForTimeout(100);

      // Search & clear (300ms debounce)
      const searchInput = page.locator('input[type="search"]');
      await searchInput.fill('Velvet');
      await page.locator('text=Hypernova Drift').waitFor({ state: 'hidden', timeout: 2000 });
      await page.waitForSelector('text=Velvet Midnight');
      await searchInput.fill('');
      await page.waitForSelector('text=Hypernova Drift', { timeout: 2000 });

      // Global player volume slider: hover open, click mute stays open, and out-of-bounds stepless drag must NOT interrupt!
      await page.getByTestId('play-btn-1001').click();
      await page.getByTestId('global-player').waitFor({ state: 'visible', timeout: 5000 });
      await page.getByTestId('player-volume-btn').hover();
      await page.getByTestId('player-volume-popover').waitFor({ state: 'visible', timeout: 5000 });
      // Clicking mute while hovering must toggle mute WITHOUT closing the popover.
      await page.getByTestId('player-volume-btn').click();
      await page.waitForTimeout(80);
      const mutedVal = (await page.getByTestId('player-volume-value').textContent())?.trim();
      if (mutedVal !== '0%' || !(await page.getByTestId('player-volume-popover').isVisible())) {
        throw new Error(`[${lang}@player-volume] mute toggle failed or closed popover: val=${mutedVal}`);
      }
      await page.getByTestId('player-volume-btn').click();
      // Now drag steplessly far outside the popover vertically and hold past hover-close delay (350ms > 220ms)
      const sliderBox = await page.getByTestId('player-volume-slider').boundingBox();
      if (!sliderBox) throw new Error(`[${lang}@player-volume] missing slider boundingBox`);
      await page.mouse.move(sliderBox.x + sliderBox.width * 0.5, sliderBox.y + sliderBox.height / 2);
      await page.mouse.down();
      await page.mouse.move(sliderBox.x + sliderBox.width * 0.23, sliderBox.y + 120, { steps: 8 });
      await page.waitForTimeout(350);
      if (!(await page.getByTestId('player-volume-popover').isVisible())) {
        throw new Error(`[${lang}@player-volume] volume popover closed mid-drag when pointer moved outside!`);
      }
      await page.mouse.move(sliderBox.x + sliderBox.width * 0.87, sliderBox.y + 120, { steps: 10 });
      const draggedVal = (await page.getByTestId('player-volume-value').textContent())?.trim();
      if (!draggedVal || parseInt(draggedVal, 10) < 82 || parseInt(draggedVal, 10) > 92) {
        throw new Error(`[${lang}@player-volume] stepless out-of-bounds drag lost tracking: got ${draggedVal}`);
      }
      if (screenshotDir && lang === 'zh-CN') {
        await page.screenshot({
          path: path.join(screenshotDir, 'volume-slider-dragging-zh-CN.png'),
          fullPage: false,
        });
      }
      await page.mouse.up();
      await page.waitForTimeout(380);
      if (await page.getByTestId('player-volume-popover').isVisible()) {
        throw new Error(`[${lang}@player-volume] volume popover stayed open after releasing outside`);
      }

      // Desktop-native zero-focus-conflict check:
      // 1) Click a regular control (e.g., XD difficulty filter pill), confirm focus does NOT stick on it with an outline.
      // 2) Press Space -> must control global player (playing <-> paused), NEVER re-toggle the previously clicked control!
      // 3) Click into search input -> typing Space must go into search text, not pause playback.
      await page.getByTestId('global-player').waitFor({ state: 'visible', timeout: 5000 });
      await page.waitForFunction(
        () => document.querySelector('[data-testid="global-player"]')?.getAttribute('data-status') === 'playing',
        { timeout: 5000 },
      );
      const revSwitch = page.getByTestId('expand-all-reviews-switch');
      const revBefore = await revSwitch.getAttribute('aria-checked');
      await revSwitch.click();
      await page.waitForTimeout(80);
      const revAfterClick = await revSwitch.getAttribute('aria-checked');
      if (revAfterClick === revBefore) {
        throw new Error(`[${lang}@focus-check] switch click did not toggle`);
      }
      // Collapse back so popover tests below run in default mode
      await revSwitch.click();
      await page.waitForTimeout(80);
      const activeAfterClick = await page.evaluate(() => document.activeElement?.tagName || '');
      if (activeAfterClick !== 'BODY') {
        throw new Error(`[${lang}@focus-check] expected non-text control click to release focus back to BODY, got ${activeAfterClick}`);
      }
      await page.keyboard.press('Space');
      await page.waitForTimeout(120);
      const statusAfterSpace = await page.getByTestId('global-player').getAttribute('data-status');
      const revAfterSpace = await revSwitch.getAttribute('aria-checked');
      if (statusAfterSpace !== 'paused' || revAfterSpace !== revBefore) {
        throw new Error(
          `[${lang}@focus-check] Space must control global player without toggling previous control: status=${statusAfterSpace} rev=${revAfterSpace}`,
        );
      }
      await page.keyboard.press('Space');
      await page.waitForTimeout(120);
      // Typing Space inside search input must stay inside the input and NOT toggle player state.
      await searchInput.click();
      await page.keyboard.type('a b');
      const typedSearch = await searchInput.inputValue();
      const statusDuringTyping = await page.getByTestId('global-player').getAttribute('data-status');
      if (typedSearch !== 'a b' || statusDuringTyping !== 'playing') {
        throw new Error(
          `[${lang}@focus-check] typing Space in search input failed or hijacked player: val=${JSON.stringify(typedSearch)} status=${statusDuringTyping}`,
        );
      }
      await searchInput.fill('');
      await page.evaluate(() => (document.activeElement)?.blur?.());

      // Direct switching between review popovers without closing the previous one must switch cleanly in 1 click!
      await page.getByTestId('review-toggle-1001').click();
      await page.getByRole('dialog', { name: lang === 'en' ? 'Reviews for Hypernova Drift' : 'Hypernova Drift 的评论' }).waitFor({ state: 'visible', timeout: 5000 });
      await page.getByTestId('review-toggle-1002').click();
      await page.waitForTimeout(150);
      await page.getByRole('dialog', { name: lang === 'en' ? 'Reviews for Velvet Midnight' : 'Velvet Midnight 的评论' }).waitFor({ state: 'visible', timeout: 5000 });
      await page.getByTestId('review-toggle-1003').click();
      await page.waitForTimeout(150);
      await page.getByRole('dialog', { name: lang === 'en' ? 'Reviews for Chromatic Overclock' : 'Chromatic Overclock 的评论' }).waitFor({ state: 'visible', timeout: 5000 });
      await assertLayoutAndA11y(page, `${lang}@review-popover-switched`);
      await page.keyboard.press('Escape');
      await page.getByRole('dialog', { name: lang === 'en' ? 'Reviews for Chromatic Overclock' : 'Chromatic Overclock 的评论' }).waitFor({ state: 'hidden', timeout: 5000 });

      // Expand reviews via global switch and verify review content & zero overflow
      const reviewSwitch = page.getByTestId('expand-all-reviews-switch');
      await reviewSwitch.click();
      await page.waitForSelector('text=Super smooth spin transitions', { timeout: 5000 });
      await assertLayoutAndA11y(page, `${lang}@reviews-expanded`);
      await reviewSwitch.click();

      // Zero horizontal layout shift check when Radix Select / Dialog locks scroll:
      // html keeps a permanent scrollbar gutter, so opening ChoiceSelect or SettingsDialog must not shift main/body.
      const measureMain = () =>
        page.evaluate(() => {
          const main = document.querySelector('main');
          const mr = main?.getBoundingClientRect();
          const br = document.body.getBoundingClientRect();
          const cs = window.getComputedStyle(document.body);
          return {
            mainLeft: mr?.left ?? 0,
            mainWidth: mr?.width ?? 0,
            bodyWidth: br.width,
            bodyMarginRight: cs.marginRight,
            bodyPaddingRight: cs.paddingRight,
          };
        });
      const baseGeom = await measureMain();
      const selectNames = lang === 'en'
        ? ['Upload date', 'Install status', 'Sort by', 'Order']
        : ['上传日期', '安装状态', '排序依据', '排序方向'];
      for (const selName of selectNames) {
        const trigger = page.getByRole('combobox', { name: selName });
        await trigger.click();
        await page.waitForSelector('[role="listbox"]', { state: 'visible', timeout: 3000 });
        const openGeom = await measureMain();
        if (
          Math.abs(openGeom.mainLeft - baseGeom.mainLeft) > 0.1 ||
          Math.abs(openGeom.mainWidth - baseGeom.mainWidth) > 0.1 ||
          Math.abs(openGeom.bodyWidth - baseGeom.bodyWidth) > 0.1
        ) {
          throw new Error(
            `[${lang}@select-shift:${selName}] page shifted when select opened: before=${JSON.stringify(baseGeom)} after=${JSON.stringify(openGeom)}`,
          );
        }
        await page.keyboard.press('Escape');
        await page.waitForSelector('[role="listbox"]', { state: 'hidden', timeout: 3000 });
      }

      // Open Settings modal and check a11y + zero title + zero layout shift
      const settingsLabel = lang === 'en' ? 'Settings' : '设置';
      await page.getByRole('button', { name: settingsLabel }).click();
      await page.waitForSelector('text=SpinShare Browser v3.0.0');
      const dialogGeom = await measureMain();
      if (
        Math.abs(dialogGeom.mainLeft - baseGeom.mainLeft) > 0.1 ||
        Math.abs(dialogGeom.mainWidth - baseGeom.mainWidth) > 0.1 ||
        Math.abs(dialogGeom.bodyWidth - baseGeom.bodyWidth) > 0.1
      ) {
        throw new Error(
          `[${lang}@dialog-shift:settings] page shifted when dialog opened: before=${JSON.stringify(baseGeom)} after=${JSON.stringify(dialogGeom)}`,
        );
      }
      await assertLayoutAndA11y(page, `${lang}@settings-open`);
      if (screenshotDir && lang === 'zh-CN') {
        await page.screenshot({
          path: path.join(screenshotDir, 'settings-zh-CN.png'),
          fullPage: false,
        });
      }
      await page.keyboard.press('Escape');

      // First install triggers DirectoryConfirmDialog -> confirm -> QueueDock appears
      const installLabel = lang === 'en' ? 'Download and install' : '下载并安装';
      await page.getByRole('button', { name: installLabel }).first().click();
      const confirmLabel = lang === 'en' ? 'Confirm and continue' : '确认并继续';
      await page.getByRole('button', { name: confirmLabel }).click();
      await page.waitForTimeout(150);
      await assertLayoutAndA11y(page, `${lang}@queue-dock-active`);

      // Open UserProfileView via clicking charter/uploader link or account menu
      const accountLabel = lang === 'en' ? 'Account menu: NovaChart' : '账号菜单：NovaChart';
      await page.getByRole('button', { name: accountLabel }).click();
      const myProfileLabel = lang === 'en' ? 'My profile' : '个人主页';
      await page.getByRole('button', { name: myProfileLabel, exact: true }).click();
      await page.waitForSelector('text=they/them', { timeout: 5000 });
      // Verify Reviews and SpinPlays tabs render production Symfony DateTime objects cleanly without crashing!
      const revTabLabel = lang === 'en' ? 'Reviews' : '评论';
      await page.getByRole('tab', { name: revTabLabel }).click();
      await page.waitForSelector('text=Great groove!', { timeout: 5000 });
      await page.getByRole('tab', { name: 'SpinPlays' }).click();
      const watchLabel = lang === 'en' ? 'Watch video' : '观看视频';
      await page.waitForSelector(`text=${watchLabel}`, { timeout: 5000 });
      await assertLayoutAndA11y(page, `${lang}@profile-view`);
      const backLabel = lang === 'en' ? 'Back to chart browser' : '返回谱面浏览';
      await page.getByRole('button', { name: backLabel }).click();
      await page.waitForSelector('text=Hypernova Drift');

      // Open My Playlists -> View -> ChartOverlay
      await page.getByRole('button', { name: accountLabel }).click();
      const myPlLabel = lang === 'en' ? 'My playlists' : '我的歌单';
      await page.getByRole('button', { name: myPlLabel }).click();
      await page.waitForSelector('text=Warmup Essentials');
      const viewLabel = lang === 'en' ? 'View' : '查看';
      await page.getByRole('dialog').getByRole('button', { name: viewLabel, exact: true }).first().click();
      await page.getByTestId('chart-overlay').waitFor({ state: 'visible' });
      await assertLayoutAndA11y(page, `${lang}@chart-overlay`);
      await page.keyboard.press('Escape');

      await ctx.close();
    }

    // 2. Signed-out UX check: topbar sign-in button + clicking 0-review button opens clear sign-in guidance
    {
      const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, deviceScaleFactor: 1 });
      await ctx.addInitScript(buildMockInitScript('zh-CN', false));
      const page = await ctx.newPage();
      page.on('pageerror', (e) => errors.push(`[signed-out] pageerror: ${e.message}`));
      page.on('console', (msg) => {
        if (msg.type() === 'error') errors.push(`[signed-out] console.error: ${msg.text()}`);
      });
      const coverColors = {
        spinshare_0001aaaa: ['#6d28d9', '#ec4899', 'HD'],
        spinshare_0002bbbb: ['#0f766e', '#38bdf8', 'VM'],
        spinshare_0003cccc: ['#b91c1c', '#f59e0b', 'CO'],
        spinshare_0004dddd: ['#4338ca', '#a855f7', 'ME'],
        spinshare_0005eeee: ['#1d4ed8', '#14b8a6', 'SH'],
      };
      await page.route('https://**/*', (route) => {
        const reqUrl = route.request().url();
        if (/\/uploads\/audio\/spinshare_[a-f0-9]+_0\.(ogg|mp3)$/i.test(reqUrl)) {
          return route.fulfill({
            status: 200,
            contentType: 'audio/wav',
            headers: { 'Accept-Ranges': 'bytes', 'Content-Length': String(SILENT_WAV.length) },
            body: SILENT_WAV,
          });
        }
        const match = reqUrl.match(/\/uploads\/thumbnail\/(spinshare_[a-f0-9]+)\.jpg$/i);
        if (match && coverColors[match[1]]) {
          const [c1, c2, lbl] = coverColors[match[1]];
          const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="240" height="240" viewBox="0 0 240 240"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="${c1}"/><stop offset="100%" stop-color="${c2}"/></linearGradient></defs><rect width="240" height="240" fill="url(#g)"/><circle cx="120" cy="120" r="56" fill="none" stroke="rgba(255,255,255,0.28)" stroke-width="6"/><text x="120" y="132" text-anchor="middle" fill="#ffffff" font-family="Segoe UI,sans-serif" font-size="38" font-weight="700">${lbl}</text></svg>`;
          return route.fulfill({ status: 200, contentType: 'image/svg+xml', body: svg });
        }
        return route.abort();
      });
      await page.goto(url, { waitUntil: 'networkidle' });
      await page.waitForSelector('text=Velvet Midnight', { timeout: 10000 });
      await page.getByTestId('topbar-sign-in').waitFor({ state: 'visible' });
      // Song 1002 has 0 reviews and user is signed out: review button must still be clickable and explain how to post!
      await page.getByTestId('review-toggle-1002').click();
      await page.waitForSelector('text=登录 SpinShare 账号即可发表第一条评论', { timeout: 5000 });
      await assertLayoutAndA11y(page, 'zh-CN@signed-out-zero-review-popover');
      if (screenshotDir) {
        await page.screenshot({
          path: path.join(screenshotDir, 'signed-out-zero-review-zh-CN.png'),
          fullPage: false,
        });
      }
      await ctx.close();
    }

    // 3. First-launch focused onboarding sign-in -> inline error -> skip -> topbar modal -> native sign-in
    {
      const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, deviceScaleFactor: 1 });
      await ctx.addInitScript(buildMockInitScript('zh-CN', false, false));
      const page = await ctx.newPage();
      page.on('pageerror', (e) => errors.push(`[onboarding] pageerror: ${e.message}`));
      page.on('console', (msg) => {
        if (msg.type() === 'error') errors.push(`[onboarding] console.error: ${msg.text()}`);
      });
      await page.route('https://**/*', (route) => {
        const reqUrl = route.request().url();
        if (/\/uploads\/audio\/spinshare_[a-f0-9]+_0\.(ogg|mp3)$/i.test(reqUrl)) {
          return route.fulfill({
            status: 200,
            contentType: 'audio/wav',
            headers: { 'Accept-Ranges': 'bytes', 'Content-Length': String(SILENT_WAV.length) },
            body: SILENT_WAV,
          });
        }
        const match = reqUrl.match(/\/uploads\/thumbnail\/(spinshare_[a-f0-9]+)\.jpg$/i);
        if (match) {
          const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="240" height="240"><rect width="240" height="240" fill="#2d2238"/></svg>';
          return route.fulfill({ status: 200, contentType: 'image/svg+xml', body: svg });
        }
        return route.abort();
      });
      await page.goto(url, { waitUntil: 'networkidle' });
      await page.getByTestId('auth-onboarding').waitFor({ state: 'visible', timeout: 10000 });
      await assertLayoutAndA11y(page, 'zh-CN@auth-onboarding-1280');
      if (screenshotDir) {
        await page.screenshot({
          path: path.join(screenshotDir, 'auth-onboarding-zh-CN.png'),
          fullPage: false,
        });
      }
      await page.setViewportSize({ width: 680, height: 760 });
      await page.waitForTimeout(100);
      await assertLayoutAndA11y(page, 'zh-CN@auth-onboarding-680');
      await page.setViewportSize({ width: 1280, height: 800 });

      // Test typing into password field: verify stylesheet hides Edge native ::-ms-reveal and single toggle keeps focus
      await page.fill('#auth-username', 'NovaChart');
      await page.click('#auth-password');
      await page.keyboard.type('wrong', { delay: 10 });
      const hasMsRevealRule = await page.evaluate(() => {
        const inspect = (rules) => {
          for (const r of rules) {
            const text = r.cssText || '';
            if (text.includes('::-ms-reveal') && text.includes('display: none')) return true;
            if (r.cssRules && inspect(r.cssRules)) return true;
          }
          return false;
        };
        for (const sheet of Array.from(document.styleSheets)) {
          try {
            if (inspect(sheet.cssRules)) return true;
          } catch {}
        }
        return false;
      });
      if (!hasMsRevealRule) {
        throw new Error('[zh-CN@auth-onboarding] missing CSS rule hiding Edge native ::-ms-reveal');
      }
      if (screenshotDir) {
        await page.screenshot({
          path: path.join(screenshotDir, 'auth-password-typed-zh-CN.png'),
          fullPage: false,
        });
      }
      await page.getByTestId('auth-password-toggle').click();
      const afterReveal = await page.evaluate(() => ({
        type: document.getElementById('auth-password')?.getAttribute('type'),
        activeId: document.activeElement?.id,
      }));
      if (afterReveal.type !== 'text' || afterReveal.activeId !== 'auth-password') {
        throw new Error(`[zh-CN@auth-onboarding] unexpected password reveal state: ${JSON.stringify(afterReveal)}`);
      }
      await page.getByTestId('auth-password-toggle').click();
      const maskedType = await page.locator('#auth-password').getAttribute('type');
      if (maskedType !== 'password') {
        throw new Error(`[zh-CN@auth-onboarding] expected password toggle to restore input to password, got ${maskedType}`);
      }
      await page.getByTestId('auth-submit-btn').click();
      await page.waitForSelector('text=用户名或密码不正确', { timeout: 5000 });

      // Skip onboarding ("暂不登录") -> enters chart browser cleanly
      await page.getByTestId('auth-skip-btn').click();
      await page.getByTestId('auth-onboarding').waitFor({ state: 'hidden', timeout: 5000 });
      await page.getByTestId('topbar-sign-in').click();
      await page.getByTestId('auth-modal').waitFor({ state: 'visible', timeout: 5000 });
      await page.waitForFunction(() => {
        const img = document.querySelector('[data-testid="auth-modal"] img');
        return Boolean(img && img.complete && img.naturalWidth > 0);
      }, { timeout: 5000 });
      await assertLayoutAndA11y(page, 'zh-CN@auth-modal');
      if (screenshotDir) {
        await page.screenshot({
          path: path.join(screenshotDir, 'auth-modal-zh-CN.png'),
          fullPage: false,
        });
      }

      // Sign in natively from centered modal -> account chip appears immediately
      await page.fill('#auth-username', 'NovaChart');
      await page.fill('#auth-password', 'valid-pass');
      await page.getByTestId('auth-submit-btn').click();
      await page.getByTestId('account-chip').waitFor({ state: 'visible', timeout: 5000 });
      await ctx.close();
    }

    if (errors.length > 0) {
      throw new Error(`Console/Page errors occurred:\n${errors.join('\n')}`);
    }
    console.log('E2E verification PASSED across all 4 viewports x 2 locales + full interactive workflows!');
  } finally {
    await browser.close();
    server.close();
  }
}

run().catch((err) => {
  console.error(err);
  process.exit(1);
});
