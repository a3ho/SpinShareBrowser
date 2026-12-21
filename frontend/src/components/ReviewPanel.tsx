import React, { useEffect, useRef, useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import { formatDuration } from '../i18n';
import { formatReviewDate, sanitizeAvatarURL, type ChartItem } from '../lib/chartModel';
import { IconChevronDown, IconComment, IconRefresh } from '../lib/icons';
import { handleUpstreamError } from '../lib/upstreamErrors';
import { useAppStore, useT } from '../stores/appStore';
import { useSessionStore } from '../stores/sessionStore';
import styles from './ReviewPanel.module.css';

interface ReviewPanelProps {
  chart: ChartItem;
  pinnedMode: boolean;
}

export const ReviewPanel: React.FC<ReviewPanelProps> = ({ chart, pinnedMode }) => {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const openProfile = useAppStore((s) => s.openProfile);
  const openAuthModal = useAppStore((s) => s.openAuthModal);

  const session = useSessionStore((s) => s.status);
  const entry = useSessionStore((s) => s.reviewsBySong[chart.id]);
  const openReviewSongId = useSessionStore((s) => s.openReviewSongId);
  const cooldownSec = useSessionStore((s) => s.reviewCooldownLeftSec);

  const enqueueReviewsFetch = useSessionStore((s) => s.enqueueReviewsFetch);
  const retryReviewsFetch = useSessionStore((s) => s.retryReviewsFetch);
  const refreshSongReviewsManual = useSessionStore((s) => s.refreshSongReviewsManual);
  const setOpenReviewSongId = useSessionStore((s) => s.setOpenReviewSongId);
  const postReview = useSessionStore((s) => s.postReview);
  const deleteReview = useSessionStore((s) => s.deleteReview);

  const [recommended, setRecommended] = useState(true);
  const [comment, setComment] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [composeError, setComposeError] = useState('');
  const [confirmDeleteId, setConfirmDeleteId] = useState<number | null>(null);
  const [deletingId, setDeletingId] = useState<number | null>(null);
  const confirmDeleteTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (confirmDeleteTimerRef.current !== null) {
        window.clearTimeout(confirmDeleteTimerRef.current);
        confirmDeleteTimerRef.current = null;
      }
    };
  }, []);

  useEffect(() => {
    enqueueReviewsFetch(chart.id, pinnedMode);
  }, [chart.id, pinnedMode, enqueueReviewsFetch]);

  const reviews = entry?.reviews ?? [];
  const total = reviews.length;
  const isLoaded = entry?.status === 'loaded';
  const isLoading = !entry || entry.status === 'loading';
  const isError = entry?.status === 'error';

  const commentsCount = reviews.filter((r) => r.comment.trim().length > 0).length;
  const recommendedCount = reviews.filter((r) => r.recommended).length;
  const percent = total > 0 ? Math.round((recommendedCount / total) * 100) : 0;

  const isOwnChart = session.connected && chart.uploaderId !== null && chart.uploaderId === session.userId;
  const myReviews = session.connected ? reviews.filter((r) => r.userId === session.userId) : [];

  // Every chart's review button is always interactive so users are never stuck staring at a greyed-out "0".
  const isOpen = !pinnedMode && openReviewSongId === chart.id;

  const handlePost = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = comment.trim();
    if (!trimmed || submitting) return;
    setSubmitting(true);
    setComposeError('');
    try {
      await postReview(chart.id, recommended, trimmed);
      setComment('');
    } catch (err) {
      setComposeError(handleUpstreamError(err, locale, 'reviews.errPostFailed'));
    } finally {
      setSubmitting(false);
    }
  };

  const handleDelete = async (reviewId: number) => {
    if (deletingId !== null) return;
    if (confirmDeleteId !== reviewId) {
      if (confirmDeleteTimerRef.current !== null) {
        window.clearTimeout(confirmDeleteTimerRef.current);
      }
      setConfirmDeleteId(reviewId);
      confirmDeleteTimerRef.current = window.setTimeout(() => {
        confirmDeleteTimerRef.current = null;
        setConfirmDeleteId((cur) => (cur === reviewId ? null : cur));
      }, 3200);
      return;
    }
    if (confirmDeleteTimerRef.current !== null) {
      window.clearTimeout(confirmDeleteTimerRef.current);
      confirmDeleteTimerRef.current = null;
    }
    setConfirmDeleteId(null);
    setDeletingId(reviewId);
    setComposeError('');
    try {
      await deleteReview(chart.id, reviewId);
    } catch (err) {
      setComposeError(handleUpstreamError(err, locale, 'reviews.errDeleteFailed'));
    } finally {
      setDeletingId(null);
    }
  };

  const renderReviewBody = (showContextHeading: boolean) => (
    <div
      className={showContextHeading ? styles.popoverInner : styles.pinnedInner}
      onWheel={
        showContextHeading
          ? (e) => {
              if (!e.ctrlKey) e.stopPropagation();
            }
          : undefined
      }
    >
      <div className={styles.panelHeader}>
        <div className={styles.headerMeta}>
          {showContextHeading && (
            <h3 className={styles.contextTitle}>{t('reviews.heading', { title: chart.title })}</h3>
          )}
          {isLoaded && total > 0 && (
            <span className={`${styles.summaryText} tabular-nums`}>
              {t('reviews.summary', { total, comments: commentsCount, percent })}
            </span>
          )}
        </div>

        <button
          type="button"
          className={styles.refreshBtn}
          disabled={!isError && cooldownSec > 0}
          onClick={() => void (isError ? retryReviewsFetch(chart.id) : refreshSongReviewsManual(chart.id))}
        >
          <IconRefresh size={13} />
          <span>
            {isError
              ? t('reviews.retry')
              : cooldownSec > 0
                ? t('reviews.refreshCooldown', { time: formatDuration(cooldownSec, locale) })
                : t('reviews.refresh')}
          </span>
        </button>
      </div>

      {session.connected ? (
        <div className={styles.composeBox}>
          {isOwnChart ? (
            <p className={styles.composeHint}>{t('reviews.cannotReviewOwn')}</p>
          ) : myReviews.length > 0 ? (
            <div className={styles.myReviewsRow}>
              <span className={styles.myReviewBadge}>{t('reviews.yourReview')}</span>
              {myReviews.map((mr) => (
                <button
                  key={mr.id}
                  type="button"
                  className={styles.deleteReviewBtn}
                  disabled={deletingId !== null}
                  onClick={() => void handleDelete(mr.id)}
                >
                  {deletingId === mr.id
                    ? t('install.actionDeleting')
                    : confirmDeleteId === mr.id
                      ? t('reviews.confirmDeleteReview')
                      : t('reviews.deleteReview')}
                </button>
              ))}
            </div>
          ) : (
            <form className={styles.composeForm} onSubmit={(e) => void handlePost(e)}>
              <div className={styles.recGroup} role="radiogroup">
                <label className={`${styles.recPill} ${recommended ? styles.recGood : ''}`}>
                  <input
                    type="radio"
                    name={`rec-${chart.id}`}
                    className="sr-only"
                    checked={recommended}
                    onChange={() => setRecommended(true)}
                  />
                  <span>{t('reviews.recommended')}</span>
                </label>
                <label className={`${styles.recPill} ${!recommended ? styles.recBad : ''}`}>
                  <input
                    type="radio"
                    name={`rec-${chart.id}`}
                    className="sr-only"
                    checked={!recommended}
                    onChange={() => setRecommended(false)}
                  />
                  <span>{t('reviews.notRecommended')}</span>
                </label>
              </div>
              <textarea
                className={styles.textarea}
                rows={3}
                maxLength={2000}
                placeholder={t('reviews.commentPlaceholder')}
                value={comment}
                onChange={(e) => setComment(e.target.value)}
              />
              <div className={styles.composeActions}>
                <span className={`${styles.charCount} tabular-nums`}>
                  {t('reviews.charCount', { count: comment.length })}
                </span>
                <button
                  type="submit"
                  className="btn-primary"
                  disabled={submitting || !comment.trim()}
                >
                  {submitting ? t('reviews.posting') : t('reviews.post')}
                </button>
              </div>
            </form>
          )}
          {composeError && (
            <p className={`${styles.errorText} ${styles.composeError}`} role="alert">
              {composeError}
            </p>
          )}
        </div>
      ) : (
        showContextHeading &&
        !isError && (
          <div className={styles.signInBar}>
            <span className={styles.signInPrompt}>
              {isLoaded && total === 0
                ? t('reviews.signInPromptEmpty')
                : t('reviews.signInPromptMore')}
            </span>
            <button
              type="button"
              className="btn-secondary"
              onClick={() => {
                setOpenReviewSongId(null);
                openAuthModal();
              }}
            >
              {t('account.signIn')}
            </button>
          </div>
        )
      )}

      <div className={showContextHeading ? styles.scrollList : styles.inlineList}>
        {isLoading && <p className={styles.stateMsg}>{t('reviews.loading')}</p>}
        {isError && (
          <div className={styles.errorStateRow}>
            <p className={styles.errorText}>{t('reviews.error')}</p>
            <button
              type="button"
              className="btn-secondary"
              onClick={() => void retryReviewsFetch(chart.id)}
            >
              {t('reviews.retry')}
            </button>
          </div>
        )}
        {isLoaded && total === 0 && <p className={styles.stateMsg}>{t('reviews.empty')}</p>}
        {isLoaded &&
          reviews.map((rev) => {
            const avatar = sanitizeAvatarURL(rev.avatar);
            return (
              <div key={rev.id} className={styles.reviewItem}>
                <div className={styles.reviewAuthorCol}>
                  <button
                    type="button"
                    className={styles.authorBtn}
                    onClick={() => {
                      if (rev.userId > 0) {
                        setOpenReviewSongId(null);
                        openProfile(rev.userId);
                      }
                    }}
                  >
                    {avatar ? (
                      <img src={avatar} alt="" className={styles.revAvatar} />
                    ) : (
                      <span className={styles.revAvatarFallback}>
                        {(rev.username || '?').slice(0, 1).toUpperCase()}
                      </span>
                    )}
                    <span className={styles.authorName}>{rev.username}</span>
                  </button>
                  <div className={styles.reviewSubMeta}>
                    <span className={rev.recommended ? styles.pillGood : styles.pillBad}>
                      {rev.recommended ? t('reviews.recommended') : t('reviews.notRecommended')}
                    </span>
                    <span className={`${styles.revDate} tabular-nums`}>
                      {formatReviewDate(rev.reviewDate)}
                    </span>
                  </div>
                </div>
                <div className={styles.reviewBody}>
                  {rev.comment.trim() ? (
                    <p className={styles.reviewText}>{rev.comment}</p>
                  ) : (
                    <p className={styles.ratingOnlyText}>{t('reviews.ratingOnly')}</p>
                  )}
                </div>
              </div>
            );
          })}
      </div>
    </div>
  );

  // Count label: never disguise unknown/loading/error as 0!
  const countDisplay = isLoading ? '…' : isError ? '!' : String(total);
  const toggleAria = isLoaded
    ? t('reviews.toggleAria', { title: chart.title, count: total })
    : t('reviews.toggleUnknownAria', { title: chart.title });

  if (pinnedMode) {
    return total > 0 || session.connected || isError ? renderReviewBody(false) : null;
  }

  return (
    <Popover.Root
      open={isOpen}
      onOpenChange={(next) => {
        if (next) {
          setOpenReviewSongId(chart.id);
          if (isError) void retryReviewsFetch(chart.id);
          else enqueueReviewsFetch(chart.id, true);
        } else if (useSessionStore.getState().openReviewSongId === chart.id) {
          setOpenReviewSongId(null);
        }
      }}
    >
      <Popover.Trigger asChild>
        <button
          type="button"
          className={`${styles.toggleBtn} ${isError ? styles.toggleError : ''}`}
          aria-label={toggleAria}
          data-review-toggle={chart.id}
          data-testid={`review-toggle-${chart.id}`}
        >
          <IconComment size={14} />
          <span className="tabular-nums">{countDisplay}</span>
          <span className={`${styles.chevron} ${isOpen ? styles.chevronOpen : ''}`}>
            <IconChevronDown size={13} />
          </span>
        </button>
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          side="bottom"
          align="start"
          sideOffset={8}
          collisionPadding={12}
          className={styles.popoverContent}
          role="dialog"
          aria-label={t('reviews.heading', { title: chart.title })}
          onPointerDownOutside={(e) => {
            const target = e.target as HTMLElement | null;
            // Switching directly to another chart's review button: let its trigger switch openReviewSongId atomically.
            if (target?.closest('[data-review-toggle]')) {
              e.preventDefault();
            }
          }}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          {renderReviewBody(true)}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
};
