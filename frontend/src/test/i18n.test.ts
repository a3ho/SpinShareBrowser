import { describe, expect, it } from 'vitest';
import { en } from '../i18n/en';
import { zhCN } from '../i18n/zhCN';
import { formatClock, formatDuration, translate } from '../i18n';
import { extractUpstreamErrorCode, handleUpstreamError } from '../lib/upstreamErrors';
import { useCatalogStore } from '../stores/catalogStore';
import { useSessionStore } from '../stores/sessionStore';

function extractPlaceholders(str: string): string[] {
  const matches = str.match(/\{[a-zA-Z0-9_]+\}/g) ?? [];
  return Array.from(new Set(matches)).sort();
}

describe('i18n bilingual parity', () => {
  it('has identical key sets between en and zh-CN with non-empty values', () => {
    const enKeys = Object.keys(en).sort();
    const zhKeys = Object.keys(zhCN).sort();
    expect(zhKeys).toEqual(enKeys);

    for (const key of enKeys as Array<keyof typeof en>) {
      expect(en[key].trim().length, `empty en value for ${key}`).toBeGreaterThan(0);
      expect(zhCN[key].trim().length, `empty zh-CN value for ${key}`).toBeGreaterThan(0);
      expect(
        extractPlaceholders(zhCN[key]),
        `placeholder mismatch for key "${key}"`,
      ).toEqual(extractPlaceholders(en[key]));
    }
  });

  it('interpolates parameters and formats durations accurately', () => {
    expect(translate('en', 'toolbar.resultsCount', { count: 42 })).toBe('42 charts');
    expect(translate('zh-CN', 'toolbar.resultsCount', { count: 42 })).toBe('42 首谱面');
    expect(formatDuration(125, 'en')).toBe('2m 5s');
    expect(formatDuration(125, 'zh-CN')).toBe('2 分 5 秒');
    expect(formatClock(93)).toBe('1:33');
  });

  it('localizes upstream errors and converges expired sessions cleanly', () => {
    expect(extractUpstreamErrorCode(new Error('post_unverified: could not verify published review'))).toBe(
      'post_unverified',
    );
    expect(extractUpstreamErrorCode(new Error('could not verify published review'))).toBe('post_unverified');
    expect(
      handleUpstreamError(new Error('post_unverified: could not verify published review'), 'zh-CN', 'reviews.errPostFailed'),
    ).toBe(zhCN['reviews.errPostFailed']);

    useSessionStore.setState({
      status: {
        connected: true,
        userId: 7,
        username: 'Alice',
        loginActive: false,
        webLoginActive: false,
        autoRenewEnabled: false,
        autoRenewing: false,
        savedUsername: '',
        needsReauth: false,
      },
    });
    useCatalogStore.setState({ toast: null });

    const expiredMsg = handleUpstreamError(new Error('session_expired'), 'zh-CN', 'reviews.errPostFailed');
    expect(expiredMsg).toBe(zhCN['account.sessionExpired']);
    expect(useSessionStore.getState().status.connected).toBe(false);
    expect(useCatalogStore.getState().toast?.message).toBe(zhCN['account.sessionExpired']);
  });
});
