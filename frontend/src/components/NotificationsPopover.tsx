import React, { useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import { sanitizeCoverURL } from '../lib/chartModel';
import { IconBell, IconClose, IconRefresh } from '../lib/icons';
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
  const fetchedAt = useSessionStore((s) => s.notificationsFetchedAt);
  const loadNotifications = useSessionStore((s) => s.loadNotifications);
  const clearNotification = useSessionStore((s) => s.clearNotification);
  const clearAllNotifications = useSessionStore((s) => s.clearAllNotifications);

  const [open, setOpen] = useState(false);
  const [clearingAll, setClearingAll] = useState(false);
  const [clearingIds, setClearingIds] = useState<Record<number, boolean>>({});

  const refreshNow = (silent: boolean) => {
    void loadNotifications({ silent, notifyOnIncrease: false }).then(() => {
      const err = useSessionStore.getState().notificationsError;
      if (err && extractUpstreamErrorCode(err) === 'session_expired') {
        setOpen(false);
        handleUpstreamError(err, locale, 'notifications.error');
      }
    });
  };

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) {
      const stale = fetchedAt === 0 || Date.now() - fetchedAt > 15000;
      if (stale) {
        refreshNow(fetchedAt > 0);
      }
    }
  };

  const bellAria =
    unreadCount > 0 ? t('nav.notificationsUnread', { count: unreadCount }) : t('nav.notifications');
  const badgeText = unreadCount > 99 ? '99+' : String(unreadCount);

  return (
    <Popover.Root open={open} onOpenChange={handleOpenChange}>
      <Popover.Trigger asChild>
        <button
          type="button"
          className={styles.bellBtn}
          aria-label={bellAria}
          data-testid="notifications-open"
        >
          <IconBell size={16} />
          {unreadCount > 0 && (
            <span className={styles.badge} aria-hidden="true" data-testid="notifications-badge">
              {badgeText}
            </span>
          )}
        </button>
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          side="bottom"
          align="end"
          sideOffset={8}
          className={styles.popover}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <div className={styles.header}>
            <h3 className={styles.title}>{t('notifications.title')}</h3>
            <div className={styles.headerActions}>
              <button
                type="button"
                className={styles.refreshBtn}
                aria-label={t('notifications.refresh')}
                disabled={loading}
                onClick={() => refreshNow(false)}
              >
                <IconRefresh size={13} />
              </button>
              {notifications.length > 0 && (
                <button
                  type="button"
                  className={styles.clearAllBtn}
                  disabled={clearingAll}
                  onClick={() => {
                    if (clearingAll) return;
                    setClearingAll(true);
                    void clearAllNotifications()
                      .catch((err: unknown) => {
                        if (extractUpstreamErrorCode(err) === 'session_expired') setOpen(false);
                        handleUpstreamError(err, locale, 'notifications.error');
                      })
                      .finally(() => setClearingAll(false));
                  }}
                >
                  {t('notifications.clearAll')}
                </button>
              )}
            </div>
          </div>

          <div className={styles.list}>
            {loading && notifications.length === 0 && (
              <p className={styles.stateText}>{t('notifications.loading')}</p>
            )}
            {error && <p className={styles.errorText}>{t('notifications.error')}</p>}
            {!loading && !error && notifications.length === 0 && (
              <p className={styles.stateText}>{t('notifications.empty')}</p>
            )}
            {notifications.map((item) => {
              const iconUrl = sanitizeCoverURL(item.icon);
              const refMatch = item.icon ? item.icon.match(NOTIF_REF_RE) : null;
              const linkedChart = refMatch ? byRef[refMatch[1].toLowerCase()] : undefined;
              const isClearing = clearingAll || Boolean(clearingIds[item.id]);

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
                    disabled={isClearing}
                    onClick={() => {
                      if (isClearing) return;
                      setClearingIds((prev) => ({ ...prev, [item.id]: true }));
                      void clearNotification(item.id)
                        .catch((err: unknown) => {
                          if (extractUpstreamErrorCode(err) === 'session_expired') setOpen(false);
                          handleUpstreamError(err, locale, 'notifications.error');
                        })
                        .finally(() => {
                          setClearingIds((prev) => {
                            const next = { ...prev };
                            delete next[item.id];
                            return next;
                          });
                        });
                    }}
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
