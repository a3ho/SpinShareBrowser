import { Events } from '@wailsio/runtime';
import * as Backend from '../bindings/github.com/a3ho/SpinShareBrowser/internal/app/backendservice';
import type {
  BootstrapState,
  CatalogPayload,
  ChooseDirectoryResult,
  HostDialog,
  PickZipResult,
  WindowState,
} from '../bindings/github.com/a3ho/SpinShareBrowser/internal/app/models';
import type { RunResult as AutoUpdateResult } from '../bindings/github.com/a3ho/SpinShareBrowser/internal/autoupdate/models';
import type { Progress as CatalogProgress, StatusSnapshot as CatalogStatus, SyncResult } from '../bindings/github.com/a3ho/SpinShareBrowser/internal/catalog/models';
import type { Config } from '../bindings/github.com/a3ho/SpinShareBrowser/internal/config/models';
import type {
  ActivitySnapshot,
  ChartCheckRequest,
  ChartCheckResult,
  DeleteResult,
  IndexResponse,
  JobSnapshot as RawJobSnapshot,
} from '../bindings/github.com/a3ho/SpinShareBrowser/internal/installer/models';

export type JobSnapshot = RawJobSnapshot & { seq?: number };
import type { ResolveResult as PreviewResolveResult } from '../bindings/github.com/a3ho/SpinShareBrowser/internal/preview/models';
import type { Status as SessionStatus } from '../bindings/github.com/a3ho/SpinShareBrowser/internal/session/models';
import type {
  NotificationItem,
  NotificationsResponse,
  PickedFileHandle,
  PlaylistDetail,
  PlaylistSummary,
  ReviewItem,
  ReviewsResponse,
  UpdateChartRequest,
  UploadOptions,
  UploadRequest,
} from '../bindings/github.com/a3ho/SpinShareBrowser/internal/upstream/models';

export type {
  ActivitySnapshot,
  AutoUpdateResult,
  BootstrapState,
  CatalogPayload,
  CatalogProgress,
  CatalogStatus,
  ChartCheckRequest,
  ChartCheckResult,
  ChooseDirectoryResult,
  Config,
  DeleteResult,
  HostDialog,
  IndexResponse,
  NotificationItem,
  NotificationsResponse,
  PickedFileHandle,
  PickZipResult,
  PlaylistDetail,
  PlaylistSummary,
  PreviewResolveResult,
  ReviewItem,
  ReviewsResponse,
  SessionStatus,
  SyncResult,
  UpdateChartRequest,
  UploadOptions,
  UploadRequest,
  WindowState,
};

export interface BridgeAPI {
  getBootstrap(): Promise<BootstrapState>;
  setLanguage(lang: string): Promise<Config>;
  setCloseBehavior(behavior: string): Promise<Config>;
  setPlayerVolume(vol: number): Promise<Config>;
  setPlayerShortcutHintShown(): Promise<Config>;
  setAutoUpdateCharts(enabled: boolean): Promise<Config>;
  dismissLoginPrompt(dismissed: boolean): Promise<Config>;
  chooseInstallDirectory(expectedRevision: string): Promise<ChooseDirectoryResult>;
  restoreDefaultDirectory(expectedRevision: string): Promise<Config>;
  confirmInstallDirectory(expectedRevision: string): Promise<Config>;
  windowAction(action: string): Promise<void>;
  getWindowState(): Promise<WindowState>;
  resolveDialog(id: string, action: string, remember: boolean): Promise<HostDialog | null | void>;
  openExternalURL(url: string): Promise<void>;
  getCatalog(): Promise<CatalogPayload>;
  getCatalogStatus(): Promise<CatalogStatus>;
  syncCatalogManual(): Promise<SyncResult>;
  syncCatalogAutomatic(afterInstall: boolean): Promise<SyncResult>;
  submitInstall(songId: number, title: string, requestId: string, settingsRevision: string): Promise<JobSnapshot>;
  getActivity(): Promise<ActivitySnapshot>;
  checkInstallations(expectedRevision: string, charts: ChartCheckRequest[]): Promise<ChartCheckResult[]>;
  indexInstallations(expectedRevision: string): Promise<IndexResponse>;
  deleteChart(expectedRevision: string, songId: number, fileReference: string, updateHash: string): Promise<DeleteResult>;
  runAutoUpdate(): Promise<AutoUpdateResult>;
  resolvePreviewAudio(fileReference: string, updateHash: string): Promise<PreviewResolveResult>;
  getSessionStatus(): Promise<SessionStatus>;
  loginWithPassword(username: string, password: string, keepSignedIn: boolean): Promise<SessionStatus>;
  cancelLogin(): Promise<void>;
  focusWebLogin(): Promise<void>;
  startLogin(): Promise<void>;
  logout(): Promise<void>;
  getUser(userId: number): Promise<string>;
  searchUsers(query: string): Promise<string>;
  getUserTab(userId: number, tab: string): Promise<string>;
  getSongReviews(songId: number): Promise<ReviewsResponse>;
  postReview(songId: number, recommended: boolean, comment: string): Promise<ReviewItem>;
  deleteReview(songId: number, reviewId: number): Promise<void>;
  listMyPlaylists(): Promise<PlaylistSummary[]>;
  listUserPlaylists(userId: number): Promise<PlaylistSummary[]>;
  getPlaylistDetail(playlistId: number): Promise<PlaylistDetail>;
  createPlaylist(title: string, description: string): Promise<PlaylistSummary>;
  deletePlaylist(playlistId: number): Promise<void>;
  removeSongFromPlaylist(playlistId: number, songId: number): Promise<void>;
  setSongMembership(songId: number, playlistIds: number[]): Promise<void>;
  fetchNotifications(): Promise<NotificationsResponse>;
  clearNotification(notifId: number): Promise<number>;
  clearAllNotifications(): Promise<number>;
  getUploadOptions(): Promise<UploadOptions>;
  pickUploadZip(): Promise<PickZipResult>;
  uploadChart(req: UploadRequest): Promise<number>;
  updateChart(req: UpdateChartRequest): Promise<void>;
  deleteOwnChart(songId: number): Promise<void>;
  onEvent(name: string, handler: (data: unknown) => void): () => void;
}

const wailsBridge: BridgeAPI = {
  getBootstrap: () => Backend.GetBootstrap(),
  setLanguage: (lang) => Backend.SetLanguage(lang),
  setCloseBehavior: (b) => Backend.SetCloseBehavior(b),
  setPlayerVolume: (v) => Backend.SetPlayerVolume(v),
  setPlayerShortcutHintShown: () => Backend.SetPlayerShortcutHintShown(),
  setAutoUpdateCharts: (e) => Backend.SetAutoUpdateCharts(e),
  dismissLoginPrompt: (d) => Backend.DismissLoginPrompt(d),
  chooseInstallDirectory: (rev) => Backend.ChooseInstallDirectory(rev),
  restoreDefaultDirectory: (rev) => Backend.RestoreDefaultDirectory(rev),
  confirmInstallDirectory: (rev) => Backend.ConfirmInstallDirectory(rev),
  windowAction: (action) => Backend.WindowAction(action),
  getWindowState: () => Backend.GetWindowState(),
  resolveDialog: (id, action, remember) => Backend.ResolveDialog(id, action, remember),
  openExternalURL: (url) => Backend.OpenExternalURL(url),
  getCatalog: () => Backend.GetCatalog(),
  getCatalogStatus: () => Backend.GetCatalogStatus(),
  syncCatalogManual: () => Backend.SyncCatalogManual(),
  syncCatalogAutomatic: (afterInstall) => Backend.SyncCatalogAutomatic(afterInstall),
  submitInstall: (songId, title, requestId, rev) => Backend.SubmitInstall(songId, title, requestId, rev),
  getActivity: () => Backend.GetActivity(),
  checkInstallations: (rev, charts) => Backend.CheckInstallations(rev, charts),
  indexInstallations: (rev) => Backend.IndexInstallations(rev),
  deleteChart: (rev, songId, ref, hash) => Backend.DeleteChart(rev, songId, ref, hash),
  runAutoUpdate: () => Backend.RunAutoUpdate(),
  resolvePreviewAudio: (ref, hash) => Backend.ResolvePreviewAudio(ref, hash),
  getSessionStatus: () => Backend.GetSessionStatus(),
  loginWithPassword: (u, p, keep) => Backend.LoginWithPassword(u, p, keep),
  cancelLogin: () => Backend.CancelLogin(),
  focusWebLogin: () => Backend.FocusWebLogin(),
  startLogin: () => Backend.StartLogin(),
  logout: () => Backend.Logout(),
  getUser: (uid) => Backend.GetUser(uid),
  searchUsers: (q) => Backend.SearchUsers(q),
  getUserTab: (uid, tab) => Backend.GetUserTab(uid, tab),
  getSongReviews: (sid) => Backend.GetSongReviews(sid),
  postReview: (sid, rec, comment) => Backend.PostReview(sid, rec, comment),
  deleteReview: (sid, rid) => Backend.DeleteReview(sid, rid),
  listMyPlaylists: () => Backend.ListMyPlaylists(),
  listUserPlaylists: (uid) => Backend.ListUserPlaylists(uid),
  getPlaylistDetail: (pid) => Backend.GetPlaylistDetail(pid),
  createPlaylist: (title, desc) => Backend.CreatePlaylist(title, desc),
  deletePlaylist: (pid) => Backend.DeletePlaylist(pid),
  removeSongFromPlaylist: (pid, sid) => Backend.RemoveSongFromPlaylist(pid, sid),
  setSongMembership: (sid, pids) => Backend.SetSongMembership(sid, pids),
  fetchNotifications: () => Backend.FetchNotifications(),
  clearNotification: (nid) => Backend.ClearNotification(nid),
  clearAllNotifications: () => Backend.ClearAllNotifications(),
  getUploadOptions: () => Backend.GetUploadOptions(),
  pickUploadZip: () => Backend.PickUploadZip(),
  uploadChart: (req) => Backend.UploadChart(req),
  updateChart: (req) => Backend.UpdateChart(req),
  deleteOwnChart: (sid) => Backend.DeleteOwnChart(sid),
  onEvent: (name, handler) => {
    try {
      return Events.On(name, (ev: { data?: unknown }) => handler(ev?.data));
    } catch {
      return () => {};
    }
  },
};

declare global {
  interface Window {
    __SPINSHARE_MOCK__?: Partial<BridgeAPI>;
  }
}

let testOverride: Partial<BridgeAPI> | null = null;

export function setBridgeOverride(mock: Partial<BridgeAPI> | null): void {
  testOverride = mock;
}

export function getBridge(): BridgeAPI {
  const custom = testOverride ?? (typeof window !== 'undefined' ? window.__SPINSHARE_MOCK__ : undefined);
  if (!custom) return wailsBridge;
  return new Proxy(wailsBridge, {
    get(target, prop: keyof BridgeAPI) {
      if (prop in custom && custom[prop] !== undefined) {
        return custom[prop];
      }
      return target[prop];
    },
  });
}

export function generateRequestId(): string {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}
