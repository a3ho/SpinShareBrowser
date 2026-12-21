import { create } from 'zustand';
import {
  getBridge,
  type CatalogProgress,
  type CatalogStatus,
  type SyncResult,
} from '../lib/bridge';
import { parseRawChart, type ChartItem } from '../lib/chartModel';
import { usePlayerStore } from './playerStore';

export interface SyncToast {
  id: number;
  kind: 'info' | 'success' | 'error';
  message: string;
}

interface CatalogStoreState {
  charts: ChartItem[];
  byId: Record<number, ChartItem>;
  byRef: Record<string, ChartItem>;
  status: CatalogStatus | null;
  progress: CatalogProgress;
  syncing: boolean;
  startupOpen: boolean;
  startupMode: 'loading' | 'success' | 'error';
  startupIsFirst: boolean;
  startupErrorCode: string;
  toast: SyncToast | null;

  loadFromBackend: () => Promise<CatalogStatus>;
  setProgress: (p: CatalogProgress) => void;
  setStatus: (st: CatalogStatus) => void;
  runStartupSync: () => Promise<void>;
  dismissStartupWithLocal: () => void;
  syncManual: (fromStartup?: boolean) => Promise<SyncResult>;
  syncAutomatic: (afterInstall: boolean) => Promise<SyncResult>;
  showToast: (kind: SyncToast['kind'], message: string) => void;
  clearToast: () => void;
  removeChartLocally: (songId: number) => void;
}

const defaultProgress: CatalogProgress = {
  inProgress: false,
  channel: '',
  phase: 'idle',
  bytesReceived: 0,
  contentLength: -1,
};

let toastSeq = 0;
let inFlightCatalogLoad: Promise<CatalogStatus> | null = null;
let pendingCatalogReload = false;
let pendingCatalogPromise: Promise<CatalogStatus> | null = null;

function fallbackCatalogStatus(cur: CatalogStatus | null, count: number): CatalogStatus {
  if (cur) return cur;
  return {
    hasData: count > 0,
    stale: count === 0,
    chartCount: count,
    retryAfterSeconds: 0,
    automaticRetryAfterSeconds: 0,
    progress: defaultProgress,
  } as CatalogStatus;
}

function indexCharts(rawList: unknown[]): {
  charts: ChartItem[];
  byId: Record<number, ChartItem>;
  byRef: Record<string, ChartItem>;
} {
  const charts: ChartItem[] = [];
  const byId: Record<number, ChartItem> = {};
  const byRef: Record<string, ChartItem> = {};
  for (const item of rawList) {
    if (!item || typeof item !== 'object') continue;
    const parsed = parseRawChart(item as Record<string, unknown>);
    if (!parsed) continue;
    charts.push(parsed);
    byId[parsed.id] = parsed;
    if (parsed.fileReference) {
      byRef[parsed.fileReference.toLowerCase()] = parsed;
    }
  }
  return { charts, byId, byRef };
}

export const useCatalogStore = create<CatalogStoreState>((set, get) => ({
  charts: [],
  byId: {},
  byRef: {},
  status: null,
  progress: defaultProgress,
  syncing: false,
  startupOpen: false,
  startupMode: 'loading',
  startupIsFirst: false,
  startupErrorCode: '',
  toast: null,

  loadFromBackend: async () => {
    if (inFlightCatalogLoad) {
      pendingCatalogReload = true;
      if (!pendingCatalogPromise) {
        pendingCatalogPromise = inFlightCatalogLoad
          .catch(() => fallbackCatalogStatus(get().status, get().charts.length))
          .then(() => {
            pendingCatalogPromise = null;
            if (pendingCatalogReload) {
              pendingCatalogReload = false;
              return get().loadFromBackend();
            }
            return fallbackCatalogStatus(get().status, get().charts.length);
          });
      }
      return pendingCatalogPromise;
    }
    const task = (async (): Promise<CatalogStatus> => {
      // Prefer zero-copy same-origin HTTP fetch (/local/catalog.json) when running inside Wails desktop
      // to avoid double-encoding 14+ MB JSON across Wails JSON-RPC bindings; fall back seamlessly to
      // getBridge().getCatalog() in tests / mock environments.
      const isMocked =
        typeof window !== 'undefined' &&
        Boolean((window as { __SPINSHARE_MOCK__?: unknown }).__SPINSHARE_MOCK__);
      if (!isMocked && typeof fetch === 'function') {
        try {
          const [st, resp] = await Promise.all([
            getBridge().getCatalogStatus(),
            fetch('/local/catalog.json', { cache: 'no-store' }),
          ]);
          const ct = resp.headers.get('content-type') || '';
          if (resp.ok && ct.includes('application/json')) {
            const rawList = (await resp.json()) as unknown[];
            if (Array.isArray(rawList)) {
              const { charts, byId, byRef } = indexCharts(rawList);
              set({
                charts,
                byId,
                byRef,
                status: st,
                progress: st?.progress ?? defaultProgress,
              });
              return st;
            }
          }
        } catch {
          // Fallback to RPC bridge below.
        }
      }

      const payload = await getBridge().getCatalog();
      const { charts, byId, byRef } = indexCharts(payload.charts ?? []);
      set({
        charts,
        byId,
        byRef,
        status: payload.status,
        progress: payload.status?.progress ?? defaultProgress,
      });
      return payload.status;
    })();
    inFlightCatalogLoad = task;
    try {
      return await task;
    } finally {
      if (inFlightCatalogLoad === task) {
        inFlightCatalogLoad = null;
      }
    }
  },

  setProgress: (p) => set({ progress: p, syncing: p.inProgress }),
  setStatus: (st) => set({ status: st, progress: st.progress ?? defaultProgress }),

  runStartupSync: async () => {
    const st = get().status;
    // Blocking startup modal is strictly for first launch with zero local chart data.
    // When cached data already exists, App runs a non-blocking background refresh instead.
    if (st && st.hasData) return;

    set({
      startupOpen: true,
      startupMode: 'loading',
      startupIsFirst: true,
      startupErrorCode: '',
      syncing: true,
    });

    try {
      const res = await getBridge().syncCatalogAutomatic(false);
      set({ status: res.status });

      if (res.outcome === 'updated' || res.outcome === 'unchanged' || res.outcome === 'fresh') {
        await get().loadFromBackend();
        set({ startupMode: 'success' });
        const delay = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ? 320 : 620;
        window.setTimeout(() => {
          set({ startupOpen: false });
        }, delay);
        return;
      }

      if (res.outcome === 'manual_cooldown' || res.outcome === 'cooldown' || res.outcome === 'backoff') {
        // If we have local data already, let the user browse immediately.
        if (res.status.hasData) {
          set({ startupOpen: false });
          return;
        }
        set({ startupMode: 'error', startupErrorCode: res.errorCode || 'charts_rate_limited' });
        return;
      }

      set({
        startupMode: 'error',
        startupErrorCode: res.errorCode || 'charts_network_error',
      });
    } catch {
      set({
        startupMode: 'error',
        startupErrorCode: 'charts_network_error',
      });
    } finally {
      set({ syncing: false });
    }
  },

  dismissStartupWithLocal: () => {
    if (get().status?.hasData) {
      set({ startupOpen: false });
    }
  },

  syncManual: async (fromStartup = false) => {
    set({ syncing: true });
    if (fromStartup) {
      set({ startupOpen: true, startupMode: 'loading', startupErrorCode: '' });
    }
    try {
      const res = await getBridge().syncCatalogManual();
      set({ status: res.status });

      if (res.outcome === 'updated' || res.outcome === 'unchanged') {
        await get().loadFromBackend();
        if (fromStartup) {
          set({ startupMode: 'success' });
          window.setTimeout(() => set({ startupOpen: false }), 500);
        }
      } else if (fromStartup) {
        set({
          startupMode: 'error',
          startupErrorCode: res.errorCode || 'charts_network_error',
        });
      }
      return res;
    } catch {
      if (fromStartup) {
        set({
          startupMode: 'error',
          startupErrorCode: 'charts_network_error',
        });
      }
      return {
        outcome: 'failed',
        changed: false,
        errorCode: 'charts_network_error',
        status: fallbackCatalogStatus(get().status, get().charts.length),
      } as SyncResult;
    } finally {
      set({ syncing: false });
    }
  },

  syncAutomatic: async (afterInstall) => {
    set({ syncing: true });
    try {
      const res = await getBridge().syncCatalogAutomatic(afterInstall);
      set({ status: res.status });
      if (res.outcome === 'updated' || res.outcome === 'unchanged') {
        await get().loadFromBackend();
      }
      return res;
    } catch {
      return {
        outcome: 'failed',
        changed: false,
        errorCode: 'charts_network_error',
        status: fallbackCatalogStatus(get().status, get().charts.length),
      } as SyncResult;
    } finally {
      set({ syncing: false });
    }
  },

  showToast: (kind, message) => {
    const id = ++toastSeq;
    set({ toast: { id, kind, message } });
  },

  clearToast: () => set({ toast: null }),

  removeChartLocally: (songId) => {
    let removed = false;
    set((s) => {
      const target = s.byId[songId];
      if (!target) return s;
      removed = true;
      const nextCharts = s.charts.filter((c) => c.id !== songId);
      const nextById = { ...s.byId };
      delete nextById[songId];
      const nextByRef = { ...s.byRef };
      if (target.fileReference) {
        delete nextByRef[target.fileReference.toLowerCase()];
      }
      const nextStatus = s.status
        ? { ...s.status, chartCount: Math.max(0, nextCharts.length) }
        : s.status;
      return { charts: nextCharts, byId: nextById, byRef: nextByRef, status: nextStatus };
    });
    if (removed) {
      usePlayerStore.getState().reconcileCatalog(get().byId);
    }
  },
}));
