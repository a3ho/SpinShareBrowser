import { en, type Locale, type MessageKey } from './en';
import { zhCN } from './zhCN';

export type { Locale, MessageKey };

const dictionaries: Record<Locale, Record<MessageKey, string>> = {
  en,
  'zh-CN': zhCN,
};

export function translate(
  locale: Locale,
  key: MessageKey,
  params?: Record<string, string | number>,
): string {
  const dict = dictionaries[locale] ?? en;
  let text = dict[key] ?? en[key];
  if (params) {
    for (const [k, v] of Object.entries(params)) {
      text = text.replaceAll(`{${k}}`, String(v));
    }
  }
  return text;
}

export function formatDuration(seconds: number, locale: Locale): string {
  const s = Math.max(0, Math.ceil(seconds));
  const min = Math.floor(s / 60);
  const rem = s % 60;
  if (locale === 'zh-CN') {
    if (min > 0 && rem > 0) return `${min} 分 ${rem} 秒`;
    if (min > 0) return `${min} 分钟`;
    return `${rem} 秒`;
  }
  if (min > 0 && rem > 0) return `${min}m ${rem}s`;
  if (min > 0) return `${min}m`;
  return `${rem}s`;
}

export function formatClock(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return '0:00';
  const total = Math.floor(seconds);
  const m = Math.floor(total / 60);
  const s = total % 60;
  return `${m}:${String(s).padStart(2, '0')}`;
}
