import { create } from 'zustand';
import { translate } from '../i18n';
import {
  getBridge,
  type NotificationItem,
  type PlaylistDetail,
  type PlaylistSummary,
  type ReviewItem,
  type SessionStatus,
} from '../lib/bridge';
import { sanitizeAvatarURL } from '../lib/chartModel';
import { extractUpstreamErrorCode, handleUpstreamError } from '../lib/upstreamErrors';
import { useAppStore } from './appStore';
import { useCatalogStore } from './catalogStore';

export interface ReviewCacheEntry {
  status: 'loading' | 'loaded' | 'error';
  average: number | null;
  reviews: ReviewItem[];
  error?: string;
}

const REVIEW_REFRESH_MS = 60000;
const REVIEW_COOLDOWN_KEY = 'spinshare.reviewRefreshNextAllowedAt';
const MAX_REVIEW_CONCURRENCY = 2;

function readStoredCooldown(): number {
  try {
    const raw = window.localStorage.getItem(REVIEW_COOLDOWN_KEY);
    const n = Number(raw);
    return Number.isFinite(n) && n > Date.now() ? n : 0;
  } catch {
    return 0;
  }
}

function writeStoredCooldown(ts: number): void {
  try {
    window.localStorage.setItem(REVIEW_COOLDOWN_KEY, String(ts));
  } catch {
    // ignore storage errors
  }
}

interface SessionStoreState {
  status: SessionStatus;
  avatarUrl: string | null;

  // Playlists
  myPlaylists: PlaylistSummary[];
  playlistsLoading: boolean;
  playlistDetails: Record<number, PlaylistDetail>;
  songPlaylists: Record<number, number[]>; // songId -> playlistIds containing it

  // Notifications
  notifications: NotificationItem[];
  unreadCount: number;
  notificationsLoading: boolean;
  notificationsError: string | null;
  notificationsFetchedAt: number;

  // Reviews (2-concurrency background queue + shared 60s manual refresh cooldown)
  reviewsBySong: Record<number, ReviewCacheEntry>;
  openReviewSongId: number | null;
  reviewCooldownUntil: number;
  reviewCooldownLeftSec: number;

  // Actions
  setSessionStatus: (st: SessionStatus) => void;
  loginWithPassword: (username: string, password: string, keepSignedIn: boolean) => Promise<SessionStatus>;
  cancelLogin: () => Promise<void>;
  focusWebLogin: () => Promise<void>;
  startLogin: () => Promise<void>;
  logout: () => Promise<void>;
  refreshMyPlaylists: () => Promise<void>;
  loadPlaylistDetail: (playlistId: number, force?: boolean) => Promise<PlaylistDetail | null>;
  createPlaylist: (title: string) => Promise<PlaylistSummary>;
  deletePlaylist: (playlistId: number) => Promise<void>;
  saveSongPlaylists: (songId: number, playlistIds: number[]) => Promise<void>;

  loadNotifications: (opts?: { silent?: boolean; notifyOnIncrease?: boolean }) => Promise<void>;
  maybeRefreshNotifications: (minIntervalMs: number, notifyOnIncrease?: boolean) => Promise<void>;
  clearNotification: (id: number) => Promise<void>;
  clearAllNotifications: () => Promise<void>;

  enqueueReviewsFetch: (songId: number, priority?: boolean) => void;
  retryReviewsFetch: (songId: number) => Promise<void>;
  refreshSongReviewsManual: (songId: number) => Promise<void>;
  setOpenReviewSongId: (songId: number | null) => void;
  postReview: (songId: number, recommended: boolean, comment: string) => Promise<ReviewItem>;
  deleteReview: (songId: number, reviewId: number) => Promise<void>;
  tickCooldown: () => void;
}

const reviewQueue: number[] = [];
const queuedSet = new Set<number>();
let activeReviewFetches = 0;
let notificationsInFlight: Promise<void> | null = null;
let notificationsInFlightEpoch = 0;
let sessionEpoch = 0;
let playlistMutationSeq = 0;

export const useSessionStore = create<SessionStoreState>((set, get) => {
  const pumpReviewQueue = () => {
    while (activeReviewFetches < MAX_REVIEW_CONCURRENCY && reviewQueue.length > 0) {
      const songId = reviewQueue.shift()!;
      queuedSet.delete(songId);
      const existing = get().reviewsBySong[songId];
      if (existing && existing.status === 'loaded') continue;

      activeReviewFetches++;
      set((s) => ({
        reviewsBySong: {
          ...s.reviewsBySong,
          [songId]: existing ?? { status: 'loading', average: null, reviews: [] },
        },
      }));

      void getBridge()
        .getSongReviews(songId)
        .then((res) => {
          set((s) => ({
            reviewsBySong: {
              ...s.reviewsBySong,
              [songId]: {
                status: 'loaded',
                average: res.average ?? null,
                reviews: res.reviews ?? [],
              },
            },
          }));
        })
        .catch((err: unknown) => {
          set((s) => {
            const prev = s.reviewsBySong[songId];
            if (prev && prev.status === 'loaded') return s;
            return {
              reviewsBySong: {
                ...s.reviewsBySong,
                [songId]: {
                  status: 'error',
                  average: null,
                  reviews: [],
                  error: err instanceof Error ? err.message : String(err),
                },
              },
            };
          });
        })
        .finally(() => {
          activeReviewFetches--;
          pumpReviewQueue();
        });
    }
  };

  const rebuildMembershipIndex = (details: Record<number, PlaylistDetail>): Record<number, number[]> => {
    const map: Record<number, number[]> = {};
    for (const det of Object.values(details)) {
      for (const sid of det.songIds ?? []) {
        if (!map[sid]) map[sid] = [];
        if (!map[sid].includes(det.id)) map[sid].push(det.id);
      }
    }
    return map;
  };

  const initUntil = readStoredCooldown();

  return {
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
    avatarUrl: null,

    myPlaylists: [],
    playlistsLoading: false,
    playlistDetails: {},
    songPlaylists: {},

    notifications: [],
    unreadCount: 0,
    notificationsLoading: false,
    notificationsError: null,
    notificationsFetchedAt: 0,

    reviewsBySong: {},
    openReviewSongId: null,
    reviewCooldownUntil: initUntil,
    reviewCooldownLeftSec: initUntil > Date.now() ? Math.ceil((initUntil - Date.now()) / 1000) : 0,

    setSessionStatus: (st) => {
      const prev = get().status;
      const prevConnected = prev.connected;
      const prevUserId = prev.userId;

      if (!st.connected) {
        if (prevConnected || prevUserId !== 0) {
          sessionEpoch++;
        }
        set({
          status: st,
          avatarUrl: null,
          myPlaylists: [],
          playlistsLoading: false,
          playlistDetails: {},
          songPlaylists: {},
          notifications: [],
          unreadCount: 0,
          notificationsLoading: false,
          notificationsError: null,
          notificationsFetchedAt: 0,
        });
        return;
      }

      if (st.userId > 0) {
        const userChanged = prevUserId !== st.userId;
        if (userChanged) {
          sessionEpoch++;
          set({
            status: st,
            avatarUrl: null,
            myPlaylists: [],
            playlistsLoading: false,
            playlistDetails: {},
            songPlaylists: {},
            notifications: [],
            unreadCount: 0,
            notificationsLoading: false,
            notificationsError: null,
            notificationsFetchedAt: 0,
          });
        } else {
          set({ status: st });
        }

        if (userChanged || !prevConnected || !get().avatarUrl) {
          const epoch = sessionEpoch;
          void getBridge()
            .getUser(st.userId)
            .then((raw) => {
              if (epoch !== sessionEpoch) return;
              const obj = JSON.parse(raw || '{}') as { avatar?: string };
              set({ avatarUrl: sanitizeAvatarURL(obj.avatar) });
            })
            .catch(() => {});
          if (userChanged || !prevConnected) {
            void get().refreshMyPlaylists();
            void get().loadNotifications({ silent: true, notifyOnIncrease: false });
          }
        }
      } else {
        set({ status: st });
      }
    },

    loginWithPassword: async (username, password, keepSignedIn) => {
      const st = await getBridge().loginWithPassword(username, password, keepSignedIn);
      get().setSessionStatus(st);
      return st;
    },

    cancelLogin: async () => {
      await getBridge().cancelLogin();
    },

    focusWebLogin: async () => {
      await getBridge().focusWebLogin();
    },

    startLogin: async () => {
      await getBridge().startLogin();
    },

    logout: async () => {
      await getBridge().logout();
      get().setSessionStatus({
        connected: false,
        userId: 0,
        username: '',
        loginActive: false,
        webLoginActive: false,
        autoRenewEnabled: false,
        autoRenewing: false,
        savedUsername: '',
        needsReauth: false,
      });
    },

    refreshMyPlaylists: async () => {
      if (!get().status.connected) return;
      const epoch = sessionEpoch;
      const startMutSeq = playlistMutationSeq;
      set({ playlistsLoading: true });
      try {
        const list = (await getBridge().listMyPlaylists()) ?? [];
        if (epoch !== sessionEpoch || !get().status.connected) return;

        const validIds = new Set(list.map((p) => p.id));
        set((s) => {
          const pruned: Record<number, PlaylistDetail> = {};
          for (const [idStr, det] of Object.entries(s.playlistDetails)) {
            const id = Number(idStr);
            if (validIds.has(id)) pruned[id] = det;
          }
          return {
            myPlaylists: list,
            playlistDetails: pruned,
            songPlaylists: rebuildMembershipIndex(pruned),
          };
        });

        // Bounded 4-concurrency detail fetch; merge functionally so mid-flight mutations are never rolled back.
        const fetchedDetails: Record<number, PlaylistDetail> = {};
        const CONCURRENCY = 4;
        let cursor = 0;
        const worker = async () => {
          while (cursor < list.length) {
            if (epoch !== sessionEpoch) return;
            const p = list[cursor++];
            try {
              const det = await getBridge().getPlaylistDetail(p.id);
              if (epoch === sessionEpoch && det) {
                fetchedDetails[p.id] = det;
              }
            } catch {
              // continue
            }
          }
        };
        if (list.length > 0) {
          await Promise.all(
            Array.from({ length: Math.min(CONCURRENCY, list.length) }, () => worker()),
          );
        }
        if (epoch !== sessionEpoch) return;

        set((s) => {
          const liveIds = new Set(s.myPlaylists.map((p) => p.id));
          const merged: Record<number, PlaylistDetail> = {};
          for (const [idStr, det] of Object.entries(s.playlistDetails)) {
            const id = Number(idStr);
            if (liveIds.has(id)) merged[id] = det;
          }
          const mutatedMidFlight = playlistMutationSeq !== startMutSeq;
          for (const [idStr, det] of Object.entries(fetchedDetails)) {
            const id = Number(idStr);
            if (!liveIds.has(id)) continue;
            if (!mutatedMidFlight || !merged[id]) {
              merged[id] = det;
            }
          }
          return {
            playlistDetails: merged,
            songPlaylists: rebuildMembershipIndex(merged),
            playlistsLoading: false,
          };
        });
      } catch {
        if (epoch === sessionEpoch) {
          set({ playlistsLoading: false });
        }
      }
    },

    loadPlaylistDetail: async (playlistId, force = false) => {
      if (!force && get().playlistDetails[playlistId]) {
        return get().playlistDetails[playlistId];
      }
      const epoch = sessionEpoch;
      try {
        const det = await getBridge().getPlaylistDetail(playlistId);
        if (epoch !== sessionEpoch) return null;
        set((s) => {
          const next = { ...s.playlistDetails, [playlistId]: det };
          return { playlistDetails: next, songPlaylists: rebuildMembershipIndex(next) };
        });
        return det;
      } catch {
        return null;
      }
    },

    createPlaylist: async (title) => {
      const created = await getBridge().createPlaylist(title, '');
      playlistMutationSeq++;
      set((s) => ({
        myPlaylists: [created, ...s.myPlaylists],
        playlistDetails: {
          ...s.playlistDetails,
          [created.id]: { id: created.id, title: created.title, description: '', cover: created.cover, songIds: [] },
        },
      }));
      return created;
    },

    deletePlaylist: async (playlistId) => {
      await getBridge().deletePlaylist(playlistId);
      playlistMutationSeq++;
      set((s) => {
        const nextDetails = { ...s.playlistDetails };
        delete nextDetails[playlistId];
        return {
          myPlaylists: s.myPlaylists.filter((p) => p.id !== playlistId),
          playlistDetails: nextDetails,
          songPlaylists: rebuildMembershipIndex(nextDetails),
        };
      });
    },

    saveSongPlaylists: async (songId, playlistIds) => {
      await getBridge().setSongMembership(songId, playlistIds);
      playlistMutationSeq++;
      set((s) => {
        const wanted = new Set(playlistIds);
        const nextDetails: Record<number, PlaylistDetail> = {};
        for (const [idStr, det] of Object.entries(s.playlistDetails)) {
          const id = Number(idStr);
          const has = (det.songIds ?? []).includes(songId);
          let nextSongs = det.songIds ?? [];
          if (wanted.has(id) && !has) {
            nextSongs = [...nextSongs, songId];
          } else if (!wanted.has(id) && has) {
            nextSongs = nextSongs.filter((x) => x !== songId);
          }
          nextDetails[id] = { ...det, songIds: nextSongs };
        }
        const nextLists = s.myPlaylists.map((p) => ({
          ...p,
          songs: nextDetails[p.id]?.songIds.length ?? p.songs,
        }));
        return {
          myPlaylists: nextLists,
          playlistDetails: nextDetails,
          songPlaylists: rebuildMembershipIndex(nextDetails),
        };
      });
    },

    loadNotifications: async (opts) => {
      if (!get().status.connected) return;
      const epoch = sessionEpoch;
      if (notificationsInFlight && notificationsInFlightEpoch === epoch) {
        await notificationsInFlight;
        return;
      }
      const silent = opts?.silent ?? get().notificationsFetchedAt > 0;
      const prevFetchedAt = get().notificationsFetchedAt;
      const prevUnread = get().unreadCount;
      if (!silent) {
        set({ notificationsLoading: true, notificationsError: null });
      }
      let run: Promise<void> | null = null;
      run = (async () => {
        try {
          const res = await getBridge().fetchNotifications();
          if (epoch !== sessionEpoch) return;
          const list = res.notifications ?? [];
          const nextUnread = res.unread ?? list.length;
          set({
            notifications: list,
            unreadCount: nextUnread,
            notificationsLoading: false,
            notificationsError: null,
            notificationsFetchedAt: Date.now(),
          });
          if (opts?.notifyOnIncrease && prevFetchedAt > 0 && nextUnread > prevUnread) {
            const loc = useAppStore.getState().locale;
            useCatalogStore.getState().showToast(
              'info',
              translate(loc, 'notifications.newToast', { count: nextUnread - prevUnread }),
            );
          }
        } catch (err) {
          if (epoch !== sessionEpoch) return;
          const code = extractUpstreamErrorCode(err);
          if (code === 'session_expired') {
            handleUpstreamError(err, useAppStore.getState().locale, 'notifications.error');
            set({ notificationsLoading: false });
            return;
          }
          if (!silent) {
            set({
              notificationsLoading: false,
              notificationsError: err instanceof Error ? err.message : String(err),
            });
          } else {
            set({ notificationsLoading: false });
          }
        } finally {
          if (notificationsInFlight === run) {
            notificationsInFlight = null;
          }
        }
      })();
      notificationsInFlight = run;
      notificationsInFlightEpoch = epoch;
      await run;
    },

    maybeRefreshNotifications: async (minIntervalMs, notifyOnIncrease = true) => {
      const st = get();
      if (!st.status.connected) return;
      if (st.notificationsFetchedAt > 0 && Date.now() - st.notificationsFetchedAt < minIntervalMs) {
        return;
      }
      await get().loadNotifications({ silent: true, notifyOnIncrease });
    },

    clearNotification: async (id) => {
      const rem = await getBridge().clearNotification(id);
      set((s) => ({
        notifications: s.notifications.filter((n) => n.id !== id),
        unreadCount: rem,
      }));
    },

    clearAllNotifications: async () => {
      await getBridge().clearAllNotifications();
      set({ notifications: [], unreadCount: 0 });
    },

    enqueueReviewsFetch: (songId, priority = false) => {
      const cur = get().reviewsBySong[songId];
      if (cur && (cur.status === 'loaded' || cur.status === 'loading')) return;
      if (queuedSet.has(songId)) {
        if (priority) {
          const idx = reviewQueue.indexOf(songId);
          if (idx > 0) {
            reviewQueue.splice(idx, 1);
            reviewQueue.unshift(songId);
          }
        }
        return;
      }
      queuedSet.add(songId);
      if (priority) {
        reviewQueue.unshift(songId);
      } else {
        reviewQueue.push(songId);
      }
      pumpReviewQueue();
    },

    retryReviewsFetch: async (songId) => {
      const prev = get().reviewsBySong[songId];
      if (prev && prev.status === 'loading') return;
      set((s) => ({
        reviewsBySong: {
          ...s.reviewsBySong,
          [songId]: { status: 'loading', average: null, reviews: [] },
        },
      }));
      try {
        const res = await getBridge().getSongReviews(songId);
        set((s) => ({
          reviewsBySong: {
            ...s.reviewsBySong,
            [songId]: {
              status: 'loaded',
              average: res.average ?? null,
              reviews: res.reviews ?? [],
            },
          },
        }));
      } catch (err) {
        set((s) => ({
          reviewsBySong: {
            ...s.reviewsBySong,
            [songId]: {
              status: 'error',
              average: null,
              reviews: [],
              error: err instanceof Error ? err.message : String(err),
            },
          },
        }));
      }
    },

    refreshSongReviewsManual: async (songId) => {
      const prev = get().reviewsBySong[songId];
      // Retrying a failed load must never be blocked by the 60s manual refresh cooldown.
      if (!prev || prev.status === 'error') {
        await get().retryReviewsFetch(songId);
        return;
      }
      const now = Date.now();
      if (get().reviewCooldownUntil > now) return;
      const nextUntil = now + REVIEW_REFRESH_MS;
      writeStoredCooldown(nextUntil);
      set({
        reviewCooldownUntil: nextUntil,
        reviewCooldownLeftSec: 60,
      });

      try {
        const res = await getBridge().getSongReviews(songId);
        set((s) => ({
          reviewsBySong: {
            ...s.reviewsBySong,
            [songId]: {
              status: 'loaded',
              average: res.average ?? null,
              reviews: res.reviews ?? [],
            },
          },
        }));
      } catch (err) {
        // Keep previously known count/reviews on failure; show error only if unknown.
        if (!prev || prev.status !== 'loaded') {
          set((s) => ({
            reviewsBySong: {
              ...s.reviewsBySong,
              [songId]: {
                status: 'error',
                average: null,
                reviews: [],
                error: err instanceof Error ? err.message : String(err),
              },
            },
          }));
        }
      }
    },

    setOpenReviewSongId: (songId) => set({ openReviewSongId: songId }),

    postReview: async (songId, recommended, comment) => {
      const created = await getBridge().postReview(songId, recommended, comment);
      // Refresh authoritative review list cleanly.
      const fresh = await getBridge().getSongReviews(songId).catch(() => null);
      set((s) => {
        if (fresh) {
          return {
            reviewsBySong: {
              ...s.reviewsBySong,
              [songId]: { status: 'loaded', average: fresh.average ?? null, reviews: fresh.reviews ?? [] },
            },
          };
        }
        const cur = s.reviewsBySong[songId]?.reviews ?? [];
        return {
          reviewsBySong: {
            ...s.reviewsBySong,
            [songId]: {
              status: 'loaded',
              average: s.reviewsBySong[songId]?.average ?? null,
              reviews: [created, ...cur],
            },
          },
        };
      });
      return created;
    },

    deleteReview: async (songId, reviewId) => {
      await getBridge().deleteReview(songId, reviewId);
      set((s) => {
        const cur = s.reviewsBySong[songId];
        if (!cur) return s;
        const nextList = cur.reviews.filter((r) => r.id !== reviewId);
        const nextAverage =
          nextList.length === 0
            ? null
            : Math.round((nextList.filter((r) => r.recommended).length / nextList.length) * 100);
        return {
          reviewsBySong: {
            ...s.reviewsBySong,
            [songId]: { ...cur, average: nextAverage, reviews: nextList },
          },
        };
      });
    },

    tickCooldown: () => {
      const stored = readStoredCooldown();
      const until = Math.max(get().reviewCooldownUntil, stored);
      const rem = until > Date.now() ? Math.ceil((until - Date.now()) / 1000) : 0;
      if (rem !== get().reviewCooldownLeftSec || until !== get().reviewCooldownUntil) {
        set({ reviewCooldownUntil: rem > 0 ? until : 0, reviewCooldownLeftSec: rem });
      }
    },
  };
});
