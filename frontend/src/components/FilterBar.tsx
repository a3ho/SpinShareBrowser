import React, { useState } from 'react';
import { formatDuration, type MessageKey } from '../i18n';
import { DIFFICULTIES, type DifficultyIndex } from '../lib/chartModel';
import type { DatePreset } from '../lib/filtering';
import { IconChevronDown, IconRefresh } from '../lib/icons';
import { useAppStore, useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useFilterStore } from '../stores/filterStore';
import { ChoiceSelect, type ChoiceOption } from './ChoiceSelect';
import { DateCalendar } from './DateCalendar';
import { HelpPopover } from './HelpPopover';
import styles from './FilterBar.module.css';

export const FilterBar: React.FC = () => {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const exiting = useAppStore((s) => s.exiting);

  const syncing = useCatalogStore((s) => s.syncing);
  const catalogStatus = useCatalogStore((s) => s.status);
  const syncManual = useCatalogStore((s) => s.syncManual);
  const showToast = useCatalogStore((s) => s.showToast);

  const draft = useFilterStore((s) => s.draft);
  const applied = useFilterStore((s) => s.applied);
  const validationError = useFilterStore((s) => s.validationError);
  const toggleDraftDifficulty = useFilterStore((s) => s.toggleDraftDifficulty);
  const setDraftMinRating = useFilterStore((s) => s.setDraftMinRating);
  const setDraftMaxRating = useFilterStore((s) => s.setDraftMaxRating);
  const setDraftDatePreset = useFilterStore((s) => s.setDraftDatePreset);
  const setDraftDateFrom = useFilterStore((s) => s.setDraftDateFrom);
  const setDraftDateTo = useFilterStore((s) => s.setDraftDateTo);
  const isDirty = useFilterStore((s) => s.isDirty);
  const differsFromDefaults = useFilterStore((s) => s.differsFromDefaults);
  const applyFilters = useFilterStore((s) => s.applyFilters);
  const resetFilters = useFilterStore((s) => s.resetFilters);

  const [open, setOpen] = useState(true);

  const dirty = isDirty();
  const canReset = differsFromDefaults();

  const dateOptions: ChoiceOption[] = [
    { value: 'all', label: t('filters.dateAll') },
    { value: '1', label: t('filters.date1') },
    { value: '2', label: t('filters.date2') },
    { value: '7', label: t('filters.date7') },
    { value: 'month', label: t('filters.dateMonth') },
    { value: 'quarter', label: t('filters.dateQuarter') },
    { value: 'custom', label: t('filters.dateCustom') },
  ];

  const diffLabels: Record<DifficultyIndex, string> = {
    0: t('filters.diffEasy'),
    1: t('filters.diffNormal'),
    2: t('filters.diffHard'),
    3: t('filters.diffExpert'),
    4: t('filters.diffXD'),
  };

  const handleManualSync = async () => {
    const res = await syncManual(false);
    if (res.outcome === 'updated') {
      showToast('success', t('sync.toastUpdated', { count: res.status.chartCount }));
    } else if (res.outcome === 'unchanged') {
      showToast('info', t('sync.toastUnchanged'));
    } else if (res.outcome === 'cooldown') {
      showToast(
        'info',
        t('sync.toastCooldown', { time: formatDuration(res.status.retryAfterSeconds, locale) }),
      );
    } else {
      const reasonKey: MessageKey =
        res.errorCode === 'charts_rate_limited'
          ? 'sync.errRateLimited'
          : res.errorCode === 'charts_access_denied'
            ? 'sync.errAccessDenied'
            : res.errorCode === 'charts_request_timeout' || res.errorCode === 'charts_remote_timeout'
              ? 'sync.errTimeout'
              : res.errorCode === 'charts_server_error'
                ? 'sync.errServer'
                : res.errorCode === 'charts_cache_error'
                  ? 'sync.errCache'
                  : 'sync.errNetwork';
      showToast('error', t('sync.toastFailed', { reason: t(reasonKey) }));
    }
  };

  const appliedDiffSummary = applied.difficulties.map((d) => DIFFICULTIES[d].shortLabel).join('/');
  const appliedDateLabel =
    applied.datePreset === 'custom'
      ? `${applied.dateFrom || '…'} – ${applied.dateTo || '…'}`
      : dateOptions.find((o) => o.value === applied.datePreset)?.label ?? '';

  return (
    <section className={styles.panel} aria-label={t('filters.summary')}>
      <div className={styles.headerRow}>
        <button
          type="button"
          className={styles.summaryBtn}
          data-filter-summary
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
        >
          <span className={`${styles.chevron} ${open ? styles.chevronOpen : ''}`}>
            <IconChevronDown size={15} />
          </span>
          <span className={styles.summaryTitle}>{t('filters.summary')}</span>
          {!open && (
            <span className={styles.scopeInline}>
              {t('filters.scopeSummary', {
                difficulties: appliedDiffSummary,
                min: applied.minRating,
                max: applied.maxRating,
                date: appliedDateLabel,
              })}
            </span>
          )}
        </button>

        <div className={styles.syncControls}>
          <button
            type="button"
            className={styles.syncBtn}
            disabled={syncing || exiting}
            data-testid="sync-catalog-btn"
            onClick={() => void handleManualSync()}
          >
            <IconRefresh size={14} className={syncing ? styles.spin : ''} />
            <span>
              {syncing
                ? t('sync.syncing')
                : catalogStatus && catalogStatus.retryAfterSeconds > 0
                  ? `${t('sync.manualButton')} (${formatDuration(catalogStatus.retryAfterSeconds, locale)})`
                  : t('sync.manualButton')}
            </span>
          </button>

          <HelpPopover ariaLabel={t('sync.helpAria')}>
            <div className={styles.helpBlock}>
              <strong>{t('sync.helpAutoTitle')}</strong>
              <p>{t('sync.helpAutoBody')}</p>
            </div>
            <div className={styles.helpBlock}>
              <strong>{t('sync.helpManualTitle')}</strong>
              <p>{t('sync.helpManualBody')}</p>
            </div>
          </HelpPopover>
        </div>
      </div>

      {open && (
        <form
          className={styles.form}
          onSubmit={(e) => {
            e.preventDefault();
            applyFilters();
          }}
        >
          <div className={styles.groups}>
            <fieldset className={styles.group}>
              <legend className="sr-only">{t('filters.difficulty')}</legend>
              <span className={styles.groupLabel}>{t('filters.difficulty')}</span>
              <div className={styles.pillRow}>
                {DIFFICULTIES.map((spec) => {
                  const checked = draft.difficulties.includes(spec.index);
                  return (
                    <label
                      key={spec.index}
                      className={`${styles.pill} ${checked ? styles.pillActive : ''}`}
                    >
                      <input
                        type="checkbox"
                        className="sr-only"
                        checked={checked}
                        onChange={() => toggleDraftDifficulty(spec.index)}
                      />
                      <span>{diffLabels[spec.index]}</span>
                    </label>
                  );
                })}
              </div>
            </fieldset>

            <fieldset className={styles.group}>
              <legend className="sr-only">{t('filters.rating')}</legend>
              <span className={styles.groupLabel}>{t('filters.rating')}</span>
              <div className={styles.ratingRow}>
                <input
                  type="number"
                  min={0}
                  max={999}
                  value={draft.minRating}
                  aria-label={t('filters.ratingMin')}
                  className={`${styles.ratingInput} tabular-nums`}
                  onChange={(e) => setDraftMinRating(Number(e.target.value))}
                />
                <span className={styles.dash} aria-hidden="true">–</span>
                <input
                  type="number"
                  min={0}
                  max={999}
                  value={draft.maxRating}
                  aria-label={t('filters.ratingMax')}
                  className={`${styles.ratingInput} tabular-nums`}
                  onChange={(e) => setDraftMaxRating(Number(e.target.value))}
                />
              </div>
            </fieldset>

            <fieldset className={styles.group}>
              <legend className="sr-only">{t('filters.uploadDate')}</legend>
              <span className={styles.groupLabel}>{t('filters.uploadDate')}</span>
              <div className={styles.dateRow}>
                <ChoiceSelect
                  value={draft.datePreset}
                  onValueChange={(v) => setDraftDatePreset(v as DatePreset)}
                  options={dateOptions}
                  ariaLabel={t('filters.uploadDate')}
                />
                {draft.datePreset === 'custom' && (
                  <div className={styles.customDates}>
                    <div className={styles.dateInputWrap}>
                      <input
                        type="text"
                        placeholder="YYYY-MM-DD"
                        value={draft.dateFrom}
                        aria-label={t('filters.dateFrom')}
                        className={`${styles.dateInput} tabular-nums`}
                        onChange={(e) => setDraftDateFrom(e.target.value)}
                      />
                      <DateCalendar
                        endpoint="from"
                        value={draft.dateFrom}
                        rangeStart={draft.dateFrom}
                        rangeEnd={draft.dateTo}
                        onChange={setDraftDateFrom}
                      />
                    </div>
                    <span className={styles.dash} aria-hidden="true">–</span>
                    <div className={styles.dateInputWrap}>
                      <input
                        type="text"
                        placeholder="YYYY-MM-DD"
                        value={draft.dateTo}
                        aria-label={t('filters.dateTo')}
                        className={`${styles.dateInput} tabular-nums`}
                        onChange={(e) => setDraftDateTo(e.target.value)}
                      />
                      <DateCalendar
                        endpoint="to"
                        value={draft.dateTo}
                        rangeStart={draft.dateFrom}
                        rangeEnd={draft.dateTo}
                        onChange={setDraftDateTo}
                      />
                    </div>
                  </div>
                )}
              </div>
            </fieldset>

            <div className={styles.actionGroup}>
              <button
                type="submit"
                className={`btn-primary ${dirty ? styles.pendingApply : ''}`}
                disabled={exiting || !dirty}
                data-testid="apply-filters-btn"
              >
                {t('filters.apply')}
              </button>
              <button
                type="button"
                className="btn-secondary"
                disabled={exiting || !canReset}
                data-testid="reset-filters-btn"
                onClick={resetFilters}
              >
                {t('filters.reset')}
              </button>
            </div>
          </div>

          {validationError && (
            <p className={styles.errorBanner} role="alert">
              {t(validationError as MessageKey)}
            </p>
          )}
          <span className="sr-only" aria-live="polite">
            {dirty ? t('filters.pendingChanges') : ''}
          </span>
        </form>
      )}
    </section>
  );
};
