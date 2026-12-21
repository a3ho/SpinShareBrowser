package autoupdate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/a3ho/SpinShareBrowser/internal/catalog"
	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/installer"
)

const (
	BaselineFileName      = "update-baseline.json"
	BaselineSchemaVersion = 2
	MaxBaselineEntries    = 32768
	MaxBaselineBytes      = 8 * 1024 * 1024
	MaxBaselineTargets    = 64
)

type baselineDoc struct {
	SchemaVersion int                          `json:"schemaVersion"`
	Targets       map[string]map[string]string `json:"targets"`
}

var (
	reRef = regexp.MustCompile(`^spinshare_[a-f0-9]{1,64}$`)
	reMD5 = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// PlanResult summarizes the protected-by-default auto-update plan.
type PlanResult struct {
	ToUpdate       []catalog.ChartSummary
	ProtectedLocal []string // modified or first-seen without baseline (never overwritten)
	NextBaseline   map[string]string
}

// RunResult is returned after running an auto-update pass.
type RunResult struct {
	Enabled   bool     `json:"enabled"`
	Deferred  bool     `json:"deferred"`
	Updated   int      `json:"updated"`
	Protected int      `json:"protected"`
	QueuedIDs []int64  `json:"queuedIds,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// Service manages update-baseline.json and opt-in safe chart auto-updates.
type Service struct {
	mu      sync.Mutex
	cfg     *config.Store
	catalog *catalog.Store
	inst    *installer.Manager
	pending bool
}

// NewService creates an AutoUpdate service wired to config, catalog, and installer.
func NewService(cfg *config.Store, cat *catalog.Store, inst *installer.Manager) *Service {
	return &Service{cfg: cfg, catalog: cat, inst: inst}
}

func normalizeTargetKey(targetDir string) string {
	cleaned := filepath.Clean(strings.TrimSpace(targetDir))
	return strings.ToLower(cleaned)
}

func sanitizeBaselineMap(in map[string]string) map[string]string {
	clean := make(map[string]string, len(in))
	if len(in) == 0 {
		return clean
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		kLow := strings.ToLower(k)
		vLow := strings.ToLower(in[k])
		if reRef.MatchString(kLow) && reMD5.MatchString(vLow) && len(clean) < MaxBaselineEntries {
			clean[kLow] = vLow
		}
	}
	return clean
}

func loadBaselineDoc(stateDir string) (doc baselineDoc, legacy map[string]string, isV2 bool, err error) {
	path := filepath.Join(stateDir, BaselineFileName)
	raw, err := fsguard.ReadSafeRegularFile(path, MaxBaselineBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return baselineDoc{
				SchemaVersion: BaselineSchemaVersion,
				Targets:       make(map[string]map[string]string),
			}, nil, true, nil
		}
		// Never disguise I/O, permission, lock, or safety errors as an empty baseline.
		return baselineDoc{}, nil, false, err
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return baselineDoc{}, nil, false, err
	}
	if _, hasSchema := top["schemaVersion"]; hasSchema {
		var parsed baselineDoc
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return baselineDoc{}, nil, false, err
		}
		if parsed.SchemaVersion != BaselineSchemaVersion || parsed.Targets == nil {
			return baselineDoc{}, nil, false, errors.New("invalid update-baseline schema")
		}
		cleanTargets := make(map[string]map[string]string, len(parsed.Targets))
		for tKey, entries := range parsed.Targets {
			normKey := normalizeTargetKey(tKey)
			if normKey == "" {
				continue
			}
			cleanTargets[normKey] = sanitizeBaselineMap(entries)
		}
		return baselineDoc{SchemaVersion: BaselineSchemaVersion, Targets: cleanTargets}, nil, true, nil
	}

	var flat map[string]string
	if err := json.Unmarshal(raw, &flat); err != nil {
		return baselineDoc{}, nil, false, err
	}
	if len(flat) > MaxBaselineEntries {
		return baselineDoc{}, nil, false, errors.New("update-baseline exceeds entry limit")
	}
	return baselineDoc{}, sanitizeBaselineMap(flat), false, nil
}

// LoadBaseline reads and validates <stateDir>/update-baseline.json.
// Only os.ErrNotExist is treated as an empty baseline; I/O, lock, or parse errors are returned
// directly so callers never overwrite update-baseline.json on transient failures.
func LoadBaseline(stateDir string) (map[string]string, error) {
	doc, legacy, isV2, err := loadBaselineDoc(stateDir)
	if err != nil {
		return nil, err
	}
	if !isV2 {
		return legacy, nil
	}
	merged := make(map[string]string)
	tKeys := make([]string, 0, len(doc.Targets))
	for k := range doc.Targets {
		tKeys = append(tKeys, k)
	}
	sort.Strings(tKeys)
	for _, tk := range tKeys {
		for ref, h := range doc.Targets[tk] {
			merged[ref] = h
		}
	}
	return merged, nil
}

// LoadBaselineForTarget reads the baseline partition for targetDir from <stateDir>/update-baseline.json,
// transparently migrating legacy flat v1 baselines and returning an error on non-ErrNotExist failures.
func LoadBaselineForTarget(stateDir, targetDir string) (map[string]string, error) {
	doc, legacy, isV2, err := loadBaselineDoc(stateDir)
	if err != nil {
		return nil, err
	}
	if !isV2 {
		out := make(map[string]string, len(legacy))
		for k, v := range legacy {
			out[k] = v
		}
		return out, nil
	}
	key := normalizeTargetKey(targetDir)
	part := doc.Targets[key]
	out := make(map[string]string, len(part))
	for k, v := range part {
		out[k] = v
	}
	return out, nil
}

// SaveBaseline atomically persists a legacy-compatible flat update-baseline.json.
func SaveBaseline(stateDir, tempDir string, baseline map[string]string) error {
	clean := sanitizeBaselineMap(baseline)
	raw, err := fsguard.MarshalCompactJSON(clean)
	if err != nil {
		return err
	}
	if len(raw) > MaxBaselineBytes {
		return errors.New("update-baseline exceeds size limit")
	}
	return fsguard.AtomicWriteFile(filepath.Join(stateDir, BaselineFileName), raw, tempDir)
}

// SaveBaselineForTarget atomically persists the partitioned baseline for targetDir without
// disturbing other targetDir partitions and without overwriting on existing file I/O errors.
func SaveBaselineForTarget(stateDir, tempDir, targetDir string, baseline map[string]string) error {
	doc, _, isV2, err := loadBaselineDoc(stateDir)
	if err != nil {
		return err
	}
	if !isV2 || doc.Targets == nil {
		doc = baselineDoc{
			SchemaVersion: BaselineSchemaVersion,
			Targets:       make(map[string]map[string]string),
		}
	}
	key := normalizeTargetKey(targetDir)
	clean := sanitizeBaselineMap(baseline)
	if len(clean) == 0 {
		delete(doc.Targets, key)
	} else {
		doc.Targets[key] = clean
	}
	if len(doc.Targets) > MaxBaselineTargets {
		return errors.New("update-baseline exceeds target directory partition limit")
	}
	raw, err := fsguard.MarshalCompactJSON(doc)
	if err != nil {
		return err
	}
	if len(raw) > MaxBaselineBytes {
		return errors.New("update-baseline exceeds size limit")
	}
	return fsguard.AtomicWriteFile(filepath.Join(stateDir, BaselineFileName), raw, tempDir)
}

// RecordInstalled records the exact installed .srtb MD5 for fileReference in update-baseline.json
// scoped to the current target directory so future upstream updates can be auto-updated safely.
func (s *Service) RecordInstalled(fileReference, md5Hash string) error {
	ref := strings.ToLower(fileReference)
	h := strings.ToLower(md5Hash)
	if !reRef.MatchString(ref) || !reMD5.MatchString(h) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	targetDir := s.cfg.TargetDir()
	base, err := LoadBaselineForTarget(s.cfg.StateDir(), targetDir)
	if err != nil {
		return err
	}
	base[ref] = h
	return SaveBaselineForTarget(s.cfg.StateDir(), s.cfg.TempDir(), targetDir, base)
}

// RemoveBaseline removes fileReference from the current target directory's baseline
// (called after deleting a local chart so a later manual install is not misclassified).
func (s *Service) RemoveBaseline(fileReference string) error {
	ref := strings.ToLower(strings.TrimSpace(fileReference))
	if !reRef.MatchString(ref) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	targetDir := s.cfg.TargetDir()
	base, err := LoadBaselineForTarget(s.cfg.StateDir(), targetDir)
	if err != nil {
		return err
	}
	if _, exists := base[ref]; !exists {
		return nil
	}
	delete(base, ref)
	return SaveBaselineForTarget(s.cfg.StateDir(), s.cfg.TempDir(), targetDir, base)
}

// Plan computes which installed charts can be safely auto-updated.
// Protected-by-default invariant (v3 blueprint §3.4 & domain-invariants §3):
//   - local == catalog: up to date; record baseline[ref] = catalog.
//   - local != catalog && baseline[ref] == local: unmodified since we installed/recorded -> UPDATE.
//   - local != catalog && baseline[ref] != "" && baseline[ref] != local: locally edited -> PROTECT (never touch).
//   - local != catalog && baseline[ref] == "": first-seen unmatched file -> PROTECT BY DEFAULT (never overwrite!).
//   - installed ref missing from catalog (removed upstream): never delete, keep existing baseline.
//   - baseline entries absent from installed (deleted locally) are always pruned.
func Plan(installed map[string]string, cat map[string]catalog.ChartSummary, baseline map[string]string) PlanResult {
	next := make(map[string]string, len(baseline))
	var toUpdate []catalog.ChartSummary
	var protected []string

	// Retain baselines ONLY for charts still present locally.
	for ref, baseHash := range baseline {
		if _, inLocal := installed[ref]; inLocal {
			next[ref] = baseHash
		}
	}

	refs := make([]string, 0, len(installed))
	for ref := range installed {
		refs = append(refs, ref)
	}
	sort.Strings(refs)

	for _, ref := range refs {
		localHash := strings.ToLower(installed[ref])
		cs, inCat := cat[ref]
		if !inCat || cs.ID <= 0 || !reMD5.MatchString(strings.ToLower(cs.UpdateHash)) {
			continue
		}
		catHash := strings.ToLower(cs.UpdateHash)
		if localHash == catHash {
			next[ref] = catHash
			continue
		}
		baseHash, hasBase := baseline[ref]
		if hasBase && baseHash == localHash {
			// Confirmed installed by us and untouched locally while upstream moved forward.
			toUpdate = append(toUpdate, cs)
			continue
		}
		// Either locally modified (baseHash != localHash) OR first-seen without baseline -> protected!
		protected = append(protected, ref)
	}
	return PlanResult{
		ToUpdate:       toUpdate,
		ProtectedLocal: protected,
		NextBaseline:   next,
	}
}

// Run executes one auto-update pass if enabled, confirmed, and idle.
// Always passes the current settingsRevision to installer.Manager.Submit.
func (s *Service) Run() RunResult {
	return s.run(false)
}

// RunIfPending executes an auto-update pass only if a prior Run was deferred
// (installer busy / unconfirmed) or truncated by queue capacity (queue_full).
func (s *Service) RunIfPending() RunResult {
	return s.run(true)
}

func (s *Service) run(onlyIfPending bool) RunResult {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg := s.cfg.Snapshot()
	if !cfg.AutoUpdateCharts {
		s.pending = false
		return RunResult{Enabled: false}
	}
	if onlyIfPending && !s.pending {
		return RunResult{Enabled: true}
	}
	if !cfg.InstallDirectoryConfirmed {
		s.pending = true
		return RunResult{Enabled: true, Deferred: true}
	}

	if s.inst.ActiveCount() > 0 {
		s.pending = true
		return RunResult{Enabled: true, Deferred: true}
	}
	rev := s.cfg.Revision()
	idx, err := s.inst.IndexInstallations(rev)
	if err != nil {
		if errors.Is(err, config.ErrSettingsChanged) || installer.ErrorCode(err) == "installer_busy" {
			s.pending = true
			return RunResult{Enabled: true, Deferred: true}
		}
		return RunResult{Enabled: true, Error: err.Error()}
	}

	installed := make(map[string]string, len(idx.Installations))
	for _, item := range idx.Installations {
		installed[strings.ToLower(item.FileReference)] = strings.ToLower(item.UpdateHash)
	}
	targetDir := s.cfg.TargetDir()
	catSummaries := s.catalog.Summaries()
	baseline, err := LoadBaselineForTarget(s.cfg.StateDir(), targetDir)
	if err != nil {
		return RunResult{Enabled: true, Error: err.Error()}
	}
	plan := Plan(installed, catSummaries, baseline)

	if err := SaveBaselineForTarget(s.cfg.StateDir(), s.cfg.TempDir(), targetDir, plan.NextBaseline); err != nil {
		return RunResult{Enabled: true, Protected: len(plan.ProtectedLocal), Error: err.Error()}
	}

	res := RunResult{
		Enabled:   true,
		Protected: len(plan.ProtectedLocal),
	}
	truncated := false
	for _, cs := range plan.ToUpdate {
		reqID, err := fsguard.RandomHex(16)
		if err != nil {
			break
		}
		if _, err := s.inst.Submit(cs.ID, cs.Title, reqID, rev); err != nil {
			code := installer.ErrorCode(err)
			if code == "queue_full" || code == "deletion_active" || code == "settings_changed" || code == "directory_confirmation_required" {
				truncated = true
			}
			break
		}
		res.Updated++
		res.QueuedIDs = append(res.QueuedIDs, cs.ID)
	}
	s.pending = truncated
	if truncated {
		res.Deferred = true
	}
	return res
}

// ValidateBaselineFile checks that path (if present) is a valid v1 flat or v2 target-partitioned
// update-baseline.json (used by maintenance cleanup).
func ValidateBaselineFile(path string) error {
	raw, err := fsguard.ReadSafeRegularFile(path, MaxBaselineBytes)
	if err != nil {
		return err
	}
	var top map[string]json.RawMessage
	if err := fsguard.DecodeStrictJSON(raw, &top); err != nil {
		return err
	}
	if _, hasSchema := top["schemaVersion"]; hasSchema {
		if len(top) != 2 {
			return errors.New("unexpected fields in v2 update-baseline.json")
		}
		var doc baselineDoc
		if err := fsguard.DecodeStrictJSON(raw, &doc); err != nil {
			return err
		}
		if doc.SchemaVersion != BaselineSchemaVersion || doc.Targets == nil {
			return errors.New("invalid v2 update-baseline.json schema")
		}
		if len(doc.Targets) > MaxBaselineTargets {
			return errors.New("update-baseline exceeds target partition limit")
		}
		for targetKey, entries := range doc.Targets {
			if strings.TrimSpace(targetKey) == "" {
				return errors.New("empty target key in update-baseline.json")
			}
			if len(entries) > MaxBaselineEntries {
				return errors.New("update-baseline partition exceeds entry limit")
			}
			for k, v := range entries {
				if !reRef.MatchString(k) || !reMD5.MatchString(v) {
					return errors.New("invalid entry in update-baseline.json")
				}
			}
		}
		return nil
	}

	var obj map[string]string
	if err := fsguard.DecodeStrictJSON(raw, &obj); err != nil {
		return err
	}
	if len(obj) > MaxBaselineEntries {
		return errors.New("update-baseline exceeds entry limit")
	}
	for k, v := range obj {
		if !reRef.MatchString(k) || !reMD5.MatchString(v) {
			return errors.New("invalid entry in update-baseline.json")
		}
	}
	return nil
}

// HasBaseline reports whether stateDir/update-baseline.json exists.
func HasBaseline(stateDir string) bool {
	_, err := os.Stat(filepath.Join(stateDir, BaselineFileName))
	return err == nil
}
