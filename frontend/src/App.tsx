import { useEffect, useLayoutEffect, useMemo, useRef } from 'react';
import {
  getBridge,
  type CatalogProgress,
  type Config,
  type HostDialog,
  type JobSnapshot,
  type SessionStatus,
  type WindowState,
} from './lib/bridge';
import { computeFilteredResults } from './lib/filtering';
import { translate } from './i18n';
import { mapSyncErrorKey } from './lib/upstreamErrors';
import { useAppStore, useT } from './stores/appStore';
import { useCatalogStore } from './stores/catalogStore';
import { useFilterStore } from './stores/filterStore';
import { useInstallStore } from './stores/installStore';
import { usePlayerStore } from './stores/playerStore';
import { useSessionStore } from './stores/sessionStore';
import { TitleBar } from './components/TitleBar';
import { FilterBar } from './components/FilterBar';
import { SearchToolbar } from './components/SearchToolbar';
import { ChartList } from './components/ChartList';
import { UserProfileView } from './components/UserProfileView';
import { ChartOverlay } from './components/ChartOverlay';
import { MyPlaylistsDialog, PlaylistSyncDialog } from './components/PlaylistPopover';
import { UploadDialog } from './components/UploadDialog';
import { SettingsDialog } from './components/SettingsDialog';
import { AuthModal } from './components/AuthModal';
import { StartupSyncModal, SyncToastBanner } from './components/StartupSyncModal';
import { DeleteDifferentDialog, DirectoryConfirmDialog, HostConfirmDialog, QueueDock } from './components/QueueDock';
import { Footer } from './components/Footer';
import styles from './App.module.css';

const NOTIF_FOCUS_REFRESH_MS = 5 * 60 * 1000;
const NOTIF_VISIBLE_POLL_MS = 10 * 60 * 1000;

const NON_TEXT_INPUT_TYPES = new Set([
  'button',
  'submit',
  'reset',
  'checkbox',
  'radio',
  'range',
  'file',
  'color',
  'image',
]);

function isTextEditingElement(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  if (target.tagName === 'TEXTAREA') return true;
  if (target.tagName === 'INPUT') {
    const inputType = ((target as HTMLInputElement).type || 'text').toLowerCase();
    return !NON_TEXT_INPUT_TYPES.has(inputType);
  }
  return false;
}

const INTERACTIVE_KEYBOARD_SELECTOR =
  'button, a[href], input, select, [role="button"], [role="switch"], [role="checkbox"], [role="radio"], [role="combobox"], [role="menuitem"], [role="option"], [role="grid"], [role="slider"], [role="tab"]';

function isNativeKeyboardControl(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.closest(INTERACTIVE_KEYBOARD_SELECTOR)) {
    return true;
  }
  return false;
}

export function App() {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const settingsOpen = useAppStore((s) => s.settingsOpen);
  const authModalOpen = useAppStore((s) => s.authModalOpen);
  const onboardingAuthActive = useAppStore((s) => s.onboardingAuthActive);
  const playlistsOpen = useAppStore((s) => s.playlistsOpen);
  const uploadOpen = useAppStore((s) => s.uploadOpen);
  const syncPlaylistId = useAppStore((s) => s.syncPlaylistId);
  const profileUserId = useAppStore((s) => s.profileUserId);
  const chartOverlay = useAppStore((s) => s.chartOverlay);
  const hostDialog = useAppStore((s) => s.hostDialog);

  const charts = useCatalogStore((s) => s.charts);
  const startupOpen = useCatalogStore((s) => s.startupOpen);

  const applied = useFilterStore((s) => s.applied);
  const searchQuery = useFilterStore((s) => s.searchQuery);
  const searchScopes = useFilterStore((s) => s.searchScopes);
  const selectedTags = useFilterStore((s) => s.selectedTags);
  const installFilter = useFilterStore((s) => s.installFilter);
  const sortBy = useFilterStore((s) => s.sortBy);
  const sortDir = useFilterStore((s) => s.sortDir);
  const uploaderNames = useFilterStore((s) => s.uploaderNames);

  const presenceMap = useInstallStore((s) => s.presenceMap);
  const confirmChart = useInstallStore((s) => s.confirmChart);
  const confirmCallback = useInstallStore((s) => s.confirmCallback);
  const confirmDeleteChart = useInstallStore((s) => s.confirmDeleteChart);

  const modalOpen =
    settingsOpen ||
    authModalOpen ||
    onboardingAuthActive ||
    playlistsOpen ||
    uploadOpen ||
    syncPlaylistId !== null ||
    chartOverlay !== null ||
    hostDialog !== null ||
    startupOpen ||
    confirmChart !== null ||
    confirmCallback !== null ||
    confirmDeleteChart !== null;

  const modalOpenRef = useRef(modalOpen);
  modalOpenRef.current = modalOpen;

  // Compute filtered & sorted chart results reactively from local cache only (zero network scraping).
  const { filtered, tagCandidates, unknownExcluded, hiddenInstallByBaseCriteria } = useMemo(
    () =>
      computeFilteredResults(charts, {
        criteria: applied,
        searchQuery,
        searchScopes,
        selectedTags,
        installFilter,
        sortBy,
        sortDir,
        locale,
        presenceMap,
        uploaderNames,
      }),
    [
      charts,
      applied,
      searchQuery,
      searchScopes,
      selectedTags,
      installFilter,
      sortBy,
      sortDir,
      locale,
      presenceMap,
      uploaderNames,
    ],
  );

  // Initial bootstrap + Wails event subscriptions.
  useEffect(() => {
    let disposed = false;
    let lastFocusRefreshAt = 0;
    let focusRefreshTimer: number | null = null;
    const bridge = getBridge();

    const triggerFocusRefresh = () => {
      if (disposed) return;
      if (useInstallStore.getState().activeJobsCount === 0 && useCatalogStore.getState().charts.length > 0) {
        void useInstallStore.getState().refreshIndex({ silent: true });
      }
    };

    const unsubs = [
      bridge.onEvent('catalog:progress', (data) => {
        if (data && typeof data === 'object') {
          useCatalogStore.getState().setProgress(data as CatalogProgress);
        }
      }),
      bridge.onEvent('catalog:updated', () => {
        void useCatalogStore
          .getState()
          .loadFromBackend()
          .then(() => {
            if (disposed) return;
            usePlayerStore.getState().reconcileCatalog(useCatalogStore.getState().byId);
            void useInstallStore.getState().refreshIndex({ silent: true });
          });
      }),
      bridge.onEvent('job:updated', (data) => {
        if (data && typeof data === 'object') {
          useInstallStore.getState().applyJobUpdate(data as JobSnapshot);
        }
      }),
      bridge.onEvent('session:updated', (data) => {
        if (data && typeof data === 'object') {
          const prev = useSessionStore.getState().status;
          const next = data as SessionStatus;
          useSessionStore.getState().setSessionStatus(next);
          if (next.connected) {
            useAppStore.getState().closeAuthModal();
            useAppStore.getState().setOnboardingAuthActive(false);
          } else if (next.needsReauth && !prev.needsReauth) {
            const loc = useAppStore.getState().locale;
            useCatalogStore.getState().showToast('error', translate(loc, 'auth.reauthNotice'));
          }
        }
      }),
      bridge.onEvent('window:state', (data) => {
        if (data && typeof data === 'object') {
          useAppStore.getState().setWindowState(data as WindowState);
        }
      }),
      bridge.onEvent('window:focus', () => {
        const now = Date.now();
        const elapsed = now - lastFocusRefreshAt;
        if (elapsed >= 400) {
          lastFocusRefreshAt = now;
          if (focusRefreshTimer !== null) {
            window.clearTimeout(focusRefreshTimer);
            focusRefreshTimer = null;
          }
          triggerFocusRefresh();
        } else if (focusRefreshTimer === null) {
          focusRefreshTimer = window.setTimeout(() => {
            focusRefreshTimer = null;
            lastFocusRefreshAt = Date.now();
            triggerFocusRefresh();
          }, 400 - elapsed);
        }
        void useSessionStore.getState().maybeRefreshNotifications(NOTIF_FOCUS_REFRESH_MS, true);
      }),
      bridge.onEvent('app:dialog', (data) => {
        useAppStore.getState().setHostDialog((data as HostDialog | null) ?? null);
      }),
      bridge.onEvent('app:exiting', (data) => {
        useAppStore.getState().setExiting(Boolean(data));
      }),
      bridge.onEvent('config:updated', (data) => {
        if (data && typeof data === 'object') {
          useAppStore.getState().setConfig(data as Config);
        }
      }),
    ];

    void (async () => {
      try {
        const boot = await bridge.getBootstrap();
        if (disposed) return;

        useAppStore.getState().setFromBootstrap({
          version: boot.version,
          config: boot.config,
          targetDir: boot.targetDir,
          defaultGameDir: boot.defaultGameDir,
          window: boot.window,
          pendingDialog: boot.pendingDialog,
          sessionConnected: boot.session.connected,
          sessionAutoRenewing: boot.session.autoRenewing,
        });
        usePlayerStore.getState().initVolume(boot.config.playerVolume);
        useCatalogStore.getState().setStatus(boot.catalogStatus);
        useSessionStore.getState().setSessionStatus(boot.session);
        useInstallStore.getState().applyActivity(boot.activity);

        if (boot.session.needsReauth) {
          const loc = useAppStore.getState().locale;
          useCatalogStore.getState().showToast('error', translate(loc, 'auth.reauthNotice'));
        }

        if (boot.catalogStatus.hasData) {
          await useCatalogStore.getState().loadFromBackend();
          if (disposed) return;
          void useInstallStore.getState().refreshIndex();

          if (boot.catalogStatus.stale) {
            // Instant startup with cached charts + non-blocking background refresh.
            void useCatalogStore
              .getState()
              .syncAutomatic(false)
              .then((res) => {
                if (disposed) return;
                const loc = useAppStore.getState().locale;
                if (res.outcome === 'updated') {
                  usePlayerStore.getState().reconcileCatalog(useCatalogStore.getState().byId);
                  void useInstallStore.getState().refreshIndex({ silent: true });
                  useCatalogStore.getState().showToast(
                    'success',
                    translate(loc, 'sync.toastUpdated', { count: res.status.chartCount }),
                  );
                } else if (res.outcome === 'failed') {
                  useCatalogStore.getState().showToast(
                    'error',
                    translate(loc, 'sync.toastFailed', {
                      reason: translate(loc, mapSyncErrorKey(res.errorCode || '')),
                    }),
                  );
                }
              })
              .catch(() => {});
          }
        } else {
          await useCatalogStore.getState().runStartupSync();
          if (disposed) return;
          if (useCatalogStore.getState().charts.length > 0) {
            usePlayerStore.getState().reconcileCatalog(useCatalogStore.getState().byId);
            void useInstallStore.getState().refreshIndex();
          }
        }

        if (boot.config.autoUpdateCharts && useCatalogStore.getState().charts.length > 0) {
          void bridge.runAutoUpdate().catch(() => {});
        }
      } catch {
        // Ignore bootstrap rejection in detached environments.
      }
    })();

    return () => {
      disposed = true;
      if (focusRefreshTimer !== null) {
        window.clearTimeout(focusRefreshTimer);
        focusRefreshTimer = null;
      }
      for (const unsub of unsubs) {
        try {
          unsub();
        } catch {
          // ignore
        }
      }
    };
  }, []);

  // Scroll to top when entering a user profile; restore previous scroll position on return.
  const prevProfileRef = useRef<number | null>(null);
  useLayoutEffect(() => {
    const prev = prevProfileRef.current;
    prevProfileRef.current = profileUserId;
    if (profileUserId !== null) {
      window.scrollTo({ top: 0, behavior: 'auto' });
    } else if (prev !== null) {
      const targetY = useAppStore.getState().savedScrollY;
      window.scrollTo({ top: targetY, behavior: 'auto' });
      const raf = window.requestAnimationFrame(() => {
        window.scrollTo({ top: targetY, behavior: 'auto' });
      });
      return () => window.cancelAnimationFrame(raf);
    }
  }, [profileUserId]);

  // Global desktop-native keyboard control (capture phase) + clear residual non-text control focus + hidden pause.
  useEffect(() => {
    const clearResidualControlFocus = (target: EventTarget | null) => {
      if (isTextEditingElement(target)) return;
      if (target instanceof HTMLElement && target.closest('select')) return;
      window.setTimeout(() => {
        const active = document.activeElement;
        if (
          active instanceof HTMLElement &&
          active !== document.body &&
          active !== document.documentElement &&
          !isTextEditingElement(active) &&
          active.tagName !== 'SELECT' &&
          !active.closest('[role="listbox"]')
        ) {
          active.blur();
        }
      }, 0);
    };

    const onPointerUp = (e: PointerEvent) => {
      if (e.pointerType && e.pointerType !== 'mouse') return;
      clearResidualControlFocus(e.target);
    };

    const onKeyDown = (e: KeyboardEvent) => {
      if (modalOpenRef.current) return;
      if (e.ctrlKey || e.metaKey || e.altKey || e.isComposing) return;
      // Yield keyboard control while typing or actively operating native select/grid/slider/tab controls.
      if (
        isTextEditingElement(e.target) ||
        isTextEditingElement(document.activeElement) ||
        isNativeKeyboardControl(e.target) ||
        isNativeKeyboardControl(document.activeElement)
      ) {
        return;
      }
      if (document.querySelector('[role="listbox"][data-state="open"]')) return;

      const player = usePlayerStore.getState();
      const hasActiveTrack = Boolean(player.track && player.status !== 'idle' && player.status !== 'error');
      if (!hasActiveTrack) return;

      if (e.code === 'Space') {
        e.preventDefault();
        e.stopPropagation();
        if (!e.repeat) {
          player.togglePlayPause(true);
        }
      } else if (e.code === 'ArrowLeft') {
        e.preventDefault();
        e.stopPropagation();
        player.seekRelative(-5);
      } else if (e.code === 'ArrowRight') {
        e.preventDefault();
        e.stopPropagation();
        player.seekRelative(5);
      }
    };

    const onVisibility = () => {
      if (document.hidden) {
        usePlayerStore.getState().pauseForHidden();
      } else {
        void useSessionStore.getState().maybeRefreshNotifications(NOTIF_FOCUS_REFRESH_MS, true);
      }
    };

    const onPageHide = () => {
      usePlayerStore.getState().pauseForHidden();
    };

    document.addEventListener('pointerup', onPointerUp, true);
    window.addEventListener('keydown', onKeyDown, true);
    document.addEventListener('visibilitychange', onVisibility);
    window.addEventListener('pagehide', onPageHide);
    return () => {
      document.removeEventListener('pointerup', onPointerUp, true);
      window.removeEventListener('keydown', onKeyDown, true);
      document.removeEventListener('visibilitychange', onVisibility);
      window.removeEventListener('pagehide', onPageHide);
    };
  }, []);

  // Polite visible-window notification check (every 10 minutes, never while hidden/minimized).
  useEffect(() => {
    const id = window.setInterval(() => {
      if (!document.hidden) {
        void useSessionStore.getState().maybeRefreshNotifications(NOTIF_VISIBLE_POLL_MS, true);
      }
    }, NOTIF_VISIBLE_POLL_MS);
    return () => window.clearInterval(id);
  }, []);

  // Scroll performance isolation class (`html.is-scrolling`).
  useEffect(() => {
    let timer: number | null = null;
    const onScroll = () => {
      document.documentElement.classList.add('is-scrolling');
      if (timer !== null) window.clearTimeout(timer);
      timer = window.setTimeout(() => {
        document.documentElement.classList.remove('is-scrolling');
      }, 140);
    };
    window.addEventListener('scroll', onScroll, { passive: true });
    return () => {
      window.removeEventListener('scroll', onScroll);
      if (timer !== null) window.clearTimeout(timer);
      document.documentElement.classList.remove('is-scrolling');
    };
  }, []);

  // Shared 60s manual review refresh countdown ticker.
  useEffect(() => {
    const id = window.setInterval(() => {
      useSessionStore.getState().tickCooldown();
    }, 1000);
    return () => window.clearInterval(id);
  }, []);

  return (
    <div className={styles.shell}>
      <TitleBar modalOpen={modalOpen} />

      <main className={styles.main} aria-label={t('app.browseHeading')}>
        {profileUserId !== null ? (
          <UserProfileView key={profileUserId} userId={profileUserId} />
        ) : (
          <>
            <FilterBar />
            <SearchToolbar
              totalResults={filtered.length}
              tagCandidates={tagCandidates}
              unknownExcluded={unknownExcluded}
              hiddenInstallByBaseCriteria={hiddenInstallByBaseCriteria}
            />
            <ChartList charts={filtered} />
          </>
        )}
      </main>

      <Footer />

      {/* Overlays, Modals, Floating Dock & Toasts */}
      <ChartOverlay />
      <MyPlaylistsDialog />
      <PlaylistSyncDialog />
      <UploadDialog />
      <SettingsDialog />
      <AuthModal />
      <DirectoryConfirmDialog />
      <DeleteDifferentDialog />
      <HostConfirmDialog />
      <StartupSyncModal />
      <QueueDock />
      <SyncToastBanner />
    </div>
  );
}
export default App;
