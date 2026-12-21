import { create } from 'zustand';
import { getBridge } from '../lib/bridge';
import { PREVIEW_REF_RE, type ChartItem } from '../lib/chartModel';
import { useAppStore } from './appStore';

export type PlayerStatus = 'idle' | 'loading' | 'playing' | 'paused' | 'ended' | 'error';

const LOAD_TIMEOUT_MS = 15000;
const SHORTCUT_FEEDBACK_MS = 900;
const SHORTCUT_HINT_MS = 6500;
const VOLUME_DEBOUNCE_MS = 600;

interface PlayerStoreState {
  track: ChartItem | null;
  status: PlayerStatus;
  errorCode: string;
  currentTime: number;
  duration: number;
  volume: number;
  lastNonZeroVolume: number;
  shortcutHintVisible: boolean;
  shortcutFeedbackActive: boolean;

  initVolume: (vol: number) => void;
  toggleTrack: (chart: ChartItem) => void;
  togglePlayPause: (viaShortcut?: boolean) => void;
  seekTo: (seconds: number) => void;
  seekRelative: (deltaSeconds: number) => void;
  retryCurrent: () => void;
  setVolume: (vol: number, immediate?: boolean) => void;
  toggleMute: () => void;
  pauseForHidden: () => void;
  reconcileCatalog: (byId: Record<number, ChartItem>) => void;
  dispose: () => void;
}

// Single global HTMLAudioElement instance shared across the entire application.
let audioEl: HTMLAudioElement | null = null;
let loadToken = 0;
let tier: 'ogg' | 'mp3' | 'local' = 'ogg';
let resumeAt = 0;
let userPausedWhileLoading = false;
let watchdogTimer: number | null = null;
let volumeSaveTimer: number | null = null;
let shortcutFeedbackTimer: number | null = null;
let shortcutHintTimer: number | null = null;

function clearWatchdog() {
  if (watchdogTimer !== null) {
    window.clearTimeout(watchdogTimer);
    watchdogTimer = null;
  }
}

function ensureAudio(): HTMLAudioElement {
  if (!audioEl) {
    audioEl = new Audio();
    audioEl.preload = 'auto';
  }
  return audioEl;
}

function persistVolume(vol: number, immediate: boolean) {
  if (volumeSaveTimer !== null) {
    window.clearTimeout(volumeSaveTimer);
    volumeSaveTimer = null;
  }
  const send = () => {
    void getBridge().setPlayerVolume(Math.max(0, Math.min(1, vol))).catch(() => {});
  };
  if (immediate) {
    send();
  } else {
    volumeSaveTimer = window.setTimeout(send, VOLUME_DEBOUNCE_MS);
  }
}

export const usePlayerStore = create<PlayerStoreState>((set, get) => {
  const triggerShortcutFeedback = () => {
    if (shortcutFeedbackTimer !== null) window.clearTimeout(shortcutFeedbackTimer);
    set({ shortcutFeedbackActive: true });
    shortcutFeedbackTimer = window.setTimeout(() => {
      set({ shortcutFeedbackActive: false });
    }, SHORTCUT_FEEDBACK_MS);
  };

  const failTrack = (tok: number, code: string) => {
    if (tok !== loadToken) return;
    clearWatchdog();
    set({ status: 'error', errorCode: code });
  };

  const tryLoadTier = (chart: ChartItem, nextTier: 'ogg' | 'mp3' | 'local', tok: number) => {
    if (tok !== loadToken) return;
    tier = nextTier;
    const ref = chart.fileReference.toLowerCase();
    if (!PREVIEW_REF_RE.test(ref)) {
      failTrack(tok, 'preview_unavailable');
      return;
    }

    clearWatchdog();
    const audio = ensureAudio();
    audio.volume = get().volume;

    if (nextTier === 'local') {
      void getBridge()
        .resolvePreviewAudio(ref, chart.updateHash)
        .then((res) => {
          if (tok !== loadToken) return;
          if (!res.url || !/^\/media\/preview\/[a-f0-9]{48}$/.test(res.url)) {
            failTrack(tok, 'preview_unavailable');
            return;
          }
          startSource(audio, res.url, chart, tok);
        })
        .catch((err: unknown) => {
          if (tok !== loadToken) return;
          const msg = String(err ?? '');
          if (msg.includes('game_audio_not_found')) {
            failTrack(tok, 'game_audio_not_found');
          } else if (msg.includes('preview_lookup_failed')) {
            failTrack(tok, 'preview_lookup_failed');
          } else {
            failTrack(tok, 'preview_unavailable');
          }
        });
      return;
    }

    const ext = nextTier === 'ogg' ? 'ogg' : 'mp3';
    const url = `https://spinshare.b-cdn.net/uploads/audio/${ref}_0.${ext}`;
    startSource(audio, url, chart, tok);
  };

  const startSource = (audio: HTMLAudioElement, url: string, chart: ChartItem, tok: number) => {
    const advanceFallback = () => {
      if (tok !== loadToken) return;
      clearWatchdog();
      if (tier === 'ogg') {
        tryLoadTier(chart, 'mp3', tok);
      } else if (tier === 'mp3') {
        tryLoadTier(chart, 'local', tok);
      } else {
        failTrack(tok, 'preview_unavailable');
      }
    };

    audio.onloadedmetadata = () => {
      if (tok !== loadToken) return;
      const dur = Number.isFinite(audio.duration) ? audio.duration : 0;
      if (resumeAt > 0 && dur > 0 && resumeAt < dur) {
        audio.currentTime = resumeAt;
      }
      set({ duration: dur, currentTime: audio.currentTime || 0 });
    };
    audio.onplaying = () => {
      if (tok !== loadToken) return;
      clearWatchdog();
      if (userPausedWhileLoading) {
        audio.pause();
        set({ status: 'paused' });
        return;
      }
      set({ status: 'playing', errorCode: '' });
    };
    audio.onpause = () => {
      if (tok !== loadToken) return;
      if (get().status === 'playing') {
        set({ status: 'paused' });
      }
    };
    audio.ontimeupdate = () => {
      if (tok !== loadToken) return;
      set({
        currentTime: audio.currentTime || 0,
        duration: Number.isFinite(audio.duration) ? audio.duration : get().duration,
      });
    };
    audio.onended = () => {
      if (tok !== loadToken) return;
      clearWatchdog();
      set({ status: 'ended', currentTime: get().duration });
    };
    audio.onerror = () => {
      advanceFallback();
    };

    watchdogTimer = window.setTimeout(() => {
      if (tok !== loadToken) return;
      if (get().status === 'loading') {
        advanceFallback();
      }
    }, LOAD_TIMEOUT_MS);

    audio.src = url;
    audio.load();
    if (!userPausedWhileLoading) {
      void audio.play().catch(() => {
        // Autoplay rejection or immediate load error handled via onerror / watchdog.
      });
    }
  };

  return {
    track: null,
    status: 'idle',
    errorCode: '',
    currentTime: 0,
    duration: 0,
    volume: 1,
    lastNonZeroVolume: 1,
    shortcutHintVisible: false,
    shortcutFeedbackActive: false,

    initVolume: (vol) => {
      const clamped = Number.isFinite(vol) ? Math.max(0, Math.min(1, vol)) : 1;
      set({ volume: clamped, lastNonZeroVolume: clamped > 0 ? clamped : 1 });
      if (audioEl) audioEl.volume = clamped;
    },

    toggleTrack: (chart) => {
      const cur = get();
      if (cur.track && cur.track.id === chart.id && cur.status !== 'error') {
        get().togglePlayPause(false);
        return;
      }
      loadToken++;
      const tok = loadToken;
      resumeAt = 0;
      userPausedWhileLoading = false;
      clearWatchdog();
      if (audioEl) {
        audioEl.pause();
      }
      set({
        track: chart,
        status: 'loading',
        errorCode: '',
        currentTime: 0,
        duration: 0,
      });
      tryLoadTier(chart, 'ogg', tok);

      // Show one-time keyboard shortcut hint on first play directly from cached config (zero extra bootstrap RPC).
      const cfg = useAppStore.getState().config;
      if (cfg && !cfg.playerShortcutHintShown) {
        useAppStore.getState().setConfig({ ...cfg, playerShortcutHintShown: true });
        set({ shortcutHintVisible: true });
        void getBridge()
          .setPlayerShortcutHintShown()
          .then((updated) => {
            if (updated) useAppStore.getState().setConfig(updated);
          })
          .catch(() => {});
        if (shortcutHintTimer !== null) window.clearTimeout(shortcutHintTimer);
        shortcutHintTimer = window.setTimeout(() => {
          set({ shortcutHintVisible: false });
        }, SHORTCUT_HINT_MS);
      }
    },

    togglePlayPause: (viaShortcut = false) => {
      const { track, status, duration } = get();
      if (!track || status === 'idle' || status === 'error') return;
      const audio = ensureAudio();
      if (status === 'loading') {
        userPausedWhileLoading = true;
        clearWatchdog();
        audio.pause();
        set({ status: 'paused' });
        if (viaShortcut) triggerShortcutFeedback();
      } else if (status === 'playing') {
        userPausedWhileLoading = false;
        audio.pause();
        set({ status: 'paused' });
        if (viaShortcut) triggerShortcutFeedback();
      } else if (status === 'paused' || status === 'ended') {
        userPausedWhileLoading = false;
        if (!audio.src) {
          get().retryCurrent();
          if (viaShortcut) triggerShortcutFeedback();
          return;
        }
        if (status === 'ended' && duration > 0) {
          audio.currentTime = 0;
        }
        void audio
          .play()
          .then(() => {
            set({ status: 'playing' });
            if (viaShortcut) triggerShortcutFeedback();
          })
          .catch(() => {});
      }
    },

    seekTo: (seconds) => {
      const { track, duration } = get();
      if (!track || !audioEl || duration <= 0) return;
      const clamped = Math.max(0, Math.min(duration, seconds));
      resumeAt = clamped;
      audioEl.currentTime = clamped;
      if (duration - clamped <= 0.015) {
        audioEl.pause();
        set({ currentTime: duration, status: 'ended' });
      } else {
        set({ currentTime: clamped });
        if (get().status === 'ended') {
          void audioEl.play().then(() => set({ status: 'playing' })).catch(() => {});
        }
      }
    },

    seekRelative: (deltaSeconds) => {
      const { track, currentTime, duration } = get();
      if (!track || duration <= 0) return;
      get().seekTo(currentTime + deltaSeconds);
    },

    retryCurrent: () => {
      const { track } = get();
      if (!track) return;
      loadToken++;
      const tok = loadToken;
      userPausedWhileLoading = false;
      set({ status: 'loading', errorCode: '' });
      tryLoadTier(track, 'ogg', tok);
    },

    setVolume: (vol, immediate = false) => {
      // Preserve stepless continuous precision (0..1) so dragging is genuinely smooth without 1% stair-stepping.
      const clamped = Number.isFinite(vol) ? Math.max(0, Math.min(1, vol)) : 1;
      const normalized = clamped < 0.001 ? 0 : clamped > 0.999 ? 1 : clamped;
      if (audioEl) audioEl.volume = normalized;
      set((s) => ({
        volume: normalized,
        lastNonZeroVolume: normalized > 0 ? normalized : s.lastNonZeroVolume,
      }));
      persistVolume(normalized, immediate);
    },

    toggleMute: () => {
      const { volume, lastNonZeroVolume } = get();
      if (volume > 0) {
        get().setVolume(0, true);
      } else {
        get().setVolume(lastNonZeroVolume > 0 ? lastNonZeroVolume : 1, true);
      }
    },

    pauseForHidden: () => {
      const st = get().status;
      if (st === 'playing' || st === 'loading') {
        userPausedWhileLoading = true;
        clearWatchdog();
        audioEl?.pause();
        set({ status: 'paused' });
      }
    },

    reconcileCatalog: (byId) => {
      const cur = get().track;
      if (!cur) return;
      const updated = byId[cur.id];
      if (
        !updated ||
        updated.fileReference !== cur.fileReference ||
        updated.updateHash !== cur.updateHash
      ) {
        get().dispose();
      }
    },

    dispose: () => {
      loadToken++;
      userPausedWhileLoading = false;
      clearWatchdog();
      if (audioEl) {
        audioEl.pause();
        audioEl.removeAttribute('src');
        audioEl.load();
      }
      set({ track: null, status: 'idle', errorCode: '', currentTime: 0, duration: 0 });
    },
  };
});
