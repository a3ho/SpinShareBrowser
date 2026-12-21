import React, { useEffect, useMemo, useState } from 'react';
import * as Dialog from '@radix-ui/react-dialog';
import { getBridge, type PickedFileHandle, type UploadOptions } from '../lib/bridge';
import { IconClose } from '../lib/icons';
import { handleUpstreamError } from '../lib/upstreamErrors';
import { useAppStore, useT } from '../stores/appStore';
import { ChoiceSelect } from './ChoiceSelect';
import styles from './UploadDialog.module.css';

export const UploadDialog: React.FC = () => {
  const t = useT();
  const locale = useAppStore((s) => s.locale);
  const open = useAppStore((s) => s.uploadOpen);
  const setOpen = useAppStore((s) => s.setUploadOpen);

  const [remoteOptions, setRemoteOptions] = useState<UploadOptions | null>(null);
  const [picked, setPicked] = useState<PickedFileHandle | null>(null);
  const [description, setDescription] = useState('');
  const [tags, setTags] = useState('');
  const [dlc, setDlc] = useState(0);
  const [publicationStatus, setPublicationStatus] = useState(0);
  const [isExplicit, setIsExplicit] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [error, setError] = useState('');
  const [successId, setSuccessId] = useState<number | null>(null);

  const options = useMemo<UploadOptions>(() => {
    const fallbackDlc = [{ value: 0, label: t('upload.optNone') }];
    const fallbackPub = [{ value: 0, label: t('upload.optPublic') }];
    return {
      dlc: remoteOptions?.dlc?.length ? remoteOptions.dlc : fallbackDlc,
      publication: remoteOptions?.publication?.length ? remoteOptions.publication : fallbackPub,
    };
  }, [remoteOptions, t]);

  useEffect(() => {
    if (!open) {
      setPicked(null);
      setDescription('');
      setTags('');
      setDlc(0);
      setPublicationStatus(0);
      setIsExplicit(false);
      setError('');
      setSuccessId(null);
      return;
    }
    let cancelled = false;
    setError('');
    setSuccessId(null);
    void getBridge()
      .getUploadOptions()
      .then((opts) => {
        if (cancelled) return;
        if (opts.dlc?.length || opts.publication?.length) {
          setRemoteOptions(opts);
        }
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        const msg = handleUpstreamError(err, locale, 'upload.errFailed');
        setError(msg);
      });
    return () => {
      cancelled = true;
    };
  }, [open, locale]);

  const handlePickZip = async () => {
    setError('');
    try {
      const res = await getBridge().pickUploadZip();
      if (!res.cancelled && res.handle) {
        setPicked(res.handle);
      }
    } catch (err) {
      setError(handleUpstreamError(err, locale, 'upload.errInvalidBackup'));
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!picked || uploading) return;
    setUploading(true);
    setError('');
    try {
      const songId = await getBridge().uploadChart({
        fileToken: picked.token,
        description,
        tags,
        dlc,
        publicationStatus,
        isExplicit,
      });
      setSuccessId(songId);
      setPicked(null);
      setDescription('');
      setTags('');
    } catch (err) {
      setError(handleUpstreamError(err, locale, 'upload.errFailed'));
    } finally {
      setUploading(false);
    }
  };

  return (
    <Dialog.Root
      open={open}
      onOpenChange={(next) => {
        if (!uploading) setOpen(next);
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className={styles.overlay} />
        <Dialog.Content
          className={styles.dialog}
          aria-describedby={undefined}
          data-testid="upload-dialog"
          onCloseAutoFocus={(e) => e.preventDefault()}
        >
          <div className={styles.header}>
            <Dialog.Title className={styles.title}>{t('upload.title')}</Dialog.Title>
            {!uploading && (
              <Dialog.Close asChild>
                <button type="button" className={styles.closeBtn} aria-label={t('dialog.close')}>
                  <IconClose size={15} />
                </button>
              </Dialog.Close>
            )}
          </div>

          <form className={styles.form} onSubmit={(e) => void handleSubmit(e)}>
            <div className={styles.field}>
              <span className={styles.label}>{t('upload.zipLabel')}</span>
              <div className={styles.zipRow}>
                <button
                  type="button"
                  className="btn-secondary"
                  disabled={uploading}
                  onClick={() => void handlePickZip()}
                >
                  {t('upload.pickZip')}
                </button>
                <span className={styles.fileName}>
                  {picked
                    ? `${picked.fileName} (${(picked.size / (1024 * 1024)).toFixed(2)} MB)`
                    : t('upload.noFile')}
                </span>
              </div>
            </div>

            <div className={styles.field}>
              <label htmlFor="upload-desc" className={styles.label}>
                {t('upload.description')}
              </label>
              <textarea
                id="upload-desc"
                rows={4}
                maxLength={4000}
                className={styles.textarea}
                value={description}
                disabled={uploading}
                onChange={(e) => setDescription(e.target.value)}
              />
            </div>

            <div className={styles.field}>
              <label htmlFor="upload-tags" className={styles.label}>
                {t('upload.tags')}
              </label>
              <input
                id="upload-tags"
                type="text"
                maxLength={200}
                className={styles.input}
                value={tags}
                disabled={uploading}
                onChange={(e) => setTags(e.target.value)}
              />
            </div>

            <div className={styles.twoCol}>
              <div className={styles.field}>
                <span className={styles.label}>{t('upload.dlc')}</span>
                <ChoiceSelect
                  value={String(dlc)}
                  onValueChange={(v) => setDlc(Number(v))}
                  options={options.dlc.map((o) => ({ value: String(o.value), label: o.label }))}
                  ariaLabel={t('upload.dlc')}
                  disabled={uploading}
                />
              </div>

              <div className={styles.field}>
                <span className={styles.label}>{t('upload.publication')}</span>
                <ChoiceSelect
                  value={String(publicationStatus)}
                  onValueChange={(v) => setPublicationStatus(Number(v))}
                  options={options.publication.map((o) => ({
                    value: String(o.value),
                    label: o.label,
                  }))}
                  ariaLabel={t('upload.publication')}
                  disabled={uploading}
                />
              </div>
            </div>

            <label className={styles.checkbox}>
              <input
                type="checkbox"
                checked={isExplicit}
                disabled={uploading}
                onChange={(e) => setIsExplicit(e.target.checked)}
              />
              <span>{t('upload.explicit')}</span>
            </label>

            {error && <p className={styles.errorText}>{error}</p>}
            {successId !== null && (
              <p className={styles.successText}>
                {t('upload.success')} (#{successId})
              </p>
            )}

            <div className={styles.footer}>
              <button
                type="submit"
                className="btn-primary"
                disabled={!picked || uploading}
              >
                {uploading ? t('upload.uploading') : t('upload.submit')}
              </button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
};
