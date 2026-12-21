import { describe, expect, it, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { setBridgeOverride, type BridgeAPI } from '../lib/bridge';
import { App } from '../App';
import { useAppStore } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useFilterStore, DEFAULT_CRITERIA } from '../stores/filterStore';
import { useInstallStore } from '../stores/installStore';
import { useSessionStore } from '../stores/sessionStore';

function resetStores() {
  useAppStore.setState({
    bootstrapped: false,
    version: '3.0.1',
    config: null,
    locale: 'en',
    targetDir: '',
    defaultGameDir: '',
    settingsOpen: false,
    authModalOpen: false,
    onboardingAuthActive: false,
    playlistsOpen: false,
    uploadOpen: false,
    syncPlaylistId: null,
    profileUserId: null,
    chartOverlay: null,
    hostDialog: null,
    exiting: false,
  });
  useCatalogStore.setState({
    charts: [],
    byId: {},
    byRef: {},
    status: null,
    syncing: false,
    startupOpen: false,
    toast: null,
  });
  useFilterStore.setState({
    draft: { ...DEFAULT_CRITERIA, difficulties: [4], datePreset: 'all' },
    applied: { ...DEFAULT_CRITERIA, difficulties: [4], datePreset: 'all' },
    searchQuery: '',
    selectedTags: [],
    installFilter: 'all',
    sortBy: 'date',
    sortDir: 'desc',
    pageSize: 20,
    page: 1,
    expandAllReviews: false,
  });
  useInstallStore.setState({
    presenceMap: {},
    localHashes: {},
    indexLoaded: false,
    indexing: false,
    jobsById: {},
    activeJobBySong: {},
    activeJobsCount: 0,
    confirmChart: null,
    confirmCallback: null,
    confirmDeleteChart: null,
  });
  useSessionStore.setState({
    status: {
      connected: false,
      userId: 0,
      username: '',
      loginActive: false,
      webLoginActive: false,
      autoRenewEnabled: false,
      autoRenewing: false,
      savedUsername: '',
      needsReauth: false,
    },
    myPlaylists: [],
    notifications: [],
    unreadCount: 0,
    reviewsBySong: {},
    openReviewSongId: null,
  });
}

function createMockBridge(overrides: Partial<BridgeAPI> = {}): BridgeAPI {
  let cfg = {
    schemaVersion: 2,
    language: 'en',
    closeBehavior: 'ask',
    customDirectory: '',
    installDirectoryConfirmed: false,
    playerVolume: 0.8,
    playerShortcutHintShown: true,
    autoUpdateCharts: false,
    trayNoticeShown: false,
    loginPromptDismissed: true,
    revision: 'rev-1',
  };

  const mockCharts = [
    {
      id: 201,
      title: 'Starlight Velocity',
      subtitle: 'Club Edit',
      artist: 'Aurora',
      charter: 'Kaze',
      uploader: 12,
      fileReference: 'spinshare_1111aaaa',
      updateHash: 'md5hash201',
      uploadDate: '2026-12-13T10:00:00Z',
      views: 840,
      downloads: 320,
      hasXDDifficulty: true,
      XDDifficulty: 44,
      tags: ['Electronic', 'Dance'],
      description: 'Energetic synth chart',
    },
    {
      id: 202,
      title: 'Midnight Groove',
      subtitle: '',
      artist: 'Luna',
      charter: 'Sora',
      uploader: 13,
      fileReference: 'spinshare_2222bbbb',
      updateHash: 'md5hash202',
      uploadDate: '2026-12-11T08:00:00Z',
      views: 410,
      downloads: 180,
      hasXDDifficulty: true,
      XDDifficulty: 32,
      tags: ['Funk'],
      description: 'Groovy bassline',
    },
  ];

  const base: BridgeAPI = {
    getBootstrap: vi.fn(async () => ({
      version: '3.0.1',
      config: { ...cfg } as never,
      targetDir: 'C:\\Users\\Demo\\AppData\\LocalLow\\Super Spin Digital\\Spin Rhythm XD\\Custom',
      defaultGameDir: 'C:\\Users\\Demo\\AppData\\LocalLow\\Super Spin Digital\\Spin Rhythm XD\\Custom',
      catalogStatus: {
        hasData: true,
        stale: false,
        chartCount: mockCharts.length,
        retryAfterSeconds: 0,
        automaticRetryAfterSeconds: 0,
        progress: { inProgress: false, channel: '', phase: 'idle', bytesReceived: 0, contentLength: -1 },
      } as never,
      session: {
        connected: false,
        userId: 0,
        username: '',
        loginActive: false,
        webLoginActive: false,
        autoRenewEnabled: false,
        autoRenewing: false,
        savedUsername: '',
        needsReauth: false,
      } as never,
      activity: { activeJobs: 0, exiting: false, jobs: [] } as never,
      window: { customChrome: true, visible: true, maximized: false, minimized: false } as never,
      pendingDialog: null,
    })),
    setLanguage: vi.fn(async (lang: string) => {
      cfg = { ...cfg, language: lang };
      return { ...cfg } as never;
    }),
    setCloseBehavior: vi.fn(async (b: string) => {
      cfg = { ...cfg, closeBehavior: b };
      return { ...cfg } as never;
    }),
    setPlayerVolume: vi.fn(async (v: number) => {
      cfg = { ...cfg, playerVolume: v };
      return { ...cfg } as never;
    }),
    setPlayerShortcutHintShown: vi.fn(async () => ({ ...cfg } as never)),
    setAutoUpdateCharts: vi.fn(async (e: boolean) => {
      cfg = { ...cfg, autoUpdateCharts: e };
      return { ...cfg } as never;
    }),
    dismissLoginPrompt: vi.fn(async (d: boolean) => {
      cfg = { ...cfg, loginPromptDismissed: d };
      return { ...cfg } as never;
    }),
    chooseInstallDirectory: vi.fn(async () => ({ cancelled: true, config: { ...cfg } as never, targetDir: '' })),
    restoreDefaultDirectory: vi.fn(async () => ({ ...cfg } as never)),
    confirmInstallDirectory: vi.fn(async () => {
      cfg = { ...cfg, installDirectoryConfirmed: true };
      return { ...cfg } as never;
    }),
    windowAction: vi.fn(async () => {}),
    getWindowState: vi.fn(async () => ({ customChrome: true, visible: true, maximized: false, minimized: false } as never)),
    resolveDialog: vi.fn(async () => {}),
    openExternalURL: vi.fn(async () => {}),
    getCatalog: vi.fn(async () => ({
      status: {
        hasData: true,
        stale: false,
        chartCount: mockCharts.length,
        retryAfterSeconds: 0,
        automaticRetryAfterSeconds: 0,
        progress: { inProgress: false, channel: '', phase: 'idle', bytesReceived: 0, contentLength: -1 },
      } as never,
      charts: mockCharts as never,
    })),
    getCatalogStatus: vi.fn(async () => ({ hasData: true, stale: false, chartCount: 2 } as never)),
    syncCatalogManual: vi.fn(async () => ({ outcome: 'unchanged', status: { hasData: true, stale: false, chartCount: 2 } } as never)),
    syncCatalogAutomatic: vi.fn(async () => ({ outcome: 'fresh', status: { hasData: true, stale: false, chartCount: 2 } } as never)),
    submitInstall: vi.fn(async (songId: number, title: string) => ({
      id: `job-${songId}`,
      songId,
      title,
      state: 'queued',
      downloadedBytes: 0,
      totalBytes: 0,
      filesExtracted: 0,
      totalFiles: 0,
      createdAt: Date.now(),
      updatedAt: Date.now(),
    } as never)),
    getActivity: vi.fn(async () => ({ activeJobs: 0, exiting: false, jobs: [] } as never)),
    checkInstallations: vi.fn(async () => []),
    indexInstallations: vi.fn(async () => ({
      settingsRevision: 'rev-1',
      installations: [{ fileReference: 'spinshare_2222bbbb', updateHash: 'md5hash202' }],
    } as never)),
    deleteChart: vi.fn(async () => ({ settingsRevision: 'rev-1', songId: 202, deleted: true, filesDeleted: 2 } as never)),
    runAutoUpdate: vi.fn(async () => ({ checked: 0, queued: 0, skippedModified: 0 } as never)),
    resolvePreviewAudio: vi.fn(async () => ({ url: '/media/preview/' + 'a'.repeat(48) } as never)),
    getSessionStatus: vi.fn(async () => ({
      connected: false,
      userId: 0,
      username: '',
      loginActive: false,
      webLoginActive: false,
      autoRenewEnabled: false,
      autoRenewing: false,
      savedUsername: '',
      needsReauth: false,
    } as never)),
    loginWithPassword: vi.fn(async (username: string, _p: string, keep: boolean) => ({
      connected: true,
      userId: 42,
      username,
      loginActive: false,
      webLoginActive: false,
      autoRenewEnabled: keep,
      autoRenewing: false,
      savedUsername: keep ? username : '',
      needsReauth: false,
    } as never)),
    cancelLogin: vi.fn(async () => {}),
    focusWebLogin: vi.fn(async () => {}),
    startLogin: vi.fn(async () => {}),
    logout: vi.fn(async () => {}),
    getUser: vi.fn(async () => '{}'),
    searchUsers: vi.fn(async () => '[]'),
    getUserTab: vi.fn(async () => '[]'),
    getSongReviews: vi.fn(async () => ({ average: 100, reviews: [] } as never)),
    postReview: vi.fn(async () => ({ id: 1 } as never)),
    deleteReview: vi.fn(async () => {}),
    listMyPlaylists: vi.fn(async () => []),
    listUserPlaylists: vi.fn(async () => []),
    getPlaylistDetail: vi.fn(async () => ({ id: 1, title: '', description: '', cover: '', songIds: [] } as never)),
    createPlaylist: vi.fn(async () => ({ id: 1, title: '', songs: 0, cover: '' } as never)),
    deletePlaylist: vi.fn(async () => {}),
    removeSongFromPlaylist: vi.fn(async () => {}),
    setSongMembership: vi.fn(async () => {}),
    fetchNotifications: vi.fn(async () => ({ notifications: [], unread: 0 } as never)),
    clearNotification: vi.fn(async () => 0),
    clearAllNotifications: vi.fn(async () => 0),
    getUploadOptions: vi.fn(async () => ({ dlc: [], publication: [] } as never)),
    pickUploadZip: vi.fn(async () => ({ cancelled: true } as never)),
    uploadChart: vi.fn(async () => 1),
    updateChart: vi.fn(async () => {}),
    deleteOwnChart: vi.fn(async () => {}),
    onEvent: vi.fn(() => () => {}),
    ...overrides,
  };
  return base;
}

describe('App integration & UI invariants', () => {
  it('renders charts from local cache with zero native title attributes and gates first install on directory confirmation', async () => {
    resetStores();
    const mock = createMockBridge();
    setBridgeOverride(mock);
    const user = userEvent.setup();

    const { container } = render(<App />);

    await waitFor(() => {
      expect(screen.getByText('Starlight Velocity')).toBeInTheDocument();
      expect(screen.getByText('Midnight Groove')).toBeInTheDocument();
    });

    // Domain invariant: zero native HTML `title` tooltips anywhere in the rendered DOM.
    expect(container.querySelectorAll('[title]').length).toBe(0);

    // Every icon-only button must carry an accessible name.
    const buttons = Array.from(container.querySelectorAll('button'));
    for (const btn of buttons) {
      const name = (btn.getAttribute('aria-label') || btn.textContent || '').trim();
      expect(name.length, `button missing accessible name: ${btn.outerHTML}`).toBeGreaterThan(0);
    }

    // First install triggers DirectoryConfirmDialog before calling submitInstall.
    const installBtn = await screen.findByRole('button', { name: 'Download and install' });
    await user.click(installBtn);

    expect(await screen.findByText('Current chart install directory')).toBeInTheDocument();
    expect(mock.submitInstall).not.toHaveBeenCalled();

    const confirmBtn = screen.getByRole('button', { name: 'Confirm and continue' });
    await user.click(confirmBtn);

    await waitFor(() => {
      expect(mock.confirmInstallDirectory).toHaveBeenCalledTimes(1);
      expect(mock.submitInstall).toHaveBeenCalledTimes(1);
    });

    // Open Settings dialog & verify version + zero title attributes inside modal portals too.
    const settingsBtn = screen.getByRole('button', { name: 'Settings' });
    await user.click(settingsBtn);
    expect(await screen.findByText('SpinShare Browser v3.0.1')).toBeInTheDocument();
    expect(document.body.querySelectorAll('[title]').length).toBe(0);
  });

  it('opens immediately with stale cached charts and refreshes non-blockingly in the background', async () => {
    resetStores();
    let resolveSync!: (v: unknown) => void;
    const pendingSync = new Promise((r) => {
      resolveSync = r;
    });

    const base = createMockBridge();
    const bootVal = await base.getBootstrap();
    const mock = createMockBridge({
      getBootstrap: vi.fn(async () => ({
        ...bootVal,
        catalogStatus: { ...bootVal.catalogStatus, hasData: true, stale: true },
      })),
      syncCatalogAutomatic: vi.fn(() => pendingSync as never),
    });
    setBridgeOverride(mock);

    render(<App />);

    // Cached charts appear immediately with NO blocking startup sync modal!
    await waitFor(() => {
      expect(screen.getByText('Starlight Velocity')).toBeInTheDocument();
    });
    expect(screen.queryByRole('dialog', { name: 'Syncing chart library' })).not.toBeInTheDocument();
    expect(mock.syncCatalogAutomatic).toHaveBeenCalledWith(false);

    // Complete background sync -> toast reports updated chart count.
    resolveSync({
      outcome: 'updated',
      changed: true,
      status: { ...bootVal.catalogStatus, hasData: true, stale: false, chartCount: 2 },
    });
    expect(await screen.findByText('Chart library updated (2 charts)')).toBeInTheDocument();
  });

  it('shows the blocking startup sync modal only on first launch with no local cache', async () => {
    resetStores();
    const base = createMockBridge();
    const bootVal = await base.getBootstrap();
    const mock = createMockBridge({
      getBootstrap: vi.fn(async () => ({
        ...bootVal,
        catalogStatus: { ...bootVal.catalogStatus, hasData: false, stale: true, chartCount: 0 },
      })),
      syncCatalogAutomatic: vi.fn(
        () => new Promise(() => {}) as never, // keep in loading state to inspect modal
      ),
    });
    setBridgeOverride(mock);

    render(<App />);

    expect(await screen.findByRole('dialog', { name: 'Syncing chart library' })).toBeInTheDocument();
    expect(
      screen.getByText('Downloading the SpinShare chart library for local browsing'),
    ).toBeInTheDocument();
  });

  it('keeps 0-review buttons interactive with sign-in guidance and lets failed review loads retry immediately', async () => {
    resetStores();
    let failFirst = true;
    const mock = createMockBridge({
      getSongReviews: vi.fn(async (songId: number) => {
        if (songId === 201 && failFirst) {
          failFirst = false;
          throw new Error('network glitch');
        }
        if (songId === 201) {
          return {
            average: 100,
            reviews: [
              {
                id: 88,
                userId: 9,
                username: 'Tester',
                avatar: '',
                recommended: true,
                comment: 'Recovered review!',
                reviewDate: '2026-12-14',
              },
            ],
          } as never;
        }
        return { average: null, reviews: [] } as never;
      }),
    });
    setBridgeOverride(mock);
    const user = userEvent.setup();

    render(<App />);
    await screen.findByText('Starlight Velocity');

    // Wait for initial review background fetches to settle (201 errors with '!', 202 confirms '0').
    await waitFor(() => {
      expect(screen.getByTestId('review-toggle-201')).toHaveTextContent('!');
      expect(screen.getByTestId('review-toggle-202')).toHaveTextContent('0');
    });

    // Song 202 has 0 reviews and user is signed out: button must NOT be disabled!
    const zeroBtn = screen.getByTestId('review-toggle-202');
    expect(zeroBtn).not.toBeDisabled();
    await user.click(zeroBtn);
    expect(
      await screen.findByText('Sign in to SpinShare to write the first review'),
    ).toBeInTheDocument();

    // Switching directly to failed song 201's review button retries immediately and loads the review!
    await user.keyboard('{Escape}');
    const errBtn = screen.getByTestId('review-toggle-201');
    await user.click(errBtn);
    expect(await screen.findByText('Recovered review!')).toBeInTheDocument();
  });

  it('shows focused onboarding sign-in on first launch, handles errors, and supports Not now or direct sign-in', async () => {
    resetStores();
    const base = createMockBridge();
    const bootVal = await base.getBootstrap();
    let attempt = 0;
    const mock = createMockBridge({
      getBootstrap: vi.fn(async () => ({
        ...bootVal,
        config: { ...bootVal.config, loginPromptDismissed: false } as never,
      })),
      loginWithPassword: vi.fn(async (u: string, _p: string, keep: boolean) => {
        attempt++;
        if (attempt === 1) {
          throw new Error('invalid_credentials');
        }
        return {
          connected: true,
          userId: 42,
          username: u,
          loginActive: false,
          webLoginActive: false,
          autoRenewEnabled: keep,
          autoRenewing: false,
          savedUsername: keep ? u : '',
          needsReauth: false,
        } as never;
      }),
    });
    setBridgeOverride(mock);
    const user = userEvent.setup();

    render(<App />);

    // Focused onboarding screen appears automatically when not dismissed & signed out.
    expect(await screen.findByTestId('auth-onboarding')).toBeInTheDocument();
    expect(screen.getByTestId('auth-skip-btn')).toHaveTextContent('Not now');

    // Wrong password displays localized inline error cleanly.
    await user.type(screen.getByLabelText('Username'), 'NovaChart');
    await user.type(screen.getByLabelText('Password'), 'bad-pass');
    await user.click(screen.getByTestId('auth-submit-btn'));
    expect(await screen.findByText('Incorrect username or password')).toBeInTheDocument();

    // Correct password signs in, dismisses onboarding, and reveals main chart list!
    await user.clear(screen.getByLabelText('Password'));
    await user.type(screen.getByLabelText('Password'), 'good-pass');
    await user.click(screen.getByTestId('auth-submit-btn'));

    await waitFor(() => {
      expect(screen.queryByTestId('auth-onboarding')).not.toBeInTheDocument();
      expect(screen.getByTestId('account-chip')).toHaveTextContent('NovaChart');
    });
    expect(mock.loginWithPassword).toHaveBeenLastCalledWith('NovaChart', 'good-pass', true);
  });

  it('requires explicit confirmation to delete locally different charts and verifies observed localHash', async () => {
    resetStores();
    const localDiffHash = '0123456789abcdef0123456789abcdef';
    const mock = createMockBridge({
      indexInstallations: vi.fn(async (rev: string) => ({
        settingsRevision: rev,
        installations: [{ fileReference: 'spinshare_1111aaaa', updateHash: localDiffHash }],
      })),
      deleteChart: vi.fn(async (rev: string, songId: number) => ({
        settingsRevision: rev,
        songId,
        deleted: true,
        filesDeleted: 3,
      })),
    });
    setBridgeOverride(mock);
    const user = userEvent.setup();

    render(<App />);

    // Chart 201 has catalog hash 'md5hash201' != localDiffHash -> marked 'different', delete button visible.
    const deleteBtn = await screen.findByTestId('delete-btn-201');
    await user.click(deleteBtn);

    // Must NOT delete immediately; confirmation dialog must appear first.
    expect(mock.deleteChart).not.toHaveBeenCalled();
    expect(await screen.findByTestId('delete-different-dialog')).toBeInTheDocument();

    // Confirming calls backend deleteChart with the observed localHash (not catalog updateHash).
    await user.click(screen.getByTestId('confirm-delete-different-btn'));
    await waitFor(() => {
      expect(mock.deleteChart).toHaveBeenCalledWith('rev-1', 201, 'spinshare_1111aaaa', localDiffHash);
    });
    await waitFor(() => {
      expect(screen.queryByTestId('delete-btn-201')).not.toBeInTheDocument();
    });
  });
});
