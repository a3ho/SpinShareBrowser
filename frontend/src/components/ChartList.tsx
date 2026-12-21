import React, { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useWindowVirtualizer } from '@tanstack/react-virtual';
import type { ChartItem } from '../lib/chartModel';
import { useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { useFilterStore, type PageSizeOption } from '../stores/filterStore';
import { useSessionStore } from '../stores/sessionStore';
import { ChartCard } from './ChartCard';
import { ChoiceSelect, type ChoiceOption } from './ChoiceSelect';
import styles from './ChartList.module.css';

interface ChartListProps {
  charts: ChartItem[];
}

export const ChartList: React.FC<ChartListProps> = ({ charts }) => {
  const t = useT();
  const hasCatalogData = useCatalogStore((s) => (s.charts.length > 0 || Boolean(s.status?.hasData)));

  const pageSize = useFilterStore((s) => s.pageSize);
  const page = useFilterStore((s) => s.page);
  const visibleCount = useFilterStore((s) => s.visibleCount);
  const setPageSize = useFilterStore((s) => s.setPageSize);
  const setPage = useFilterStore((s) => s.setPage);
  const loadMore = useFilterStore((s) => s.loadMore);

  const [jumpInput, setJumpInput] = useState('');
  const [narrowPager, setNarrowPager] = useState(() =>
    typeof window !== 'undefined' ? window.innerWidth <= 900 : false,
  );
  const [scrollMargin, setScrollMargin] = useState(0);
  const listContainerRef = useRef<HTMLDivElement>(null);
  const resultsStartRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const onResize = () => setNarrowPager(window.innerWidth <= 900);
    window.addEventListener('resize', onResize, { passive: true });
    return () => window.removeEventListener('resize', onResize);
  }, []);

  const hasResults = charts.length > 0;
  useLayoutEffect(() => {
    if (!hasResults) return;
    const updateMargin = () => {
      const top = listContainerRef.current?.offsetTop ?? 0;
      setScrollMargin((prev) => (prev === top ? prev : top));
    };
    updateMargin();
    window.addEventListener('resize', updateMargin, { passive: true });
    if (typeof ResizeObserver === 'undefined') {
      return () => window.removeEventListener('resize', updateMargin);
    }
    const ro = new ResizeObserver(updateMargin);
    const mainEl = listContainerRef.current?.closest('main') ?? document.body;
    ro.observe(mainEl);
    if (resultsStartRef.current) {
      ro.observe(resultsStartRef.current);
      const parent = resultsStartRef.current.parentElement;
      if (parent) {
        for (const child of Array.from(parent.children)) {
          if (child !== resultsStartRef.current) {
            ro.observe(child);
          }
        }
      }
    }
    return () => {
      ro.disconnect();
      window.removeEventListener('resize', updateMargin);
    };
  }, [hasResults]);

  const isUnlimited = pageSize === 'all';
  const totalPages = isUnlimited ? 1 : Math.max(1, Math.ceil(charts.length / pageSize));
  const safePage = Math.min(page, totalPages);

  useEffect(() => {
    if (page !== safePage) setPage(safePage);
  }, [page, safePage, setPage]);

  const displayedCharts = useMemo(() => {
    if (isUnlimited) {
      return charts.slice(0, Math.min(charts.length, visibleCount));
    }
    const start = (safePage - 1) * pageSize;
    return charts.slice(start, start + pageSize);
  }, [charts, isUnlimited, pageSize, safePage, visibleCount]);

  // Dynamic-height window virtualizer via @tanstack/react-virtual (handles hundreds/thousands smoothly).
  const virtualizer = useWindowVirtualizer({
    count: displayedCharts.length,
    estimateSize: () => 230,
    overscan: 5,
    scrollMargin,
    getItemKey: (index) => displayedCharts[index]?.id ?? index,
  });

  const pageSizeOptions: ChoiceOption[] = [
    { value: '10', label: '10' },
    { value: '20', label: '20' },
    { value: '30', label: '30' },
    { value: 'all', label: t('pager.unlimited') },
  ];

  const goToPage = (target: number) => {
    useSessionStore.getState().setOpenReviewSongId(null);
    const clamped = Math.max(1, Math.min(totalPages, target));
    setPage(clamped);
    resultsStartRef.current?.scrollIntoView({ behavior: 'auto', block: 'start' });
  };

  const renderPageButtons = () => {
    const maxWindow = narrowPager ? 3 : 10;
    const pages: (number | 'ellipsis')[] = [];
    if (totalPages <= maxWindow + 2) {
      for (let i = 1; i <= totalPages; i++) pages.push(i);
    } else {
      const half = Math.floor(maxWindow / 2);
      let start = Math.max(2, safePage - half);
      let end = Math.min(totalPages - 1, start + maxWindow - 1);
      start = Math.max(2, end - maxWindow + 1);
      pages.push(1);
      if (start > 2) pages.push('ellipsis');
      for (let i = start; i <= end; i++) pages.push(i);
      if (end < totalPages - 1) pages.push('ellipsis');
      pages.push(totalPages);
    }
    return pages.map((item, idx) =>
      item === 'ellipsis' ? (
        <span key={`e-${idx}`} className={styles.ellipsis}>
          …
        </span>
      ) : (
        <button
          key={item}
          type="button"
          className={`${styles.pageBtn} ${item === safePage ? styles.pageActive : ''}`}
          aria-current={item === safePage ? 'page' : undefined}
          onClick={() => goToPage(item)}
        >
          {item}
        </button>
      ),
    );
  };

  const showFullPager = !isUnlimited && totalPages > 1;

  const renderPager = (position: 'top' | 'bottom') => {
    if (position === 'bottom' && !showFullPager) return null;

    return (
      <nav className={styles.pager} aria-label={t('pager.perPage')}>
        <div className={styles.pagerLeft}>
          <span className={styles.perPageLabel}>{t('pager.perPage')}</span>
          <ChoiceSelect
            value={String(pageSize)}
            onValueChange={(v) => setPageSize(v === 'all' ? 'all' : (Number(v) as PageSizeOption))}
            options={pageSizeOptions}
            ariaLabel={t('pager.perPage')}
          />
          {showFullPager && (
            <span className={`${styles.pageSummary} tabular-nums`}>
              {t('pager.pageSummary', { page: safePage, total: totalPages, count: charts.length })}
            </span>
          )}
        </div>

        {showFullPager && (
          <div className={styles.pagerRight}>
            <button
              type="button"
              className={styles.navBtn}
              disabled={safePage <= 1}
              onClick={() => goToPage(safePage - 1)}
            >
              {t('pager.prev')}
            </button>
            <div className={styles.pageNumbers}>{renderPageButtons()}</div>
            <button
              type="button"
              className={styles.navBtn}
              disabled={safePage >= totalPages}
              onClick={() => goToPage(safePage + 1)}
            >
              {t('pager.next')}
            </button>
            <form
              className={styles.jumpForm}
              onSubmit={(e) => {
                e.preventDefault();
                const n = Number(jumpInput);
                if (Number.isInteger(n) && n >= 1) {
                  goToPage(n);
                  setJumpInput('');
                }
              }}
            >
              <input
                type="number"
                min={1}
                max={totalPages}
                placeholder={t('pager.jumpPlaceholder')}
                value={jumpInput}
                onChange={(e) => setJumpInput(e.target.value)}
                className={`${styles.jumpInput} tabular-nums`}
              />
              <button type="submit" className={styles.navBtn}>
                {t('pager.go')}
              </button>
            </form>
          </div>
        )}
      </nav>
    );
  };

  if (charts.length === 0) {
    return (
      <div className={styles.emptyStage} data-testid="empty-stage">
        <p className={styles.emptyText}>
          {hasCatalogData ? t('empty.noResults') : t('empty.noCatalog')}
        </p>
      </div>
    );
  }

  const vItems = virtualizer.getVirtualItems();

  return (
    <div id="results" ref={resultsStartRef} className={styles.container}>
      {renderPager('top')}

      <div
        ref={listContainerRef}
        role="list"
        className={styles.virtualList}
        style={{ height: `${virtualizer.getTotalSize()}px` }}
        data-testid="chart-list"
      >
        {vItems.length > 0
          ? vItems.map((vRow) => {
              const chart = displayedCharts[vRow.index];
              if (!chart) return null;
              return (
                <div
                  key={chart.id}
                  data-index={vRow.index}
                  ref={virtualizer.measureElement}
                  className={styles.virtualRow}
                  style={{
                    transform: `translateY(${vRow.start - virtualizer.options.scrollMargin}px)`,
                  }}
                >
                  <ChartCard chart={chart} />
                </div>
              );
            })
          : /* Fallback for jsdom environments without layout viewport geometry */
            displayedCharts.map((chart) => (
              <div key={chart.id} className={styles.staticRow}>
                <ChartCard chart={chart} />
              </div>
            ))}
      </div>

      {isUnlimited && displayedCharts.length < charts.length && (
        <div className={styles.loadMoreWrap}>
          <button type="button" className="btn-secondary" onClick={loadMore}>
            {t('pager.loadMore')} ({displayedCharts.length} / {charts.length})
          </button>
        </div>
      )}

      {renderPager('bottom')}
    </div>
  );
};
