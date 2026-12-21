import { create } from 'zustand';
import { getBridge } from '../lib/bridge';
import {
  FIRST_UPLOAD_DATE,
  getBerlinToday,
  isValidYMD,
  normalizeSearchText,
  type DifficultyIndex,
} from '../lib/chartModel';
import {
  canSearchUsers,
  type BaseCriteria,
  type DatePreset,
  type InstallFilterMode,
  type SearchScope,
  type SortDirection,
  type SortField,
} from '../lib/filtering';

export type PageSizeOption = 10 | 20 | 30 | 'all';

export const DEFAULT_CRITERIA: BaseCriteria = {
  difficulties: [4, 5],
  minRating: 0,
  maxRating: 99,
  datePreset: '7',
  dateFrom: '',
  dateTo: '',
};

export const ALL_SCOPES: SearchScope[] = ['title', 'subtitle', 'artist', 'creator'];

let uploaderSearchSeq = 0;

interface FilterStoreState {
  // Panel collapse persistence across profile navigation
  filterPanelOpen: boolean;
  setFilterPanelOpen: (open: boolean) => void;

  // Draft form values
  draft: BaseCriteria;
  // Applied values
  applied: BaseCriteria;
  hasApplied: boolean;
  validationError: string | null;

  // Result toolbar & search/tags
  searchQuery: string;
  searchScopes: SearchScope[];
  selectedTags: string[]; // lowercased keys
  tagLabels: Record<string, string>; // key -> display label
  installFilter: InstallFilterMode;
  sortBy: SortField;
  sortDir: SortDirection;
  pageSize: PageSizeOption;
  page: number;
  visibleCount: number;
  expandAllReviews: boolean;

  // On-demand uploader search cache
  uploaderNames: Record<number, string>; // userId -> normalized lowercase username
  uploaderDisplayNames: Record<number, string>; // userId -> display username
  uploaderSearching: boolean;
  uploaderSearchError: boolean;
  searchedUserQueries: Record<string, boolean>;

  // Draft mutations
  toggleDraftDifficulty: (d: DifficultyIndex) => void;
  setDraftMinRating: (v: number) => void;
  setDraftMaxRating: (v: number) => void;
  setDraftDatePreset: (p: DatePreset) => void;
  setDraftDateFrom: (v: string) => void;
  setDraftDateTo: (v: string) => void;

  // Apply / Reset
  isDirty: () => boolean;
  differsFromDefaults: () => boolean;
  applyFilters: () => boolean;
  resetFilters: () => void;
  expandBaseCriteriaToAll: () => void;

  // Search, Tags, Sort, Paging
  setSearchQuery: (q: string) => void;
  toggleSearchScope: (scope: SearchScope) => void;
  addTag: (key: string, label: string) => void;
  removeTag: (key: string) => void;
  clearTags: () => void;
  setInstallFilter: (mode: InstallFilterMode) => void;
  setSortBy: (field: SortField) => void;
  setSortDir: (dir: SortDirection) => void;
  setPageSize: (size: PageSizeOption) => void;
  setPage: (page: number) => void;
  loadMore: () => void;
  setExpandAllReviews: (expanded: boolean) => void;

  // Uploader online completion
  registerUploaderProfile: (userId: number, username: string) => void;
  searchUploadersIfNeeded: (query: string) => Promise<void>;
}

function criteriaEqual(a: BaseCriteria, b: BaseCriteria): boolean {
  return (
    a.minRating === b.minRating &&
    a.maxRating === b.maxRating &&
    a.datePreset === b.datePreset &&
    a.dateFrom === b.dateFrom &&
    a.dateTo === b.dateTo &&
    a.difficulties.length === b.difficulties.length &&
    a.difficulties.every((v, i) => v === b.difficulties[i])
  );
}

function validateCriteria(c: BaseCriteria): string | null {
  if (c.difficulties.length === 0) return 'filters.errDifficulty';
  if (
    !Number.isInteger(c.minRating) ||
    !Number.isInteger(c.maxRating) ||
    c.minRating < 0 ||
    c.maxRating > 999 ||
    c.minRating > c.maxRating
  ) {
    return 'filters.errRating';
  }
  if (c.datePreset === 'custom') {
    const today = getBerlinToday();
    if (c.dateFrom) {
      if (!isValidYMD(c.dateFrom) || c.dateFrom < FIRST_UPLOAD_DATE || c.dateFrom > today) {
        return 'filters.errDate';
      }
    }
    if (c.dateTo) {
      if (!isValidYMD(c.dateTo) || c.dateTo < FIRST_UPLOAD_DATE || c.dateTo > today) {
        return 'filters.errDate';
      }
    }
    if (c.dateFrom && c.dateTo && c.dateFrom > c.dateTo) {
      return 'filters.errDate';
    }
  }
  return null;
}

export function selectIsDirty(s: FilterStoreState): boolean {
  return !criteriaEqual(s.draft, s.applied) || validateCriteria(s.draft) !== null;
}

export function selectDiffersFromDefaults(s: FilterStoreState): boolean {
  return (
    !criteriaEqual(s.draft, DEFAULT_CRITERIA) ||
    s.searchQuery !== '' ||
    s.selectedTags.length > 0 ||
    s.installFilter !== 'all' ||
    s.sortBy !== 'date' ||
    s.sortDir !== 'desc' ||
    s.searchScopes.length !== ALL_SCOPES.length
  );
}

export const useFilterStore = create<FilterStoreState>((set, get) => ({
  filterPanelOpen: true,
  setFilterPanelOpen: (open) => set({ filterPanelOpen: open }),

  draft: { ...DEFAULT_CRITERIA, difficulties: [...DEFAULT_CRITERIA.difficulties] },
  applied: { ...DEFAULT_CRITERIA, difficulties: [...DEFAULT_CRITERIA.difficulties] },
  hasApplied: true, // Ready immediately once local catalog is loaded!
  validationError: null,

  searchQuery: '',
  searchScopes: [...ALL_SCOPES],
  selectedTags: [],
  tagLabels: {},
  installFilter: 'all',
  sortBy: 'date',
  sortDir: 'desc',
  pageSize: 20,
  page: 1,
  visibleCount: 20,
  expandAllReviews: false,

  uploaderNames: {},
  uploaderDisplayNames: {},
  uploaderSearching: false,
  uploaderSearchError: false,
  searchedUserQueries: {},

  toggleDraftDifficulty: (d) =>
    set((s) => {
      const exists = s.draft.difficulties.includes(d);
      const next = exists
        ? s.draft.difficulties.filter((x) => x !== d)
        : ([...s.draft.difficulties, d].sort((a, b) => a - b) as DifficultyIndex[]);
      return { draft: { ...s.draft, difficulties: next }, validationError: null };
    }),

  setDraftMinRating: (v) =>
    set((s) => ({ draft: { ...s.draft, minRating: v }, validationError: null })),

  setDraftMaxRating: (v) =>
    set((s) => ({ draft: { ...s.draft, maxRating: v }, validationError: null })),

  setDraftDatePreset: (p) =>
    set((s) => ({ draft: { ...s.draft, datePreset: p }, validationError: null })),

  setDraftDateFrom: (v) =>
    set((s) => ({ draft: { ...s.draft, dateFrom: v.trim() }, validationError: null })),

  setDraftDateTo: (v) =>
    set((s) => ({ draft: { ...s.draft, dateTo: v.trim() }, validationError: null })),

  isDirty: () => selectIsDirty(get()),

  differsFromDefaults: () => selectDiffersFromDefaults(get()),

  applyFilters: () => {
    const s = get();
    const err = validateCriteria(s.draft);
    if (err) {
      set({ validationError: err });
      return false;
    }
    set({
      applied: { ...s.draft, difficulties: [...s.draft.difficulties] },
      hasApplied: true,
      validationError: null,
      page: 1,
      visibleCount: 20,
    });
    return true;
  },

  resetFilters: () => {
    uploaderSearchSeq++;
    set({
      draft: { ...DEFAULT_CRITERIA, difficulties: [...DEFAULT_CRITERIA.difficulties] },
      applied: { ...DEFAULT_CRITERIA, difficulties: [...DEFAULT_CRITERIA.difficulties] },
      validationError: null,
      searchQuery: '',
      searchScopes: [...ALL_SCOPES],
      selectedTags: [],
      installFilter: 'all',
      sortBy: 'date',
      sortDir: 'desc',
      page: 1,
      visibleCount: 20,
      uploaderSearching: false,
      uploaderSearchError: false,
    });
  },

  expandBaseCriteriaToAll: () => {
    const broadest: BaseCriteria = {
      difficulties: [0, 1, 2, 3, 4, 5],
      minRating: 0,
      maxRating: 999,
      datePreset: 'all',
      dateFrom: '',
      dateTo: '',
    };
    set({
      draft: { ...broadest, difficulties: [...broadest.difficulties] },
      applied: { ...broadest, difficulties: [...broadest.difficulties] },
      hasApplied: true,
      validationError: null,
      page: 1,
      visibleCount: 20,
    });
  },

  setSearchQuery: (q) => {
    const canSearch = canSearchUsers(q);
    if (!canSearch) {
      uploaderSearchSeq++;
    }
    set({
      searchQuery: q,
      page: 1,
      visibleCount: 20,
      uploaderSearchError: false,
      ...(canSearch ? {} : { uploaderSearching: false }),
    });
  },

  toggleSearchScope: (scope) => {
    let triggerQuery = '';
    set((s) => {
      const has = s.searchScopes.includes(scope);
      if (has && s.searchScopes.length <= 1) return s; // At least 1 scope must remain active.
      const next = has ? s.searchScopes.filter((x) => x !== scope) : [...s.searchScopes, scope];
      if (scope === 'creator' && has) {
        uploaderSearchSeq++;
      } else if (scope === 'creator' && !has && s.searchQuery.trim()) {
        triggerQuery = s.searchQuery;
      }
      return {
        searchScopes: next,
        page: 1,
        visibleCount: 20,
        ...(scope === 'creator' && has ? { uploaderSearching: false, uploaderSearchError: false } : {}),
      };
    });
    if (triggerQuery) {
      void get().searchUploadersIfNeeded(triggerQuery);
    }
  },

  addTag: (key, label) =>
    set((s) => {
      const norm = key.trim().toLowerCase();
      if (!norm || s.selectedTags.includes(norm)) return s;
      return {
        selectedTags: [...s.selectedTags, norm],
        tagLabels: { ...s.tagLabels, [norm]: label || norm },
        page: 1,
        visibleCount: 20,
      };
    }),

  removeTag: (key) =>
    set((s) => ({
      selectedTags: s.selectedTags.filter((k) => k !== key),
      page: 1,
      visibleCount: 20,
    })),

  clearTags: () => set({ selectedTags: [], page: 1, visibleCount: 20 }),

  setInstallFilter: (mode) => set({ installFilter: mode, page: 1, visibleCount: 20 }),
  setSortBy: (field) => set({ sortBy: field, page: 1, visibleCount: 20 }),
  setSortDir: (dir) => set({ sortDir: dir, page: 1, visibleCount: 20 }),
  setPageSize: (size) => set({ pageSize: size, page: 1, visibleCount: 20 }),
  setPage: (page) => set({ page: Math.max(1, page) }),
  loadMore: () => set((s) => ({ visibleCount: s.visibleCount + 20 })),
  setExpandAllReviews: (expanded) => set({ expandAllReviews: expanded }),

  registerUploaderProfile: (userId, username) =>
    set((s) => {
      if (!userId || !username) return s;
      const norm = normalizeSearchText(username);
      if (s.uploaderNames[userId] === norm) return s;
      return {
        uploaderNames: { ...s.uploaderNames, [userId]: norm },
        uploaderDisplayNames: { ...s.uploaderDisplayNames, [userId]: username },
      };
    }),

  searchUploadersIfNeeded: async (query) => {
    const s = get();
    if (!s.searchScopes.includes('creator')) return;
    if (!canSearchUsers(query)) return;
    const norm = normalizeSearchText(query);
    if (s.searchedUserQueries[norm]) return;

    const reqSeq = ++uploaderSearchSeq;
    set({ uploaderSearching: true, uploaderSearchError: false });
    try {
      const rawJSON = await getBridge().searchUsers(query.trim());
      if (reqSeq !== uploaderSearchSeq || !get().searchScopes.includes('creator')) return;
      const parsed = JSON.parse(rawJSON || '[]') as Array<{ id?: number; username?: string }>;
      const nextNorm = { ...get().uploaderNames };
      const nextDisp = { ...get().uploaderDisplayNames };
      if (Array.isArray(parsed)) {
        for (const u of parsed) {
          if (u && typeof u.id === 'number' && typeof u.username === 'string' && u.username.trim()) {
            nextNorm[u.id] = normalizeSearchText(u.username);
            nextDisp[u.id] = u.username.trim();
          }
        }
      }
      set((cur) => ({
        uploaderNames: nextNorm,
        uploaderDisplayNames: nextDisp,
        uploaderSearching: false,
        uploaderSearchError: false,
        searchedUserQueries: { ...cur.searchedUserQueries, [norm]: true },
      }));
    } catch {
      if (reqSeq !== uploaderSearchSeq || !get().searchScopes.includes('creator')) return;
      set({ uploaderSearching: false, uploaderSearchError: true });
    }
  },
}));
