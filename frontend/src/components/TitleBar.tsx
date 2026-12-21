import React, { useEffect, useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import {
  IconArrowUp,
  IconClose,
  IconMaximize,
  IconMinimize,
  IconRestore,
  IconSettings,
  IconUser,
} from '../lib/icons';
import { useAppStore, useT } from '../stores/appStore';
import { useSessionStore } from '../stores/sessionStore';
import { GlobalPlayer } from './GlobalPlayer';
import { NotificationsPopover } from './NotificationsPopover';
import styles from './TitleBar.module.css';

interface TitleBarProps {
  modalOpen: boolean;
}

export const TitleBar: React.FC<TitleBarProps> = ({ modalOpen }) => {
  const t = useT();
  const windowState = useAppStore((s) => s.windowState);
  const windowAction = useAppStore((s) => s.windowAction);
  const setSettingsOpen = useAppStore((s) => s.setSettingsOpen);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const onboardingAuthActive = useAppStore((s) => s.onboardingAuthActive);
  const setPlaylistsOpen = useAppStore((s) => s.setPlaylistsOpen);
  const setUploadOpen = useAppStore((s) => s.setUploadOpen);
  const openProfile = useAppStore((s) => s.openProfile);
  const closeProfile = useAppStore((s) => s.closeProfile);

  const session = useSessionStore((s) => s.status);
  const avatarUrl = useSessionStore((s) => s.avatarUrl);
  const logout = useSessionStore((s) => s.logout);

  const [showBackToTop, setShowBackToTop] = useState(false);
  const [accountOpen, setAccountOpen] = useState(false);

  useEffect(() => {
    const onScroll = () => {
      const threshold = Math.max(300, window.innerHeight * 0.5);
      setShowBackToTop(window.scrollY > threshold);
    };
    onScroll();
    window.addEventListener('scroll', onScroll, { passive: true });
    window.addEventListener('resize', onScroll, { passive: true });
    return () => {
      window.removeEventListener('scroll', onScroll);
      window.removeEventListener('resize', onScroll);
    };
  }, []);

  const scrollToTop = () => {
    const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
    window.scrollTo({ top: 0, behavior: reduced ? 'auto' : 'smooth' });
  };

  const fullscreenModalCoveringBar = modalOpen && !onboardingAuthActive;

  return (
    <header
      className={`${styles.topbar} ${windowState.customChrome ? styles.customChrome : ''} ${modalOpen ? styles.noDrag : ''} ${fullscreenModalCoveringBar ? styles.modalCovered : ''}`}
      data-testid="topbar"
    >
      <div className={styles.left}>
        <a
          href="#results"
          className={styles.brand}
          onClick={(e) => {
            e.preventDefault();
            closeProfile();
            scrollToTop();
          }}
        >
          <img
            src="/favicon.png"
            alt=""
            className={`${styles.brandIcon} ${showBackToTop ? styles.iconHidden : ''}`}
          />
          <span className={styles.brandName}>{t('app.name')}</span>
        </a>

        <button
          type="button"
          className={`${styles.backToTop} ${showBackToTop ? styles.backToTopVisible : ''}`}
          aria-label={t('app.backToTop')}
          aria-hidden={!showBackToTop}
          tabIndex={showBackToTop ? 0 : -1}
          onClick={scrollToTop}
        >
          <IconArrowUp size={18} />
        </button>
      </div>

      <div className={styles.center}>
        <GlobalPlayer modalOpen={modalOpen} />
      </div>

      <div className={styles.right}>
        <div className={styles.actions}>
          {session.connected && <NotificationsPopover />}

          {session.connected && (
            <Popover.Root open={accountOpen} onOpenChange={setAccountOpen}>
              <Popover.Trigger asChild>
                <button
                  type="button"
                  className={styles.accountChip}
                  aria-label={t('nav.accountMenu', { username: session.username })}
                  data-testid="account-chip"
                >
                  {avatarUrl ? (
                    <img src={avatarUrl} alt="" className={styles.avatar} />
                  ) : (
                    <span className={styles.avatarFallback} aria-hidden="true">
                      {session.username.slice(0, 1).toUpperCase()}
                    </span>
                  )}
                  <span className={styles.username}>{session.username}</span>
                </button>
              </Popover.Trigger>
              <Popover.Portal>
                <Popover.Content
                  side="bottom"
                  align="end"
                  sideOffset={8}
                  className={styles.accountMenu}
                  onOpenAutoFocus={(e) => e.preventDefault()}
                  onCloseAutoFocus={(e) => e.preventDefault()}
                >
                  <button
                    type="button"
                    className={styles.menuItem}
                    onClick={() => {
                      setAccountOpen(false);
                      setPlaylistsOpen(true);
                    }}
                  >
                    {t('account.myPlaylists')}
                  </button>
                  <button
                    type="button"
                    className={styles.menuItem}
                    onClick={() => {
                      setAccountOpen(false);
                      openProfile(session.userId);
                    }}
                  >
                    {t('account.myProfile')}
                  </button>
                  <div className={styles.menuDivider} />
                  <button
                    type="button"
                    className={styles.menuItem}
                    onClick={() => {
                      setAccountOpen(false);
                      setUploadOpen(true);
                    }}
                  >
                    {t('account.uploadChart')}
                  </button>
                  <div className={styles.menuDivider} />
                  <button
                    type="button"
                    className={`${styles.menuItem} ${styles.menuDanger}`}
                    onClick={() => {
                      setAccountOpen(false);
                      void logout();
                    }}
                  >
                    {t('account.signOut')}
                  </button>
                </Popover.Content>
              </Popover.Portal>
            </Popover.Root>
          )}

          {!session.connected && !onboardingAuthActive && (
            <button
              type="button"
              className={styles.signInBtn}
              aria-label={
                session.loginActive || session.autoRenewing
                  ? t('account.signingIn')
                  : t('account.signIn')
              }
              data-testid="topbar-sign-in"
              onClick={openAuthModal}
            >
              <IconUser size={15} />
              <span className={styles.signInLabel}>
                {session.loginActive || session.autoRenewing ? t('auth.submitting') : t('nav.signIn')}
              </span>
            </button>
          )}

          <button
            type="button"
            className={styles.settingsBtn}
            aria-label={t('nav.settings')}
            data-testid="settings-open"
            onClick={() => setSettingsOpen(true)}
          >
            <IconSettings size={16} />
            <span className={styles.settingsLabel}>{t('nav.settings')}</span>
          </button>
        </div>

        {windowState.customChrome && (
          <div className={styles.windowControls} data-testid="window-controls">
            <button
              type="button"
              className={`${styles.winBtn} ${styles.winMinimize}`}
              aria-label={t('window.minimize')}
              onClick={() => void windowAction('minimize')}
            >
              <IconMinimize size={12} />
            </button>
            <button
              type="button"
              className={`${styles.winBtn} ${styles.winMaximize}`}
              aria-label={windowState.maximized ? t('window.restore') : t('window.maximize')}
              onClick={() => void windowAction('maximize')}
            >
              {windowState.maximized ? <IconRestore size={12} /> : <IconMaximize size={12} />}
            </button>
            <button
              type="button"
              className={`${styles.winBtn} ${styles.winClose}`}
              aria-label={t('window.close')}
              onClick={() => void windowAction('close')}
            >
              <IconClose size={13} />
            </button>
          </div>
        )}
      </div>
    </header>
  );
};
