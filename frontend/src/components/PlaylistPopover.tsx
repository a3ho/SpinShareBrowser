import React, { useEffect, useRef, useState } from 'react';
import * as Dialog from '@radix-ui/react-dialog';
import * as Popover from '@radix-ui/react-popover';
import { sanitizeCoverURL } from '../lib/chartModel';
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
  const currentIds = useSessionStore((s) => s.songPlaylists[songId]);
  const refreshMyPlaylists = useSessionStore((s) => s.refreshMyPlaylists);
  const createPlaylist = useSessionStore((s) => s.createPlaylist);
  const saveSongPlaylists = useSessionStore((s) => s.saveSongPlaylists);

  const [open, setOpen] = useState(false);
  const [checked, setChecked] = useState<Set<number>>(new Set());
  const [newName, setNewName] = useState('');
  const [creating, setCreating] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) {
      setChecked(new Set(currentIds ?? []));
      setError('');
      void refreshMyPlaylists();
    }
  };

  const toggle = (id: number) => {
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
    if (!title || creating) return;
    setCreating(true);
    setError('');
    try {
      const created = await createPlaylist(title);
      setNewName('');
      setChecked((prev) => new Set(prev).add(created.id));
    } catch (err) {
      setError(handleUpstreamError(err, locale, 'playlists.errActionFailed'));
    } finally {
      setCreating(false);
    }
  };

  const handleSave = async () => {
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
            {myPlaylists.length === 0 ? (
              <p className={styles.emptyText}>{t('playlists.empty')}</p>
            ) : (
              myPlaylists.map((pl) => (
                <label key={pl.id} className={styles.checkboxRow}>
                  <input
                    type="checkbox"
                    checked={checked.has(pl.id)}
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
              onChange={(e) => setNewName(e.target.value)}
            />
            <button type="submit" className="btn-secondary" disabled={creating || !newName.trim()}>
              {creating ? t('playlists.creating') : t('playlists.createButton')}
            </button>
          </form>

          {error && <p className={styles.errorText}>{error}</p>}

          <div className={styles.pickerFooter}>
            <button
              type="button"
              className="btn-primary"
              disabled={saving}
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
  const refreshMyPlaylists = useSessionStore((s) => s.refreshMyPlaylists);
  const loadPlaylistDetail = useSessionStore((s) => s.loadPlaylistDetail);
  const createPlaylist = useSessionStore((s) => s.createPlaylist);
  const deletePlaylist = useSessionStore((s) => s.deletePlaylist);

  const [newName, setNewName] = useState('');
  const [creating, setCreating] = useState(false);
  const [confirmDelId, setConfirmDelId] = useState<number | null>(null);
  const [error, setError] = useState('');

  useEffect(() => {
    if (open) {
      setError('');
      void refreshMyPlaylists();
    }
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
    const det = await loadPlaylistDetail(id, true);
    if (det) {
      setOpen(false);
      openChartOverlay(title, det.songIds);
    }
  };

  const handleDelete = async (id: number) => {
    if (confirmDelId !== id) {
      setConfirmDelId(id);
      window.setTimeout(() => setConfirmDelId((c) => (c === id ? null : c)), 3200);
      return;
    }
    setConfirmDelId(null);
    setError('');
    try {
      await deletePlaylist(id);
    } catch (err) {
      setError(handleUpstreamError(err, locale, 'playlists.errActionFailed'));
    }
  };

  return (
    <Dialog.Root open={open} onOpenChange={setOpen}>
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.dialog}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <div className={styles.dialogHeader}>
            <Dialog.Title className={styles.dialogTitle}>{t('playlists.title')}</Dialog.Title>
            <Dialog.Close asChild>
              <button type="button" className={styles.closeBtn} aria-label={t('overlay.close')}>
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
            {myPlaylists.length === 0 ? (
              <p className={styles.emptyText}>{t('playlists.empty')}</p>
            ) : (
              myPlaylists.map((pl) => {
                const cov = sanitizeCoverURL(pl.cover);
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
                        onClick={() => void handleView(pl.id, pl.title)}
                      >
                        {t('playlists.view')}
                      </button>
                      <button
                        type="button"
                        className="btn-secondary"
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
                        onClick={() => void handleDelete(pl.id)}
                      >
                        {confirmDelId === pl.id ? t('playlists.confirmDelete') : t('playlists.delete')}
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
  const [running, setRunning] = useState(false);
  const [doneCount, setDoneCount] = useState(0);
  const [installedCount, setInstalledCount] = useState(0);
  const [failedCount, setFailedCount] = useState(0);
  const [finished, setFinished] = useState(false);
  const stopRef = useRef(false);

  useEffect(() => {
    if (playlistId === null) return;
    setLoading(true);
    setFinished(false);
    setRunning(false);
    stopRef.current = false;
    void (async () => {
      await refreshIndex();
      const det = await loadPlaylistDetail(playlistId, true);
      if (det) {
        setTitle(det.title);
        setSongIds(det.songIds);
      }
      setLoading(false);
    })();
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

  const startSync = async () => {
    if (!requireDirectoryConfirmation(() => void startSync())) {
      return;
    }
    setRunning(true);
    setFinished(false);
    setDoneCount(0);
    setInstalledCount(0);
    setFailedCount(0);
    stopRef.current = false;

    let ok = 0;
    let fail = 0;
    for (let i = 0; i < toInstall.length; i++) {
      if (stopRef.current) break;
      const chart = toInstall[i];
      const job = await requestInstall(chart);
      if (!job) {
        fail++;
      } else {
        // Wait for job completion cleanly via store state without force-killing on Stop!
        await new Promise<void>((resolve) => {
          const iv = window.setInterval(() => {
            const cur = useInstallStore.getState().jobsById[job.id];
            if (!cur || cur.state === 'complete' || cur.state === 'error') {
              window.clearInterval(iv);
              if (cur?.state === 'complete') ok++;
              else fail++;
              resolve();
            }
          }, 300);
        });
      }
      setDoneCount(i + 1);
      setInstalledCount(ok);
      setFailedCount(fail);
      if (i + 1 < toInstall.length && !stopRef.current) {
        await new Promise((r) => window.setTimeout(r, 1200));
      }
    }
    setRunning(false);
    setFinished(true);
    void refreshIndex();
  };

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
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <div className={styles.dialogHeader}>
            <Dialog.Title className={styles.dialogTitle}>
              {t('playlists.syncTitle')}: {title}
            </Dialog.Title>
            {!running && (
              <Dialog.Close asChild>
                <button type="button" className={styles.closeBtn} aria-label={t('overlay.close')}>
                  <IconClose size={15} />
                </button>
              </Dialog.Close>
            )}
          </div>

          {loading ? (
            <p className={styles.emptyText}>{t('toolbar.checkingInstall')}</p>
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
                <p className={styles.progressText}>
                  {t('playlists.syncProgress', { done: doneCount, total: toInstall.length })}
                </p>
              )}
              {finished && (
                <p className={styles.doneText}>
                  {t('playlists.syncDone', { installed: installedCount, failed: failedCount })}
                </p>
              )}
              <div className={styles.syncActions}>
                {running ? (
                  <button
                    type="button"
                    className="btn-danger"
                    onClick={() => {
                      stopRef.current = true;
                    }}
                  >
                    {t('playlists.syncStop')}
                  </button>
                ) : (
                  <button
                    type="button"
                    className="btn-primary"
                    disabled={toInstall.length === 0}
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
