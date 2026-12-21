import React, { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import {
  DIFFICULTIES,
  PREVIEW_REF_RE,
  tokenizeDescription,
  type ChartItem,
} from '../lib/chartModel';
import { getBridge } from '../lib/bridge';
import { formatInstallError, handleUpstreamError } from '../lib/upstreamErrors';
import {
  IconBookmark,
  IconDisc,
  IconDownload,
  IconExternalLink,
  IconEye,
  IconPause,
  IconPlay,
  IconRefresh,
} from '../lib/icons';
import { useAppStore, useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useFilterStore } from '../stores/filterStore';
import { useInstallStore } from '../stores/installStore';
import { usePlayerStore } from '../stores/playerStore';
import { useSessionStore } from '../stores/sessionStore';
import { AnchoredDisclosure } from './AnchoredDisclosure';
import { PlaylistPickerPopover } from './PlaylistPopover';
import { ReviewPanel } from './ReviewPanel';
import styles from './ChartCard.module.css';

interface ChartCardProps {
  chart: ChartItem;
  allowTagClick?: boolean;
}

export const ChartCard: React.FC<ChartCardProps> = React.memo(({ chart, allowTagClick = true }) => {
  const t = useT();
  const headingId = useId();
  const locale = useAppStore((s) => s.locale);
  const exiting = useAppStore((s) => s.exiting);
  const openExternal = useAppStore((s) => s.openExternal);
  const openProfile = useAppStore((s) => s.openProfile);
  const removeChartLocally = useCatalogStore((s) => s.removeChartLocally);

  const applied = useFilterStore((s) => s.applied);
  const selectedTags = useFilterStore((s) => s.selectedTags);
  const expandAllReviews = useFilterStore((s) => s.expandAllReviews);
  const addTag = useFilterStore((s) => s.addTag);
  const uploaderDisplay = useFilterStore((s) =>
    chart.uploaderId ? s.uploaderDisplayNames[chart.uploaderId] : undefined,
  );

  // Fine-grained player slice for THIS chart only
  const isCurrentTrack = usePlayerStore((s) => s.track?.id === chart.id);
  const playerStatus = usePlayerStore((s) => (s.track?.id === chart.id ? s.status : 'idle'));
  const toggleTrack = usePlayerStore((s) => s.toggleTrack);

  // Fine-grained install/delete slice for THIS chart only
  const refKey = chart.fileReference.toLowerCase();
  const presence = useInstallStore((s) => (refKey ? s.presenceMap[refKey] : undefined));
  const localHash = useInstallStore((s) => (refKey ? s.localHashes[refKey] : undefined));
  const indexLoaded = useInstallStore((s) => s.indexLoaded);
  const activeJob = useInstallStore((s) => s.activeJobBySong[chart.id]);
  const lastError = useInstallStore((s) => s.lastErrorBySong[chart.id]);
  const isDeleting = useInstallStore((s) => Boolean(s.deletingBySong[chart.id]));
  const deleteError = useInstallStore((s) => s.deleteErrorBySong[chart.id]);
  const anyActiveJobs = useInstallStore((s) => s.activeJobsCount > 0);
  const anyDeleting = useInstallStore((s) => Object.values(s.deletingBySong).some(Boolean));
  const requestInstall = useInstallStore((s) => s.requestInstall);
  const requestDeleteChart = useInstallStore((s) => s.requestDeleteChart);

  // Fine-grained session slice
  const session = useSessionStore((s) => s.status);
  const savedPlaylists = useSessionStore((s) => s.songPlaylists[chart.id]);

  // Cover retry state
  const [coverIdx, setCoverIdx] = useState(0);
  const [coverFailed, setCoverFailed] = useState(false);
  const [coverNonce, setCoverNonce] = useState(0);

  // Own chart 2-step delete
  const [confirmOwnDelete, setConfirmOwnDelete] = useState(false);
  const [deletingOwn, setDeletingOwn] = useState(false);
  const ownDeleteTimerRef = useRef<number | null>(null);

  const [allTagsOpen, setAllTagsOpen] = useState(false);
  const tagsTrackRef = useRef<HTMLDivElement>(null);
  const [tagsOverflowCount, setTagsOverflowCount] = useState(0);

  useEffect(() => {
    return () => {
      if (ownDeleteTimerRef.current !== null) {
        window.clearTimeout(ownDeleteTimerRef.current);
        ownDeleteTimerRef.current = null;
      }
    };
  }, []);

  useLayoutEffect(() => {
    const el = tagsTrackRef.current;
    if (!el || chart.tags.length === 0) {
      setTagsOverflowCount(0);
      return;
    }
    const measureTags = () => {
      if (el.scrollWidth <= el.clientWidth + 1) {
        setTagsOverflowCount(0);
        return;
      }
      const trackRight = el.getBoundingClientRect().right;
      let hidden = 0;
      for (const child of Array.from(el.children)) {
        if (child.getBoundingClientRect().right > trackRight + 1) {
          hidden++;
        }
      }
      setTagsOverflowCount(Math.max(1, hidden));
    };
    measureTags();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(measureTags);
    ro.observe(el);
    return () => ro.disconnect();
  }, [chart.tags]);

  const coverSrc =
    !coverFailed && chart.coverCandidates[coverIdx]
      ? coverNonce > 0
        ? `${chart.coverCandidates[coverIdx]}?v=${coverNonce}`
        : chart.coverCandidates[coverIdx]
      : null;

  const canPlay = PREVIEW_REF_RE.test(chart.fileReference);
  const hasNotesOrTags = Boolean(chart.description.trim() || chart.tags.length > 0);
  const descriptionTokens = useMemo(
    () => (chart.description ? tokenizeDescription(chart.description) : []),
    [chart.description],
  );
  const descriptionNodes = useMemo(
    () =>
      descriptionTokens.map((tok, i) =>
        tok.type === 'link' && tok.href ? (
          <a
            key={i}
            href={tok.href}
            className={styles.descLink}
            onClick={(e) => {
              e.preventDefault();
              void openExternal(tok.href!);
            }}
          >
            {tok.value}
          </a>
        ) : (
          <React.Fragment key={i}>{tok.value}</React.Fragment>
        ),
      ),
    [descriptionTokens, openExternal],
  );

  const isOwnChart = session.connected && chart.uploaderId !== null && chart.uploaderId === session.userId;
  const isSavedInAnyPlaylist = (savedPlaylists?.length ?? 0) > 0;

  const installStateLabel = !indexLoaded && !presence
    ? t('install.statusChecking')
    : presence === 'installed'
      ? t('install.statusInstalled')
      : presence === 'different'
        ? t('install.statusDifferent')
        : presence === 'missing'
          ? t('install.statusMissing')
          : t('install.statusUnknown');

  const installBtnLabel = activeJob
    ? activeJob.state === 'queued'
      ? t('install.actionQueued')
      : activeJob.state === 'downloading'
        ? t('install.actionDownloading')
        : activeJob.state === 'validating'
          ? t('install.actionValidating')
          : t('install.actionExtracting')
    : lastError
      ? t('install.actionRetry')
      : presence === 'installed' || presence === 'different'
        ? t('install.actionReinstall')
        : t('install.actionDownload');

  const progressRatio = activeJob
    ? activeJob.state === 'extracting' && activeJob.totalFiles > 0
      ? activeJob.filesExtracted / activeJob.totalFiles
      : activeJob.totalBytes > 0
        ? Math.min(1, activeJob.downloadedBytes / activeJob.totalBytes)
        : 0
    : 0;

  const handleOwnDelete = async () => {
    if (!confirmOwnDelete) {
      if (ownDeleteTimerRef.current !== null) {
        window.clearTimeout(ownDeleteTimerRef.current);
      }
      setConfirmOwnDelete(true);
      ownDeleteTimerRef.current = window.setTimeout(() => {
        ownDeleteTimerRef.current = null;
        setConfirmOwnDelete(false);
      }, 3600);
      return;
    }
    if (ownDeleteTimerRef.current !== null) {
      window.clearTimeout(ownDeleteTimerRef.current);
      ownDeleteTimerRef.current = null;
    }
    setDeletingOwn(true);
    try {
      await getBridge().deleteOwnChart(chart.id);
      removeChartLocally(chart.id);
    } catch (err) {
      const msg = handleUpstreamError(err, locale, 'card.errDeleteOwnChart');
      useCatalogStore.getState().showToast('error', msg);
    } finally {
      setDeletingOwn(false);
      setConfirmOwnDelete(false);
    }
  };

  return (
    <article
      className={styles.card}
      role="listitem"
      data-testid={`chart-card-${chart.id}`}
    >
      <div className={`${styles.headingGrid} ${!hasNotesOrTags ? styles.headingFull : ''}`}>
        <div className={styles.songInfo}>
          <div className={`${styles.coverBox} ${isCurrentTrack ? styles.coverPlaying : ''}`}>
            {coverSrc ? (
              <img
                src={coverSrc}
                alt=""
                loading="lazy"
                className={styles.coverImg}
                onError={() => {
                  if (coverIdx + 1 < chart.coverCandidates.length) {
                    setCoverIdx((i) => i + 1);
                  } else {
                    setCoverFailed(true);
                  }
                }}
              />
            ) : (
              <span className={styles.coverFallback}>
                <IconDisc size={28} />
                {coverFailed && <span className={styles.noCoverText}>{t('card.noCover')}</span>}
              </span>
            )}

            {coverFailed && chart.coverCandidates.length > 0 && (
              <button
                type="button"
                className={styles.coverRetryBtn}
                aria-label={t('card.retryCover', { title: chart.title })}
                onClick={(e) => {
                  e.stopPropagation();
                  setCoverIdx(0);
                  setCoverFailed(false);
                  setCoverNonce(Date.now());
                }}
              >
                <IconRefresh size={13} />
              </button>
            )}

            <button
              type="button"
              className={styles.playOverlay}
              disabled={!canPlay}
              aria-label={
                isCurrentTrack && playerStatus === 'playing'
                  ? t('player.pause', { title: chart.title })
                  : t('player.play', { title: chart.title })
              }
              data-testid={`play-btn-${chart.id}`}
              onClick={() => toggleTrack(chart)}
            >
              <span className={styles.playCircle}>
                {isCurrentTrack && playerStatus === 'playing' ? (
                  <IconPause size={18} />
                ) : (
                  <IconPlay size={18} />
                )}
              </span>
            </button>
          </div>

          <div className={styles.titleBlock}>
            <div className={styles.titleRow}>
              <h2 className={styles.title} id={headingId} tabIndex={-1}>
                {chart.title}
              </h2>
              <button
                type="button"
                className={styles.officialLink}
                aria-label={t('card.openOnSpinShare', { title: chart.title })}
                onClick={() => void openExternal(`https://spinsha.re/song/${chart.id}`)}
              >
                <IconExternalLink size={14} />
              </button>
            </div>

            {chart.subtitle && (
              <AnchoredDisclosure
                budgetLines={2}
                fallbackPreviewLines={1.5}
                expandAriaLabel={t('card.expandSubtitle', { title: chart.title })}
                collapseAriaLabel={t('card.collapseSubtitle', { title: chart.title })}
                className={styles.subtitle}
              >
                {chart.subtitle}
              </AnchoredDisclosure>
            )}

            {chart.artist && (
              <AnchoredDisclosure
                budgetLines={2}
                fallbackPreviewLines={1.5}
                expandAriaLabel={t('card.expandArtist', { title: chart.title })}
                collapseAriaLabel={t('card.collapseArtist', { title: chart.title })}
                className={styles.artist}
              >
                {chart.artist}
              </AnchoredDisclosure>
            )}

            {chart.dlc && (
              <div className={styles.dlcRow}>
                {chart.dlc.title && chart.dlc.storeLink ? (
                  <button
                    type="button"
                    className={styles.dlcBadgeLink}
                    aria-label={t('card.openSteamDLC', { dlc: chart.dlc.title })}
                    onClick={() => void openExternal(chart.dlc!.storeLink!)}
                  >
                    <span>{t('card.requiresDLC', { dlc: chart.dlc.title })}</span>
                    <IconExternalLink size={12} />
                  </button>
                ) : (
                  <span className={styles.dlcBadge}>
                    {chart.dlc.title
                      ? t('card.requiresDLC', { dlc: chart.dlc.title })
                      : t('card.requiresDLCGeneric')}
                  </span>
                )}
              </div>
            )}
          </div>

          <div className={styles.levelsRow}>
            {DIFFICULTIES.map((spec) => {
              if (!chart.hasDifficulty[spec.index]) return null;
              const rating = chart.ratings[spec.index];
              const matched =
                applied.difficulties.includes(spec.index) &&
                rating !== null &&
                rating >= applied.minRating &&
                rating <= applied.maxRating;
              const isXD = spec.index === 4;
              const isRMX = spec.index === 5;
              return (
                <span
                  key={spec.index}
                  className={[
                    styles.levelBadge,
                    matched ? styles.levelMatched : styles.levelMuted,
                    matched && isXD ? styles.levelXD : '',
                    matched && isRMX ? styles.levelRMX : '',
                  ]
                    .filter(Boolean)
                    .join(' ')}
                >
                  <span>{spec.shortLabel}</span>
                  {rating !== null && <span className="tabular-nums">{rating}</span>}
                </span>
              );
            })}
          </div>

          <div className={styles.charterRow}>
            {chart.uploaderId ? (
              <button
                type="button"
                className={styles.charterLink}
                aria-label={t('card.openProfile', { name: chart.charter || uploaderDisplay || `#${chart.uploaderId}` })}
                onClick={() => openProfile(chart.uploaderId!)}
              >
                {t('card.byCharter', { charter: chart.charter || uploaderDisplay || `#${chart.uploaderId}` })}
              </button>
            ) : (
              <span className={styles.charterText}>
                {t('card.byCharter', { charter: chart.charter })}
              </span>
            )}
            {uploaderDisplay &&
              chart.uploaderId &&
              uploaderDisplay.toLowerCase() !== chart.charter.toLowerCase() && (
                <button
                  type="button"
                  className={styles.uploaderLink}
                  onClick={() => openProfile(chart.uploaderId!)}
                >
                  {t('card.uploadedBy', { uploader: uploaderDisplay })}
                </button>
              )}
          </div>
        </div>

        {hasNotesOrTags && (
          <div className={styles.notesCol}>
            {chart.description.trim() && (
              <AnchoredDisclosure
                budgetLines={5}
                fallbackPreviewLines={4.5}
                expandAriaLabel={t('card.expandNote', { title: chart.title })}
                collapseAriaLabel={t('card.collapseNote', { title: chart.title })}
                expandHintLabel={t('card.expandHint')}
                className={styles.description}
              >
                {descriptionNodes}
              </AnchoredDisclosure>
            )}

            {chart.tags.length > 0 && (
              <div className={styles.tagsLine}>
                <div ref={tagsTrackRef} className={styles.tagsTrack}>
                  {chart.tags.map((tag, idx) => {
                    const key = chart.tagKeys[idx];
                    const active = selectedTags.includes(key);
                    return (
                      <button
                        key={key}
                        type="button"
                        disabled={!allowTagClick}
                        className={`${styles.tagChip} ${active ? styles.tagChipSelected : ''}`}
                        aria-label={t('tags.filterAria', { tag })}
                        onClick={() => allowTagClick && addTag(key, tag)}
                      >
                        {tag}
                      </button>
                    );
                  })}
                </div>
                {tagsOverflowCount > 0 && (
                  <Popover.Root open={allTagsOpen} onOpenChange={setAllTagsOpen}>
                    <Popover.Trigger asChild>
                      <button
                        type="button"
                        className={styles.tagsMoreBtn}
                        aria-label={t('tags.allTagsAria', { count: chart.tags.length })}
                      >
                        {t('tags.more', { count: tagsOverflowCount })}
                      </button>
                    </Popover.Trigger>
                    <Popover.Portal>
                      <Popover.Content
                        side="bottom"
                        align="end"
                        sideOffset={6}
                        className={styles.allTagsPopover}
                        onOpenAutoFocus={(e) => e.preventDefault()}
                        onCloseAutoFocus={(e) => e.preventDefault()}
                      >
                        {chart.tags.map((tag, idx) => {
                          const key = chart.tagKeys[idx];
                          const active = selectedTags.includes(key);
                          return (
                            <button
                              key={key}
                              type="button"
                              disabled={!allowTagClick}
                              className={`${styles.tagChip} ${active ? styles.tagChipSelected : ''}`}
                              onClick={() => {
                                if (allowTagClick) {
                                  addTag(key, tag);
                                  setAllTagsOpen(false);
                                }
                              }}
                            >
                              {tag}
                            </button>
                          );
                        })}
                      </Popover.Content>
                    </Popover.Portal>
                  </Popover.Root>
                )}
              </div>
            )}
          </div>
        )}
      </div>

      <div className={styles.statsFooter}>
        <div className={styles.metricsGroup}>
          <span className={`${styles.metric} tabular-nums`}>{chart.uploadDate || '—'}</span>
          <span className={`${styles.metric} tabular-nums`}>
            <IconEye size={13} />
            <span>{chart.views.toLocaleString()}</span>
            <span className={styles.metricLabel}>{t('card.metricViews')}</span>
          </span>
          <span className={`${styles.metric} tabular-nums`}>
            <IconDownload size={13} />
            <span>{chart.downloads.toLocaleString()}</span>
            <span className={styles.metricLabel}>{t('card.metricDownloads')}</span>
          </span>

          {!expandAllReviews && <ReviewPanel chart={chart} pinnedMode={false} />}

          {isOwnChart && (
            <button
              type="button"
              className={styles.ownDeleteBtn}
              disabled={deletingOwn}
              onClick={() => void handleOwnDelete()}
            >
              {confirmOwnDelete ? t('card.confirmDeleteOwnChart') : t('card.deleteOwnChart')}
            </button>
          )}
        </div>

        <div className={styles.actionsGroup}>
          <span
            className={`${styles.installStatus} ${presence === 'installed' ? styles.statusInstalled : ''}`}
            data-testid={`install-status-${chart.id}`}
          >
            {installStateLabel}
          </span>

          {session.connected && (
            <PlaylistPickerPopover
              songId={chart.id}
              songTitle={chart.title}
              trigger={
                <button
                  type="button"
                  className={`${styles.playlistBtn} ${isSavedInAnyPlaylist ? styles.playlistSaved : ''}`}
                  aria-label={t('playlists.saveAria', { title: chart.title })}
                  data-testid={`playlist-save-${chart.id}`}
                >
                  <IconBookmark size={15} filled={isSavedInAnyPlaylist} />
                </button>
              }
            />
          )}

          {/* Exact matches delete immediately; 'different' requires explicit confirmation and verifies localHash */}
          {(presence === 'installed' || (presence === 'different' && Boolean(localHash))) && (
            <button
              type="button"
              className={styles.deleteBtn}
              disabled={exiting || anyActiveJobs || isDeleting}
              aria-label={t('install.deleteAria', { title: chart.title })}
              data-testid={`delete-btn-${chart.id}`}
              onClick={() => void requestDeleteChart(chart)}
            >
              {isDeleting ? t('install.actionDeleting') : t('install.actionDelete')}
            </button>
          )}

          <button
            type="button"
            className={`${styles.installBtn} ${presence === 'installed' ? styles.installBtnDone : ''}`}
            disabled={exiting || Boolean(activeJob) || anyDeleting}
            data-testid={`install-btn-${chart.id}`}
            onClick={() => void requestInstall(chart)}
          >
            {installBtnLabel}
          </button>
        </div>
      </div>

      {presence === 'different' && !activeJob && (
        <p className={styles.differentHint}>{t('install.differentHint')}</p>
      )}
      {lastError && !activeJob && (
        <p className={styles.cardError} role="alert">
          {formatInstallError(lastError.code, lastError.message, locale)}
        </p>
      )}
      {deleteError && (
        <p className={styles.cardError} role="alert">
          {formatInstallError('delete_failed', deleteError, locale)}
        </p>
      )}

      {activeJob && (
        <div className={styles.progressTrack} aria-hidden="true">
          <div
            className={styles.progressFill}
            style={{ width: `${Math.max(4, Math.round(progressRatio * 100))}%` }}
          />
        </div>
      )}

      {expandAllReviews && <ReviewPanel chart={chart} pinnedMode={true} />}
    </article>
  );
});

ChartCard.displayName = 'ChartCard';
