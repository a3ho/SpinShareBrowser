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
  refreshIndex: () => Promise<boolean>;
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

export const useInstallStore = create<InstallStoreState>((set, get) => ({
  presenceMap: {},
  localHashes: {},
  indexLoaded: false,
  indexing: false,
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
    const jobsById: Record<string, JobSnapshot> = {};
    const activeBySong: Record<number, JobSnapshot> = {};
    for (const j of snap.jobs ?? []) {
      jobsById[j.id] = j;
      if (isJobActive(j.state)) {
        activeBySong[j.songId] = j;
      }
    }
    set({
      jobsById,
      activeJobBySong: activeBySong,
      activeJobsCount: snap.activeJobs ?? Object.keys(activeBySong).length,
    });
  },

  applyJobUpdate: (job) => {
    set((s) => {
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

    if (job.state === 'complete') {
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
    set({ presenceMap: {}, localHashes: {}, indexLoaded: false, indexError: null });
  },

  refreshIndex: async () => {
    const rev = useAppStore.getState().config?.revision;
    if (!rev) return false;
    if (get().activeJobsCount > 0) return false;

    set({ indexing: true });
    try {
      const res = await getBridge().indexInstallations(rev);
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
        indexError: null,
      });
      return true;
    } catch (err) {
      // Preserve last confirmed presenceMap on error (never disguise read errors as "missing"!).
      set({
        indexing: false,
        indexError: err instanceof Error ? err.message : String(err),
      });
      return false;
    }
  },

  checkSingleChart: async (chart) => {
    const rev = useAppStore.getState().config?.revision;
    const ref = chart.fileReference.toLowerCase();
    if (!rev || !ref || !chart.updateHash) return 'unknown';
    try {
      const results = await getBridge().checkInstallations(rev, [
        { songId: chart.id, fileReference: ref, updateHash: chart.updateHash },
      ]);
      const item = results[0];
      if (!item) return 'unknown';
      const st: PresenceState =
        item.installed === 'installed' || item.installed === 'missing' || item.installed === 'different'
          ? item.installed
          : 'unknown';
      set((s) => ({
        presenceMap: { ...s.presenceMap, [ref]: st },
        localHashes:
          item.localHash ? { ...s.localHashes, [ref]: item.localHash } : s.localHashes,
      }));
      return st;
    } catch {
      void get().refreshIndex();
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
}));
