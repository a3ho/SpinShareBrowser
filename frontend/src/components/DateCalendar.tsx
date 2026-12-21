import React, { useEffect, useMemo, useRef, useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import {
  FIRST_UPLOAD_DATE,
  getBerlinToday,
  isValidYMD,
  toYMD,
} from '../lib/chartModel';
import { IconCalendar, IconChevronLeft, IconChevronRight } from '../lib/icons';
import { useAppStore, useT } from '../stores/appStore';
import styles from './DateCalendar.module.css';

interface DateCalendarProps {
  endpoint: 'from' | 'to';
  value: string;
  rangeStart: string;
  rangeEnd: string;
  onChange: (ymd: string) => void;
  disabled?: boolean;
}

export const DateCalendar: React.FC<DateCalendarProps> = ({
  endpoint,
  value,
  rangeStart,
  rangeEnd,
  onChange,
  disabled,
}) => {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const todayYMD = getBerlinToday();
  const maxYear = Number(todayYMD.slice(0, 4));
  const minYear = 2020;

  const initialYMD = isValidYMD(value) ? value : todayYMD;
  const [open, setOpen] = useState(false);
  const [viewYear, setViewYear] = useState(() => Number(initialYMD.slice(0, 4)));
  const [viewMonth, setViewMonth] = useState(() => Number(initialYMD.slice(5, 7)) - 1);
  const [focusedYMD, setFocusedYMD] = useState(initialYMD);
  const gridRef = useRef<HTMLDivElement>(null);
  const pendingFocusRef = useRef<string | null>(null);

  useEffect(() => {
    if (!open || pendingFocusRef.current !== focusedYMD) return;
    pendingFocusRef.current = null;
    const btn = gridRef.current?.querySelector<HTMLButtonElement>(`button[data-ymd="${focusedYMD}"]`);
    btn?.focus();
  }, [focusedYMD, viewYear, viewMonth, open]);

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) {
      const target = isValidYMD(value) ? value : todayYMD;
      setViewYear(Number(target.slice(0, 4)));
      setViewMonth(Number(target.slice(5, 7)) - 1);
      setFocusedYMD(target);
    }
  };

  const monthNames = useMemo(() => {
    const fmt = new Intl.DateTimeFormat(locale, { month: 'long', timeZone: 'UTC' });
    return Array.from({ length: 12 }, (_, m) => fmt.format(new Date(Date.UTC(2024, m, 1))));
  }, [locale]);

  const weekdayNames = useMemo(() => {
    const fmt = new Intl.DateTimeFormat(locale, { weekday: 'short', timeZone: 'UTC' });
    // 2024-01-01 is a Monday.
    return Array.from({ length: 7 }, (_, i) => fmt.format(new Date(Date.UTC(2024, 0, 1 + i))));
  }, [locale]);

  const cells = useMemo(() => {
    const firstOfMonth = new Date(Date.UTC(viewYear, viewMonth, 1));
    const mondayOffset = (firstOfMonth.getUTCDay() + 6) % 7;
    const gridStart = new Date(Date.UTC(viewYear, viewMonth, 1 - mondayOffset));
    return Array.from({ length: 42 }, (_, idx) => {
      const d = new Date(gridStart.getTime() + idx * 86400000);
      const ymd = toYMD(d);
      const outside = d.getUTCMonth() !== viewMonth;
      const outOfBounds = ymd < FIRST_UPLOAD_DATE || ymd > todayYMD;
      return { ymd, day: d.getUTCDate(), outside, disabled: outOfBounds };
    });
  }, [viewYear, viewMonth, todayYMD]);

  const clampYMD = (ymd: string): string => {
    if (ymd < FIRST_UPLOAD_DATE) return FIRST_UPLOAD_DATE;
    if (ymd > todayYMD) return todayYMD;
    return ymd;
  };

  const moveFocus = (nextYMD: string) => {
    const clamped = clampYMD(nextYMD);
    pendingFocusRef.current = clamped;
    setFocusedYMD(clamped);
    setViewYear(Number(clamped.slice(0, 4)));
    setViewMonth(Number(clamped.slice(5, 7)) - 1);
  };

  const shiftDays = (ymd: string, delta: number): string => {
    const [y, m, d] = ymd.split('-').map(Number);
    const dt = new Date(Date.UTC(y, m - 1, d + delta));
    return toYMD(dt);
  };

  const shiftMonths = (ymd: string, delta: number): string => {
    const [y, m, d] = ymd.split('-').map(Number);
    const targetM = m - 1 + delta;
    const targetY = y + Math.floor(targetM / 12);
    const normM = ((targetM % 12) + 12) % 12;
    const maxD = new Date(Date.UTC(targetY, normM + 1, 0)).getUTCDate();
    return toYMD(new Date(Date.UTC(targetY, normM, Math.min(d, maxD))));
  };

  const handleGridKeyDown = (e: React.KeyboardEvent, ymd: string) => {
    switch (e.key) {
      case 'ArrowLeft':
        e.preventDefault();
        moveFocus(shiftDays(ymd, -1));
        break;
      case 'ArrowRight':
        e.preventDefault();
        moveFocus(shiftDays(ymd, 1));
        break;
      case 'ArrowUp':
        e.preventDefault();
        moveFocus(shiftDays(ymd, -7));
        break;
      case 'ArrowDown':
        e.preventDefault();
        moveFocus(shiftDays(ymd, 7));
        break;
      case 'Home': {
        e.preventDefault();
        const [y, m, d] = ymd.split('-').map(Number);
        const dow = (new Date(Date.UTC(y, m - 1, d)).getUTCDay() + 6) % 7;
        moveFocus(shiftDays(ymd, -dow));
        break;
      }
      case 'End': {
        e.preventDefault();
        const [y, m, d] = ymd.split('-').map(Number);
        const dow = (new Date(Date.UTC(y, m - 1, d)).getUTCDay() + 6) % 7;
        moveFocus(shiftDays(ymd, 6 - dow));
        break;
      }
      case 'PageUp':
        e.preventDefault();
        moveFocus(shiftMonths(ymd, e.shiftKey ? -12 : -1));
        break;
      case 'PageDown':
        e.preventDefault();
        moveFocus(shiftMonths(ymd, e.shiftKey ? 12 : 1));
        break;
      case 'Enter':
      case ' ':
        e.preventDefault();
        onChange(ymd);
        setOpen(false);
        break;
    }
  };

  const canPrev = viewYear > minYear || (viewYear === minYear && viewMonth > 0);
  const maxMonth = Number(todayYMD.slice(5, 7)) - 1;
  const canNext = viewYear < maxYear || (viewYear === maxYear && viewMonth < maxMonth);

  const label = endpoint === 'from' ? t('filters.chooseStartDate') : t('filters.chooseEndDate');
  const hasClosedRange = isValidYMD(rangeStart) && isValidYMD(rangeEnd) && rangeStart <= rangeEnd;

  return (
    <Popover.Root open={open} onOpenChange={handleOpenChange}>
      <Popover.Trigger asChild>
        <button
          type="button"
          className={styles.trigger}
          aria-label={label}
          disabled={disabled}
        >
          <IconCalendar size={15} />
        </button>
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          side="bottom"
          align="start"
          sideOffset={8}
          className={styles.popover}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <div className={styles.header}>
            <span className={styles.heading}>{label}</span>
          </div>
          <div className={styles.navRow}>
            <button
              type="button"
              className={styles.navBtn}
              aria-label={t('filters.prevMonth')}
              disabled={!canPrev}
              onClick={() => {
                if (viewMonth === 0) {
                  setViewYear((y) => y - 1);
                  setViewMonth(11);
                } else {
                  setViewMonth((m) => m - 1);
                }
              }}
            >
              <IconChevronLeft size={14} />
            </button>

            <div className={styles.selectGroup}>
              <select
                className={styles.nativeSelect}
                aria-label={t('filters.year')}
                value={viewYear}
                onChange={(e) => {
                  const yr = Number(e.target.value);
                  setViewYear(yr);
                  if (yr === maxYear && viewMonth > maxMonth) {
                    setViewMonth(maxMonth);
                  }
                }}
              >
                {Array.from({ length: maxYear - minYear + 1 }, (_, i) => minYear + i).map((yr) => (
                  <option key={yr} value={yr}>
                    {yr}
                  </option>
                ))}
              </select>
              <select
                className={styles.nativeSelect}
                aria-label={t('filters.month')}
                value={viewMonth}
                onChange={(e) => setViewMonth(Number(e.target.value))}
              >
                {monthNames.map((name, idx) => (
                  <option
                    key={name}
                    value={idx}
                    disabled={viewYear === maxYear && idx > maxMonth}
                  >
                    {name}
                  </option>
                ))}
              </select>
            </div>

            <button
              type="button"
              className={styles.navBtn}
              aria-label={t('filters.nextMonth')}
              disabled={!canNext}
              onClick={() => {
                if (viewMonth === 11) {
                  setViewYear((y) => y + 1);
                  setViewMonth(0);
                } else {
                  setViewMonth((m) => m + 1);
                }
              }}
            >
              <IconChevronRight size={14} />
            </button>
          </div>

          <div className={styles.weekdays}>
            {weekdayNames.map((wd) => (
              <span key={wd} className={styles.weekday}>
                {wd}
              </span>
            ))}
          </div>

          <div ref={gridRef} className={styles.grid} role="grid">
            {cells.map((c) => {
              const isSelected = c.ymd === value;
              const isToday = c.ymd === todayYMD;
              const inRange = hasClosedRange && c.ymd >= rangeStart && c.ymd <= rangeEnd;
              return (
                <button
                  key={c.ymd}
                  type="button"
                  data-ymd={c.ymd}
                  disabled={c.disabled}
                  tabIndex={c.ymd === focusedYMD ? 0 : -1}
                  aria-pressed={isSelected}
                  aria-current={isToday ? 'date' : undefined}
                  aria-label={c.ymd}
                  className={[
                    styles.day,
                    c.outside ? styles.dayOutside : '',
                    isToday ? styles.dayToday : '',
                    inRange ? styles.dayInRange : '',
                    isSelected ? styles.daySelected : '',
                  ]
                    .filter(Boolean)
                    .join(' ')}
                  onClick={() => {
                    onChange(c.ymd);
                    setOpen(false);
                  }}
                  onKeyDown={(e) => handleGridKeyDown(e, c.ymd)}
                >
                  {c.day}
                </button>
              );
            })}
          </div>

          <div className={styles.footer}>
            <button
              type="button"
              className={styles.footBtn}
              onClick={() => {
                onChange(todayYMD);
                setOpen(false);
              }}
            >
              {t('filters.today')}
            </button>
            <button
              type="button"
              className={styles.footBtn}
              onClick={() => {
                onChange('');
                setOpen(false);
              }}
            >
              {t('filters.clearDate')}
            </button>
          </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
};
