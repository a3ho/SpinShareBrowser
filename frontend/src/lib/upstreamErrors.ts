import { translate, type Locale, type MessageKey } from '../i18n';
import { useCatalogStore } from '../stores/catalogStore';
import { useSessionStore } from '../stores/sessionStore';

const CODE_PREFIX_RE = /^([a-z][a-z0-9_]*)(?::|$)/;

/**
 * Maps Go catalog sync error codes to localized i18n message keys.
 */
export function mapSyncErrorKey(code: string): MessageKey {
  switch (code) {
    case 'charts_access_denied':
      return 'sync.errAccessDenied';
    case 'charts_rate_limited':
      return 'sync.errRateLimited';
    case 'charts_request_timeout':
    case 'charts_remote_timeout':
    case 'charts_timeout':
    case 'charts_response_incomplete':
      return 'sync.errTimeout';
    case 'charts_server_error':
      return 'sync.errServer';
    case 'charts_invalid_response':
    case 'charts_response_too_large':
    case 'charts_request_rejected':
      return 'sync.errInvalid';
    case 'charts_cache_error':
      return 'sync.errCache';
    default:
      return 'sync.errNetwork';
  }
}

/**
 * Extracts a structured backend error code from a Wails RPC Error or string.
 */
export function extractUpstreamErrorCode(err: unknown): string {
  const raw = (err instanceof Error ? err.message : String(err ?? '')).trim();
  if (!raw) return '';
  if (raw === 'session_expired' || raw.includes('session_expired')) {
    return 'session_expired';
  }
  if (raw === 'not_connected' || raw.includes('not_connected')) {
    return 'not_connected';
  }
  const m = raw.match(CODE_PREFIX_RE);
  if (m) return m[1];
  if (raw.toLowerCase().includes('could not verify published review')) {
    return 'post_unverified';
  }
  return '';
}

/**
 * Maps a backend upstream/session error into a localized user-facing message.
 * When the error indicates session expiry, converges session state to signed-out
 * and displays a localized toast so the user knows to sign in again.
 */
export function handleUpstreamError(
  err: unknown,
  locale: Locale,
  fallbackKey: MessageKey,
): string {
  const code = extractUpstreamErrorCode(err);

  if (code === 'session_expired') {
    const msg = translate(locale, 'account.sessionExpired');
    const sess = useSessionStore.getState();
    if (sess.status.connected) {
      sess.setSessionStatus({
        connected: false,
        userId: 0,
        username: '',
        loginActive: false,
        webLoginActive: false,
        autoRenewEnabled: sess.status.autoRenewEnabled,
        autoRenewing: false,
        savedUsername: sess.status.savedUsername,
        needsReauth: sess.status.needsReauth,
      });
    }
    useCatalogStore.getState().showToast('error', msg);
    return msg;
  }
  if (code === 'not_connected') {
    return translate(locale, 'account.notSignedInError');
  }

  switch (code) {
    case 'invalid_comment':
      return translate(locale, 'reviews.errInvalidComment');
    case 'review_not_found':
      return translate(locale, 'reviews.errNotFound');
    case 'post_unverified':
      return translate(locale, 'reviews.errPostFailed');
    case 'delete_unverified':
      return translate(locale, fallbackKey);
    case 'invalid_title':
      return translate(locale, 'playlists.errInvalidTitle');
    case 'invalid_backup':
      return translate(locale, 'upload.errInvalidBackup');
    default:
      return translate(locale, fallbackKey);
  }
}

/**
 * Localizes installation/deletion error codes so non-English UIs never expose raw Go errors.
 */
export function formatInstallError(code: string, rawMsg: string, locale: Locale): string {
  const combined = `${code} ${rawMsg}`.toLowerCase();
  if (combined.includes('installation_recovery_required')) {
    return translate(locale, 'install.recoveryNeeded');
  }
  if (combined.includes('installer_busy')) {
    return translate(locale, 'install.errBusy');
  }
  if (combined.includes('delete') || code === 'delete_failed') {
    return translate(locale, 'install.errDeleteFailed');
  }
  return translate(locale, 'install.errFailed');
}
