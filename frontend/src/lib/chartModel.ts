export type DifficultyIndex = 0 | 1 | 2 | 3 | 4 | 5;

export interface DifficultySpec {
  index: DifficultyIndex;
  shortLabel: string;
  hasKey: string;
  ratingKey: string;
}

export const DIFFICULTIES: readonly DifficultySpec[] = [
  { index: 0, shortLabel: 'E', hasKey: 'hasEasyDifficulty', ratingKey: 'easyDifficulty' },
  { index: 1, shortLabel: 'N', hasKey: 'hasNormalDifficulty', ratingKey: 'normalDifficulty' },
  { index: 2, shortLabel: 'H', hasKey: 'hasHardDifficulty', ratingKey: 'hardDifficulty' },
  { index: 3, shortLabel: 'EX', hasKey: 'hasExtremeDifficulty', ratingKey: 'expertDifficulty' },
  { index: 4, shortLabel: 'XD', hasKey: 'hasXDDifficulty', ratingKey: 'XDDifficulty' },
  { index: 5, shortLabel: 'RMX', hasKey: 'hasRemiXDDifficulty', ratingKey: 'remiXDDifficulty' },
] as const;

export interface ChartDLC {
  title: string;
  storeLink: string | null;
}

export interface ChartItem {
  id: number;
  title: string;
  subtitle: string;
  artist: string;
  charter: string;
  description: string;
  uploaderId: number | null;
  fileReference: string;
  updateHash: string;
  uploadDate: string; // YYYY-MM-DD (Berlin)
  uploadTimestamp: number;
  views: number;
  downloads: number;
  tags: string[];
  tagKeys: string[]; // lowercased trimmed keys
  coverCandidates: string[];
  hasDifficulty: [boolean, boolean, boolean, boolean, boolean, boolean];
  ratings: [number | null, number | null, number | null, number | null, number | null, number | null];
  dlc: ChartDLC | null;
  // Normalized lowercase search fields
  searchTitle: string;
  searchSubtitle: string;
  searchArtist: string;
  searchCharter: string;
}

export const FIRST_UPLOAD_DATE = '2020-01-01';
export const PREVIEW_REF_RE = /^spinshare_[a-f0-9]{1,64}$/i;
const COVER_PATH_RE = /^\/uploads\/(?:cover|thumbnail)\/[a-zA-Z0-9_-]+\.(?:png|jpg|jpeg|webp|gif|avif)$/i;
const STEAM_PATH_RE = /^\/app\/[1-9]\d{0,11}(?:\/[A-Za-z0-9_-]{1,200})?\/?$/;
const CTRL_CHAR_RE = /[\p{Cc}\p{Cf}\p{Cs}]/u;

export function normalizeSearchText(s: string): string {
  return s.normalize('NFKC').trim().replace(/\s+/g, ' ').toLowerCase();
}

export function isSafeHttpURL(raw: string): string | null {
  try {
    const u = new URL(raw);
    if ((u.protocol !== 'http:' && u.protocol !== 'https:') || !u.hostname) {
      return null;
    }
    return u.toString();
  } catch {
    return null;
  }
}

export function sanitizeCoverURL(raw: unknown): string | null {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const u = new URL(trimmed, 'https://spinshare.b-cdn.net');
    const host = u.hostname.toLowerCase();
    if (host !== 'spinsha.re' && host !== 'spinshare.b-cdn.net') return null;
    if (u.pathname.endsWith('/defaultAlbumArt.jpg')) {
      return 'https://spinshare.b-cdn.net/uploads/thumbnail/defaultAlbumArt.jpg';
    }
    if (!COVER_PATH_RE.test(u.pathname)) return null;
    return `https://spinshare.b-cdn.net${u.pathname}`;
  } catch {
    return null;
  }
}

export function sanitizeAvatarURL(raw: unknown): string | null {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const u = new URL(trimmed, 'https://spinshare.b-cdn.net');
    const host = u.hostname.toLowerCase();
    if (u.protocol !== 'https:') return null;
    if (host !== 'spinsha.re' && host !== 'spinshare.b-cdn.net') return null;
    return u.toString();
  } catch {
    return null;
  }
}

export function sanitizeVideoThumbURL(raw: unknown): string | null {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const u = new URL(trimmed);
    const host = u.hostname.toLowerCase();
    if (u.protocol !== 'https:') return null;
    if (host !== 'i.ytimg.com' && host !== 'spinshare.b-cdn.net' && host !== 'spinsha.re') {
      return null;
    }
    return u.toString();
  } catch {
    return null;
  }
}

export function sanitizeSteamDLC(rawDlc: unknown): ChartDLC | null {
  if (!rawDlc) return null;
  if (rawDlc === true) {
    return { title: '', storeLink: null };
  }
  if (typeof rawDlc !== 'object') return null;
  const obj = rawDlc as Record<string, unknown>;
  const rawTitle = typeof obj.title === 'string' ? obj.title.trim() : '';
  const validTitle = rawTitle.length > 0 && rawTitle.length <= 160 && !CTRL_CHAR_RE.test(rawTitle) ? rawTitle : '';

  let validLink: string | null = null;
  if (typeof obj.storeLink === 'string' && obj.storeLink.trim() !== '') {
    try {
      const u = new URL(obj.storeLink.trim());
      if (
        u.origin === 'https://store.steampowered.com' &&
        !u.username &&
        !u.password &&
        !u.search &&
        !u.hash &&
        STEAM_PATH_RE.test(u.pathname)
      ) {
        validLink = u.toString();
      }
    } catch {
      validLink = null;
    }
  }
  return { title: validTitle, storeLink: validTitle ? validLink : null };
}

export function parseUploadDate(raw: unknown): { dateStr: string; ts: number } {
  if (!raw) return { dateStr: '', ts: 0 };
  let dateObj: Date | null = null;
  if (typeof raw === 'object' && raw !== null && 'date' in (raw as Record<string, unknown>)) {
    const dStr = String((raw as Record<string, unknown>).date ?? '').trim();
    const match = dStr.match(/^(\d{4}-\d{2}-\d{2})/);
    if (match) {
      const parsed = Date.parse(dStr.replace(' ', 'T') + 'Z');
      return { dateStr: match[1], ts: Number.isFinite(parsed) ? parsed : Date.parse(match[1] + 'T00:00:00Z') };
    }
  } else if (typeof raw === 'string') {
    const match = raw.trim().match(/^(\d{4}-\d{2}-\d{2})/);
    if (match) {
      const parsed = Date.parse(raw);
      return { dateStr: match[1], ts: Number.isFinite(parsed) ? parsed : Date.parse(match[1] + 'T00:00:00Z') };
    }
    dateObj = new Date(raw);
  } else if (typeof raw === 'number' && Number.isFinite(raw)) {
    dateObj = new Date(raw > 1e12 ? raw : raw * 1000);
  }
  if (dateObj && Number.isFinite(dateObj.getTime())) {
    const dateStr = formatDateInBerlin(dateObj);
    return { dateStr, ts: dateObj.getTime() };
  }
  return { dateStr: '', ts: 0 };
}

export function formatDateInBerlin(date: Date): string {
  const parts = new Intl.DateTimeFormat('en-CA', {
    timeZone: 'Europe/Berlin',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(date);
  const y = parts.find((p) => p.type === 'year')?.value ?? '2026';
  const m = parts.find((p) => p.type === 'month')?.value ?? '01';
  const d = parts.find((p) => p.type === 'day')?.value ?? '01';
  return `${y}-${m}-${d}`;
}

export function getBerlinToday(): string {
  return formatDateInBerlin(new Date());
}

export function isValidYMD(s: string): boolean {
  const m = s.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  if (!m) return false;
  const y = Number(m[1]);
  const mo = Number(m[2]);
  const d = Number(m[3]);
  if (mo < 1 || mo > 12 || d < 1 || d > 31) return false;
  const probe = new Date(Date.UTC(y, mo - 1, d));
  return probe.getUTCFullYear() === y && probe.getUTCMonth() === mo - 1 && probe.getUTCDate() === d;
}

export function computePresetStartDate(preset: string, todayYMD: string): string {
  const [y, m, d] = todayYMD.split('-').map(Number);
  const base = new Date(Date.UTC(y, m - 1, d));
  if (preset === '1' || preset === '2' || preset === '7') {
    const days = Number(preset) - 1;
    base.setUTCDate(base.getUTCDate() - days);
    return toYMD(base);
  }
  if (preset === 'month' || preset === 'quarter') {
    const backMonths = preset === 'month' ? 1 : 3;
    const targetMonthIndex = m - 1 - backMonths;
    const targetYear = y + Math.floor(targetMonthIndex / 12);
    const normMonth = ((targetMonthIndex % 12) + 12) % 12;
    const daysInTarget = new Date(Date.UTC(targetYear, normMonth + 1, 0)).getUTCDate();
    const clampedDay = Math.min(d, daysInTarget);
    const start = new Date(Date.UTC(targetYear, normMonth, clampedDay));
    start.setUTCDate(start.getUTCDate() + 1);
    return toYMD(start);
  }
  return '';
}

export function toYMD(date: Date): string {
  const y = date.getUTCFullYear();
  const m = String(date.getUTCMonth() + 1).padStart(2, '0');
  const d = String(date.getUTCDate()).padStart(2, '0');
  return `${y}-${m}-${d}`;
}

export function parseRawChart(raw: Record<string, unknown>): ChartItem | null {
  const id = Number(raw.id);
  if (!Number.isFinite(id) || id <= 0) return null;

  const title = typeof raw.title === 'string' ? raw.title : '';
  const subtitle = typeof raw.subtitle === 'string' ? raw.subtitle : '';
  const artist = typeof raw.artist === 'string' ? raw.artist : '';
  const charter = typeof raw.charter === 'string' ? raw.charter : '';
  const description = typeof raw.description === 'string' ? raw.description : '';
  const fileReference = typeof raw.fileReference === 'string' ? raw.fileReference.trim() : '';
  const updateHash = typeof raw.updateHash === 'string' ? raw.updateHash.trim().toLowerCase() : '';
  const uploaderRaw = Number(raw.uploader);
  const uploaderId = Number.isFinite(uploaderRaw) && uploaderRaw > 0 ? uploaderRaw : null;

  const { dateStr, ts } = parseUploadDate(raw.uploadDate);
  const views = Math.max(0, Number(raw.views) || 0);
  const downloads = Math.max(0, Number(raw.downloads) || 0);

  const tags: string[] = [];
  const tagKeys: string[] = [];
  const seenTag = new Set<string>();
  if (Array.isArray(raw.tags)) {
    for (const t of raw.tags) {
      if (typeof t !== 'string') continue;
      const trimmed = t.trim();
      const key = trimmed.toLowerCase();
      if (trimmed && !seenTag.has(key)) {
        seenTag.add(key);
        tags.push(trimmed);
        tagKeys.push(key);
      }
    }
  }

  const covers: string[] = [];
  const thumb = sanitizeCoverURL(
    raw.thumbnail ?? (raw.paths && (raw.paths as Record<string, unknown>).cover),
  );
  const cover = sanitizeCoverURL(raw.cover);
  if (thumb) covers.push(thumb);
  if (cover && !covers.includes(cover)) covers.push(cover);
  if (covers.length === 0 && PREVIEW_REF_RE.test(fileReference)) {
    covers.push(`https://spinshare.b-cdn.net/uploads/thumbnail/${fileReference.toLowerCase()}.jpg`);
  }

  const hasDiff: [boolean, boolean, boolean, boolean, boolean, boolean] = [
    false,
    false,
    false,
    false,
    false,
    false,
  ];
  const ratings: [
    number | null,
    number | null,
    number | null,
    number | null,
    number | null,
    number | null,
  ] = [null, null, null, null, null, null];
  for (const spec of DIFFICULTIES) {
    hasDiff[spec.index] = Boolean(
      raw[spec.hasKey] || (spec.index === 3 && raw.hasExpertDifficulty),
    );
    const rVal = raw[spec.ratingKey];
    if (rVal !== null && rVal !== undefined && rVal !== '') {
      const n = Number(rVal);
      if (Number.isFinite(n) && n >= 0) {
        ratings[spec.index] = n;
      }
    }
  }

  const dlc = sanitizeSteamDLC(raw.dlc ?? raw.requiredDLC);

  return {
    id,
    title,
    subtitle,
    artist,
    charter,
    description,
    uploaderId,
    fileReference,
    updateHash,
    uploadDate: dateStr,
    uploadTimestamp: ts,
    views,
    downloads,
    tags,
    tagKeys,
    coverCandidates: covers,
    hasDifficulty: hasDiff,
    ratings,
    dlc,
    searchTitle: normalizeSearchText(title),
    searchSubtitle: normalizeSearchText(subtitle),
    searchArtist: normalizeSearchText(artist),
    searchCharter: normalizeSearchText(charter),
  };
}

export interface DescriptionToken {
  type: 'text' | 'link';
  value: string;
  href?: string;
}

// Matches either a safe Markdown link `[label](https://...)` or a bare http(s) URL.
const DESC_LINK_RE = /\[([^\]\r\n]{1,160})\]\((https?:\/\/[^\s)<>"]+)\)|https?:\/\/[^\s<>"'`]+/gi;
const TRAILING_PUNCT_RE = /[.,!?;:\u3002\uff0c\uff01\uff1f\uff1b\uff1a]+$/;

export function tokenizeDescription(text: string): DescriptionToken[] {
  const tokens: DescriptionToken[] = [];
  let lastIndex = 0;
  DESC_LINK_RE.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = DESC_LINK_RE.exec(text)) !== null) {
    if (match.index > lastIndex) {
      tokens.push({ type: 'text', value: text.slice(lastIndex, match.index) });
    }
    if (match[1] !== undefined && match[2] !== undefined) {
      // Markdown link [label](url)
      const label = match[1].trim() || match[2];
      const safe = isSafeHttpURL(match[2]);
      if (safe) {
        tokens.push({ type: 'link', value: label, href: safe });
      } else {
        tokens.push({ type: 'text', value: match[0] });
      }
      lastIndex = match.index + match[0].length;
      continue;
    }

    let rawUrl = match[0];
    let tail = '';
    const punct = rawUrl.match(TRAILING_PUNCT_RE);
    if (punct) {
      tail = punct[0] + tail;
      rawUrl = rawUrl.slice(0, -punct[0].length);
    }
    // Strip unbalanced closing brackets.
    for (const [open, close] of [
      ['(', ')'],
      ['[', ']'],
      ['{', '}'],
    ] as const) {
      while (rawUrl.endsWith(close)) {
        const opens = rawUrl.split(open).length - 1;
        const closes = rawUrl.split(close).length - 1;
        if (closes > opens) {
          tail = close + tail;
          rawUrl = rawUrl.slice(0, -1);
        } else {
          break;
        }
      }
    }
    const safe = isSafeHttpURL(rawUrl);
    if (safe) {
      tokens.push({ type: 'link', value: rawUrl, href: safe });
    } else {
      tokens.push({ type: 'text', value: rawUrl });
    }
    if (tail) {
      tokens.push({ type: 'text', value: tail });
    }
    lastIndex = match.index + match[0].length;
  }
  if (lastIndex < text.length) {
    tokens.push({ type: 'text', value: text.slice(lastIndex) });
  }
  return tokens;
}

export function formatReviewDate(raw: unknown): string {
  if (!raw) return '';
  let str = '';
  if (typeof raw === 'string') {
    str = raw;
  } else if (typeof raw === 'object' && raw !== null && 'date' in (raw as Record<string, unknown>)) {
    str = String((raw as Record<string, unknown>).date ?? '');
  } else if (typeof raw === 'number' && Number.isFinite(raw)) {
    const d = new Date(raw > 1e12 ? raw : raw * 1000);
    return Number.isFinite(d.getTime()) ? formatDateInBerlin(d) : '';
  } else {
    return '';
  }
  // Strip any " · Europe/Berlin" timezone suffix while preserving date text.
  const cleaned = str.replace(/\s*·\s*Europe\/Berlin$/i, '').trim();
  if (!cleaned) return '';
  const match = cleaned.match(/^(\d{4}-\d{2}-\d{2})/);
  if (match) return match[1];
  const d = new Date(cleaned);
  if (Number.isFinite(d.getTime())) {
    return formatDateInBerlin(d);
  }
  return cleaned;
}
