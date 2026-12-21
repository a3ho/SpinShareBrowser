import { create } from 'zustand';
import {
  getBridge,
  type Config,
  type HostDialog,
  type WindowState,
} from '../lib/bridge';
import { translate, type Locale, type MessageKey } from '../i18n';

export interface ChartOverlayState {
  title: string;
  songIds: number[];
}

interface AppStoreState {
  bootstrapped: boolean;
  version: string;
  config: Config | null;
  locale: Locale;
  targetDir: string;
  defaultGameDir: string;
  windowState: WindowState;
  exiting: boolean;

  // Modals & view navigation
  settingsOpen: boolean;
  authModalOpen: boolean;
  onboardingAuthActive: boolean;
  playlistsOpen: boolean;
  uploadOpen: boolean;
  syncPlaylistId: number | null;
  profileUserId: number | null;
  savedScrollY: number;
  chartOverlay: ChartOverlayState | null;
  hostDialog: HostDialog | null;

  // Actions
  setFromBootstrap: (data: {
    version: string;
    config: Config;
    targetDir: string;
    defaultGameDir: string;
    window: WindowState;
    pendingDialog?: HostDialog | null;
    sessionConnected?: boolean;
    sessionAutoRenewing?: boolean;
  }) => void;
  reloadBootstrapConfig: () => Promise<boolean>;
  setConfig: (cfg: Config, targetDir?: string) => void;
  setWindowState: (ws: WindowState) => void;
  setExiting: (exiting: boolean) => void;
  setHostDialog: (dlg: HostDialog | null) => void;

  setSettingsOpen: (open: boolean) => void;
  openAuthModal: () => void;
  closeAuthModal: () => void;
  dismissOnboardingAuth: () => Promise<void>;
  setOnboardingAuthActive: (active: boolean) => void;
  setPlaylistsOpen: (open: boolean) => void;
  setUploadOpen: (open: boolean) => void;
  setSyncPlaylistId: (id: number | null) => void;
  openProfile: (userId: number) => void;
  closeProfile: () => void;
  openChartOverlay: (title: string, songIds: number[]) => void;
  closeChartOverlay: () => void;

  changeLanguage: (lang: Locale) => Promise<void>;
  changeCloseBehavior: (behavior: string) => Promise<void>;
  changeAutoUpdate: (enabled: boolean) => Promise<void>;
  chooseInstallDirectory: () => Promise<boolean>;
  restoreDefaultDirectory: () => Promise<void>;
  confirmInstallDirectory: () => Promise<void>;
  resolveHostDialog: (action: string, remember?: boolean) => Promise<void>;
  windowAction: (action: string) => Promise<void>;
  openExternal: (url: string) => Promise<void>;
}

export const useAppStore = create<AppStoreState>((set, get) => ({
  bootstrapped: false,
  version: '3.0.0',
  config: null,
  locale: 'zh-CN',
  targetDir: '',
  defaultGameDir: '',
  windowState: { customChrome: false, visible: true, maximized: false, minimized: false },
  exiting: false,

  settingsOpen: false,
  authModalOpen: false,
  onboardingAuthActive: false,
  playlistsOpen: false,
  uploadOpen: false,
  syncPlaylistId: null,
  profileUserId: null,
  savedScrollY: 0,
  chartOverlay: null,
  hostDialog: null,

  setFromBootstrap: (data) => {
    const loc: Locale = data.config.language === 'en' ? 'en' : 'zh-CN';
    document.documentElement.lang = loc;
    const showOnboarding =
      !data.sessionConnected &&
      !data.sessionAutoRenewing &&
      !data.config.loginPromptDismissed;
    set({
      bootstrapped: true,
      version: data.version,
      config: data.config,
      locale: loc,
      targetDir: data.targetDir,
      defaultGameDir: data.defaultGameDir,
      windowState: data.window,
      hostDialog: data.pendingDialog ?? null,
      onboardingAuthActive: showOnboarding,
    });
  },

  reloadBootstrapConfig: async () => {
    try {
      const boot = await getBridge().getBootstrap();
      get().setConfig(boot.config, boot.targetDir);
      return true;
    } catch {
      return false;
    }
  },

  setConfig: (cfg, targetDir) => {
    const loc: Locale = cfg.language === 'en' ? 'en' : 'zh-CN';
    document.documentElement.lang = loc;
    set((s) => ({
      config: cfg,
      locale: loc,
      targetDir: targetDir ?? (cfg.customDirectory || s.defaultGameDir),
    }));
  },

  setWindowState: (ws) => set({ windowState: ws }),
  setExiting: (exiting) => set({ exiting }),
  setHostDialog: (dlg) => set({ hostDialog: dlg }),

  setSettingsOpen: (open) => set({ settingsOpen: open }),
  openAuthModal: () => set({ settingsOpen: false, authModalOpen: true }),
  closeAuthModal: () => set({ authModalOpen: false }),
  setOnboardingAuthActive: (active) => set({ onboardingAuthActive: active }),
  dismissOnboardingAuth: async () => {
    set({ onboardingAuthActive: false });
    try {
      const updated = await getBridge().dismissLoginPrompt(true);
      get().setConfig(updated);
    } catch {
      // Ignore persistence errors when dismissing onboarding.
    }
  },
  setPlaylistsOpen: (open) => set({ playlistsOpen: open }),
  setUploadOpen: (open) => set({ uploadOpen: open }),
  setSyncPlaylistId: (id) => set({ syncPlaylistId: id }),
  openProfile: (userId) =>
    set((s) => ({
      profileUserId: userId,
      chartOverlay: null,
      savedScrollY:
        s.profileUserId === null && typeof window !== 'undefined' ? window.scrollY : s.savedScrollY,
    })),
  closeProfile: () => set({ profileUserId: null }),
  openChartOverlay: (title, songIds) => set({ chartOverlay: { title, songIds } }),
  closeChartOverlay: () => set({ chartOverlay: null }),

  changeLanguage: async (lang) => {
    const updated = await getBridge().setLanguage(lang);
    get().setConfig(updated);
  },

  changeCloseBehavior: async (behavior) => {
    const updated = await getBridge().setCloseBehavior(behavior);
    get().setConfig(updated);
  },

  changeAutoUpdate: async (enabled) => {
    const updated = await getBridge().setAutoUpdateCharts(enabled);
    get().setConfig(updated);
  },

  chooseInstallDirectory: async () => {
    const rev = get().config?.revision;
    if (!rev) return false;
    const res = await getBridge().chooseInstallDirectory(rev);
    if (res.cancelled) return false;
    get().setConfig(res.config, res.targetDir);
    return true;
  },

  restoreDefaultDirectory: async () => {
    const rev = get().config?.revision;
    if (!rev) return;
    const updated = await getBridge().restoreDefaultDirectory(rev);
    get().setConfig(updated, get().defaultGameDir);
  },

  confirmInstallDirectory: async () => {
    const rev = get().config?.revision;
    if (!rev) return;
    const updated = await getBridge().confirmInstallDirectory(rev);
    get().setConfig(updated);
  },

  resolveHostDialog: async (action, remember = false) => {
    const dlg = get().hostDialog;
    if (!dlg) return;
    const next = await getBridge().resolveDialog(dlg.id, action, remember);
    if (next && typeof next === 'object' && 'id' in next && next.id) {
      set({ hostDialog: next });
    } else {
      set((s) => (s.hostDialog?.id === dlg.id ? { hostDialog: null } : s));
    }
  },

  windowAction: async (action) => {
    await getBridge().windowAction(action);
  },

  openExternal: async (url) => {
    try {
      await getBridge().openExternalURL(url);
    } catch {
      window.open(url, '_blank', 'noopener,noreferrer');
    }
  },
}));

export function useT() {
  const locale = useAppStore((s) => s.locale);
  return (key: MessageKey, params?: Record<string, string | number>) =>
    translate(locale, key, params);
}
