import React, { useEffect, useRef, useState } from 'react';
import * as Dialog from '@radix-ui/react-dialog';
import * as Popover from '@radix-ui/react-popover';
import { sanitizeCoverURL, type ChartItem } from '../lib/chartModel';
import { IconClose } from '../lib/icons';
import { handleUpstreamError } from '../lib/upstreamErrors';
import { useAppStore, useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useInstallStore } from '../stores/installStore';
import { useSessionStore } from '../stores/sessionStore';
import styles from './PlaylistPopover.module.css';

interface PlaylistPickerProps {
  songId: number;
  songTitle: string;
  trigger: React.ReactNode;
}

export const PlaylistPickerPopover: React.FC<PlaylistPickerProps> = ({
  songId,
  trigger,
}) => {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const myPlaylists = useSessionStore((s) => s.myPlaylists);
  const playlistsLoading = useSessionStore((s) => s.playlistsLoading);
  const currentIds = useSessionStore((s) => s.songPlaylists[songId]);
  const refreshMyPlaylists = useSessionStore((s) => s.refreshMyPlaylists);
  const createPlaylist = useSessionStore((s) => s.createPlaylist);
  const saveSongPlaylists = useSessionStore((s) => s.saveSongPlaylists);

  const [open, setOpen] = useState(false);
  const [checked, setChecked] = useState<Set<number>>(new Set());
  const [dirty, setDirty] = useState(false);
  const [newName, setNewName] = useState('');
  const [creating, setCreating] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (open && !dirty) {
      setChecked(new Set(currentIds ?? []));
    }
  }, [open, dirty, currentIds]);

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) {
      setDirty(false);
      setChecked(new Set(currentIds ?? []));
      setError('');
      void refreshMyPlaylists();
    }
  };

  const toggle = (id: number) => {
    if (playlistsLoading || saving) return;
    setDirty(true);
    setChecked((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const handleCreate = async (e: React.FormEvent) => {
    e.preventDefault();
    const title = newName.trim();
    if (!title || creating || playlistsLoading) return;
    setCreating(true);
    setError('');
    try {
      const created = await createPlaylist(title);
      setNewName('');
      setDirty(true);
      setChecked((prev) => new Set(prev).add(created.id));
    } catch (err) {
      setError(handleUpstreamError(err, locale, 'playlists.errActionFailed'));
    } finally {
      setCreating(false);
    }
  };

  const handleSave = async () => {
    if (playlistsLoading || saving) return;
    setSaving(true);
    setError('');
    try {
      await saveSongPlaylists(songId, Array.from(checked));
      setOpen(false);
    } catch (err) {
      setError(handleUpstreamError(err, locale, 'playlists.errActionFailed'));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Popover.Root open={open} onOpenChange={handleOpenChange}>
      <Popover.Trigger asChild>{trigger}</Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          side="bottom"
          align="end"
          sideOffset={8}
          className={styles.pickerPopover}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <h4 className={styles.pickerTitle}>{t('playlists.pickerTitle')}</h4>

          <div className={styles.pickerList}>
            {playlistsLoading && myPlaylists.length === 0 ? (
              <p className={styles.emptyText}>{t('playlists.loading')}</p>
            ) : myPlaylists.length === 0 ? (
              <p className={styles.emptyText}>{t('playlists.empty')}</p>
            ) : (
              myPlaylists.map((pl) => (
                <label key={pl.id} className={styles.checkboxRow}>
                  <input
                    type="checkbox"
                    checked={checked.has(pl.id)}
                    disabled={playlistsLoading || saving}
                    onChange={() => toggle(pl.id)}
                  />
                  <span className={styles.checkboxTitle}>{pl.title}</span>
                  <span className={`${styles.countMeta} tabular-nums`}>{pl.songs}</span>
                </label>
              ))
            )}
          </div>

          <form className={styles.inlineCreate} onSubmit={(e) => void handleCreate(e)}>
            <input
              type="text"
              maxLength={64}
              className={styles.textInput}
              placeholder={t('playlists.createPlaceholder')}
              value={newName}
              disabled={creating || playlistsLoading || saving}
              onChange={(e) => setNewName(e.target.value)}
            />
            <button
              type="submit"
              className="btn-secondary"
              disabled={creating || playlistsLoading || saving || !newName.trim()}
            >
              {creating ? t('playlists.creating') : t('playlists.createButton')}
            </button>
          </form>

          {error && <p className={styles.errorText}>{error}</p>}

          <div className={styles.pickerFooter}>
            <button
              type="button"
              className="btn-primary"
              disabled={saving || playlistsLoading}
              onClick={() => void handleSave()}
            >
              {saving ? t('playlists.saving') : t('playlists.save')}
            </button>
          </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
};

export const MyPlaylistsDialog: React.FC = () => {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const open = useAppStore((s) => s.playlistsOpen);
  const setOpen = useAppStore((s) => s.setPlaylistsOpen);
  const openChartOverlay = useAppStore((s) => s.openChartOverlay);
  const setSyncPlaylistId = useAppStore((s) => s.setSyncPlaylistId);

  const myPlaylists = useSessionStore((s) => s.myPlaylists);
  const playlistsLoading = useSessionStore((s) => s.playlistsLoading);
  const refreshMyPlaylists = useSessionStore((s) => s.refreshMyPlaylists);
  const loadPlaylistDetail = useSessionStore((s) => s.loadPlaylistDetail);
  const createPlaylist = useSessionStore((s) => s.createPlaylist);
  const deletePlaylist = useSessionStore((s) => s.deletePlaylist);

  const [newName, setNewName] = useState('');
  const [creating, setCreating] = useState(false);
  const [confirmDelId, setConfirmDelId] = useState<number | null>(null);
  const [deletingId, setDeletingId] = useState<number | null>(null);
  const [viewingId, setViewingId] = useState<number | null>(null);
  const [error, setError] = useState('');
  const confirmTimerRef = useRef<number | null>(null);

  const clearConfirmTimer = () => {
    if (confirmTimerRef.current !== null) {
      window.clearTimeout(confirmTimerRef.current);
      confirmTimerRef.current = null;
    }
  };

  useEffect(() => {
    if (open) {
      setError('');
      setConfirmDelId(null);
      clearConfirmTimer();
      void refreshMyPlaylists();
    } else {
      clearConfirmTimer();
      setConfirmDelId(null);
    }
    return () => clearConfirmTimer();
  }, [open, refreshMyPlaylists]);

  const handleCreate = async (e: React.FormEvent) => {
    e.preventDefault();
    const title = newName.trim();
    if (!title || creating) return;
    setCreating(true);
    setError('');
    try {
      await createPlaylist(title);
      setNewName('');
    } catch (err) {
      setError(handleUpstreamError(err, locale, 'playlists.errActionFailed'));
    } finally {
      setCreating(false);
    }
  };

  const handleView = async (id: number, title: string) => {
    if (viewingId !== null || deletingId !== null) return;
    setViewingId(id);
    setError('');
    try {
      const det = await loadPlaylistDetail(id, true);
      if (det) {
        setOpen(false);
        openChartOverlay(title, det.songIds);
      } else {
        setError(t('playlists.errActionFailed'));
      }
    } finally {
      setViewingId(null);
    }
  };

  const handleDelete = async (id: number) => {
    if (deletingId !== null) return;
    if (confirmDelId !== id) {
      clearConfirmTimer();
      setConfirmDelId(id);
      confirmTimerRef.current = window.setTimeout(() => {
        confirmTimerRef.current = null;
        setConfirmDelId((c) => (c === id ? null : c));
      }, 3200);
      return;
    }
    clearConfirmTimer();
    setConfirmDelId(null);
    setDeletingId(id);
    setError('');
    try {
      await deletePlaylist(id);
    } catch (err) {
      setError(handleUpstreamError(err, locale, 'playlists.errActionFailed'));
    } finally {
      setDeletingId(null);
    }
  };

  return (
    <Dialog.Root open={open} onOpenChange={setOpen}>
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.dialog}
          aria-describedby={undefined}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <div className={styles.dialogHeader}>
            <Dialog.Title className={styles.dialogTitle}>{t('playlists.title')}</Dialog.Title>
            <Dialog.Close asChild>
              <button type="button" className={styles.closeBtn} aria-label={t('dialog.close')}>
                <IconClose size={15} />
              </button>
            </Dialog.Close>
          </div>

          <form className={styles.createBar} onSubmit={(e) => void handleCreate(e)}>
            <input
              type="text"
              maxLength={64}
              className={styles.textInput}
              placeholder={t('playlists.createPlaceholder')}
              value={newName}
              onChange={(e) => setNewName(e.target.value)}
            />
            <button type="submit" className="btn-primary" disabled={creating || !newName.trim()}>
              {creating ? t('playlists.creating') : t('playlists.createButton')}
            </button>
          </form>

          {error && <p className={styles.errorText}>{error}</p>}

          <div className={styles.playlistRows}>
            {playlistsLoading && myPlaylists.length === 0 ? (
              <p className={styles.emptyText}>{t('playlists.loading')}</p>
            ) : myPlaylists.length === 0 ? (
              <p className={styles.emptyText}>{t('playlists.empty')}</p>
            ) : (
              myPlaylists.map((pl) => {
                const cov = sanitizeCoverURL(pl.cover);
                const isViewing = viewingId === pl.id;
                const isDeleting = deletingId === pl.id;
                return (
                  <div key={pl.id} className={styles.playlistRow}>
                    {cov ? (
                      <img src={cov} alt="" className={styles.plCover} />
                    ) : (
                      <span className={styles.plCoverFallback} aria-hidden="true" />
                    )}
                    <div className={styles.plInfo}>
                      <span className={styles.plName}>{pl.title}</span>
                      <span className={`${styles.countMeta} tabular-nums`}>
                        {t('playlists.songCount', { count: pl.songs })}
                      </span>
                    </div>
                    <div className={styles.plActions}>
                      <button
                        type="button"
                        className="btn-secondary"
                        disabled={viewingId !== null || deletingId !== null}
                        onClick={() => void handleView(pl.id, pl.title)}
                      >
                        {isViewing ? t('playlists.loading') : t('playlists.view')}
                      </button>
                      <button
                        type="button"
                        className="btn-secondary"
                        disabled={deletingId !== null}
                        onClick={() => {
                          setOpen(false);
                          setSyncPlaylistId(pl.id);
                        }}
                      >
                        {t('playlists.syncToGame')}
                      </button>
                      <button
                        type="button"
                        className="btn-danger"
                        disabled={deletingId !== null}
                        onClick={() => void handleDelete(pl.id)}
                      >
                        {isDeleting
                          ? t('install.actionDeleting')
                          : confirmDelId === pl.id
                            ? t('playlists.confirmDelete')
                            : t('playlists.delete')}
                      </button>
                    </div>
                  </div>
                );
              })
            )}
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
};

export const PlaylistSyncDialog: React.FC = () => {
  const t = useT();
  const playlistId = useAppStore((s) => s.syncPlaylistId);
  const setSyncPlaylistId = useAppStore((s) => s.setSyncPlaylistId);
  const byId = useCatalogStore((s) => s.byId);

  const loadPlaylistDetail = useSessionStore((s) => s.loadPlaylistDetail);
  const presenceMap = useInstallStore((s) => s.presenceMap);
  const refreshIndex = useInstallStore((s) => s.refreshIndex);
  const requireDirectoryConfirmation = useInstallStore((s) => s.requireDirectoryConfirmation);
  const requestInstall = useInstallStore((s) => s.requestInstall);

  const [title, setTitle] = useState('');
  const [songIds, setSongIds] = useState<number[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState('');
  const [running, setRunning] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [syncQueue, setSyncQueue] = useState<ChartItem[]>([]);
  const [doneCount, setDoneCount] = useState(0);
  const [installedCount, setInstalledCount] = useState(0);
  const [failedCount, setFailedCount] = useState(0);
  const [finished, setFinished] = useState(false);

  const stopRef = useRef(false);
  const runningRef = useRef(false);
  const mountedRef = useRef(true);
  const songIdsRef = useRef<number[]>([]);
  const activeUnsubRef = useRef<(() => void) | null>(null);
  const activeTimerRef = useRef<number | null>(null);

  songIdsRef.current = songIds;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      stopRef.current = true;
      activeUnsubRef.current?.();
      activeUnsubRef.current = null;
      if (activeTimerRef.current !== null) {
        window.clearTimeout(activeTimerRef.current);
        activeTimerRef.current = null;
      }
    };
  }, []);

  useEffect(() => {
    setTitle('');
    setSongIds([]);
    setLoadError('');
    setFinished(false);
    setRunning(false);
    setStopping(false);
    setSyncQueue([]);
    setDoneCount(0);
    setInstalledCount(0);
    setFailedCount(0);
    stopRef.current = false;
    runningRef.current = false;

    if (playlistId === null) {
      setLoading(false);
      return;
    }

    let cancelled = false;
    setLoading(true);
    void (async () => {
      await refreshIndex({ silent: true });
      const det = await loadPlaylistDetail(playlistId, true);
      if (cancelled) return;
      if (det) {
        setTitle(det.title);
        setSongIds(det.songIds ?? []);
      } else {
        setLoadError(t('playlists.errActionFailed'));
      }
      setLoading(false);
    })();

    return () => {
      cancelled = true;
      stopRef.current = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [playlistId, loadPlaylistDetail, refreshIndex]);

  const toInstall = songIds
    .map((id) => byId[id])
    .filter((ch): ch is NonNullable<typeof ch> => {
      if (!ch) return false;
      const st = presenceMap[ch.fileReference.toLowerCase()];
      return st !== 'installed' && st !== 'different';
    });
  const alreadyInstalled = songIds.filter((id) => {
    const ch = byId[id];
    if (!ch) return false;
    const st = presenceMap[ch.fileReference.toLowerCase()];
    return st === 'installed' || st === 'different';
  }).length;
  const missingFromCatalog = songIds.filter((id) => !byId[id]).length;
  const dlcCount = toInstall.filter((ch) => Boolean(ch.dlc)).length;

  const waitForJobTerminal = (jobId: string): Promise<'complete' | 'error'> => {
    return new Promise<'complete' | 'error'>((resolve) => {
      const check = () => {
        const cur = useInstallStore.getState().jobsById[jobId];
        if (!cur || cur.state === 'complete' || cur.state === 'error') {
          return cur?.state === 'complete' ? 'complete' : 'error';
        }
        return null;
      };
      const immediate = check();
      if (immediate) {
        resolve(immediate);
        return;
      }
      let settled = false;
      const unsub = useInstallStore.subscribe(() => {
        if (settled) return;
        const outcome = check();
        if (outcome) {
          settled = true;
          unsub();
          activeUnsubRef.current = null;
          resolve(outcome);
        }
      });
      activeUnsubRef.current = () => {
        if (!settled) {
          settled = true;
          unsub();
          resolve('error');
        }
      };
    });
  };

  const computeFreshToInstall = (): ChartItem[] => {
    const latestById = useCatalogStore.getState().byId;
    const latestPresence = useInstallStore.getState().presenceMap;
    return songIdsRef.current
      .map((id) => latestById[id])
      .filter((ch): ch is ChartItem => {
        if (!ch) return false;
        const st = latestPresence[ch.fileReference.toLowerCase()];
        return st !== 'installed' && st !== 'different';
      });
  };

  const startSync = async () => {
    if (runningRef.current) return;
    if (!requireDirectoryConfirmation(() => void startSync())) {
      return;
    }
    const frozenQueue = computeFreshToInstall();
    if (frozenQueue.length === 0) return;

    runningRef.current = true;
    setSyncQueue(frozenQueue);
    setRunning(true);
    setStopping(false);
    setFinished(false);
    setDoneCount(0);
    setInstalledCount(0);
    setFailedCount(0);
    stopRef.current = false;

    let ok = 0;
    let fail = 0;
    try {
      for (let i = 0; i < frozenQueue.length; i++) {
        if (stopRef.current || !mountedRef.current) break;
        const chart = frozenQueue[i];
        const job = await requestInstall(chart);
        if (!job) {
          fail++;
        } else {
          // Wait for job completion reactively via Zustand store subscription (never force-kill on Stop!).
          const outcome = await waitForJobTerminal(job.id);
          if (outcome === 'complete') ok++;
          else fail++;
        }
        if (!mountedRef.current) break;
        setDoneCount(i + 1);
        setInstalledCount(ok);
        setFailedCount(fail);
        if (i + 1 < frozenQueue.length && !stopRef.current && mountedRef.current) {
          await new Promise<void>((resolve) => {
            activeTimerRef.current = window.setTimeout(() => {
              activeTimerRef.current = null;
              resolve();
            }, 1200);
          });
        }
      }
    } finally {
      runningRef.current = false;
      if (mountedRef.current) {
        setRunning(false);
        setStopping(false);
        setFinished(true);
      }
      void refreshIndex({ silent: true });
    }
  };

  const totalCount = syncQueue.length;

  return (
    <Dialog.Root
      open={playlistId !== null}
      onOpenChange={(o) => {
        if (!o && !running) setSyncPlaylistId(null);
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.syncDialog}
          aria-describedby={undefined}
          data-testid="playlist-sync-dialog"
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <div className={styles.dialogHeader}>
            <Dialog.Title className={styles.dialogTitle}>
              {t('playlists.syncTitle')}: {title}
            </Dialog.Title>
            {!running && (
              <Dialog.Close asChild>
                <button type="button" className={styles.closeBtn} aria-label={t('dialog.close')}>
                  <IconClose size={15} />
                </button>
              </Dialog.Close>
            )}
          </div>

          {loading ? (
            <p className={styles.emptyText}>{t('toolbar.checkingInstall')}</p>
          ) : loadError ? (
            <p className={styles.errorText}>{loadError}</p>
          ) : (
            <div className={styles.syncBody}>
              <p className={styles.syncSummary}>
                {t('playlists.syncSummary', {
                  toInstall: toInstall.length,
                  alreadyInstalled,
                  missing: missingFromCatalog,
                })}
              </p>
              {dlcCount > 0 && (
                <p className={styles.dlcNote}>{t('playlists.syncDLCNote', { count: dlcCount })}</p>
              )}
              {running && (
                <p className={styles.progressText} data-testid="playlist-sync-progress">
                  {stopping
                    ? t('playlists.stopping')
                    : t('playlists.syncProgress', { done: doneCount, total: totalCount })}
                </p>
              )}
              {finished && (
                <p className={styles.doneText} data-testid="playlist-sync-done">
                  {t('playlists.syncDone', { installed: installedCount, failed: failedCount })}
                </p>
              )}
              <div className={styles.syncActions}>
                {running ? (
                  <button
                    type="button"
                    className="btn-danger"
                    disabled={stopping}
                    onClick={() => {
                      stopRef.current = true;
                      setStopping(true);
                    }}
                  >
                    {stopping ? t('playlists.stopping') : t('playlists.syncStop')}
                  </button>
                ) : (
                  <button
                    type="button"
                    className="btn-primary"
                    disabled={toInstall.length === 0}
                    data-testid="playlist-sync-start-btn"
                    onClick={() => void startSync()}
                  >
                    {t('playlists.syncStart')}
                  </button>
                )}
              </div>
            </div>
          )}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
};
