import { create } from 'zustand';
import {
  generateRequestId,
  getBridge,
  type ActivitySnapshot,
  type JobSnapshot,
} from '../lib/bridge';
import type { ChartItem } from '../lib/chartModel';
import type { PresenceState } from '../lib/filtering';
import { useAppStore } from './appStore';
import { useCatalogStore } from './catalogStore';

interface InstallStoreState {
  presenceMap: Record<string, PresenceState>; // lowercase fileReference -> presence
  localHashes: Record<string, string>; // lowercase fileReference -> local MD5
  indexLoaded: boolean;
  indexing: boolean;
  backgroundRefreshing: boolean;
  indexError: string | null;

  jobsById: Record<string, JobSnapshot>;
  activeJobBySong: Record<number, JobSnapshot>;
  lastErrorBySong: Record<number, { code: string; message: string }>;
  deletingBySong: Record<number, boolean>;
  deleteErrorBySong: Record<number, string>;
  activeJobsCount: number;

  // First-time directory confirmation gate
  confirmChart: ChartItem | null;
  confirmCallback: (() => void) | null;
  // Explicit confirmation gate before deleting locally modified/outdated charts
  confirmDeleteChart: ChartItem | null;

  // Actions
  applyActivity: (snap: ActivitySnapshot) => void;
  applyJobUpdate: (job: JobSnapshot) => void;
  refreshIndex: (options?: { silent?: boolean }) => Promise<boolean>;
  invalidateAllPresence: () => void;
  checkSingleChart: (chart: ChartItem) => Promise<PresenceState>;
  requestInstall: (chart: ChartItem) => Promise<JobSnapshot | null>;
  requireDirectoryConfirmation: (onConfirmed: () => void) => boolean;
  closeDirConfirm: () => void;
  confirmDirAndResume: () => Promise<void>;
  requestDeleteChart: (chart: ChartItem) => Promise<boolean>;
  closeDeleteConfirm: () => void;
  confirmDeleteDifferentChart: () => Promise<boolean>;
  deleteChart: (chart: ChartItem, expectedHash?: string) => Promise<boolean>;
}

function isJobActive(state: string): boolean {
  return state === 'queued' || state === 'downloading' || state === 'validating' || state === 'extracting';
}

function isJobTerminal(state: string): boolean {
  return state === 'complete' || state === 'error';
}

function shouldIgnoreJobSnapshot(prev: JobSnapshot | undefined, next: JobSnapshot): boolean {
  if (!prev) return false;
  if (typeof prev.seq === 'number' && typeof next.seq === 'number' && next.seq < prev.seq) {
    return true;
  }
  if (isJobTerminal(prev.state) && isJobActive(next.state)) {
    return true;
  }
  return false;
}

let indexToken = 0;
let inFlightIndex: Promise<boolean> | null = null;
let inFlightMeta: { token: number; rev: string; chartsRef: ChartItem[] } | null = null;
let queuedRefresh: { silent: boolean } | null = null;
let pendingNextPromise: Promise<boolean> | null = null;

export const useInstallStore = create<InstallStoreState>((set, get) => {
  const runRefreshIndex = async (
    options?: { silent?: boolean },
    retriedSettings = false,
  ): Promise<boolean> => {
    const rev = useAppStore.getState().config?.revision;
    if (!rev) return false;
    if (get().activeJobsCount > 0) return false;

    const silent = Boolean(options?.silent) || get().indexLoaded;
    const chartsRef = useCatalogStore.getState().charts;

    if (inFlightIndex && inFlightMeta) {
      if (
        inFlightMeta.token === indexToken &&
        inFlightMeta.rev === rev &&
        inFlightMeta.chartsRef === chartsRef
      ) {
        return inFlightIndex;
      }
      queuedRefresh = {
        silent: queuedRefresh ? queuedRefresh.silent && silent : silent,
      };
      if (!pendingNextPromise) {
        pendingNextPromise = inFlightIndex
          .catch(() => false)
          .then(() => {
            const nextOpts = queuedRefresh;
            queuedRefresh = null;
            pendingNextPromise = null;
            if (!nextOpts) return false;
            return runRefreshIndex(nextOpts, false);
          });
      }
      return pendingNextPromise;
    }

    const myToken = ++indexToken;
    let shouldRetrySettings = false;
    const task = (async (): Promise<boolean> => {
      if (!silent && !get().indexLoaded) {
        set({ indexing: true, backgroundRefreshing: true });
      } else {
        set({ backgroundRefreshing: true });
      }
      try {
        const res = await getBridge().indexInstallations(rev);
        if (myToken !== indexToken || useAppStore.getState().config?.revision !== rev) {
          if (myToken === indexToken) {
            set({ indexing: false, backgroundRefreshing: false });
          }
          return false;
        }
        const localMap: Record<string, string> = {};
        for (const item of res.installations ?? []) {
          localMap[item.fileReference.toLowerCase()] = item.updateHash.toLowerCase();
        }
        const catalogCharts = useCatalogStore.getState().charts;
        const presence: Record<string, PresenceState> = {};
        for (const ch of catalogCharts) {
          const ref = ch.fileReference.toLowerCase();
          if (!ref || !ch.updateHash) continue;
          const localHash = localMap[ref];
          if (!localHash) {
            presence[ref] = 'missing';
          } else if (localHash === ch.updateHash.toLowerCase()) {
            presence[ref] = 'installed';
          } else {
            presence[ref] = 'different';
          }
        }
        set({
          presenceMap: presence,
          localHashes: localMap,
          indexLoaded: true,
          indexing: false,
          backgroundRefreshing: false,
          indexError: null,
        });
        return true;
      } catch (err) {
        if (myToken !== indexToken) return false;
        const msg = err instanceof Error ? err.message : String(err);
        const lower = msg.toLowerCase();
        if (lower.includes('installer_busy')) {
          set({ indexing: false, backgroundRefreshing: false });
          return false;
        }
        if (lower.includes('settings_changed') && !retriedSettings) {
          set({ indexing: false, backgroundRefreshing: false });
          shouldRetrySettings = true;
          return false;
        }
        // Preserve last confirmed presenceMap on error (never disguise read errors as "missing"!).
        set({
          indexing: false,
          backgroundRefreshing: false,
          indexError: msg,
        });
        return false;
      }
    })();

    inFlightIndex = task;
    inFlightMeta = { token: myToken, rev, chartsRef };
    let ok = false;
    try {
      ok = await task;
    } finally {
      if (inFlightIndex === task) {
        inFlightIndex = null;
        inFlightMeta = null;
      }
    }

    if (shouldRetrySettings && myToken === indexToken) {
      const reloaded = await useAppStore.getState().reloadBootstrapConfig();
      if (reloaded && myToken === indexToken) {
        return runRefreshIndex({ silent: true }, true);
      }
    }
    return ok;
  };

  return {
  presenceMap: {},
  localHashes: {},
  indexLoaded: false,
  indexing: false,
  backgroundRefreshing: false,
  indexError: null,

  jobsById: {},
  activeJobBySong: {},
  lastErrorBySong: {},
  deletingBySong: {},
  deleteErrorBySong: {},
  activeJobsCount: 0,

  confirmChart: null,
  confirmCallback: null,
  confirmDeleteChart: null,

  applyActivity: (snap) => {
    set((s) => {
      const jobsById: Record<string, JobSnapshot> = {};
      const activeBySong: Record<number, JobSnapshot> = {};
      for (const j of snap.jobs ?? []) {
        const prev = s.jobsById[j.id];
        const chosen = shouldIgnoreJobSnapshot(prev, j) && prev ? prev : j;
        jobsById[chosen.id] = chosen;
        if (isJobActive(chosen.state)) {
          activeBySong[chosen.songId] = chosen;
        }
      }
      return {
        jobsById,
        activeJobBySong: activeBySong,
        activeJobsCount: Object.keys(activeBySong).length,
      };
    });
  },

  applyJobUpdate: (job) => {
    const prev = get().jobsById[job.id];
    if (shouldIgnoreJobSnapshot(prev, job)) {
      return;
    }

    set((s) => {
      const curPrev = s.jobsById[job.id];
      if (shouldIgnoreJobSnapshot(curPrev, job)) {
        return s;
      }
      const nextById = { ...s.jobsById, [job.id]: job };
      const nextActive = { ...s.activeJobBySong };
      const nextErrors = { ...s.lastErrorBySong };
      if (isJobActive(job.state)) {
        nextActive[job.songId] = job;
        delete nextErrors[job.songId];
      } else {
        if (nextActive[job.songId]?.id === job.id) {
          delete nextActive[job.songId];
        }
        if (job.state === 'error') {
          nextErrors[job.songId] = {
            code: job.errorCode || 'install_failed',
            message: job.errorMessage || 'Install failed',
          };
        } else if (job.state === 'complete') {
          delete nextErrors[job.songId];
        }
      }
      return {
        jobsById: nextById,
        activeJobBySong: nextActive,
        lastErrorBySong: nextErrors,
        activeJobsCount: Object.keys(nextActive).length,
      };
    });

    if (job.state === 'complete' && prev?.state !== 'complete') {
      const chart = useCatalogStore.getState().byId[job.songId];
      if (chart) {
        void get()
          .checkSingleChart(chart)
          .then((res) => {
            if (res === 'different') {
              // Trigger afterInstall coalesced catalog reconciliation (v2.1.1 invariant).
              void useCatalogStore.getState().syncAutomatic(true);
            }
          });
      }
    }
  },

  invalidateAllPresence: () => {
    indexToken++;
    set({
      presenceMap: {},
      localHashes: {},
      indexLoaded: false,
      indexing: false,
      backgroundRefreshing: false,
      indexError: null,
    });
  },

  refreshIndex: (options) => runRefreshIndex(options, false),

  checkSingleChart: async (chart) => {
    const rev = useAppStore.getState().config?.revision;
    const ref = chart.fileReference.toLowerCase();
    if (!rev || !ref || !chart.updateHash) return 'unknown';
    try {
      const results = await getBridge().checkInstallations(rev, [
        { songId: chart.id, fileReference: ref, updateHash: chart.updateHash },
      ]);
      if (useAppStore.getState().config?.revision !== rev) return 'unknown';
      const item = results[0];
      if (!item) return 'unknown';
      const st: PresenceState =
        item.installed === 'installed' || item.installed === 'missing' || item.installed === 'different'
          ? item.installed
          : 'unknown';
      const nextHash = item.localHash ? item.localHash.toLowerCase() : '';
      set((s) => {
        const nextHashes = { ...s.localHashes };
        if (st === 'missing' || !nextHash) {
          delete nextHashes[ref];
        } else {
          nextHashes[ref] = nextHash;
        }
        return {
          presenceMap: { ...s.presenceMap, [ref]: st },
          localHashes: nextHashes,
        };
      });
      return st;
    } catch {
      void get().refreshIndex({ silent: true });
      return 'unknown';
    }
  },

  requireDirectoryConfirmation: (onConfirmed) => {
    const cfg = useAppStore.getState().config;
    if (cfg?.installDirectoryConfirmed) {
      return true;
    }
    set({ confirmChart: null, confirmCallback: onConfirmed });
    return false;
  },

  requestInstall: async (chart) => {
    const app = useAppStore.getState();
    const cfg = app.config;
    if (!cfg) return null;
    if (Object.values(get().deletingBySong).some(Boolean)) return null;

    if (!cfg.installDirectoryConfirmed) {
      set({ confirmChart: chart, confirmCallback: null });
      return null;
    }

    const reqId = generateRequestId();
    try {
      const job = await getBridge().submitInstall(chart.id, chart.title, reqId, cfg.revision);
      get().applyJobUpdate(job);
      return job;
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      if (msg.includes('directory_confirmation_required')) {
        set({ confirmChart: chart, confirmCallback: null });
        return null;
      }
      set((s) => ({
        lastErrorBySong: {
          ...s.lastErrorBySong,
          [chart.id]: { code: 'submit_failed', message: msg },
        },
      }));
      return null;
    }
  },

  closeDirConfirm: () => set({ confirmChart: null, confirmCallback: null }),

  confirmDirAndResume: async () => {
    const { confirmChart, confirmCallback } = get();
    await useAppStore.getState().confirmInstallDirectory();
    set({ confirmChart: null, confirmCallback: null });
    if (confirmChart) {
      await get().requestInstall(confirmChart);
    } else if (confirmCallback) {
      confirmCallback();
    }
  },

  requestDeleteChart: async (chart) => {
    const ref = chart.fileReference.toLowerCase();
    if (!ref) return false;
    const state = get();
    if (state.activeJobsCount > 0 || state.deletingBySong[chart.id]) return false;
    const presence = state.presenceMap[ref];
    if (presence === 'installed') {
      return state.deleteChart(chart, chart.updateHash);
    }
    if (presence === 'different' && state.localHashes[ref]) {
      set({ confirmDeleteChart: chart });
      return false;
    }
    return false;
  },

  closeDeleteConfirm: () => set({ confirmDeleteChart: null }),

  confirmDeleteDifferentChart: async () => {
    const chart = get().confirmDeleteChart;
    if (!chart) return false;
    const ref = chart.fileReference.toLowerCase();
    const localHash = get().localHashes[ref];
    set({ confirmDeleteChart: null });
    if (!localHash) {
      void get().checkSingleChart(chart);
      return false;
    }
    return get().deleteChart(chart, localHash);
  },

  deleteChart: async (chart, expectedHash) => {
    const cfg = useAppStore.getState().config;
    const ref = chart.fileReference.toLowerCase();
    const hashToVerify = (expectedHash || chart.updateHash || '').toLowerCase();
    if (!cfg || !ref || !hashToVerify) return false;
    if (get().activeJobsCount > 0 || get().deletingBySong[chart.id]) return false;

    set((s) => ({
      deletingBySong: { ...s.deletingBySong, [chart.id]: true },
      deleteErrorBySong: { ...s.deleteErrorBySong, [chart.id]: '' },
    }));

    try {
      await getBridge().deleteChart(cfg.revision, chart.id, ref, hashToVerify);
      set((s) => {
        const nextDel = { ...s.deletingBySong };
        delete nextDel[chart.id];
        const nextHashes = { ...s.localHashes };
        delete nextHashes[ref];
        return {
          deletingBySong: nextDel,
          presenceMap: { ...s.presenceMap, [ref]: 'missing' },
          localHashes: nextHashes,
        };
      });
      return true;
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      set((s) => {
        const nextDel = { ...s.deletingBySong };
        delete nextDel[chart.id];
        return {
          deletingBySong: nextDel,
          deleteErrorBySong: { ...s.deleteErrorBySong, [chart.id]: msg },
        };
      });
      void get().checkSingleChart(chart);
      return false;
    }
  },
  };
});
