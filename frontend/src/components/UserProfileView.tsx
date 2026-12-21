import React, { useEffect, useMemo, useState } from 'react';
import * as Tabs from '@radix-ui/react-tabs';
import { getBridge } from '../lib/bridge';
import {
  formatReviewDate,
  isSafeHttpURL,
  parseRawChart,
  sanitizeAvatarURL,
  sanitizeCoverURL,
  sanitizeVideoThumbURL,
  type ChartItem,
} from '../lib/chartModel';
import { IconClose, IconExternalLink } from '../lib/icons';
import { useAppStore, useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useSessionStore } from '../stores/sessionStore';
import { ChartCard } from './ChartCard';
import styles from './UserProfileView.module.css';

interface UserProfileData {
  id: number;
  username: string;
  avatar?: string;
  pronouns?: string;
  isVerified?: boolean;
  isPatreon?: boolean;
}

interface ProfilePlaylist {
  id: number;
  title: string;
  songs: number;
  cover?: string;
}

interface ProfileReview {
  id: number;
  recommended: boolean;
  comment?: string | null;
  reviewDate?: unknown;
  song?: { id: number; title?: string };
}

interface ProfileSpinPlay {
  id: number;
  videoUrl?: string;
  videoThumbnail?: string;
  submitDate?: unknown;
  song?: { id: number; title?: string };
}

export const UserProfileView: React.FC<{ userId: number }> = ({ userId }) => {
  const t = useT();
  const closeProfile = useAppStore((s) => s.closeProfile);
  const setUploadOpen = useAppStore((s) => s.setUploadOpen);
  const openChartOverlay = useAppStore((s) => s.openChartOverlay);
  const setSyncPlaylistId = useAppStore((s) => s.setSyncPlaylistId);
  const openExternal = useAppStore((s) => s.openExternal);

  const byId = useCatalogStore((s) => s.byId);
  const session = useSessionStore((s) => s.status);
  const loadPlaylistDetail = useSessionStore((s) => s.loadPlaylistDetail);

  const [profile, setProfile] = useState<UserProfileData | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState(false);
  const [profileRetryNonce, setProfileRetryNonce] = useState(0);
  const [tab, setTab] = useState<'charts' | 'playlists' | 'reviews' | 'spinplays'>('charts');

  const [rawCharts, setRawCharts] = useState<ChartItem[]>([]);
  const [playlists, setPlaylists] = useState<ProfilePlaylist[]>([]);
  const [reviews, setReviews] = useState<ProfileReview[]>([]);
  const [spinplays, setSpinplays] = useState<ProfileSpinPlay[]>([]);
  const [tabLoading, setTabLoading] = useState(false);
  const [tabError, setTabError] = useState(false);
  const [tabRetryNonce, setTabRetryNonce] = useState(0);
  const [viewingPlaylistId, setViewingPlaylistId] = useState<number | null>(null);

  const charts = useMemo(
    () => rawCharts.map((c) => byId[c.id] ?? c),
    [rawCharts, byId],
  );

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError(false);
    void getBridge()
      .getUser(userId)
      .then((raw) => {
        if (cancelled) return;
        const parsed = JSON.parse(raw || '{}') as UserProfileData;
        setProfile(parsed);
        setLoading(false);
      })
      .catch(() => {
        if (!cancelled) {
          setError(true);
          setLoading(false);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [userId, profileRetryNonce]);

  useEffect(() => {
    let cancelled = false;
    setTabLoading(true);
    setTabError(false);
    void getBridge()
      .getUserTab(userId, tab)
      .then((raw) => {
        if (cancelled) return;
        const list = JSON.parse(raw || '[]');
        if (!Array.isArray(list)) {
          setTabLoading(false);
          return;
        }
        if (tab === 'charts') {
          const resolved: ChartItem[] = [];
          for (const item of list) {
            const p = parseRawChart(item as Record<string, unknown>);
            if (p) resolved.push(p);
          }
          setRawCharts(resolved);
        } else if (tab === 'playlists') {
          setPlaylists(list as ProfilePlaylist[]);
        } else if (tab === 'reviews') {
          setReviews(list as ProfileReview[]);
        } else if (tab === 'spinplays') {
          setSpinplays(list as ProfileSpinPlay[]);
        }
        setTabLoading(false);
      })
      .catch(() => {
        if (!cancelled) {
          setTabError(true);
          setTabLoading(false);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [userId, tab, tabRetryNonce]);

  const hue = (userId * 137) % 360;
  const isMe = session.connected && session.userId === userId;
  const avatar = sanitizeAvatarURL(profile?.avatar);

  return (
    <section className={styles.view} data-testid="user-profile-view">
      <div
        className={styles.banner}
        style={{
          background: `linear-gradient(120deg, hsl(${hue} 30% 10%), hsl(${(hue + 40) % 360} 35% 19%))`,
        }}
      >
        <div className={styles.bannerLeft}>
          {avatar ? (
            <img src={avatar} alt="" className={styles.avatar} />
          ) : (
            <span className={styles.avatarFallback}>
              {(profile?.username || '?').slice(0, 1).toUpperCase()}
            </span>
          )}
          <div className={styles.identity}>
            <div className={styles.nameRow}>
              <h1 className={styles.username}>{profile?.username ?? `#${userId}`}</h1>
              {profile?.isVerified && (
                <span className={styles.verifiedBadge}>{t('profile.verified')}</span>
              )}
              {profile?.isPatreon && (
                <span className={styles.patreonBadge}>{t('profile.patreon')}</span>
              )}
            </div>
            {profile?.pronouns && <span className={styles.pronouns}>{profile.pronouns}</span>}
          </div>
        </div>

        <div className={styles.bannerActions}>
          {isMe && (
            <button type="button" className="btn-primary" onClick={() => setUploadOpen(true)}>
              {t('account.uploadChart')}
            </button>
          )}
          <button
            type="button"
            className={styles.closeBtn}
            aria-label={t('profile.close')}
            onClick={closeProfile}
          >
            <IconClose size={16} />
          </button>
        </div>
      </div>

      {loading && <p className={styles.stateMsg}>{t('profile.loading')}</p>}
      {error && (
        <div className={styles.errorStateBox}>
          <p className={styles.errorMsg}>{t('profile.error')}</p>
          <button
            type="button"
            className="btn-secondary"
            onClick={() => setProfileRetryNonce((n) => n + 1)}
          >
            {t('profile.retry')}
          </button>
        </div>
      )}

      {!loading && !error && (
        <Tabs.Root
          value={tab}
          onValueChange={(v) => setTab(v as typeof tab)}
          className={styles.tabsRoot}
        >
          <Tabs.List className={styles.tabsList}>
            <Tabs.Trigger value="charts" className={styles.tabTrigger}>
              {t('profile.tabCharts')}
            </Tabs.Trigger>
            <Tabs.Trigger value="playlists" className={styles.tabTrigger}>
              {t('profile.tabPlaylists')}
            </Tabs.Trigger>
            <Tabs.Trigger value="reviews" className={styles.tabTrigger}>
              {t('profile.tabReviews')}
            </Tabs.Trigger>
            <Tabs.Trigger value="spinplays" className={styles.tabTrigger}>
              {t('profile.tabSpinPlays')}
            </Tabs.Trigger>
          </Tabs.List>

          {tabLoading ? (
            <p className={styles.stateMsg}>{t('profile.loading')}</p>
          ) : tabError ? (
            <div className={styles.errorStateBox}>
              <p className={styles.errorMsg}>{t('profile.tabError')}</p>
              <button
                type="button"
                className="btn-secondary"
                onClick={() => setTabRetryNonce((n) => n + 1)}
              >
                {t('profile.retry')}
              </button>
            </div>
          ) : (
            <>
              <Tabs.Content value="charts" className={styles.tabPanel}>
                {charts.length === 0 ? (
                  <p className={styles.stateMsg}>{t('profile.empty')}</p>
                ) : (
                  <div className={styles.cardStack} role="list">
                    {charts.map((c) => (
                      <ChartCard key={c.id} chart={c} allowTagClick={false} />
                    ))}
                  </div>
                )}
              </Tabs.Content>

              <Tabs.Content value="playlists" className={styles.tabPanel}>
                {playlists.length === 0 ? (
                  <p className={styles.stateMsg}>{t('profile.empty')}</p>
                ) : (
                  <div className={styles.rowList}>
                    {playlists.map((pl) => {
                      const cov = sanitizeCoverURL(pl.cover);
                      return (
                        <div key={pl.id} className={styles.itemRow}>
                          {cov ? (
                            <img src={cov} alt="" className={styles.rowThumb} />
                          ) : (
                            <span className={styles.rowThumbFallback} />
                          )}
                          <div className={styles.rowInfo}>
                            <span className={styles.rowTitle}>{pl.title}</span>
                            <span className={styles.rowMeta}>
                              {t('playlists.songCount', { count: pl.songs })}
                            </span>
                          </div>
                          <div className={styles.rowActions}>
                            <button
                              type="button"
                              className="btn-secondary"
                              disabled={viewingPlaylistId !== null}
                              onClick={async () => {
                                setViewingPlaylistId(pl.id);
                                try {
                                  const det = await loadPlaylistDetail(pl.id, true);
                                  if (det) {
                                    openChartOverlay(pl.title, det.songIds);
                                  } else {
                                    useCatalogStore.getState().showToast('error', t('playlists.errActionFailed'));
                                  }
                                } finally {
                                  setViewingPlaylistId(null);
                                }
                              }}
                            >
                              {viewingPlaylistId === pl.id ? t('playlists.loading') : t('playlists.view')}
                            </button>
                            <button
                              type="button"
                              className="btn-secondary"
                              onClick={() => setSyncPlaylistId(pl.id)}
                            >
                              {t('playlists.syncToGame')}
                            </button>
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </Tabs.Content>

              <Tabs.Content value="reviews" className={styles.tabPanel}>
                {reviews.length === 0 ? (
                  <p className={styles.stateMsg}>{t('profile.empty')}</p>
                ) : (
                  <div className={styles.rowList}>
                    {reviews.map((rev) => {
                      const hasSongId = Boolean(rev.song?.id);
                      return (
                      <button
                        key={rev.id}
                        type="button"
                        className={styles.reviewRowBtn}
                        disabled={!hasSongId}
                        onClick={() => {
                          if (rev.song?.id) {
                            openChartOverlay(rev.song.title || `#${rev.song.id}`, [rev.song.id]);
                          }
                        }}
                      >
                        <div className={styles.reviewRowTop}>
                          <span className={styles.rowTitle}>
                            {rev.song?.title || `#${rev.song?.id ?? ''}`}
                          </span>
                          <span className={rev.recommended ? styles.pillGood : styles.pillBad}>
                            {rev.recommended ? t('reviews.recommended') : t('reviews.notRecommended')}
                          </span>
                          <span className={`${styles.rowMeta} tabular-nums`}>
                            {formatReviewDate(rev.reviewDate)}
                          </span>
                        </div>
                        {typeof rev.comment === 'string' && rev.comment.trim() ? (
                          <p className={styles.reviewExcerpt}>{rev.comment}</p>
                        ) : (
                          <p className={styles.rowMeta}>{t('reviews.ratingOnly')}</p>
                        )}
                      </button>
                      );
                    })}
                  </div>
                )}
              </Tabs.Content>

              <Tabs.Content value="spinplays" className={styles.tabPanel}>
                {spinplays.length === 0 ? (
                  <p className={styles.stateMsg}>{t('profile.empty')}</p>
                ) : (
                  <div className={styles.rowList}>
                    {spinplays.map((sp) => {
                      const safeUrl = sp.videoUrl ? isSafeHttpURL(sp.videoUrl) : null;
                      const thumb = sanitizeVideoThumbURL(sp.videoThumbnail);
                      const dateText = formatReviewDate(sp.submitDate);
                      return (
                        <div key={sp.id} className={styles.itemRow}>
                          {thumb ? (
                            <img src={thumb} alt="" className={styles.spinplayThumb} />
                          ) : (
                            <span className={styles.rowThumbFallback} />
                          )}
                          <div className={styles.rowInfo}>
                            <span className={styles.rowTitle}>
                              {sp.song?.title || `SpinPlay #${sp.id}`}
                            </span>
                            {dateText && (
                              <span className={`${styles.rowMeta} tabular-nums`}>{dateText}</span>
                            )}
                          </div>
                          {safeUrl && (
                            <button
                              type="button"
                              className="btn-secondary"
                              onClick={() => void openExternal(safeUrl)}
                            >
                              <IconExternalLink size={14} />
                              <span>{t('profile.watchVideo')}</span>
                            </button>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </Tabs.Content>
            </>
          )}
        </Tabs.Root>
      )}
    </section>
  );
};
