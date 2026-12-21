import React, { useCallback, useEffect, useRef, useState } from 'react';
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
import { useFilterStore } from '../stores/filterStore';
import { usePlayerStore } from '../stores/playerStore';
import styles from './GlobalPlayer.module.css';

interface GlobalPlayerProps {
  modalOpen?: boolean;
}

function ratioFromPointer(el: HTMLElement, clientX: number): number {
  const rect = el.getBoundingClientRect();
  if (rect.width <= 0) return 0;
  return Math.max(0, Math.min(1, (clientX - rect.left) / rect.width));
}

export const GlobalPlayer: React.FC<GlobalPlayerProps> = ({ modalOpen = false }) => {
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
  const seekRelative = usePlayerStore((s) => s.seekRelative);
  const retryCurrent = usePlayerStore((s) => s.retryCurrent);
  const setVolume = usePlayerStore((s) => s.setVolume);
  const toggleMute = usePlayerStore((s) => s.toggleMute);

  const currentPage = useFilterStore((s) => s.page);

  // Dual-slot crossfade cover artwork
  const [slotA, setSlotA] = useState<string | null>(null);
  const [slotB, setSlotB] = useState<string | null>(null);
  const [activeSlot, setActiveSlot] = useState<0 | 1>(0);
  const [coverReady, setCoverReady] = useState(false);

  // Volume popover hover / focus / pointer-capture drag state
  const [volOpen, setVolOpen] = useState(false);
  const [volDragging, setVolDragging] = useState(false);
  const volDraggingRef = useRef(false);
  const volPointerIdRef = useRef<number | null>(null);
  const volHoverBtnRef = useRef(false);
  const volHoverPopRef = useRef(false);
  const volFocusInsideRef = useRef(false);
  const volCloseTimer = useRef<number | null>(null);
  const volBtnRef = useRef<HTMLButtonElement | null>(null);
  const volSliderRef = useRef<HTMLDivElement>(null);
  const volPopRef = useRef<HTMLDivElement | null>(null);
  const [volBtnEl, setVolBtnEl] = useState<HTMLButtonElement | null>(null);
  const [volPopEl, setVolPopEl] = useState<HTMLDivElement | null>(null);

  const attachVolBtnRef = useCallback((el: HTMLButtonElement | null) => {
    volBtnRef.current = el;
    setVolBtnEl(el);
  }, []);

  const attachVolPopRef = useCallback((el: HTMLDivElement | null) => {
    volPopRef.current = el;
    setVolPopEl(el);
  }, []);

  // Progress bar stepless pointer-capture scrubbing state
  const [scrubTime, setScrubTime] = useState<number | null>(null);
  const scrubTimeRef = useRef<number | null>(null);
  const scrubPointerIdRef = useRef<number | null>(null);
  const progressSliderRef = useRef<HTMLDivElement>(null);

  const coverBtnRef = useRef<HTMLButtonElement>(null);

  const clearVolTimer = useCallback(() => {
    if (volCloseTimer.current !== null) {
      window.clearTimeout(volCloseTimer.current);
      volCloseTimer.current = null;
    }
  }, []);

  const openVol = useCallback(() => {
    clearVolTimer();
    setVolOpen(true);
  }, [clearVolTimer]);

  const scheduleVolClose = useCallback(
    (delayMs = 220) => {
      clearVolTimer();
      if (volDraggingRef.current) return;
      volCloseTimer.current = window.setTimeout(() => {
        volCloseTimer.current = null;
        if (
          volDraggingRef.current ||
          volHoverBtnRef.current ||
          volHoverPopRef.current ||
          volFocusInsideRef.current
        ) {
          return;
        }
        setVolOpen(false);
      }, delayMs);
    },
    [clearVolTimer],
  );

  useEffect(() => {
    return () => clearVolTimer();
  }, [clearVolTimer]);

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

  // Close volume popover on track hide/error, modal open, or page navigation (per PRODUCT.md).
  useEffect(() => {
    if (status === 'error' || !track || modalOpen) {
      volDraggingRef.current = false;
      volPointerIdRef.current = null;
      setVolDragging(false);
      setVolOpen(false);
    }
  }, [status, track, modalOpen]);

  useEffect(() => {
    if (!volDraggingRef.current) {
      setVolOpen(false);
    }
  }, [currentPage]);

  // Reset scrubbing state if track changes mid-drag.
  useEffect(() => {
    scrubPointerIdRef.current = null;
    scrubTimeRef.current = null;
    setScrubTime(null);
  }, [track?.id]);

  // Global window pointer safety net so dragging never drops even if pointer capture is lost or crosses viewport edges.
  useEffect(() => {
    if (!volDragging) return;
    const onMove = (e: PointerEvent) => {
      if (!volDraggingRef.current || volPointerIdRef.current !== e.pointerId) return;
      const slider = volSliderRef.current;
      if (!slider) return;
      setVolume(ratioFromPointer(slider, e.clientX), false);
    };
    const onEnd = (e: PointerEvent) => {
      if (!volDraggingRef.current || volPointerIdRef.current !== e.pointerId) return;
      volDraggingRef.current = false;
      volPointerIdRef.current = null;
      setVolDragging(false);
      setVolume(usePlayerStore.getState().volume, true);
      const popRect = volPopRef.current?.getBoundingClientRect();
      const btnRect = volBtnRef.current?.getBoundingClientRect();
      const inRect = (r?: DOMRect) =>
        Boolean(r && e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom);
      volHoverPopRef.current = inRect(popRect);
      volHoverBtnRef.current = inRect(btnRect);
      if (!volHoverPopRef.current && !volHoverBtnRef.current) {
        volFocusInsideRef.current = false;
        scheduleVolClose(200);
      }
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onEnd);
    window.addEventListener('pointercancel', onEnd);
    return () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onEnd);
      window.removeEventListener('pointercancel', onEnd);
    };
  }, [volDragging, setVolume, scheduleVolClose]);

  const isScrubbing = scrubTime !== null;
  useEffect(() => {
    if (!isScrubbing) return;
    const onMove = (e: PointerEvent) => {
      if (scrubPointerIdRef.current !== e.pointerId) return;
      const slider = progressSliderRef.current;
      const dur = usePlayerStore.getState().duration;
      if (!slider || dur <= 0) return;
      const nextSec = ratioFromPointer(slider, e.clientX) * dur;
      scrubTimeRef.current = nextSec;
      setScrubTime(nextSec);
    };
    const onEnd = (e: PointerEvent) => {
      if (scrubPointerIdRef.current !== e.pointerId) return;
      scrubPointerIdRef.current = null;
      const targetSec = scrubTimeRef.current;
      scrubTimeRef.current = null;
      setScrubTime(null);
      if (e.type === 'pointerup' && targetSec !== null && usePlayerStore.getState().duration > 0) {
        seekTo(targetSec);
      }
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onEnd);
    window.addEventListener('pointercancel', onEnd);
    return () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onEnd);
      window.removeEventListener('pointercancel', onEnd);
    };
  }, [isScrubbing, seekTo]);

  // Native non-passive wheel listeners on volume trigger & popover so scrolling never leaks to main page.
  useEffect(() => {
    const onWheel = (e: WheelEvent) => {
      if (e.ctrlKey) return;
      e.preventDefault();
      e.stopPropagation();
      const cur = usePlayerStore.getState().volume;
      const step = e.deltaY < 0 ? 0.05 : -0.05;
      const next = Math.max(0, Math.min(1, Math.round((cur + step) * 20) / 20));
      usePlayerStore.getState().setVolume(next, false);
    };
    const targets = ([volBtnEl, volPopEl] as Array<HTMLElement | null>).filter(
      (el): el is HTMLElement => el !== null,
    );
    for (const el of targets) {
      el.addEventListener('wheel', onWheel, { passive: false });
    }
    return () => {
      for (const el of targets) {
        el.removeEventListener('wheel', onWheel);
      }
    };
  }, [volBtnEl, volPopEl]);

  if (!track) return null;

  const displayedTime = scrubTime !== null ? scrubTime : currentTime;
  const progressRatio = duration > 0 ? Math.max(0, Math.min(1, displayedTime / duration)) : 0;
  const volPercent = Math.round(volume * 100);
  const volPercentFloat = Math.max(0, Math.min(100, volume * 100));
  const volState = volume <= 0 ? 'mute' : volume < 0.5 ? 'low' : 'high';

  const errorText =
    errorCode === 'game_audio_not_found'
      ? { short: t('player.errGameAudioShort'), detail: t('player.errGameAudioDetail') }
      : errorCode === 'preview_lookup_failed'
        ? { short: t('player.errLookupShort'), detail: t('player.errLookupDetail') }
        : { short: t('player.errUnavailableShort'), detail: t('player.errUnavailableDetail') };

  // --- Stepless pointer-capture volume drag ---
  const handleVolumePointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return;
    e.preventDefault();
    e.stopPropagation();
    clearVolTimer();
    volDraggingRef.current = true;
    volPointerIdRef.current = e.pointerId;
    setVolDragging(true);
    try {
      e.currentTarget.setPointerCapture(e.pointerId);
    } catch {
      // ignore if capture unavailable in synthetic test environments
    }
    const next = ratioFromPointer(e.currentTarget, e.clientX);
    setVolume(next, false);
  };

  const handleVolumePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!volDraggingRef.current || volPointerIdRef.current !== e.pointerId) return;
    const next = ratioFromPointer(e.currentTarget, e.clientX);
    setVolume(next, false);
  };

  const finishVolumeDrag = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!volDraggingRef.current || volPointerIdRef.current !== e.pointerId) return;
    volDraggingRef.current = false;
    volPointerIdRef.current = null;
    setVolDragging(false);
    try {
      if (e.currentTarget.hasPointerCapture(e.pointerId)) {
        e.currentTarget.releasePointerCapture(e.pointerId);
      }
    } catch {
      // ignore
    }
    const finalVol = usePlayerStore.getState().volume;
    setVolume(finalVol, true);

    // Re-evaluate whether pointer released inside popover or button; close gently if outside.
    const popRect = volPopRef.current?.getBoundingClientRect();
    const btnRect = volBtnRef.current?.getBoundingClientRect();
    const inRect = (r?: DOMRect) =>
      Boolean(r && e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom);
    volHoverPopRef.current = inRect(popRect);
    volHoverBtnRef.current = inRect(btnRect);
    if (!volHoverPopRef.current && !volHoverBtnRef.current) {
      volFocusInsideRef.current = false;
      scheduleVolClose(200);
    }
  };

  const handleVolumeKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const step = e.shiftKey ? 0.01 : 0.05;
    if (e.key === 'ArrowRight' || e.key === 'ArrowUp') {
      e.preventDefault();
      setVolume(volume + step, true);
    } else if (e.key === 'ArrowLeft' || e.key === 'ArrowDown') {
      e.preventDefault();
      setVolume(volume - step, true);
    } else if (e.key === 'Home') {
      e.preventDefault();
      setVolume(0, true);
    } else if (e.key === 'End') {
      e.preventDefault();
      setVolume(1, true);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      volFocusInsideRef.current = false;
      setVolOpen(false);
    }
  };

  // --- Stepless pointer-capture progress bar scrubbing ---
  const handleProgressPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0 || duration <= 0) return;
    e.preventDefault();
    e.stopPropagation();
    scrubPointerIdRef.current = e.pointerId;
    try {
      e.currentTarget.setPointerCapture(e.pointerId);
    } catch {
      // ignore
    }
    const nextSec = ratioFromPointer(e.currentTarget, e.clientX) * duration;
    scrubTimeRef.current = nextSec;
    setScrubTime(nextSec);
  };

  const handleProgressPointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (scrubPointerIdRef.current !== e.pointerId || duration <= 0) return;
    const nextSec = ratioFromPointer(e.currentTarget, e.clientX) * duration;
    scrubTimeRef.current = nextSec;
    setScrubTime(nextSec);
  };

  const finishProgressDrag = (e: React.PointerEvent<HTMLDivElement>, commit: boolean) => {
    if (scrubPointerIdRef.current !== e.pointerId) return;
    scrubPointerIdRef.current = null;
    try {
      if (e.currentTarget.hasPointerCapture(e.pointerId)) {
        e.currentTarget.releasePointerCapture(e.pointerId);
      }
    } catch {
      // ignore
    }
    const targetSec = scrubTimeRef.current;
    scrubTimeRef.current = null;
    setScrubTime(null);
    if (commit && targetSec !== null && duration > 0) {
      seekTo(targetSec);
    }
  };

  const handleProgressKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (duration <= 0) return;
    if (e.key === 'ArrowLeft' || e.key === 'ArrowDown') {
      e.preventDefault();
      seekRelative(-5);
    } else if (e.key === 'ArrowRight' || e.key === 'ArrowUp') {
      e.preventDefault();
      seekRelative(5);
    } else if (e.key === 'Home') {
      e.preventDefault();
      seekTo(0);
    } else if (e.key === 'End') {
      e.preventDefault();
      seekTo(duration);
    }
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
                }}
              >
                {t('player.retry')}
              </button>
            </div>
          ) : (
            <div className={styles.timelineRow}>
              <span className={`${styles.time} tabular-nums`}>{formatClock(displayedTime)}</span>

              <div
                ref={progressSliderRef}
                role="slider"
                tabIndex={duration > 0 ? 0 : -1}
                aria-label={t('player.seekAria')}
                aria-valuemin={0}
                aria-valuemax={Math.max(1, Math.round(duration))}
                aria-valuenow={Math.round(displayedTime)}
                aria-valuetext={`${formatClock(displayedTime)} / ${formatClock(duration)}`}
                aria-disabled={duration <= 0}
                className={`${styles.progressHit} ${scrubTime !== null ? styles.sliderDragging : ''} ${duration <= 0 ? styles.sliderDisabled : ''}`}
                style={{ '--preview-progress': `${progressRatio * 100}%` } as React.CSSProperties}
                data-testid="player-progress-slider"
                onPointerDown={handleProgressPointerDown}
                onPointerMove={handleProgressPointerMove}
                onPointerUp={(e) => finishProgressDrag(e, true)}
                onPointerCancel={(e) => finishProgressDrag(e, false)}
                onKeyDown={handleProgressKeyDown}
              >
                <div className={styles.sliderTrack}>
                  <div className={styles.progressFill} />
                  <div className={styles.progressThumb} />
                </div>
              </div>

              <span className={`${styles.time} ${styles.timeTotal} tabular-nums`}>{formatClock(duration)}</span>

              <Popover.Root
                open={volOpen}
                onOpenChange={(next) => {
                  if (!next && volDraggingRef.current) return;
                  setVolOpen(next);
                }}
              >
                <Popover.Anchor asChild>
                  <button
                    ref={attachVolBtnRef}
                    type="button"
                    className={styles.volumeBtn}
                    data-volume={volState}
                    data-testid="player-volume-btn"
                    aria-label={
                      volState === 'mute'
                        ? t('player.volumeMuted')
                        : t('player.volume', { percent: volPercent })
                    }
                    aria-pressed={volState === 'mute'}
                    aria-expanded={volOpen}
                    onClick={(e) => {
                      e.stopPropagation();
                      toggleMute();
                      openVol();
                    }}
                    onPointerEnter={() => {
                      volHoverBtnRef.current = true;
                      openVol();
                    }}
                    onPointerLeave={() => {
                      volHoverBtnRef.current = false;
                      scheduleVolClose();
                    }}
                    onFocus={(e) => {
                      if (e.currentTarget.matches(':focus-visible')) {
                        volFocusInsideRef.current = true;
                        openVol();
                      }
                    }}
                    onBlur={(e) => {
                      const nextTarget = e.relatedTarget as Node | null;
                      if (nextTarget && volPopRef.current?.contains(nextTarget)) return;
                      volFocusInsideRef.current = false;
                      scheduleVolClose(180);
                    }}
                  >
                    {volState === 'mute' ? (
                      <IconVolumeMute size={16} />
                    ) : volState === 'low' ? (
                      <IconVolumeLow size={16} />
                    ) : (
                      <IconVolumeHigh size={16} />
                    )}
                  </button>
                </Popover.Anchor>
                <Popover.Portal>
                  <Popover.Content
                    ref={attachVolPopRef}
                    side="bottom"
                    align="end"
                    sideOffset={6}
                    collisionPadding={10}
                    className={styles.volumePopover}
                    data-testid="player-volume-popover"
                    onOpenAutoFocus={(e) => e.preventDefault()}
                    onCloseAutoFocus={(e) => e.preventDefault()}
                    onFocusOutside={(e) => e.preventDefault()}
                    onPointerDownOutside={(e) => {
                      if (volDraggingRef.current) {
                        e.preventDefault();
                        return;
                      }
                      const target = e.target as Node | null;
                      if (target && volBtnRef.current?.contains(target)) {
                        e.preventDefault();
                      }
                    }}
                    onPointerEnter={() => {
                      volHoverPopRef.current = true;
                      openVol();
                    }}
                    onPointerLeave={() => {
                      volHoverPopRef.current = false;
                      scheduleVolClose();
                    }}
                    onFocusCapture={(e) => {
                      const target = e.target as HTMLElement | null;
                      if (target?.matches?.(':focus-visible')) {
                        volFocusInsideRef.current = true;
                      }
                      clearVolTimer();
                    }}
                    onBlurCapture={(e) => {
                      const nextTarget = e.relatedTarget as Node | null;
                      if (
                        nextTarget &&
                        (volPopRef.current?.contains(nextTarget) || volBtnRef.current?.contains(nextTarget))
                      ) {
                        return;
                      }
                      volFocusInsideRef.current = false;
                      scheduleVolClose(180);
                    }}
                  >
                    <div
                      ref={volSliderRef}
                      role="slider"
                      tabIndex={0}
                      aria-label={t('player.volumeSlider')}
                      aria-valuemin={0}
                      aria-valuemax={100}
                      aria-valuenow={volPercent}
                      aria-valuetext={`${volPercent}%`}
                      className={`${styles.volumeHit} ${volDragging ? styles.sliderDragging : ''}`}
                      style={{ '--volume-level': `${volPercentFloat}%` } as React.CSSProperties}
                      data-testid="player-volume-slider"
                      onPointerDown={handleVolumePointerDown}
                      onPointerMove={handleVolumePointerMove}
                      onPointerUp={finishVolumeDrag}
                      onPointerCancel={finishVolumeDrag}
                      onKeyDown={handleVolumeKeyDown}
                    >
                      <div className={styles.sliderTrack}>
                        <div className={styles.volumeFill} />
                        <div className={styles.volumeThumb} />
                      </div>
                    </div>
                    <span className={`${styles.volumeValue} tabular-nums`} data-testid="player-volume-value">
                      {volPercent}%
                    </span>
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
