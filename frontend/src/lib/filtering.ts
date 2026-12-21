import {
  computePresetStartDate,
  getBerlinToday,
  normalizeSearchText,
  type ChartItem,
  type DifficultyIndex,
} from './chartModel';

export type DatePreset = 'all' | '1' | '2' | '7' | 'month' | 'quarter' | 'custom';
export type SearchScope = 'title' | 'subtitle' | 'artist' | 'creator';
export type InstallFilterMode = 'all' | 'installed' | 'uninstalled' | 'different';
export type SortField = 'date' | 'views' | 'downloads' | 'level' | 'title';
export type SortDirection = 'desc' | 'asc';
export type PresenceState = 'installed' | 'missing' | 'different' | 'unknown';

export interface BaseCriteria {
  difficulties: DifficultyIndex[];
  minRating: number;
  maxRating: number;
  datePreset: DatePreset;
  dateFrom: string;
  dateTo: string;
}

export interface FilterContext {
  criteria: BaseCriteria;
  searchQuery: string;
  searchScopes: SearchScope[];
  selectedTags: string[]; // lowercased keys
  installFilter: InstallFilterMode;
  sortBy: SortField;
  sortDir: SortDirection;
  locale: string;
  presenceMap: Record<string, PresenceState>; // lowercase fileReference -> presence
  uploaderNames: Record<number, string>; // uploaderId -> normalized username
}

export interface TagCandidate {
  key: string;
  label: string;
  count: number;
}

export function matchedLowestLevel(chart: ChartItem, diffs: DifficultyIndex[], minR: number, maxR: number): number | null {
  let lowest: number | null = null;
  for (const d of diffs) {
    if (!chart.hasDifficulty[d]) continue;
    const rating = chart.ratings[d];
    if (rating === null) continue;
    if (rating >= minR && rating <= maxR) {
      if (lowest === null || rating < lowest) {
        lowest = rating;
      }
    }
  }
  return lowest;
}

export function filterBaseCriteria(charts: ChartItem[], criteria: BaseCriteria): ChartItem[] {
  const today = getBerlinToday();
  let minDate = '';
  let maxDate = '';
  if (criteria.datePreset === 'custom') {
    minDate = criteria.dateFrom;
    maxDate = criteria.dateTo;
  } else if (criteria.datePreset !== 'all') {
    minDate = computePresetStartDate(criteria.datePreset, today);
    maxDate = today;
  }

  const out: ChartItem[] = [];
  for (const ch of charts) {
    if (matchedLowestLevel(ch, criteria.difficulties, criteria.minRating, criteria.maxRating) === null) {
      continue;
    }
    if (minDate && (!ch.uploadDate || ch.uploadDate < minDate)) continue;
    if (maxDate && (!ch.uploadDate || ch.uploadDate > maxDate)) continue;
    out.push(ch);
  }
  return out;
}

export function matchesSearch(
  chart: ChartItem,
  normQuery: string,
  scopes: SearchScope[],
  uploaderNames: Record<number, string>,
): boolean {
  if (!normQuery) return true;
  for (const sc of scopes) {
    if (sc === 'title' && chart.searchTitle.includes(normQuery)) return true;
    if (sc === 'subtitle' && chart.searchSubtitle.includes(normQuery)) return true;
    if (sc === 'artist' && chart.searchArtist.includes(normQuery)) return true;
    if (sc === 'creator') {
      if (chart.searchCharter.includes(normQuery)) return true;
      if (chart.uploaderId !== null) {
        const uName = uploaderNames[chart.uploaderId];
        if (uName && uName.includes(normQuery)) return true;
      }
    }
  }
  return false;
}

export function matchesInstallFilter(
  chart: ChartItem,
  mode: InstallFilterMode,
  presenceMap: Record<string, PresenceState>,
): boolean {
  if (mode === 'all') return true;
  const ref = chart.fileReference.toLowerCase();
  const state: PresenceState = ref ? (presenceMap[ref] ?? 'unknown') : 'unknown';
  if (mode === 'installed') return state === 'installed' || state === 'different';
  if (mode === 'uninstalled') return state === 'missing';
  if (mode === 'different') return state === 'different';
  return true;
}

export function isBroadestBaseCriteria(criteria: BaseCriteria): boolean {
  return (
    criteria.difficulties.length >= 6 &&
    criteria.minRating === 0 &&
    criteria.maxRating >= 999 &&
    criteria.datePreset === 'all'
  );
}

export function computeFilteredResults(
  charts: ChartItem[],
  ctx: FilterContext,
): {
  baseMatched: ChartItem[];
  filtered: ChartItem[];
  tagCandidates: TagCandidate[];
  unknownExcluded: number;
  hiddenInstallByBaseCriteria: number;
} {
  const baseMatched = filterBaseCriteria(charts, ctx.criteria);
  const normQuery = normalizeSearchText(ctx.searchQuery);

  let hiddenInstallByBaseCriteria = 0;
  if (
    (ctx.installFilter === 'installed' || ctx.installFilter === 'different') &&
    !isBroadestBaseCriteria(ctx.criteria)
  ) {
    let totalMatching = 0;
    for (const ch of charts) {
      if (matchesInstallFilter(ch, ctx.installFilter, ctx.presenceMap)) {
        totalMatching++;
      }
    }
    let baseMatching = 0;
    for (const ch of baseMatched) {
      if (matchesInstallFilter(ch, ctx.installFilter, ctx.presenceMap)) {
        baseMatching++;
      }
    }
    hiddenInstallByBaseCriteria = Math.max(0, totalMatching - baseMatching);
  }

  // Apply search + install filter first (before tags) so we can compute AND tag counts accurately.
  const preTag: ChartItem[] = [];
  let unknownExcluded = 0;

  for (const ch of baseMatched) {
    if (!matchesSearch(ch, normQuery, ctx.searchScopes, ctx.uploaderNames)) continue;
    if (ctx.installFilter !== 'all') {
      const ref = ch.fileReference.toLowerCase();
      const st: PresenceState = ref ? (ctx.presenceMap[ref] ?? 'unknown') : 'unknown';
      if (st === 'unknown') {
        unknownExcluded++;
        continue;
      }
      if (!matchesInstallFilter(ch, ctx.installFilter, ctx.presenceMap)) continue;
    }
    preTag.push(ch);
  }

  // Apply selected AND tags.
  const filtered: ChartItem[] = [];
  for (const ch of preTag) {
    let ok = true;
    for (const tk of ctx.selectedTags) {
      if (!ch.tagKeys.includes(tk)) {
        ok = false;
        break;
      }
    }
    if (ok) filtered.push(ch);
  }

  // Count remaining tag candidates across the current filtered set.
  const selectedSet = new Set(ctx.selectedTags);
  const tagCounts = new Map<string, { label: string; count: number }>();
  for (const ch of filtered) {
    for (let i = 0; i < ch.tagKeys.length; i++) {
      const k = ch.tagKeys[i];
      if (selectedSet.has(k)) continue;
      const cur = tagCounts.get(k);
      if (cur) {
        cur.count++;
      } else {
        tagCounts.set(k, { label: ch.tags[i], count: 1 });
      }
    }
  }
  const tagCandidates: TagCandidate[] = Array.from(tagCounts.entries()).map(([key, info]) => ({
    key,
    label: info.label,
    count: info.count,
  }));

  // Sort results (missing values always last; ties broken by songId descending).
  const dirMult = ctx.sortDir === 'asc' ? 1 : -1;
  const levelCache = new Map<number, number | null>();
  if (ctx.sortBy === 'level') {
    for (const ch of filtered) {
      levelCache.set(ch.id, matchedLowestLevel(ch, ctx.criteria.difficulties, ctx.criteria.minRating, ctx.criteria.maxRating));
    }
  }

  filtered.sort((a, b) => {
    let cmp = 0;
    switch (ctx.sortBy) {
      case 'date': {
        const aMissing = a.uploadTimestamp <= 0;
        const bMissing = b.uploadTimestamp <= 0;
        if (aMissing !== bMissing) return aMissing ? 1 : -1;
        cmp = (a.uploadTimestamp - b.uploadTimestamp) * dirMult;
        break;
      }
      case 'views':
        cmp = (a.views - b.views) * dirMult;
        break;
      case 'downloads':
        cmp = (a.downloads - b.downloads) * dirMult;
        break;
      case 'level': {
        const al = levelCache.get(a.id) ?? null;
        const bl = levelCache.get(b.id) ?? null;
        if ((al === null) !== (bl === null)) return al === null ? 1 : -1;
        if (al !== null && bl !== null) cmp = (al - bl) * dirMult;
        break;
      }
      case 'title':
        cmp = a.title.localeCompare(b.title, ctx.locale) * dirMult;
        break;
    }
    if (cmp !== 0) return cmp;
    return b.id - a.id;
  });

  return { baseMatched, filtered, tagCandidates, unknownExcluded, hiddenInstallByBaseCriteria };
}

export function canSearchUsers(query: string): boolean {
  const trimmed = query.trim();
  if (trimmed.length < 2 || trimmed.length > 80) return false;
  if (trimmed.includes('%') || trimmed.includes('*')) return false;
  const alnum = trimmed.match(/[\p{L}\p{N}]/gu);
  return (alnum?.length ?? 0) >= 2;
}
