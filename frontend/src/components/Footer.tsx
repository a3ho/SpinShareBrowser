import { useAppStore, useT } from '../stores/appStore';
import { IconExternalLink } from '../lib/icons';
import styles from './Footer.module.css';

const LINKS = [
  { key: 'footer.website' as const, url: 'https://spinsha.re/' },
  { key: 'footer.client' as const, url: 'https://spinsha.re/client' },
  { key: 'footer.community' as const, url: 'https://spinsha.re/discord' },
];

export function Footer() {
  const t = useT();
  const targetDir = useAppStore((s) => s.targetDir);
  const openExternal = useAppStore((s) => s.openExternal);

  return (
    <footer className={styles.footer}>
      <nav className={styles.links} aria-label={t('footer.linksAria')}>
        {LINKS.map((link) => (
          <a
            key={link.url}
            href={link.url}
            className={styles.link}
            onClick={(e) => {
              e.preventDefault();
              void openExternal(link.url);
            }}
          >
            <span>{t(link.key)}</span>
            <IconExternalLink size={12} />
          </a>
        ))}
      </nav>

      <div className={styles.dirWrap}>
        {targetDir && (
          <>
            <span className={styles.dirLabel}>{t('footer.directoryLabel')}:</span>
            <span className={styles.dirPath}>{targetDir}</span>
          </>
        )}
      </div>

      <div className={styles.credit}>{t('developer.credit')}</div>
    </footer>
  );
}
