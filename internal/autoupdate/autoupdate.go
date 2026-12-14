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
	BaselineFileName   = "update-baseline.json"
	MaxBaselineEntries = 4096
	MaxBaselineBytes   = 1024 * 1024
)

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
}

// NewService creates an AutoUpdate service wired to config, catalog, and installer.
func NewService(cfg *config.Store, cat *catalog.Store, inst *installer.Manager) *Service {
	return &Service{cfg: cfg, catalog: cat, inst: inst}
}

// LoadBaseline reads and validates <stateDir>/update-baseline.json.
// Corrupt, oversized, or missing files fall back safely to an empty baseline map.
func LoadBaseline(stateDir string) map[string]string {
	path := filepath.Join(stateDir, BaselineFileName)
	raw, err := fsguard.ReadSafeRegularFile(path, MaxBaselineBytes)
	if err != nil {
		return make(map[string]string)
	}
	var parsed map[string]string
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed) > MaxBaselineEntries {
		return make(map[string]string)
	}
	clean := make(map[string]string, len(parsed))
	for k, v := range parsed {
		if reRef.MatchString(k) && reMD5.MatchString(v) {
			clean[k] = v
		}
	}
	return clean
}

// SaveBaseline atomically persists update-baseline.json.
func SaveBaseline(stateDir, tempDir string, baseline map[string]string) error {
	clean := make(map[string]string, len(baseline))
	for k, v := range baseline {
		kLow := strings.ToLower(k)
		vLow := strings.ToLower(v)
		if reRef.MatchString(kLow) && reMD5.MatchString(vLow) && len(clean) < MaxBaselineEntries {
			clean[kLow] = vLow
		}
	}
	raw, err := fsguard.MarshalCompactJSON(clean)
	if err != nil {
		return err
	}
	return fsguard.AtomicWriteFile(filepath.Join(stateDir, BaselineFileName), raw, tempDir)
}

// RecordInstalled records the exact installed .srtb MD5 for fileReference in update-baseline.json
// so future upstream updates to this unmodified chart can be auto-updated safely.
func (s *Service) RecordInstalled(fileReference, md5Hash string) error {
	ref := strings.ToLower(fileReference)
	h := strings.ToLower(md5Hash)
	if !reRef.MatchString(ref) || !reMD5.MatchString(h) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	base := LoadBaseline(s.cfg.StateDir())
	base[ref] = h
	return SaveBaseline(s.cfg.StateDir(), s.cfg.TempDir(), base)
}

// Plan computes which installed charts can be safely auto-updated.
// Protected-by-default invariant (v3 blueprint §3.4 & domain-invariants §3):
//   - local == catalog: up to date; record baseline[ref] = catalog.
//   - local != catalog && baseline[ref] == local: unmodified since we installed/recorded -> UPDATE.
//   - local != catalog && baseline[ref] != "" && baseline[ref] != local: locally edited -> PROTECT (never touch).
//   - local != catalog && baseline[ref] == "": first-seen unmatched file -> PROTECT BY DEFAULT (never overwrite!).
//   - installed ref missing from catalog (removed upstream): never delete, keep existing baseline.
func Plan(installed map[string]string, cat map[string]catalog.ChartSummary, baseline map[string]string) PlanResult {
	next := make(map[string]string, len(baseline))
	var toUpdate []catalog.ChartSummary
	var protected []string

	// Retain baselines for charts still installed OR still in catalog.
	for ref, baseHash := range baseline {
		_, inLocal := installed[ref]
		_, inCat := cat[ref]
		if inLocal || inCat {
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
	cfg := s.cfg.Snapshot()
	if !cfg.AutoUpdateCharts {
		return RunResult{Enabled: false}
	}
	if !cfg.InstallDirectoryConfirmed {
		return RunResult{Enabled: true, Deferred: true}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.inst.ActiveCount() > 0 {
		return RunResult{Enabled: true, Deferred: true}
	}
	rev := s.cfg.Revision()
	idx, err := s.inst.IndexInstallations(rev)
	if err != nil {
		if errors.Is(err, config.ErrSettingsChanged) || installer.ErrorCode(err) == "installer_busy" {
			return RunResult{Enabled: true, Deferred: true}
		}
		return RunResult{Enabled: true, Error: err.Error()}
	}

	installed := make(map[string]string, len(idx.Installations))
	for _, item := range idx.Installations {
		installed[strings.ToLower(item.FileReference)] = strings.ToLower(item.UpdateHash)
	}
	catSummaries := s.catalog.Summaries()
	baseline := LoadBaseline(s.cfg.StateDir())
	plan := Plan(installed, catSummaries, baseline)

	if err := SaveBaseline(s.cfg.StateDir(), s.cfg.TempDir(), plan.NextBaseline); err != nil {
		return RunResult{Enabled: true, Protected: len(plan.ProtectedLocal), Error: err.Error()}
	}

	res := RunResult{
		Enabled:   true,
		Protected: len(plan.ProtectedLocal),
	}
	for _, cs := range plan.ToUpdate {
		reqID, err := fsguard.RandomHex(16)
		if err != nil {
			break
		}
		if _, err := s.inst.Submit(cs.ID, cs.Title, reqID, rev); err != nil {
			break
		}
		res.Updated++
		res.QueuedIDs = append(res.QueuedIDs, cs.ID)
	}
	return res
}

// ValidateBaselineFile checks that path (if present) is a valid update-baseline.json (used by maintenance cleanup).
func ValidateBaselineFile(path string) error {
	raw, err := fsguard.ReadSafeRegularFile(path, MaxBaselineBytes)
	if err != nil {
		return err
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
