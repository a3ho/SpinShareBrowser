import React, { useEffect, useRef, useState } from 'react';
import * as Dialog from '@radix-ui/react-dialog';
import {
  IconCheck,
  IconClose,
  IconExternalLink,
  IconEye,
  IconEyeOff,
  IconRefresh,
  IconShield,
} from '../lib/icons';
import { useAppStore, useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useSessionStore } from '../stores/sessionStore';
import styles from './AuthModal.module.css';

function mapAuthError(err: unknown): {
  code: 'invalid_credentials' | 'account_disabled' | 'web_login_required' | 'login_cancelled' | 'network';
} {
  const raw = (err instanceof Error ? err.message : String(err ?? '')).toLowerCase();
  if (raw.includes('login_cancelled') || raw.includes('context canceled')) {
    return { code: 'login_cancelled' };
  }
  if (raw.includes('invalid_credentials')) {
    return { code: 'invalid_credentials' };
  }
  if (raw.includes('account_disabled')) {
    return { code: 'account_disabled' };
  }
  if (raw.includes('web_login_required')) {
    return { code: 'web_login_required' };
  }
  return { code: 'network' };
}

export const AuthModal: React.FC = () => {
  const t = useT();
  const onboardingActive = useAppStore((s) => s.onboardingAuthActive);
  const modalOpen = useAppStore((s) => s.authModalOpen);
  const closeAuthModal = useAppStore((s) => s.closeAuthModal);
  const dismissOnboardingAuth = useAppStore((s) => s.dismissOnboardingAuth);
  const openExternal = useAppStore((s) => s.openExternal);

  const session = useSessionStore((s) => s.status);
  const loginWithPassword = useSessionStore((s) => s.loginWithPassword);
  const startWebLogin = useSessionStore((s) => s.startLogin);
  const focusWebLogin = useSessionStore((s) => s.focusWebLogin);
  const cancelLogin = useSessionStore((s) => s.cancelLogin);

  const syncing = useCatalogStore((s) => s.syncing);
  const syncProgress = useCatalogStore((s) => s.progress);

  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [keepSignedIn, setKeepSignedIn] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [errorCode, setErrorCode] = useState<string>('');

  const userInputRef = useRef<HTMLInputElement>(null);
  const passInputRef = useRef<HTMLInputElement>(null);

  const visible = onboardingActive || modalOpen;
  const isOnboarding = onboardingActive && !modalOpen;

  // Sync saved username when opening and clear transient secrets when closing.
  useEffect(() => {
    if (visible) {
      setErrorCode('');
      setShowPassword(false);
      if (session.savedUsername && !username) {
        setUsername(session.savedUsername);
      }
      // For non-dialog onboarding stage, synchronously focus only if the user has not focused another input yet.
      if (
        isOnboarding &&
        (!document.activeElement ||
          document.activeElement === document.body ||
          document.activeElement === document.documentElement)
      ) {
        const hasUser = Boolean(session.savedUsername || username.trim());
        (hasUser ? passInputRef.current : userInputRef.current)?.focus({ preventScroll: true });
      }
    } else {
      setPassword('');
      setSubmitting(false);
      setErrorCode('');
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [visible, isOnboarding]);

  // Close automatically the moment sign-in succeeds from any channel.
  useEffect(() => {
    if (session.connected && visible) {
      setPassword('');
      setSubmitting(false);
      setErrorCode('');
      closeAuthModal();
      useAppStore.getState().setOnboardingAuthActive(false);
    }
  }, [session.connected, visible, closeAuthModal]);

  // Block background scroll & interaction while the full-stage onboarding screen is active.
  useEffect(() => {
    if (!isOnboarding) return;
    const prevHtmlOverflow = document.documentElement.style.overflow;
    const prevBodyOverflow = document.body.style.overflow;
    document.documentElement.style.overflow = 'hidden';
    document.body.style.overflow = 'hidden';
    const bgEls = [
      document.querySelector('main'),
      document.querySelector('footer'),
    ].filter((el): el is HTMLElement => el instanceof HTMLElement);
    for (const el of bgEls) {
      el.inert = true;
    }
    return () => {
      document.documentElement.style.overflow = prevHtmlOverflow;
      document.body.style.overflow = prevBodyOverflow;
      for (const el of bgEls) {
        el.inert = false;
      }
    };
  }, [isOnboarding]);

  if (!visible) return null;

  const isBusy = submitting || session.loginActive;
  const isWebWaiting = session.webLoginActive;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const u = username.trim();
    if (!u || !password || isBusy) return;
    setSubmitting(true);
    setErrorCode('');
    try {
      await loginWithPassword(u, password, keepSignedIn);
      setPassword('');
    } catch (err) {
      const mapped = mapAuthError(err);
      if (mapped.code === 'login_cancelled') {
        setErrorCode('');
      } else {
        setErrorCode(mapped.code);
      }
    } finally {
      setSubmitting(false);
    }
  };

  const handleCancel = async () => {
    await cancelLogin().catch(() => {});
    setSubmitting(false);
    setErrorCode('');
  };

  const handleCloseModal = () => {
    if (isBusy) {
      void cancelLogin().catch(() => {});
    }
    closeAuthModal();
  };

  const handleSkipOnboarding = () => {
    if (isBusy) {
      void cancelLogin().catch(() => {});
    }
    void dismissOnboardingAuth();
  };

  const handleStartWebFallback = async () => {
    setErrorCode('');
    try {
      await startWebLogin();
    } catch {
      setErrorCode('network');
    }
  };

  const errorMessage =
    errorCode === 'invalid_credentials'
      ? t('auth.errInvalidCredentials')
      : errorCode === 'account_disabled'
        ? t('auth.errAccountDisabled')
        : errorCode === 'web_login_required'
          ? t('auth.errWebLoginRequired')
          : errorCode
            ? t('auth.errNetwork')
            : '';

  const renderCardBody = () => (
    <div className={styles.cardBody}>
      <div className={styles.brandHeader}>
        <img
          src="/favicon.png"
          alt=""
          width={44}
          height={44}
          decoding="sync"
          loading="eager"
          className={styles.logo}
        />
        <div className={styles.headingBlock}>
          <h1 className={styles.title}>{t('auth.onboardingTitle')}</h1>
          <p className={styles.subtitle}>{t('auth.onboardingSubtitle')}</p>
        </div>
      </div>

      {isOnboarding && (
        <ul className={styles.perks} aria-label={t('auth.onboardingSubtitle')}>
          <li className={styles.perkItem}>
            <span className={styles.perkIcon} aria-hidden="true">
              <IconCheck size={13} />
            </span>
            <span>{t('auth.perkPlaylists')}</span>
          </li>
          <li className={styles.perkItem}>
            <span className={styles.perkIcon} aria-hidden="true">
              <IconCheck size={13} />
            </span>
            <span>{t('auth.perkReviews')}</span>
          </li>
          <li className={styles.perkItem}>
            <span className={styles.perkIcon} aria-hidden="true">
              <IconCheck size={13} />
            </span>
            <span>{t('auth.perkAccount')}</span>
          </li>
        </ul>
      )}

      {session.needsReauth && !errorMessage && (
        <div className={styles.noticeBanner} role="status">
          {t('auth.reauthNotice')}
        </div>
      )}

      {isWebWaiting ? (
        <div className={styles.webWaitingBox} data-testid="auth-web-waiting">
          <div className={styles.webWaitingRow}>
            <IconRefresh size={18} className={styles.spin} />
            <p className={styles.webWaitingText}>{t('auth.webWindowWaiting')}</p>
          </div>
          <div className={styles.webWaitingActions}>
            <button
              type="button"
              className="btn-primary"
              onClick={() => void focusWebLogin()}
            >
              {t('auth.focusWebWindow')}
            </button>
            <button
              type="button"
              className="btn-secondary"
              onClick={() => void handleCancel()}
            >
              {t('auth.cancel')}
            </button>
          </div>
        </div>
      ) : (
        <form className={styles.form} onSubmit={(e) => void handleSubmit(e)}>
          <div className={styles.field}>
            <label htmlFor="auth-username" className={styles.label}>
              {t('auth.usernameLabel')}
            </label>
            <input
              ref={userInputRef}
              id="auth-username"
              type="text"
              autoComplete="username"
              className={styles.input}
              placeholder={t('auth.usernamePlaceholder')}
              value={username}
              disabled={isBusy}
              maxLength={128}
              onChange={(e) => {
                setUsername(e.target.value);
                if (errorCode) setErrorCode('');
              }}
            />
          </div>

          <div className={styles.field}>
            <label htmlFor="auth-password" className={styles.label}>
              {t('auth.passwordLabel')}
            </label>
            <div className={styles.passwordWrap}>
              <input
                ref={passInputRef}
                id="auth-password"
                type={showPassword ? 'text' : 'password'}
                autoComplete="current-password"
                className={`${styles.input} ${styles.passwordInput}`}
                placeholder={t('auth.passwordPlaceholder')}
                value={password}
                disabled={isBusy}
                maxLength={512}
                onChange={(e) => {
                  setPassword(e.target.value);
                  if (errorCode) setErrorCode('');
                }}
              />
              <button
                type="button"
                className={styles.eyeBtn}
                aria-label={showPassword ? t('auth.hidePassword') : t('auth.showPassword')}
                aria-pressed={showPassword}
                disabled={isBusy}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => setShowPassword((v) => !v)}
                data-testid="auth-password-toggle"
              >
                {showPassword ? <IconEyeOff size={15} /> : <IconEye size={15} />}
              </button>
            </div>
          </div>

          <label className={styles.keepRow}>
            <input
              type="checkbox"
              className={styles.checkbox}
              checked={keepSignedIn}
              disabled={isBusy}
              onChange={(e) => setKeepSignedIn(e.target.checked)}
            />
            <span className={styles.keepTextWrap}>
              <span className={styles.keepTitle}>
                <IconShield size={13} className={styles.shieldIcon} />
                <span>{t('auth.keepSignedIn')}</span>
              </span>
              <span className={styles.keepHint}>{t('auth.keepSignedInHint')}</span>
            </span>
          </label>

          {errorMessage && (
            <div className={styles.errorBox} role="alert" data-testid="auth-error">
              <p className={styles.errorText}>{errorMessage}</p>
              {errorCode === 'web_login_required' && (
                <button
                  type="button"
                  className="btn-secondary"
                  onClick={() => void handleStartWebFallback()}
                >
                  {t('auth.useWebWindow')}
                </button>
              )}
            </div>
          )}

          <div className={styles.submitRow}>
            <button
              type="submit"
              className={`btn-primary ${styles.submitBtn}`}
              disabled={isBusy || !username.trim() || !password}
              data-testid="auth-submit-btn"
            >
              {isBusy ? t('auth.submitting') : t('auth.submit')}
            </button>
            {isBusy && (
              <button
                type="button"
                className="btn-secondary"
                onClick={() => void handleCancel()}
                data-testid="auth-cancel-btn"
              >
                {t('auth.cancel')}
              </button>
            )}
          </div>

          <div className={styles.auxRow}>
            <button
              type="button"
              className={styles.textLink}
              onClick={() => void openExternal('https://spinsha.re/register/')}
            >
              <span>{t('auth.register')}</span>
              <IconExternalLink size={11} />
            </button>
            <span className={styles.sepDot} aria-hidden="true">·</span>
            <button
              type="button"
              className={styles.textLink}
              onClick={() => void openExternal('https://spinsha.re/resetting/request')}
            >
              <span>{t('auth.forgotPassword')}</span>
              <IconExternalLink size={11} />
            </button>
          </div>
        </form>
      )}

      <div className={styles.footerRow}>
        {isOnboarding && (
          <button
            type="button"
            className={styles.skipBtn}
            onClick={handleSkipOnboarding}
            data-testid="auth-skip-btn"
          >
            {t('auth.skip')}
          </button>
        )}
        {!isWebWaiting && (
          <button
            type="button"
            className={styles.fallbackLink}
            disabled={isBusy}
            onClick={() => void handleStartWebFallback()}
            data-testid="auth-web-fallback-btn"
          >
            {t('auth.useWebWindow')}
          </button>
        )}
      </div>

      {isOnboarding && syncing && (
        <div className={`${styles.bgSyncNote} tabular-nums`} role="status">
          {syncProgress.phase === 'receiving' && syncProgress.bytesReceived > 0
            ? `${t('auth.bgSyncing')} ${(syncProgress.bytesReceived / (1024 * 1024)).toFixed(1)} MB`
            : t('auth.bgSyncing')}
        </div>
      )}
    </div>
  );

  // Full-stage onboarding surface (keeps top custom titlebar visible so window controls always work).
  if (isOnboarding) {
    return (
      <div
        className={styles.onboardingStage}
        role="region"
        aria-label={t('auth.onboardingTitle')}
        data-testid="auth-onboarding"
      >
        <div className={styles.onboardingCard}>{renderCardBody()}</div>
      </div>
    );
  }

  // On-demand centered modal (triggered from topbar, reviews, or Settings).
  return (
    <Dialog.Root
      open={modalOpen}
      onOpenChange={(next) => {
        if (!next) handleCloseModal();
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.modalCard}
          aria-describedby={undefined}
          data-testid="auth-modal"
          onOpenAutoFocus={(e) => {
            e.preventDefault();
            const hasUser = Boolean(session.savedUsername || username.trim());
            (hasUser ? passInputRef.current : userInputRef.current)?.focus({ preventScroll: true });
          }}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <Dialog.Title className="sr-only">{t('auth.onboardingTitle')}</Dialog.Title>
          <Dialog.Close asChild>
            <button
              type="button"
              className={styles.closeBtn}
              aria-label={t('dialog.close')}
            >
              <IconClose size={15} />
            </button>
          </Dialog.Close>
          {renderCardBody()}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
};
