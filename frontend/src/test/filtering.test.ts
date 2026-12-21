import { describe, expect, it } from 'vitest';
import {
  formatReviewDate,
  parseRawChart,
  sanitizeAvatarURL,
  sanitizeCoverURL,
  tokenizeDescription,
  isSafeHttpURL,
} from '../lib/chartModel';
import { computeFilteredResults, type FilterContext } from '../lib/filtering';

const sampleRawCharts = [
  {
    id: 101,
    title: 'Neon Overdrive',
    subtitle: 'Extended Mix',
    artist: 'Synthwave Lab',
    charter: 'NovaChart',
    uploader: 7,
    fileReference: 'spinshare_aaaa1111',
    updateHash: 'hash101',
    uploadDate: '2026-12-10T12:00:00Z',
    views: 500,
    downloads: 120,
    hasEasyDifficulty: true,
    easyDifficulty: 12,
    hasXDDifficulty: true,
    XDDifficulty: 48,
    tags: ['Synthwave', 'Tech', 'Featured'],
    cover: 'https://spinshare.b-cdn.net/uploads/thumbnail/spinshare_aaaa1111.jpg',
  },
  {
    id: 102,
    title: 'Acoustic Sunset',
    subtitle: '',
    artist: 'Echo Strings',
    charter: 'Mira',
    uploader: 8,
    fileReference: 'spinshare_bbbb2222',
    updateHash: 'hash102',
    uploadDate: '2026-12-12T12:00:00Z',
    views: 200,
    downloads: 90,
    hasHardDifficulty: true,
    hardDifficulty: 22,
    hasXDDifficulty: true,
    XDDifficulty: 36,
    tags: ['Acoustic', 'Tech'],
    cover: 'javascript:alert(1)',
  },
  {
    id: 103,
    title: 'Hyper Speed',
    artist: 'BPM 240',
    charter: 'NovaChart',
    uploader: 7,
    fileReference: 'spinshare_cccc3333',
    updateHash: 'hash103',
    uploadDate: '2025-01-01T00:00:00Z',
    views: 1500,
    downloads: 600,
    hasXDDifficulty: true,
    XDDifficulty: 65,
    tags: ['Speed', 'Tech'],
  },
];

describe('chartModel & URL sanitization', () => {
  it('blocks unsafe URLs and enforces host allowlists', () => {
    expect(sanitizeCoverURL('javascript:alert(1)')).toBeNull();
    expect(sanitizeCoverURL('https://evil.example.com/x.jpg')).toBeNull();
    expect(sanitizeCoverURL('https://spinshare.b-cdn.net/uploads/thumbnail/a.jpg')).toBe(
      'https://spinshare.b-cdn.net/uploads/thumbnail/a.jpg',
    );
    expect(sanitizeAvatarURL('https://spinsha.re/uploads/avatar/u1.png')).toBe(
      'https://spinsha.re/uploads/avatar/u1.png',
    );
    expect(isSafeHttpURL('https://spinsha.re/song/101')).toBe('https://spinsha.re/song/101');
    expect(isSafeHttpURL('file:///C:/Windows/win.ini')).toBeNull();
  });

  it('parses charts cleanly and falls back to CDN thumbnail when cover is unsafe', () => {
    const parsed = sampleRawCharts.map((r) => parseRawChart(r)!);
    expect(parsed).toHaveLength(3);
    expect(parsed[1].coverCandidates[0]).toBe(
      'https://spinshare.b-cdn.net/uploads/thumbnail/spinshare_bbbb2222.jpg',
    );
    expect(parsed[0].ratings[4]).toBe(48);

    // RemiXD + hasExpertDifficulty + Symfony DateTime reviewDate + safe Markdown links
    const rmx = parseRawChart({
      id: 999,
      title: 'RemiXD Test',
      hasExpertDifficulty: true,
      expertDifficulty: 30,
      hasRemiXDDifficulty: true,
      remiXDDifficulty: 62,
    })!;
    expect(rmx.hasDifficulty[3]).toBe(true);
    expect(rmx.ratings[3]).toBe(30);
    expect(rmx.hasDifficulty[5]).toBe(true);
    expect(rmx.ratings[5]).toBe(62);

    expect(
      formatReviewDate({ date: '2026-12-13 19:33:22.000000', timezone_type: 3, timezone: 'UTC' }),
    ).toBe('2026-12-13');
    expect(formatReviewDate(null)).toBe('');

    const tokens = tokenizeDescription('hi [gav](https://spinsha.re/user/624). and [bad](javascript:alert(1))');
    expect(tokens).toEqual([
      { type: 'text', value: 'hi ' },
      { type: 'link', value: 'gav', href: 'https://spinsha.re/user/624' },
      { type: 'text', value: '. and [bad](javascript:alert(1))' },
    ]);
  });
});

describe('computeFilteredResults', () => {
  const charts = sampleRawCharts.map((r) => parseRawChart(r)!);

  const baseCtx: FilterContext = {
    criteria: {
      difficulties: [4],
      minRating: 0,
      maxRating: 99,
      datePreset: 'all',
      dateFrom: '',
      dateTo: '',
    },
    searchQuery: '',
    searchScopes: ['title', 'subtitle', 'artist', 'creator'],
    selectedTags: [],
    installFilter: 'all',
    sortBy: 'views',
    sortDir: 'desc',
    locale: 'en',
    presenceMap: {
      spinshare_aaaa1111: 'installed',
      spinshare_bbbb2222: 'missing',
    },
    uploaderNames: {
      8: 'mira_uploader',
    },
  };

  it('filters by rating range, multi-tag AND, and computes remaining tag candidates', () => {
    const res = computeFilteredResults(charts, {
      ...baseCtx,
      criteria: { ...baseCtx.criteria, minRating: 30, maxRating: 55 },
      selectedTags: ['tech'],
    });
    expect(res.filtered.map((c) => c.id)).toEqual([101, 102]);
    // 'tech' is already selected so it must not appear in candidates
    expect(res.tagCandidates.find((t) => t.key === 'tech')).toBeUndefined();
    expect(res.tagCandidates.find((t) => t.key === 'synthwave')?.count).toBe(1);
  });

  it('excludes unknown installation states without misclassifying them as uninstalled', () => {
    const res = computeFilteredResults(charts, {
      ...baseCtx,
      installFilter: 'uninstalled',
    });
    expect(res.filtered.map((c) => c.id)).toEqual([102]);
    // Chart 103 has no entry in presenceMap -> counted as unknownExcluded, NOT shown as uninstalled
    expect(res.unknownExcluded).toBe(1);
  });

  it('matches uploader username when creator scope is enabled', () => {
    const res = computeFilteredResults(charts, {
      ...baseCtx,
      searchQuery: 'mira_uploader',
      searchScopes: ['creator'],
    });
    expect(res.filtered.map((c) => c.id)).toEqual([102]);
  });

  it('counts installed charts hidden by top-level base criteria and clears when expanded to all', () => {
    const presence = {
      spinshare_aaaa1111: 'installed' as const,
      spinshare_bbbb2222: 'missing' as const,
      spinshare_cccc3333: 'installed' as const,
    };
    const restricted = computeFilteredResults(charts, {
      ...baseCtx,
      criteria: {
        difficulties: [4],
        minRating: 0,
        maxRating: 55,
        datePreset: 'custom',
        dateFrom: '2026-01-01',
        dateTo: '2026-12-31',
      },
      installFilter: 'installed',
      presenceMap: presence,
    });
    expect(restricted.filtered.map((c) => c.id)).toEqual([101]);
    // Chart 103 is installed but excluded by date & rating criteria
    expect(restricted.hiddenInstallByBaseCriteria).toBe(1);

    const broadened = computeFilteredResults(charts, {
      ...baseCtx,
      criteria: {
        difficulties: [0, 1, 2, 3, 4, 5],
        minRating: 0,
        maxRating: 999,
        datePreset: 'all',
        dateFrom: '',
        dateTo: '',
      },
      installFilter: 'installed',
      presenceMap: presence,
    });
    expect(broadened.filtered.map((c) => c.id)).toEqual([103, 101]);
    expect(broadened.hiddenInstallByBaseCriteria).toBe(0);

    // Must be 0 for 'all' and 'uninstalled' modes
    const uninstalled = computeFilteredResults(charts, {
      ...baseCtx,
      criteria: { ...baseCtx.criteria, datePreset: 'custom', dateFrom: '2026-01-01', dateTo: '2026-12-31' },
      installFilter: 'uninstalled',
      presenceMap: presence,
    });
    expect(uninstalled.hiddenInstallByBaseCriteria).toBe(0);
  });
});
