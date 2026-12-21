import { useEffect, useState } from 'react';
import * as Dialog from '@radix-ui/react-dialog';
import { useAppStore, useT } from '../stores/appStore';
import { useInstallStore } from '../stores/installStore';
import { IconCheck, IconClose, IconDownload, IconFolder } from '../lib/icons';
import { formatInstallError } from '../lib/upstreamErrors';
import styles from './QueueDock.module.css';

export function QueueDock() {
  const t = useT();
  const exiting = useAppStore((s) => s.exiting);
  const activeJobBySong = useInstallStore((s) => s.activeJobBySong);
  const jobs = Object.values(activeJobBySong);
  const visible = jobs.length > 0;

  useEffect(() => {
    if (visible) {
      document.documentElement.dataset.dockOpen = 'true';
    } else {
      delete document.documentElement.dataset.dockOpen;
    }
    return () => {
      delete document.documentElement.dataset.dockOpen;
    };
  }, [visible]);

  if (!visible) return null;

  const shown = jobs.slice(0, 3);
  const extra = jobs.length - shown.length;

  return (
    <aside
      className={`${styles.dock} ${exiting ? styles.dockExiting : ''}`}
      aria-label={t('dock.activeTitle', { count: jobs.length })}
    >
      <div className={styles.dockHeader}>
        <IconDownload size={14} className={styles.dockIcon} />
        <span className={styles.dockTitle}>
          {exiting
            ? t('dock.exitingTitle', { count: jobs.length })
            : t('dock.activeTitle', { count: jobs.length })}
        </span>
        {extra > 0 && <span className={styles.dockExtra}>{t('dock.more', { count: extra })}</span>}
      </div>
      <div className={styles.dockList}>
        {shown.map((job) => {
          const pct =
            job.state === 'downloading' && job.totalBytes > 0
              ? Math.min(99, Math.round((job.downloadedBytes / job.totalBytes) * 100))
              : job.state === 'extracting' && job.totalFiles > 0
                ? Math.min(99, Math.round((job.filesExtracted / job.totalFiles) * 100))
                : null;
          const phaseLabel =
            job.state === 'queued'
              ? t('install.actionQueued')
              : job.state === 'downloading'
                ? pct !== null
                  ? `${pct}%`
                  : t('install.actionDownloading')
                : job.state === 'validating'
                  ? t('install.actionValidating')
                  : job.totalFiles > 0
                    ? t('install.progressFiles', {
                        extracted: job.filesExtracted,
                        total: job.totalFiles,
                      })
                    : t('install.actionExtracting');

          return (
            <div key={job.id} className={styles.dockRow}>
              <span className={styles.dockChartTitle}>{job.title || `#${job.songId}`}</span>
              <div className={styles.dockBar}>
                <div
                  className={`${styles.dockBarFill} ${pct === null ? styles.dockBarIndet : ''}`}
                  style={pct !== null ? { width: `${pct}%` } : undefined}
                />
              </div>
              <span className={styles.dockPhase}>{phaseLabel}</span>
            </div>
          );
        })}
      </div>
    </aside>
  );
}

export function DirectoryConfirmDialog() {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const targetDir = useAppStore((s) => s.targetDir);
  const defaultGameDir = useAppStore((s) => s.defaultGameDir);
  const chooseInstallDirectory = useAppStore((s) => s.chooseInstallDirectory);

  const confirmChart = useInstallStore((s) => s.confirmChart);
  const confirmCallback = useInstallStore((s) => s.confirmCallback);
  const closeDirConfirm = useInstallStore((s) => s.closeDirConfirm);
  const confirmDirAndResume = useInstallStore((s) => s.confirmDirAndResume);
  const invalidateAllPresence = useInstallStore((s) => s.invalidateAllPresence);
  const refreshIndex = useInstallStore((s) => s.refreshIndex);

  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const open = confirmChart !== null || confirmCallback !== null;

  useEffect(() => {
    if (open) {
      setError('');
    }
  }, [open]);

  const handleChangeDir = async () => {
    setError('');
    setBusy(true);
    try {
      const changed = await chooseInstallDirectory();
      if (changed) {
        invalidateAllPresence();
        void refreshIndex();
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      setError(formatInstallError('', msg, locale));
    } finally {
      setBusy(false);
    }
  };

  const handleConfirm = async () => {
    setError('');
    setBusy(true);
    try {
      await confirmDirAndResume();
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      setError(formatInstallError('', msg, locale));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog.Root
      open={open}
      onOpenChange={(next) => {
        if (!next && !busy) closeDirConfirm();
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.dialog}
          aria-describedby={undefined}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <header className={styles.dialogHeader}>
            <Dialog.Title className={styles.dialogTitle}>{t('dirConfirm.title')}</Dialog.Title>
            <Dialog.Close asChild>
              <button
                type="button"
                className={styles.closeBtn}
                disabled={busy}
                aria-label={t('dialog.close')}
              >
                <IconClose size={16} />
              </button>
            </Dialog.Close>
          </header>

          <div className={styles.dialogBody}>
            <div className={styles.pathBox}>{targetDir || defaultGameDir}</div>
            {error && <p className={styles.errorText}>{error}</p>}
          </div>

          <footer className={styles.dialogFooter}>
            <button
              type="button"
              className={styles.btnSecondary}
              disabled={busy}
              onClick={() => void handleChangeDir()}
            >
              <IconFolder size={14} />
              <span>{t('dirConfirm.change')}</span>
            </button>
            <button
              type="button"
              className={styles.btnPrimary}
              disabled={busy}
              onClick={() => void handleConfirm()}
            >
              <IconCheck size={14} />
              <span>{t('dirConfirm.confirm')}</span>
            </button>
          </footer>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

export function HostConfirmDialog() {
  const t = useT();
  const hostDialog = useAppStore((s) => s.hostDialog);
  const resolveHostDialog = useAppStore((s) => s.resolveHostDialog);
  const [remember, setRemember] = useState(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    setRemember(false);
    setBusy(false);
  }, [hostDialog?.id]);

  if (!hostDialog) return null;

  const isClose = hostDialog.kind === 'close';
  const isExit = hostDialog.kind === 'exit';

  const handleResolve = async (action: string, rem: boolean) => {
    if (busy) return;
    setBusy(true);
    try {
      await resolveHostDialog(action, rem);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog.Root
      open
      onOpenChange={(next) => {
        if (!next && !busy) void handleResolve('cancel', false);
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.dialog}
          aria-describedby={undefined}
          data-testid={`host-dialog-${hostDialog.kind}`}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <header className={styles.dialogHeader}>
            <Dialog.Title className={styles.dialogTitle}>
              {isClose
                ? t('hostDialog.closeTitle')
                : isExit
                  ? t('hostDialog.exitBusyTitle')
                  : t('app.name')}
            </Dialog.Title>
            <button
              type="button"
              className={styles.closeBtn}
              disabled={busy}
              aria-label={t('dialog.close')}
              onClick={() => void handleResolve('cancel', false)}
            >
              <IconClose size={16} />
            </button>
          </header>

          <div className={styles.dialogBody}>
            <p className={styles.dialogText}>
              {isClose
                ? t('hostDialog.closeBody')
                : isExit
                  ? t('hostDialog.exitBusyBody', { count: hostDialog.activeJobs })
                  : hostDialog.message}
            </p>
            {isClose && (
              <label className={styles.checkboxRow}>
                <input
                  type="checkbox"
                  checked={remember}
                  disabled={busy}
                  onChange={(e) => setRemember(e.target.checked)}
                />
                <span>{t('hostDialog.remember')}</span>
              </label>
            )}
          </div>

          <footer className={styles.dialogFooter}>
            {isClose ? (
              <>
                <button
                  type="button"
                  className={styles.btnSecondary}
                  disabled={busy}
                  onClick={() => void handleResolve('tray', remember)}
                >
                  {t('hostDialog.toTray')}
                </button>
                <button
                  type="button"
                  className={styles.btnPrimary}
                  disabled={busy}
                  onClick={() => void handleResolve('exit', remember)}
                >
                  {t('hostDialog.quit')}
                </button>
              </>
            ) : isExit ? (
              <>
                <button
                  type="button"
                  className={styles.btnSecondary}
                  disabled={busy}
                  onClick={() => void handleResolve('cancel', false)}
                >
                  {t('hostDialog.keepRunning')}
                </button>
                <button
                  type="button"
                  className={styles.btnPrimary}
                  disabled={busy}
                  onClick={() => void handleResolve('wait_exit', false)}
                >
                  {t('hostDialog.waitExit')}
                </button>
              </>
            ) : (
              <button
                type="button"
                className={styles.btnPrimary}
                disabled={busy}
                onClick={() => void handleResolve('ok', false)}
              >
                {t('settings.done')}
              </button>
            )}
          </footer>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

export function DeleteDifferentDialog() {
  const t = useT();
  const confirmDeleteChart = useInstallStore((s) => s.confirmDeleteChart);
  const closeDeleteConfirm = useInstallStore((s) => s.closeDeleteConfirm);
  const confirmDeleteDifferentChart = useInstallStore((s) => s.confirmDeleteDifferentChart);
  const [busy, setBusy] = useState(false);

  if (!confirmDeleteChart) return null;

  const handleConfirm = async () => {
    setBusy(true);
    try {
      await confirmDeleteDifferentChart();
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog.Root
      open
      onOpenChange={(next) => {
        if (!next && !busy) closeDeleteConfirm();
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.dialog}
          aria-describedby={undefined}
          data-testid="delete-different-dialog"
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <header className={styles.dialogHeader}>
            <Dialog.Title className={styles.dialogTitle}>{t('deleteConfirm.title')}</Dialog.Title>
            <Dialog.Close asChild>
              <button
                type="button"
                className={styles.closeBtn}
                disabled={busy}
                aria-label={t('dialog.close')}
              >
                <IconClose size={16} />
              </button>
            </Dialog.Close>
          </header>

          <div className={styles.dialogBody}>
            <p className={styles.dialogText}>
              {t('deleteConfirm.body', { title: confirmDeleteChart.title })}
            </p>
          </div>

          <footer className={styles.dialogFooter}>
            <button
              type="button"
              className={styles.btnSecondary}
              disabled={busy}
              onClick={closeDeleteConfirm}
            >
              {t('deleteConfirm.cancel')}
            </button>
            <button
              type="button"
              className="btn-danger"
              disabled={busy}
              data-testid="confirm-delete-different-btn"
              onClick={() => void handleConfirm()}
            >
              {t('deleteConfirm.confirm')}
            </button>
          </footer>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
