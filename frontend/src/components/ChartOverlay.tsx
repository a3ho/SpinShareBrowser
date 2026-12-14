import React from 'react';
import * as Dialog from '@radix-ui/react-dialog';
import { IconClose } from '../lib/icons';
import { useAppStore, useT } from '../stores/appStore';
import { useCatalogStore } from '../stores/catalogStore';
import { ChartCard } from './ChartCard';
import styles from './ChartOverlay.module.css';

export const ChartOverlay: React.FC = () => {
  const t = useT();
  const overlay = useAppStore((s) => s.chartOverlay);
  const closeChartOverlay = useAppStore((s) => s.closeChartOverlay);
  const byId = useCatalogStore((s) => s.byId);

  if (!overlay) return null;

  const charts = overlay.songIds
    .map((id) => byId[id])
    .filter((c): c is NonNullable<typeof c> => Boolean(c));
  const missingCount = overlay.songIds.length - charts.length;

  return (
    <Dialog.Root
      open={true}
      onOpenChange={(open) => {
        if (!open) closeChartOverlay();
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.dialog}
          data-testid="chart-overlay"
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <div className={styles.header}>
            <Dialog.Title className={styles.title}>{overlay.title}</Dialog.Title>
            <Dialog.Close asChild>
              <button type="button" className={styles.closeBtn} aria-label={t('overlay.close')}>
                <IconClose size={16} />
              </button>
            </Dialog.Close>
          </div>

          {missingCount > 0 && (
            <p className={styles.missingNote}>
              {t('overlay.missingCharts', { count: missingCount })}
            </p>
          )}

          <div className={styles.body} role="list">
            {charts.map((chart) => (
              <ChartCard key={chart.id} chart={chart} allowTagClick={false} />
            ))}
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
};
