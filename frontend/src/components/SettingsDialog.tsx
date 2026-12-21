import { useEffect, useState } from 'react';
import * as Dialog from '@radix-ui/react-dialog';
import * as Switch from '@radix-ui/react-switch';
import { useAppStore, useT } from '../stores/appStore';
import { useInstallStore } from '../stores/installStore';
import { useSessionStore } from '../stores/sessionStore';
import { ChoiceSelect } from './ChoiceSelect';
import { HelpPopover } from './HelpPopover';
import { IconCheck, IconClose, IconFolder, IconLogOut, IconUser } from '../lib/icons';
import { formatInstallError, handleUpstreamError } from '../lib/upstreamErrors';
import styles from './SettingsDialog.module.css';

export function SettingsDialog() {
  const t = useT();
  const open = useAppStore((s) => s.settingsOpen);
  const setOpen = useAppStore((s) => s.setSettingsOpen);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const config = useAppStore((s) => s.config);
  const locale = useAppStore((s) => s.locale);
  const version = useAppStore((s) => s.version);
  const targetDir = useAppStore((s) => s.targetDir);
  const defaultGameDir = useAppStore((s) => s.defaultGameDir);
  const changeLanguage = useAppStore((s) => s.changeLanguage);
  const changeCloseBehavior = useAppStore((s) => s.changeCloseBehavior);
  const changeAutoUpdate = useAppStore((s) => s.changeAutoUpdate);
  const chooseInstallDirectory = useAppStore((s) => s.chooseInstallDirectory);
  const restoreDefaultDirectory = useAppStore((s) => s.restoreDefaultDirectory);

  const activeJobsCount = useInstallStore((s) => s.activeJobsCount);
  const invalidateAllPresence = useInstallStore((s) => s.invalidateAllPresence);
  const refreshIndex = useInstallStore((s) => s.refreshIndex);

  const session = useSessionStore((s) => s.status);
  const avatarUrl = useSessionStore((s) => s.avatarUrl);
  const logout = useSessionStore((s) => s.logout);

  const [dirError, setDirError] = useState('');
  const [accountError, setAccountError] = useState('');
  const [busyDir, setBusyDir] = useState(false);

  useEffect(() => {
    if (open) {
      setDirError('');
      setAccountError('');
    }
  }, [open]);

  const isCustomDir = Boolean(config?.customDirectory);
  const dirLocked = activeJobsCount > 0 || busyDir;

  const handleChooseDir = async () => {
    setDirError('');
    setBusyDir(true);
    try {
      const changed = await chooseInstallDirectory();
      if (changed) {
        invalidateAllPresence();
        void refreshIndex();
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      setDirError(formatInstallError('', msg, locale));
    } finally {
      setBusyDir(false);
    }
  };

  const handleRestoreDir = async () => {
    setDirError('');
    setBusyDir(true);
    try {
      await restoreDefaultDirectory();
      invalidateAllPresence();
      void refreshIndex();
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      setDirError(formatInstallError('', msg, locale));
    } finally {
      setBusyDir(false);
    }
  };

  const handleLogin = () => {
    setAccountError('');
    openAuthModal();
  };

  const handleLogout = async () => {
    setAccountError('');
    try {
      await logout();
    } catch (err) {
      setAccountError(handleUpstreamError(err, locale, 'account.errSignOutFailed'));
    }
  };

  return (
    <Dialog.Root
      open={open}
      onOpenChange={(next) => {
        if (!next && busyDir) return;
        setOpen(next);
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.content}
          aria-describedby={undefined}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <header className={styles.header}>
            <Dialog.Title className={styles.title}>{t('settings.title')}</Dialog.Title>
            <Dialog.Close asChild>
              <button
                type="button"
                className={styles.closeBtn}
                disabled={busyDir}
                aria-label={t('dialog.close')}
              >
                <IconClose size={16} />
              </button>
            </Dialog.Close>
          </header>

          <div className={styles.body}>
            {/* Language */}
            <section className={styles.row}>
              <div className={styles.rowLabel}>
                <span className={styles.labelText}>{t('settings.language')}</span>
              </div>
              <div className={styles.rowControl}>
                <ChoiceSelect
                  value={locale}
                  onValueChange={(v) => void changeLanguage(v === 'en' ? 'en' : 'zh-CN')}
                  ariaLabel={t('settings.language')}
                  options={[
                    { value: 'en', label: t('language.en') },
                    { value: 'zh-CN', label: t('language.zh-CN') },
                  ]}
                />
              </div>
            </section>

            {/* Close behavior */}
            <section className={styles.row}>
              <div className={styles.rowLabel}>
                <span className={styles.labelText}>{t('settings.closeBehavior')}</span>
                <HelpPopover ariaLabel={t('settings.closeHelpAria')}>
                  <p className={styles.helpText}>{t('settings.closeHelpBody')}</p>
                </HelpPopover>
              </div>
              <div className={styles.rowControl}>
                <ChoiceSelect
                  value={config?.closeBehavior || 'ask'}
                  onValueChange={(v) => void changeCloseBehavior(v)}
                  ariaLabel={t('settings.closeBehavior')}
                  options={[
                    { value: 'ask', label: t('settings.closeAsk') },
                    { value: 'tray', label: t('settings.closeTray') },
                    { value: 'exit', label: t('settings.closeExit') },
                  ]}
                />
              </div>
            </section>

            {/* Install directory */}
            <section className={styles.block}>
              <div className={styles.rowLabel}>
                <span className={styles.labelText}>{t('settings.installDir')}</span>
              </div>
              <div className={styles.pathBox} data-testid="settings-install-dir">
                {targetDir || defaultGameDir}
              </div>
              <div className={styles.dirActions}>
                <button
                  type="button"
                  className={styles.btnSecondary}
                  disabled={dirLocked}
                  onClick={() => void handleChooseDir()}
                >
                  <IconFolder size={14} />
                  <span>{t('settings.chooseFolder')}</span>
                </button>
                {isCustomDir && (
                  <button
                    type="button"
                    className={styles.btnGhost}
                    disabled={dirLocked}
                    onClick={() => void handleRestoreDir()}
                  >
                    {t('settings.restoreDefault')}
                  </button>
                )}
              </div>
              {dirError && <p className={styles.errorText}>{dirError}</p>}
            </section>

            {/* Auto-update charts */}
            <section className={styles.row}>
              <div className={styles.rowLabel}>
                <label htmlFor="settings-autoupdate" className={styles.labelText}>
                  {t('settings.autoUpdate')}
                </label>
                <HelpPopover ariaLabel={t('settings.autoUpdateHelpAria')}>
                  <p className={styles.helpText}>{t('settings.autoUpdateHelpBody')}</p>
                </HelpPopover>
              </div>
              <Switch.Root
                id="settings-autoupdate"
                className={styles.switchRoot}
                checked={Boolean(config?.autoUpdateCharts)}
                onCheckedChange={(checked) => void changeAutoUpdate(checked)}
                aria-label={t('settings.autoUpdate')}
              >
                <Switch.Thumb className={styles.switchThumb} />
              </Switch.Root>
            </section>

            {/* SpinShare Account */}
            <section className={styles.block}>
              <div className={styles.rowLabel}>
                <span className={styles.labelText}>{t('settings.accountSection')}</span>
              </div>
              <div className={styles.accountCard}>
                <div className={styles.accountInfo}>
                  {session.connected && avatarUrl ? (
                    <img src={avatarUrl} alt="" className={styles.accountAvatar} />
                  ) : (
                    <div className={styles.accountAvatarFallback}>
                      <IconUser size={18} />
                    </div>
                  )}
                  <div className={styles.accountMeta}>
                    <div className={styles.accountTitle}>
                      {session.connected
                        ? t('account.signedInAs', { username: session.username })
                        : t('account.notSignedIn')}
                    </div>
                    <div className={styles.accountHint}>
                      {session.connected
                        ? session.autoRenewEnabled
                          ? t('account.autoRenewOn')
                          : t('account.sessionOnly')
                        : t('account.signInHint')}
                    </div>
                  </div>
                </div>
                {session.connected ? (
                  <button
                    type="button"
                    className={styles.btnGhost}
                    onClick={() => void handleLogout()}
                  >
                    <IconLogOut size={14} />
                    <span>{t('account.signOut')}</span>
                  </button>
                ) : (
                  <button
                    type="button"
                    className={styles.btnPrimary}
                    onClick={handleLogin}
                  >
                    <span>{t('account.signIn')}</span>
                  </button>
                )}
              </div>
              {accountError && <p className={styles.errorText}>{accountError}</p>}
            </section>
          </div>

          <footer className={styles.footer}>
            <span className={styles.versionText}>
              {t('app.version', { version: `v${version}` })}
            </span>
            <Dialog.Close asChild>
              <button type="button" className={styles.btnPrimary} disabled={busyDir}>
                <IconCheck size={14} />
                <span>{t('settings.done')}</span>
              </button>
            </Dialog.Close>
          </footer>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
