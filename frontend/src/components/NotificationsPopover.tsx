import React, { useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import { sanitizeCoverURL } from '../lib/chartModel';
import { IconBell, IconClose } from '../lib/icons';
import { extractUpstreamErrorCode, handleUpstreamError } from '../lib/upstreamErrors';
import { useAppStore, useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useSessionStore } from '../stores/sessionStore';
import styles from './NotificationsPopover.module.css';

const NOTIF_REF_RE = /\/uploads\/thumbnail\/(spinshare_[a-f0-9]{1,64})\.jpg/i;

export const NotificationsPopover: React.FC = () => {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const openChartOverlay = useAppStore((s) => s.openChartOverlay);
  const byRef = useCatalogStore((s) => s.byRef);

  const notifications = useSessionStore((s) => s.notifications);
  const unreadCount = useSessionStore((s) => s.unreadCount);
  const loading = useSessionStore((s) => s.notificationsLoading);
  const error = useSessionStore((s) => s.notificationsError);
  const loadNotifications = useSessionStore((s) => s.loadNotifications);
  const clearNotification = useSessionStore((s) => s.clearNotification);
  const clearAllNotifications = useSessionStore((s) => s.clearAllNotifications);

  const [open, setOpen] = useState(false);

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) {
      // Explicit user-open only (never background-polled!).
      void loadNotifications().then(() => {
        const err = useSessionStore.getState().notificationsError;
        if (err && extractUpstreamErrorCode(err) === 'session_expired') {
          setOpen(false);
          handleUpstreamError(err, locale, 'notifications.error');
        }
      });
    }
  };

  return (
    <Popover.Root open={open} onOpenChange={handleOpenChange}>
      <Popover.Trigger asChild>
        <button
          type="button"
          className={styles.bellBtn}
          aria-label={t('nav.notifications')}
          data-testid="notifications-open"
        >
          <IconBell size={16} />
          {unreadCount > 0 && <span className={styles.badge} aria-hidden="true" />}
        </button>
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content side="bottom" align="end" sideOffset={8} className={styles.popover}>
          <div className={styles.header}>
            <h3 className={styles.title}>{t('notifications.title')}</h3>
            {notifications.length > 0 && (
              <button
                type="button"
                className={styles.clearAllBtn}
                onClick={() =>
                  void clearAllNotifications().catch((err: unknown) => {
                    if (extractUpstreamErrorCode(err) === 'session_expired') setOpen(false);
                    handleUpstreamError(err, locale, 'notifications.error');
                  })
                }
              >
                {t('notifications.clearAll')}
              </button>
            )}
          </div>

          <div className={styles.list}>
            {loading && <p className={styles.stateText}>{t('notifications.loading')}</p>}
            {error && <p className={styles.errorText}>{t('notifications.error')}</p>}
            {!loading && !error && notifications.length === 0 && (
              <p className={styles.stateText}>{t('notifications.empty')}</p>
            )}
            {notifications.map((item) => {
              const iconUrl = sanitizeCoverURL(item.icon);
              const refMatch = item.icon ? item.icon.match(NOTIF_REF_RE) : null;
              const linkedChart = refMatch ? byRef[refMatch[1].toLowerCase()] : undefined;

              return (
                <div key={item.id} className={styles.item}>
                  {iconUrl ? (
                    <img src={iconUrl} alt="" className={styles.thumb} />
                  ) : (
                    <span className={styles.thumbFallback} aria-hidden="true" />
                  )}
                  <div className={styles.itemBody}>
                    <p className={styles.itemText}>{item.text}</p>
                    {linkedChart && (
                      <button
                        type="button"
                        className={styles.goBtn}
                        onClick={() => {
                          setOpen(false);
                          openChartOverlay(linkedChart.title, [linkedChart.id]);
                        }}
                      >
                        {t('notifications.goToChart')}
                      </button>
                    )}
                  </div>
                  <button
                    type="button"
                    className={styles.dismissBtn}
                    aria-label={t('notifications.clearOne')}
                    onClick={() =>
                      void clearNotification(item.id).catch((err: unknown) => {
                        if (extractUpstreamErrorCode(err) === 'session_expired') setOpen(false);
                        handleUpstreamError(err, locale, 'notifications.error');
                      })
                    }
                  >
                    <IconClose size={13} />
                  </button>
                </div>
              );
            })}
          </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
};
