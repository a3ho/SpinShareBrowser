import React, { useEffect, useRef, useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import { formatClock } from '../i18n';
import {
  IconDisc,
  IconPause,
  IconPlay,
  IconVolumeHigh,
  IconVolumeLow,
  IconVolumeMute,
} from '../lib/icons';
import { useT } from '../stores/appStore';
import { usePlayerStore } from '../stores/playerStore';
import styles from './GlobalPlayer.module.css';

export const GlobalPlayer: React.FC = () => {
  const t = useT();
  const track = usePlayerStore((s) => s.track);
  const status = usePlayerStore((s) => s.status);
  const errorCode = usePlayerStore((s) => s.errorCode);
  const currentTime = usePlayerStore((s) => s.currentTime);
  const duration = usePlayerStore((s) => s.duration);
  const volume = usePlayerStore((s) => s.volume);
  const shortcutHintVisible = usePlayerStore((s) => s.shortcutHintVisible);
  const shortcutFeedbackActive = usePlayerStore((s) => s.shortcutFeedbackActive);

  const togglePlayPause = usePlayerStore((s) => s.togglePlayPause);
  const seekTo = usePlayerStore((s) => s.seekTo);
  const retryCurrent = usePlayerStore((s) => s.retryCurrent);
  const setVolume = usePlayerStore((s) => s.setVolume);
  const toggleMute = usePlayerStore((s) => s.toggleMute);

  // Dual-slot crossfade cover artwork
  const [slotA, setSlotA] = useState<string | null>(null);
  const [slotB, setSlotB] = useState<string | null>(null);
  const [activeSlot, setActiveSlot] = useState<0 | 1>(0);
  const [coverReady, setCoverReady] = useState(false);

  const [volOpen, setVolOpen] = useState(false);
  const volCloseTimer = useRef<number | null>(null);
  const coverBtnRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (!track || track.coverCandidates.length === 0) {
      setCoverReady(false);
      return;
    }
    let cancelled = false;
    const tryIndex = (idx: number) => {
      if (cancelled || idx >= track.coverCandidates.length) {
        if (!cancelled) setCoverReady(false);
        return;
      }
      const src = track.coverCandidates[idx];
      const img = new Image();
      img.onload = () => {
        if (cancelled) return;
        const nextSlot: 0 | 1 = activeSlot === 0 ? 1 : 0;
        if (nextSlot === 0) setSlotA(src);
        else setSlotB(src);
        setActiveSlot(nextSlot);
        setCoverReady(true);
      };
      img.onerror = () => tryIndex(idx + 1);
      img.src = src;
    };
    tryIndex(0);
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [track?.id]);

  useEffect(() => {
    if (status === 'error' || !track) {
      setVolOpen(false);
    }
  }, [status, track]);

  if (!track) return null;

  const progressRatio = duration > 0 ? Math.max(0, Math.min(1, currentTime / duration)) : 0;
  const volPercent = Math.round(volume * 100);
  const volState = volume <= 0 ? 'mute' : volume < 0.5 ? 'low' : 'high';

  const errorText =
    errorCode === 'game_audio_not_found'
      ? { short: t('player.errGameAudioShort'), detail: t('player.errGameAudioDetail') }
      : errorCode === 'preview_lookup_failed'
        ? { short: t('player.errLookupShort'), detail: t('player.errLookupDetail') }
        : { short: t('player.errUnavailableShort'), detail: t('player.errUnavailableDetail') };

  const openVol = () => {
    if (volCloseTimer.current !== null) {
      window.clearTimeout(volCloseTimer.current);
      volCloseTimer.current = null;
    }
    setVolOpen(true);
  };

  const closeVolDelayed = () => {
    if (volCloseTimer.current !== null) window.clearTimeout(volCloseTimer.current);
    volCloseTimer.current = window.setTimeout(() => setVolOpen(false), 160);
  };

  const handleVolumeWheel = (e: React.WheelEvent) => {
    if (e.ctrlKey) return;
    e.preventDefault();
    const step = e.deltaY < 0 ? 0.05 : -0.05;
    setVolume(volume + step, false);
  };

  const playAria =
    status === 'playing'
      ? t('player.pause', { title: track.title })
      : status === 'loading'
        ? t('player.loading', { title: track.title })
        : t('player.play', { title: track.title });

  return (
    <>
      <div className={styles.player} data-testid="global-player" data-status={status}>
        <button
          ref={coverBtnRef}
          type="button"
          className={`${styles.coverBtn} ${shortcutFeedbackActive ? styles.shortcutPulse : ''}`}
          aria-label={playAria}
          onClick={() => togglePlayPause(false)}
          disabled={status === 'error'}
        >
          <span className={styles.coverPlaceholder} aria-hidden="true">
            <IconDisc size={22} />
          </span>
          {slotA && (
            <img
              src={slotA}
              alt=""
              className={`${styles.coverImg} ${coverReady && activeSlot === 0 ? styles.coverVisible : ''}`}
            />
          )}
          {slotB && (
            <img
              src={slotB}
              alt=""
              className={`${styles.coverImg} ${coverReady && activeSlot === 1 ? styles.coverVisible : ''}`}
            />
          )}
          <span className={styles.coverOverlay}>
            {status === 'loading' ? (
              <span className={styles.spinner} />
            ) : status === 'playing' ? (
              <IconPause size={18} />
            ) : (
              <IconPlay size={18} />
            )}
          </span>
        </button>

        <div className={styles.body}>
          <div className={styles.metaRow}>
            <span className={styles.title}>{track.title}</span>
            <span className={styles.dot} aria-hidden="true">·</span>
            <span className={styles.artist}>{track.artist || t('player.unknownArtist')}</span>
          </div>

          {status === 'error' ? (
            <div className={styles.errorRow} aria-description={errorText.detail}>
              <span className={styles.errorText}>{errorText.short}</span>
              <button
                type="button"
                className={styles.retryBtn}
                aria-label={t('player.retryAria', { title: track.title })}
                onClick={() => {
                  retryCurrent();
                  coverBtnRef.current?.focus({ preventScroll: true });
                }}
              >
                {t('player.retry')}
              </button>
            </div>
          ) : (
            <div className={styles.timelineRow}>
              <span className={`${styles.time} tabular-nums`}>{formatClock(currentTime)}</span>
              <input
                type="range"
                className={styles.progress}
                min={0}
                max={duration > 0 ? duration : 1}
                step={0.01}
                value={duration > 0 ? currentTime : 0}
                aria-label={t('player.seekAria')}
                aria-valuetext={`${formatClock(currentTime)} / ${formatClock(duration)}`}
                style={{ '--preview-progress': `${progressRatio * 100}%` } as React.CSSProperties}
                onChange={(e) => seekTo(Number(e.target.value))}
                disabled={duration <= 0}
              />
              <span className={`${styles.time} tabular-nums`}>{formatClock(duration)}</span>

              <Popover.Root open={volOpen} onOpenChange={setVolOpen}>
                <Popover.Trigger asChild>
                  <button
                    type="button"
                    className={styles.volumeBtn}
                    data-volume={volState}
                    aria-label={
                      volState === 'mute'
                        ? t('player.volumeMuted')
                        : t('player.volume', { percent: volPercent })
                    }
                    aria-pressed={volState === 'mute'}
                    onClick={toggleMute}
                    onPointerEnter={openVol}
                    onPointerLeave={closeVolDelayed}
                    onFocus={openVol}
                    onBlur={closeVolDelayed}
                    onWheel={handleVolumeWheel}
                  >
                    {volState === 'mute' ? (
                      <IconVolumeMute size={16} />
                    ) : volState === 'low' ? (
                      <IconVolumeLow size={16} />
                    ) : (
                      <IconVolumeHigh size={16} />
                    )}
                  </button>
                </Popover.Trigger>
                <Popover.Portal>
                  <Popover.Content
                    side="bottom"
                    align="end"
                    sideOffset={8}
                    className={styles.volumePopover}
                    onOpenAutoFocus={(e) => e.preventDefault()}
                    onPointerEnter={openVol}
                    onPointerLeave={closeVolDelayed}
                    onWheel={handleVolumeWheel}
                  >
                    <input
                      type="range"
                      className={styles.volumeSlider}
                      min={0}
                      max={1}
                      step={0.01}
                      value={volume}
                      aria-label={t('player.volumeSlider')}
                      aria-valuetext={`${volPercent}%`}
                      style={{ '--volume-level': `${volPercent}%` } as React.CSSProperties}
                      onChange={(e) => setVolume(Number(e.target.value), false)}
                      onPointerUp={() => setVolume(volume, true)}
                      onKeyUp={() => setVolume(volume, true)}
                    />
                  </Popover.Content>
                </Popover.Portal>
              </Popover.Root>
            </div>
          )}
        </div>

        <span className="sr-only" role="status" aria-live="polite">
          {status === 'error' ? errorText.detail : ''}
        </span>
      </div>

      {shortcutHintVisible && (
        <div className={styles.shortcutHint} role="status">
          {t('player.shortcutHint')}
        </div>
      )}
    </>
  );
};
