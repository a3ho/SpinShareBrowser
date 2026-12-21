import React, { useEffect, useMemo, useRef, useState } from 'react';
import * as Popover from '@radix-ui/react-popover';
import * as Switch from '@radix-ui/react-switch';
import type {
  InstallFilterMode,
  SearchScope,
  SortDirection,
  SortField,
  TagCandidate,
} from '../lib/filtering';
import { IconClose, IconPlus, IconSearch } from '../lib/icons';
import { useAppStore, useT } from '../stores/appStore';
import { useFilterStore } from '../stores/filterStore';
import { useInstallStore } from '../stores/installStore';
import { ChoiceSelect, type ChoiceOption } from './ChoiceSelect';
import styles from './SearchToolbar.module.css';

interface SearchToolbarProps {
  totalResults: number;
  tagCandidates: TagCandidate[];
  unknownExcluded: number;
  hiddenInstallByBaseCriteria: number;
}

export const SearchToolbar: React.FC<SearchToolbarProps> = ({
  totalResults,
  tagCandidates,
  hiddenInstallByBaseCriteria,
}) => {
  const t = useT();
  const exiting = useAppStore((s) => s.exiting);

  const searchQuery = useFilterStore((s) => s.searchQuery);
  const searchScopes = useFilterStore((s) => s.searchScopes);
  const selectedTags = useFilterStore((s) => s.selectedTags);
  const tagLabels = useFilterStore((s) => s.tagLabels);
  const installFilter = useFilterStore((s) => s.installFilter);
  const sortBy = useFilterStore((s) => s.sortBy);
  const sortDir = useFilterStore((s) => s.sortDir);
  const expandAllReviews = useFilterStore((s) => s.expandAllReviews);
  const uploaderSearching = useFilterStore((s) => s.uploaderSearching);
  const uploaderSearchError = useFilterStore((s) => s.uploaderSearchError);

  const setSearchQuery = useFilterStore((s) => s.setSearchQuery);
  const toggleSearchScope = useFilterStore((s) => s.toggleSearchScope);
  const addTag = useFilterStore((s) => s.addTag);
  const removeTag = useFilterStore((s) => s.removeTag);
  const clearTags = useFilterStore((s) => s.clearTags);
  const setInstallFilter = useFilterStore((s) => s.setInstallFilter);
  const setSortBy = useFilterStore((s) => s.setSortBy);
  const setSortDir = useFilterStore((s) => s.setSortDir);
  const setExpandAllReviews = useFilterStore((s) => s.setExpandAllReviews);
  const expandBaseCriteriaToAll = useFilterStore((s) => s.expandBaseCriteriaToAll);
  const searchUploadersIfNeeded = useFilterStore((s) => s.searchUploadersIfNeeded);

  const indexing = useInstallStore((s) => s.indexing);
  const indexLoaded = useInstallStore((s) => s.indexLoaded);
  const indexError = useInstallStore((s) => s.indexError);
  const refreshIndex = useInstallStore((s) => s.refreshIndex);

  const [localInput, setLocalInput] = useState(searchQuery);
  const [tagPickerAnchor, setTagPickerAnchor] = useState<'none' | 'toolbar' | 'sticky'>('none');
  const [tagFilterInput, setTagFilterInput] = useState('');
  const [highlightedIdx, setHighlightedIdx] = useState(0);
  const debounceRef = useRef<number | null>(null);
  const lastCommittedRef = useRef(searchQuery);
  const tagListRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (searchQuery !== lastCommittedRef.current) {
      if (debounceRef.current !== null) {
        window.clearTimeout(debounceRef.current);
        debounceRef.current = null;
      }
      lastCommittedRef.current = searchQuery;
      setLocalInput(searchQuery);
    }
  }, [searchQuery]);

  useEffect(() => {
    return () => {
      if (debounceRef.current !== null) {
        window.clearTimeout(debounceRef.current);
        debounceRef.current = null;
      }
    };
  }, []);

  useEffect(() => {
    if (selectedTags.length === 0 && tagPickerAnchor === 'sticky') {
      setTagPickerAnchor('none');
    }
  }, [selectedTags.length, tagPickerAnchor]);

  const handleSearchInput = (val: string) => {
    setLocalInput(val);
    if (debounceRef.current !== null) window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(() => {
      debounceRef.current = null;
      lastCommittedRef.current = val;
      setSearchQuery(val);
      void searchUploadersIfNeeded(val);
    }, 300);
  };

  const commitSearchNow = () => {
    if (debounceRef.current !== null) {
      window.clearTimeout(debounceRef.current);
      debounceRef.current = null;
    }
    lastCommittedRef.current = localInput;
    setSearchQuery(localInput);
    void searchUploadersIfNeeded(localInput);
  };

  const handleInstallFilterChange = (val: string) => {
    const mode = val as InstallFilterMode;
    setInstallFilter(mode);
    if (mode !== 'all' && !indexLoaded && !indexing) {
      void refreshIndex();
    }
  };

  const filteredTagCandidates = useMemo(() => {
    const q = tagFilterInput.trim().toLowerCase();
    const matched = q
      ? tagCandidates.filter((c) => c.key.includes(q))
      : tagCandidates;
    return [...matched]
      .sort((a, b) => {
        if (q) {
          const aStart = a.key.startsWith(q) ? 1 : 0;
          const bStart = b.key.startsWith(q) ? 1 : 0;
          if (aStart !== bStart) return bStart - aStart;
        }
        if (a.count !== b.count) return b.count - a.count;
        return a.label.localeCompare(b.label);
      })
      .slice(0, 30);
  }, [tagCandidates, tagFilterInput]);

  useEffect(() => {
    setHighlightedIdx(0);
  }, [tagFilterInput, tagPickerAnchor]);

  useEffect(() => {
    setHighlightedIdx((cur) => {
      if (filteredTagCandidates.length === 0) return 0;
      return Math.min(cur, filteredTagCandidates.length - 1);
    });
  }, [filteredTagCandidates.length]);

  useEffect(() => {
    if (tagPickerAnchor === 'none') return;
    const listEl = tagListRef.current;
    if (!listEl) return;
    const item = listEl.children[highlightedIdx] as HTMLElement | undefined;
    item?.scrollIntoView?.({ block: 'nearest' });
  }, [highlightedIdx, tagPickerAnchor]);

  const scopeItems: { id: SearchScope; label: string }[] = [
    { id: 'title', label: t('search.scopeTitle') },
    { id: 'subtitle', label: t('search.scopeSubtitle') },
    { id: 'artist', label: t('search.scopeArtist') },
    { id: 'creator', label: t('search.scopeCreator') },
  ];

  const installOptions: ChoiceOption[] = [
    { value: 'all', label: t('toolbar.installAll') },
    { value: 'installed', label: t('toolbar.installInstalled') },
    { value: 'different', label: t('toolbar.installDifferent') },
    { value: 'uninstalled', label: t('toolbar.installUninstalled') },
  ];

  const sortOptions: ChoiceOption[] = [
    { value: 'date', label: t('toolbar.sortDate') },
    { value: 'views', label: t('toolbar.sortViews') },
    { value: 'downloads', label: t('toolbar.sortDownloads') },
    { value: 'level', label: t('toolbar.sortLevel') },
    { value: 'title', label: t('toolbar.sortTitle') },
  ];

  const dirOptions: ChoiceOption[] = [
    { value: 'desc', label: t('toolbar.dirDesc') },
    { value: 'asc', label: t('toolbar.dirAsc') },
  ];

  const renderTagPickerTrigger = (anchor: 'toolbar' | 'sticky') => {
    const compact = anchor === 'sticky';
    const isOpen = tagPickerAnchor === anchor;
    return (
    <Popover.Root
      open={isOpen}
      onOpenChange={(next) => setTagPickerAnchor(next ? anchor : 'none')}
    >
      <Popover.Trigger asChild>
        <button
          type="button"
          className={compact ? styles.stickyAddBtn : styles.addTagBtn}
          aria-label={t('tags.add')}
          data-testid={compact ? 'sticky-add-tag' : 'add-tag-btn'}
        >
          <IconPlus size={14} />
          {!compact && <span>{t('tags.add')}</span>}
        </button>
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          side="bottom"
          align="end"
          sideOffset={8}
          className={styles.tagPopover}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <input
            type="text"
            className={styles.tagSearchInput}
            placeholder={t('tags.searchPlaceholder')}
            value={tagFilterInput}
            onChange={(e) => setTagFilterInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return;
              if (e.key === 'ArrowDown') {
                e.preventDefault();
                setHighlightedIdx((i) =>
                  filteredTagCandidates.length ? (i + 1) % filteredTagCandidates.length : 0,
                );
              } else if (e.key === 'ArrowUp') {
                e.preventDefault();
                setHighlightedIdx((i) =>
                  filteredTagCandidates.length
                    ? (i - 1 + filteredTagCandidates.length) % filteredTagCandidates.length
                    : 0,
                );
              } else if (e.key === 'Enter') {
                e.preventDefault();
                const safeIdx = Math.min(highlightedIdx, filteredTagCandidates.length - 1);
                const pick = safeIdx >= 0 ? filteredTagCandidates[safeIdx] : undefined;
                if (pick) {
                  addTag(pick.key, pick.label);
                  setTagFilterInput('');
                }
              }
            }}
          />
          <div
            ref={isOpen ? tagListRef : undefined}
            className={styles.tagCandidateList}
            role="listbox"
            aria-label={t('tags.add')}
          >
            {filteredTagCandidates.length === 0 ? (
              <div className={styles.tagEmpty}>{t('tags.empty')}</div>
            ) : (
              filteredTagCandidates.map((cand, idx) => (
                <button
                  key={cand.key}
                  type="button"
                  role="option"
                  aria-selected={idx === highlightedIdx}
                  className={`${styles.tagCandidate} ${idx === highlightedIdx ? styles.tagCandidateActive : ''}`}
                  onClick={() => {
                    addTag(cand.key, cand.label);
                    setTagFilterInput('');
                  }}
                >
                  <span>{cand.label}</span>
                  <span className={`${styles.tagCount} tabular-nums`}>{cand.count}</span>
                </button>
              ))
            )}
          </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
    );
  };

  const showInitialIndexing = !indexLoaded && indexing;

  return (
    <div className={styles.wrapper}>
      <div className={styles.searchRow}>
        <div className={styles.searchField}>
          <span className={styles.searchIcon} aria-hidden="true">
            <IconSearch size={16} />
          </span>
          <input
            type="search"
            className={styles.searchInput}
            placeholder={t('search.placeholder')}
            value={localInput}
            disabled={exiting}
            data-testid="search-input"
            onChange={(e) => handleSearchInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return;
              if (e.key === 'Enter') {
                e.preventDefault();
                commitSearchNow();
              }
            }}
          />
          {localInput && (
            <button
              type="button"
              className={styles.clearBtn}
              aria-label={t('search.clear')}
              onClick={() => {
                if (debounceRef.current !== null) {
                  window.clearTimeout(debounceRef.current);
                  debounceRef.current = null;
                }
                lastCommittedRef.current = '';
                setLocalInput('');
                setSearchQuery('');
              }}
            >
              <IconClose size={14} />
            </button>
          )}
        </div>

        {renderTagPickerTrigger('toolbar')}
      </div>

      <div className={styles.scopeRow}>
        <div className={styles.scopePills} role="group" aria-label={t('search.placeholder')}>
          {scopeItems.map((sc) => {
            const active = searchScopes.includes(sc.id);
            const locked = active && searchScopes.length === 1;
            return (
              <button
                key={sc.id}
                type="button"
                className={`${styles.scopeBtn} ${active ? styles.scopeActive : ''}`}
                aria-pressed={active}
                aria-disabled={locked}
                onClick={() => {
                  const willEnableCreator = sc.id === 'creator' && !active;
                  toggleSearchScope(sc.id);
                  if (willEnableCreator && localInput.trim() && localInput !== searchQuery) {
                    void searchUploadersIfNeeded(localInput);
                  }
                }}
              >
                {sc.label}
              </button>
            );
          })}
        </div>

        {searchScopes.includes('creator') && (
          <div className={styles.uploaderNote}>
            <span>{t('search.uploaderHint')}</span>
            {uploaderSearching && (
              <span className={styles.uploaderStatus}>{t('search.uploaderLoading')}</span>
            )}
            {uploaderSearchError && (
              <button
                type="button"
                className={styles.inlineRetry}
                onClick={() => void searchUploadersIfNeeded(searchQuery)}
              >
                {t('search.uploaderRetry')}
              </button>
            )}
          </div>
        )}
      </div>

      {selectedTags.length > 0 && (
        <div className={styles.stickyTagBar} data-testid="selected-tags-bar">
          <span className={styles.stickyLabel}>{t('tags.selectedLabel')}</span>
          <div className={styles.selectedTagList}>
            {selectedTags.map((k) => {
              const lbl = tagLabels[k] ?? k;
              return (
                <button
                  key={k}
                  type="button"
                  className={styles.selectedTagChip}
                  aria-label={t('tags.removeAria', { tag: lbl })}
                  onClick={() => removeTag(k)}
                >
                  <span>{lbl}</span>
                  <IconClose size={12} />
                </button>
              );
            })}
          </div>
          {renderTagPickerTrigger('sticky')}
          <button type="button" className={styles.clearTagsBtn} onClick={clearTags}>
            {t('tags.clearAll')}
          </button>
        </div>
      )}

      <div className={styles.resultToolbar}>
        <div className={styles.toolbarFields}>
          <div className={styles.fieldGroup}>
            <span className={styles.fieldLabel}>{t('toolbar.installStatus')}</span>
            <ChoiceSelect
              value={installFilter}
              onValueChange={handleInstallFilterChange}
              options={installOptions}
              ariaLabel={t('toolbar.installStatus')}
            />
          </div>

          <div className={styles.fieldDivider} aria-hidden="true" />

          <div className={styles.fieldGroup}>
            <span className={styles.fieldLabel}>{t('toolbar.sortBy')}</span>
            <ChoiceSelect
              value={sortBy}
              onValueChange={(v) => setSortBy(v as SortField)}
              options={sortOptions}
              ariaLabel={t('toolbar.sortBy')}
            />
          </div>

          <div className={styles.fieldGroup}>
            <span className={styles.fieldLabel}>{t('toolbar.direction')}</span>
            <ChoiceSelect
              value={sortDir}
              onValueChange={(v) => setSortDir(v as SortDirection)}
              options={dirOptions}
              ariaLabel={t('toolbar.direction')}
            />
          </div>
        </div>

        <div className={styles.toolbarRight}>
          <label className={styles.switchWrap}>
            <Switch.Root
              className={styles.switchRoot}
              checked={expandAllReviews}
              onCheckedChange={setExpandAllReviews}
              aria-label={t('toolbar.expandReviews')}
              data-testid="expand-all-reviews-switch"
            >
              <Switch.Thumb className={styles.switchThumb} />
            </Switch.Root>
            <span className={styles.switchLabel}>{t('toolbar.expandReviews')}</span>
          </label>

          <span className={`${styles.resultsCount} tabular-nums`} data-testid="results-count">
            {t('toolbar.resultsCount', { count: totalResults })}
          </span>
        </div>
      </div>

      {(showInitialIndexing || Boolean(indexError)) && (
        <div className={styles.installFeedback} role="status" data-testid="install-feedback">
          {showInitialIndexing && <span>{t('toolbar.checkingInstall')}</span>}
          {indexError && (
            <>
              <span className={styles.errorText}>
                {indexError.includes('installation_recovery_required')
                  ? t('install.recoveryNeeded')
                  : t('toolbar.installCheckFailed')}
              </span>
              <button
                type="button"
                className={styles.inlineRetry}
                onClick={() => void refreshIndex()}
              >
                {t('toolbar.retryCheck')}
              </button>
            </>
          )}
        </div>
      )}

      {!showInitialIndexing && !indexError && hiddenInstallByBaseCriteria > 0 && (
        <div className={styles.installHiddenBanner} role="status" data-testid="install-hidden-banner">
          <span className="tabular-nums">
            {installFilter === 'different'
              ? t('toolbar.differentHiddenByFilters', { count: hiddenInstallByBaseCriteria })
              : t('toolbar.installHiddenByFilters', { count: hiddenInstallByBaseCriteria })}
          </span>
          <button
            type="button"
            className={styles.showAllInstalledBtn}
            data-testid="show-all-installed-btn"
            onClick={expandBaseCriteriaToAll}
          >
            {installFilter === 'different'
              ? t('toolbar.showAllDifferent')
              : t('toolbar.showAllInstalled')}
          </button>
        </div>
      )}
    </div>
  );
};
