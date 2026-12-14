import { useEffect, useState } from 'react';
import { useAppStore, useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useInstallStore } from '../stores/installStore';
import { formatDuration, type MessageKey } from '../i18n';
import { IconAlert, IconCheck, IconClose, IconRefresh } from '../lib/icons';
import styles from './StartupSyncModal.module.css';

function mapSyncErrorKey(code: string): MessageKey {
  switch (code) {
    case 'charts_access_denied':
      return 'sync.errAccessDenied';
    case 'charts_rate_limited':
      return 'sync.errRateLimited';
    case 'charts_timeout':
      return 'sync.errTimeout';
    case 'charts_server_error':
      return 'sync.errServer';
    case 'charts_invalid_response':
      return 'sync.errInvalid';
    case 'charts_cache_error':
      return 'sync.errCache';
    default:
      return 'sync.errNetwork';
  }
}

export function StartupSyncModal() {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const windowAction = useAppStore((s) => s.windowAction);

  const open = useCatalogStore((s) => s.startupOpen);
  const mode = useCatalogStore((s) => s.startupMode);
  const isFirst = useCatalogStore((s) => s.startupIsFirst);
  const errorCode = useCatalogStore((s) => s.startupErrorCode);
  const status = useCatalogStore((s) => s.status);
  const progress = useCatalogStore((s) => s.progress);
  const syncManual = useCatalogStore((s) => s.syncManual);
  const dismissStartupWithLocal = useCatalogStore((s) => s.dismissStartupWithLocal);

  const [cooldownLeft, setCooldownLeft] = useState(0);

  useEffect(() => {
    if (!open || mode !== 'error') {
      setCooldownLeft(0);
      return;
    }
    const baseSec = status?.retryAfterSeconds ?? 0;
    const deadline = Date.now() + baseSec * 1000;
    const update = () => {
      const rem = Math.max(0, Math.ceil((deadline - Date.now()) / 1000));
      setCooldownLeft(rem);
    };
    update();
    const id = window.setInterval(update, 1000);
    return () => window.clearInterval(id);
  }, [open, mode, status?.retryAfterSeconds]);

  if (!open) return null;

  const hasLocal = Boolean(status?.hasData);
  const receivedMB = (Math.max(0, progress.bytesReceived) / (1024 * 1024)).toFixed(2);
  const totalMB =
    progress.contentLength > 0 ? (progress.contentLength / (1024 * 1024)).toFixed(2) : null;
  const pct =
    mode === 'success'
      ? 100
      : progress.contentLength > 0
        ? Math.min(99, Math.round((progress.bytesReceived / progress.contentLength) * 100))
        : null;

  let phaseLabel = t('sync.phaseConnecting');
  if (progress.phase === 'saving') {
    phaseLabel = t('sync.phaseSaving');
  } else if (progress.phase === 'receiving') {
    phaseLabel = totalMB
      ? t('sync.phaseReceivingOf', { received: receivedMB, total: totalMB })
      : t('sync.phaseReceiving', { received: receivedMB });
  }

  return (
    <div className={styles.scrim} role="dialog" aria-modal="true" aria-labelledby="startup-sync-title">
      <div className={styles.card}>
        <div className={styles.header}>
          <div
            className={`${styles.badge} ${
              mode === 'success'
                ? styles.badgeSuccess
                : mode === 'error'
                  ? styles.badgeError
                  : styles.badgeLoading
            }`}
          >
            {mode === 'success' ? (
              <IconCheck size={18} />
            ) : mode === 'error' ? (
              <IconAlert size={18} />
            ) : (
              <IconRefresh size={18} className={styles.spin} />
            )}
          </div>
          <div className={styles.titleBlock}>
            <h2 id="startup-sync-title" className={styles.title}>
              {mode === 'success'
                ? t('sync.successTitle')
                : mode === 'error'
                  ? t('sync.errorTitle')
                  : t('sync.startupTitle')}
            </h2>
            <p className={styles.subtitle}>
              {mode === 'error'
                ? t(mapSyncErrorKey(errorCode))
                : isFirst
                  ? t('sync.startupFirst')
                  : t('sync.startupStale')}
            </p>
          </div>
        </div>

        {mode !== 'error' && (
          <div className={styles.progressSection}>
            <div className={styles.track} role="progressbar" aria-valuenow={pct ?? undefined} aria-valuemin={0} aria-valuemax={100}>
              {pct !== null ? (
                <div
                  className={`${styles.fill} ${mode === 'success' ? styles.fillSuccess : ''}`}
                  style={{ width: `${pct}%` }}
                />
              ) : (
                <div className={styles.fillIndeterminate} />
              )}
            </div>
            <div className={styles.progressMeta}>
              <span>{mode === 'success' ? t('sync.currentDataCount', { count: status?.chartCount ?? 0 }) : phaseLabel}</span>
              {pct !== null && <span>{pct}%</span>}
            </div>
          </div>
        )}

        {mode === 'error' && (
          <>
            <dl className={styles.metaGrid}>
              <div className={styles.metaRow}>
                <dt>{t('sync.retryLabel')}</dt>
                <dd>
                  {cooldownLeft > 0
                    ? t('sync.retryIn', { time: formatDuration(cooldownLeft, locale) })
                    : t('sync.retryAvailable')}
                </dd>
              </div>
              <div className={styles.metaRow}>
                <dt>{t('sync.currentDataLabel')}</dt>
                <dd>
                  {hasLocal
                    ? t('sync.currentDataCount', { count: status?.chartCount ?? 0 })
                    : t('sync.currentDataEmpty')}
                </dd>
              </div>
            </dl>

            <div className={styles.actions}>
              <button
                type="button"
                className={styles.btnPrimary}
                disabled={cooldownLeft > 0}
                onClick={() => void syncManual(true)}
              >
                <IconRefresh size={14} />
                <span>{t('sync.retryAction')}</span>
              </button>
              {hasLocal ? (
                <button
                  type="button"
                  className={styles.btnSecondary}
                  onClick={dismissStartupWithLocal}
                >
                  {t('sync.useLocal')}
                </button>
              ) : (
                <button
                  type="button"
                  className={styles.btnGhost}
                  onClick={() => void windowAction('exit')}
                >
                  {t('sync.quitApp')}
                </button>
              )}
            </div>
          </>
        )}
      </div>
    </div>
  );
}

export function SyncToastBanner() {
  const t = useT();
  const toast = useCatalogStore((s) => s.toast);
  const clearToast = useCatalogStore((s) => s.clearToast);
  const activeJobs = useInstallStore((s) => s.activeJobsCount);

  useEffect(() => {
    if (!toast) return;
    const ms = toast.kind === 'error' ? 7000 : 4200;
    const timer = window.setTimeout(() => clearToast(), ms);
    return () => window.clearTimeout(timer);
  }, [toast, clearToast]);

  if (!toast) return null;

  return (
    <div
      className={`${styles.toast} ${styles[`toast_${toast.kind}`]} ${
        activeJobs > 0 ? styles.toastRaised : ''
      }`}
      role={toast.kind === 'error' ? 'alert' : 'status'}
      aria-live={toast.kind === 'error' ? 'assertive' : 'polite'}
    >
      <span className={styles.toastText}>{toast.message}</span>
      <button
        type="button"
        className={styles.toastClose}
        aria-label={t('window.close')}
        onClick={clearToast}
      >
        <IconClose size={13} />
      </button>
    </div>
  );
}
