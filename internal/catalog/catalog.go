package catalog

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/version"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
)

const (
	MetaFileName        = "charts-meta.json"
	DataFileName        = "charts-data.json"
	LegacyCacheFileName = "charts-cache.json"

	MetaSchemaVersion     = 4
	MaxChartBytes         = 32 * 1024 * 1024
	MaxMetaBytes          = 16384
	MaxLegacyCacheBytes   = MaxChartBytes + MaxMetaBytes
	ManualCooldownMS      = 10 * 60 * 1000
	FreshIntervalMS       = 12 * 60 * 60 * 1000
	AfterInstallMinMS     = 10 * 60 * 1000
	ConnectTimeout        = 30 * time.Second
	HeaderTimeout         = 30 * time.Second
	BodyDeadline          = 90 * time.Second
	DefaultSearchChartsEP = "https://spinsha.re/api/searchCharts"
)

var (
	AutomaticBackoffMS = [4]int64{
		5 * 60 * 1000,
		15 * 60 * 1000,
		60 * 60 * 1000,
		6 * 60 * 60 * 1000,
	}
	reErrorCode = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
)

// Meta is persisted in lightweight charts-meta.json (<1 KB), completely separated from
// the 10-20 MB charts-data.json array so cooldown bookings cause zero write amplification.
type Meta struct {
	SchemaVersion          int     `json:"schemaVersion"`
	LastAttemptAt          *int64  `json:"lastAttemptAt"`
	FetchedAt              *int64  `json:"fetchedAt"`
	RefreshError           *string `json:"refreshError"`
	AutomaticFailureCount  int     `json:"automaticFailureCount"`
	AutomaticLastAttemptAt *int64  `json:"automaticLastAttemptAt"`
	AutomaticNextAllowedAt *int64  `json:"automaticNextAllowedAt"`
	AutomaticRefreshError  *string `json:"automaticRefreshError"`
	AutomaticErrorCode     *string `json:"automaticErrorCode"`
}

// Progress reports live catalog download phase and byte counts.
type Progress struct {
	InProgress    bool   `json:"inProgress"`
	Channel       string `json:"channel"` // "" | "manual" | "automatic"
	Phase         string `json:"phase"`   // "idle" | "connecting" | "receiving" | "saving"
	BytesReceived int64  `json:"bytesReceived"`
	ContentLength int64  `json:"contentLength"` // -1 if unknown
}

// StatusSnapshot describes the current catalog sync status and cooldown timers.
type StatusSnapshot struct {
	HasData                    bool     `json:"hasData"`
	ChartCount                 int      `json:"chartCount"`
	Stale                      bool     `json:"stale"`
	ServerNow                  int64    `json:"serverNow"`
	LastAttemptAt              *int64   `json:"lastAttemptAt"`
	FetchedAt                  *int64   `json:"fetchedAt"`
	RefreshError               *string  `json:"refreshError"`
	RetryAfterSeconds          int64    `json:"retryAfterSeconds"`
	AutomaticFailureCount      int      `json:"automaticFailureCount"`
	AutomaticLastAttemptAt     *int64   `json:"automaticLastAttemptAt"`
	AutomaticNextAllowedAt     *int64   `json:"automaticNextAllowedAt"`
	AutomaticRetryAfterSeconds int64    `json:"automaticRetryAfterSeconds"`
	AutomaticRefreshError      *string  `json:"automaticRefreshError"`
	AutomaticErrorCode         *string  `json:"automaticErrorCode"`
	Progress                   Progress `json:"progress"`
}

// SyncResult is returned by manual or automatic catalog sync attempts.
type SyncResult struct {
	Outcome      string         `json:"outcome"` // "updated"|"unchanged"|"cooldown"|"fresh"|"manual_cooldown"|"backoff"|"failed"
	Changed      bool           `json:"changed"`
	ErrorCode    string         `json:"errorCode,omitempty"`
	ErrorMessage string         `json:"errorMessage,omitempty"`
	Status       StatusSnapshot `json:"status"`
}

// ChartSummary contains the minimal metadata needed by backend modules (autoupdate/installer).
type ChartSummary struct {
	ID            int64  `json:"id"`
	FileReference string `json:"fileReference"`
	UpdateHash    string `json:"updateHash"`
	Title         string `json:"title"`
}

// UnmarshalJSON tolerates PHP field type drift (bool/number/string/null) on individual fields.
func (c *ChartSummary) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID            json.RawMessage `json:"id"`
		FileReference json.RawMessage `json:"fileReference"`
		UpdateHash    json.RawMessage `json:"updateHash"`
		Title         json.RawMessage `json:"title"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = ChartSummary{
		ID:            parseFlexInt64(raw.ID),
		FileReference: parseFlexString(raw.FileReference),
		UpdateHash:    parseFlexString(raw.UpdateHash),
		Title:         parseFlexString(raw.Title),
	}
	return nil
}

func parseFlexInt64(raw json.RawMessage) int64 {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) || bytes.Equal(b, []byte("false")) || bytes.Equal(b, []byte("true")) {
		return 0
	}
	var n int64
	if err := json.Unmarshal(b, &n); err == nil {
		return n
	}
	var f float64
	if err := json.Unmarshal(b, &f); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return int64(f)
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		if parsed, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return parsed
		}
	}
	return 0
}

func parseFlexString(raw json.RawMessage) string {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) || bytes.Equal(b, []byte("false")) || bytes.Equal(b, []byte("true")) {
		return ""
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		return s
	}
	// PHP occasionally serializes purely numeric titles/fields as JSON numbers.
	if b[0] == '-' || (b[0] >= '0' && b[0] <= '9') {
		var num json.Number
		if err := json.Unmarshal(b, &num); err == nil {
			return num.String()
		}
	}
	return ""
}

// ProgressFunc is called when sync progress changes.
type ProgressFunc func(Progress)

// Store manages charts-meta.json, charts-data.json, legacy charts-cache.json migration,
// and the dual-channel booking cooldown protocol.
type Store struct {
	stateDir   string
	tempDir    string
	endpoint   string
	tlsConfig  *tls.Config
	nowFunc    func() time.Time
	onProgress ProgressFunc

	syncMu sync.Mutex // serializes remote sync attempts (never held by readers)

	mu                sync.RWMutex
	loaded            bool
	meta              Meta
	rawData           json.RawMessage // JSON array bytes of charts
	dataSHA256        string
	chartCount        int
	summaries         map[string]ChartSummary // lowercase fileReference -> summary
	manualMonotonic   time.Time
	autoMonotonic     time.Time
	progress          Progress
}

// Options configures optional overrides (primarily for testing).
type Options struct {
	Endpoint   string
	TLSConfig  *tls.Config
	NowFunc    func() time.Time
	OnProgress ProgressFunc
}

// NewStore creates a Catalog store rooted at stateDir (with staging tempDir).
func NewStore(stateDir, tempDir string, opts Options) *Store {
	ep := opts.Endpoint
	if ep == "" {
		ep = DefaultSearchChartsEP
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Store{
		stateDir:   stateDir,
		tempDir:    tempDir,
		endpoint:   ep,
		tlsConfig:  opts.TLSConfig,
		nowFunc:    nowFn,
		onProgress: opts.OnProgress,
		meta:       Meta{SchemaVersion: MetaSchemaVersion},
		summaries:  make(map[string]ChartSummary),
		progress:   Progress{Phase: "idle", ContentLength: -1},
	}
}

// Load loads charts-meta.json and charts-data.json from disk, transparently migrating
// legacy charts-cache.json (schema 1/2/3) once if present, and clamping remaining
// cooldowns to defend against NTP clock rollback permanent lockouts.
func (s *Store) Load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *Store) loadLocked() error {
	metaPath := filepath.Join(s.stateDir, MetaFileName)
	dataPath := filepath.Join(s.stateDir, DataFileName)
	legacyPath := filepath.Join(s.stateDir, LegacyCacheFileName)

	rawMeta, metaErr := fsguard.ReadSafeRegularFile(metaPath, MaxMetaBytes)
	if metaErr != nil && errors.Is(metaErr, os.ErrNotExist) {
		// Check for legacy charts-cache.json to perform one-time split migration.
		if _, statErr := os.Stat(legacyPath); statErr == nil {
			if err := s.migrateLegacyLocked(legacyPath); err != nil {
				return err
			}
			return nil
		}
		// Fresh empty cache.
		s.meta = Meta{SchemaVersion: MetaSchemaVersion}
		s.rawData = nil
		s.dataSHA256 = ""
		s.chartCount = 0
		s.summaries = make(map[string]ChartSummary)
		s.loaded = true
		return nil
	}
	if metaErr != nil {
		return fmt.Errorf("charts_cache_error: %w", metaErr)
	}

	meta, err := parseMeta(rawMeta)
	if err != nil {
		// Corrupt or schema-mismatched charts-meta.json (file itself was readable as a safe regular file):
		// replace with a clean empty metadata file so manual/automatic sync can rebuild instead of
		// remaining permanently bricked with charts_cache_error.
		freshMeta := Meta{SchemaVersion: MetaSchemaVersion}
		if saveErr := s.saveMetaFile(freshMeta); saveErr != nil {
			return fmt.Errorf("charts_cache_error: %w", saveErr)
		}
		s.applyLoadedLocked(freshMeta, nil, make(map[string]ChartSummary), 0, "")
		return nil
	}
	var rawData json.RawMessage
	var summaries map[string]ChartSummary
	var count int
	var sum string
	if meta.FetchedAt != nil {
		dataBytes, err := fsguard.ReadSafeRegularFile(dataPath, MaxChartBytes)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Valid charts-meta.json with missing charts-data.json: preserve cooldown/backoff
				// timestamps, clear FetchedAt, and mark loaded so sync can self-heal respecting cooldowns.
				meta.FetchedAt = nil
				_ = s.saveMetaFile(meta)
				s.applyLoadedLocked(meta, nil, make(map[string]ChartSummary), 0, "")
				return nil
			}
			// Preserve permission, lock, reparse-point, or hard-link errors explicitly.
			return fmt.Errorf("charts_cache_error: %w", err)
		}
		summaries, count, err = parseChartArray(dataBytes)
		if err != nil {
			// Valid charts-meta.json with corrupt charts-data.json: preserve cooldown/backoff
			// timestamps, clear FetchedAt, and allow cooldown-compliant resync self-healing.
			meta.FetchedAt = nil
			_ = s.saveMetaFile(meta)
			s.applyLoadedLocked(meta, nil, make(map[string]ChartSummary), 0, "")
			return nil
		}
		rawData = dataBytes
		sum = fsguard.SHA256Bytes(dataBytes)
	} else {
		summaries = make(map[string]ChartSummary)
	}

	s.applyLoadedLocked(meta, rawData, summaries, count, sum)
	return nil
}

func (s *Store) migrateLegacyLocked(legacyPath string) error {
	raw, err := fsguard.ReadSafeRegularFile(legacyPath, MaxLegacyCacheBytes)
	if err != nil {
		return fmt.Errorf("charts_cache_error: %w", err)
	}
	var obj map[string]json.RawMessage
	if err := fsguard.DecodeStrictJSON(raw, &obj); err != nil {
		return fmt.Errorf("charts_cache_error: %w", err)
	}
	var ver int
	if v, ok := obj["schemaVersion"]; !ok || json.Unmarshal(v, &ver) != nil || ver < 1 || ver > 3 {
		return errors.New("charts_cache_error: unsupported legacy schemaVersion")
	}
	meta := Meta{SchemaVersion: MetaSchemaVersion}
	if v, ok := obj["lastAttemptAt"]; ok && string(v) != "null" {
		var n int64
		if err := json.Unmarshal(v, &n); err != nil {
			return errors.New("charts_cache_error: invalid lastAttemptAt")
		}
		meta.LastAttemptAt = &n
	}
	if v, ok := obj["fetchedAt"]; ok && string(v) != "null" {
		var n int64
		if err := json.Unmarshal(v, &n); err != nil {
			return errors.New("charts_cache_error: invalid fetchedAt")
		}
		meta.FetchedAt = &n
	}
	if v, ok := obj["refreshError"]; ok && string(v) != "null" {
		var str string
		if err := json.Unmarshal(v, &str); err != nil {
			return errors.New("charts_cache_error: invalid refreshError")
		}
		meta.RefreshError = &str
	}
	if ver == 3 {
		if v, ok := obj["automaticFailureCount"]; ok {
			_ = json.Unmarshal(v, &meta.AutomaticFailureCount)
		}
		if v, ok := obj["automaticLastAttemptAt"]; ok && string(v) != "null" {
			var n int64
			if json.Unmarshal(v, &n) == nil {
				meta.AutomaticLastAttemptAt = &n
			}
		}
		if v, ok := obj["automaticNextAllowedAt"]; ok && string(v) != "null" {
			var n int64
			if json.Unmarshal(v, &n) == nil {
				meta.AutomaticNextAllowedAt = &n
			}
		}
		if v, ok := obj["automaticRefreshError"]; ok && string(v) != "null" {
			var str string
			if json.Unmarshal(v, &str) == nil {
				meta.AutomaticRefreshError = &str
			}
		}
		if v, ok := obj["automaticErrorCode"]; ok && string(v) != "null" {
			var str string
			if json.Unmarshal(v, &str) == nil {
				meta.AutomaticErrorCode = &str
			}
		}
	}

	var rawData json.RawMessage
	summaries := make(map[string]ChartSummary)
	count := 0
	sum := ""
	if v, ok := obj["data"]; ok && string(v) != "null" {
		if meta.FetchedAt == nil {
			return errors.New("charts_cache_error: legacy data present without fetchedAt")
		}
		var err error
		summaries, count, err = parseChartArray(v)
		if err != nil {
			return fmt.Errorf("charts_cache_error: %w", err)
		}
		rawData = bytes.Clone(v)
		sum = fsguard.SHA256Bytes(rawData)
	} else if meta.FetchedAt != nil {
		return errors.New("charts_cache_error: legacy fetchedAt present without data")
	}

	if err := validateMeta(meta); err != nil {
		return fmt.Errorf("charts_cache_error: %w", err)
	}
	if rawData != nil {
		if err := s.saveDataFile(rawData); err != nil {
			return fmt.Errorf("charts_cache_error: %w", err)
		}
	}
	if err := s.saveMetaFile(meta); err != nil {
		return fmt.Errorf("charts_cache_error: %w", err)
	}
	_ = os.Remove(legacyPath)
	s.applyLoadedLocked(meta, rawData, summaries, count, sum)
	return nil
}

func (s *Store) applyLoadedLocked(meta Meta, rawData json.RawMessage, summaries map[string]ChartSummary, count int, sum string) {
	now := s.nowFunc()
	nowMS := now.UnixMilli()

	// Clamp future timestamps / remaining cooldowns to guard against NTP clock rollbacks.
	clampedMeta := false
	if meta.FetchedAt != nil && *meta.FetchedAt > nowMS {
		clamped := nowMS
		meta.FetchedAt = &clamped
		clampedMeta = true
	}
	if meta.LastAttemptAt != nil {
		remMS := (*meta.LastAttemptAt + ManualCooldownMS) - nowMS
		if remMS > ManualCooldownMS {
			remMS = ManualCooldownMS
			clamped := nowMS
			meta.LastAttemptAt = &clamped
			clampedMeta = true
		}
		if remMS > 0 {
			until := now.Add(time.Duration(remMS) * time.Millisecond)
			if until.After(s.manualMonotonic) {
				s.manualMonotonic = until
			}
		}
	}
	if meta.AutomaticNextAllowedAt != nil {
		maxBackoff := AutomaticBackoffMS[len(AutomaticBackoffMS)-1]
		remMS := *meta.AutomaticNextAllowedAt - nowMS
		if remMS > maxBackoff {
			remMS = maxBackoff
			clamped := nowMS + maxBackoff
			meta.AutomaticNextAllowedAt = &clamped
			clampedMeta = true
		}
		if remMS > 0 {
			until := now.Add(time.Duration(remMS) * time.Millisecond)
			if until.After(s.autoMonotonic) {
				s.autoMonotonic = until
			}
		}
	}

	s.meta = meta
	s.rawData = rawData
	s.summaries = summaries
	s.chartCount = count
	s.dataSHA256 = sum
	s.loaded = true
	if clampedMeta {
		_ = s.saveMetaFile(meta)
	}
}

// Status returns a lock-free-friendly snapshot of the current catalog metadata and progress.
func (s *Store) Status() StatusSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.statusLocked(s.nowFunc())
}

func (s *Store) statusLocked(now time.Time) StatusSnapshot {
	nowMS := now.UnixMilli()
	hasData := s.meta.FetchedAt != nil && s.rawData != nil
	stale := !hasData || (nowMS >= *s.meta.FetchedAt+FreshIntervalMS)

	manualRem := s.manualRemainingMSLocked(now)
	autoRem := s.autoRemainingMSLocked(now)

	return StatusSnapshot{
		HasData:                    hasData,
		ChartCount:                 s.chartCount,
		Stale:                      stale,
		ServerNow:                  nowMS,
		LastAttemptAt:              cloneInt64Ptr(s.meta.LastAttemptAt),
		FetchedAt:                  cloneInt64Ptr(s.meta.FetchedAt),
		RefreshError:               cloneStrPtr(s.meta.RefreshError),
		RetryAfterSeconds:          ceilSeconds(manualRem),
		AutomaticFailureCount:      s.meta.AutomaticFailureCount,
		AutomaticLastAttemptAt:     cloneInt64Ptr(s.meta.AutomaticLastAttemptAt),
		AutomaticNextAllowedAt:     cloneInt64Ptr(s.meta.AutomaticNextAllowedAt),
		AutomaticRetryAfterSeconds: ceilSeconds(autoRem),
		AutomaticRefreshError:      cloneStrPtr(s.meta.AutomaticRefreshError),
		AutomaticErrorCode:         cloneStrPtr(s.meta.AutomaticErrorCode),
		Progress:                   s.progress,
	}
}

func (s *Store) manualRemainingMSLocked(now time.Time) int64 {
	nowMS := now.UnixMilli()
	var wallRem int64
	if s.meta.LastAttemptAt != nil {
		wallRem = (*s.meta.LastAttemptAt + ManualCooldownMS) - nowMS
		if wallRem > ManualCooldownMS {
			wallRem = ManualCooldownMS
		}
	}
	var monoRem int64
	if !s.manualMonotonic.IsZero() {
		monoRem = s.manualMonotonic.Sub(now).Milliseconds()
		if monoRem > ManualCooldownMS {
			monoRem = ManualCooldownMS
		}
	}
	return maxInt64(0, maxInt64(wallRem, monoRem))
}

func (s *Store) autoRemainingMSLocked(now time.Time) int64 {
	nowMS := now.UnixMilli()
	maxBackoff := AutomaticBackoffMS[len(AutomaticBackoffMS)-1]
	var wallRem int64
	if s.meta.AutomaticNextAllowedAt != nil {
		wallRem = *s.meta.AutomaticNextAllowedAt - nowMS
		if wallRem > maxBackoff {
			wallRem = maxBackoff
		}
	}
	var monoRem int64
	if !s.autoMonotonic.IsZero() {
		monoRem = s.autoMonotonic.Sub(now).Milliseconds()
		if monoRem > maxBackoff {
			monoRem = maxBackoff
		}
	}
	return maxInt64(0, maxInt64(wallRem, monoRem))
}

// RawData returns the cached JSON array of charts (or nil if not yet fetched).
func (s *Store) RawData() json.RawMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.rawData == nil {
		return nil
	}
	return bytes.Clone(s.rawData)
}

// Summaries returns a shallow copy of lowercase fileReference -> ChartSummary.
func (s *Store) Summaries() map[string]ChartSummary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]ChartSummary, len(s.summaries))
	for k, v := range s.summaries {
		out[k] = v
	}
	return out
}

// SyncManual executes a foreground manual catalog refresh enforcing the strict
// 10-minute booking cooldown protocol.
func (s *Store) SyncManual(ctx context.Context) SyncResult {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	s.mu.Lock()
	if !s.loaded {
		if err := s.loadLocked(); err != nil {
			st := s.statusLocked(s.nowFunc())
			s.mu.Unlock()
			return SyncResult{Outcome: "failed", ErrorCode: "charts_cache_error", ErrorMessage: err.Error(), Status: st}
		}
	}
	now := s.nowFunc()
	if s.manualRemainingMSLocked(now) > 0 {
		st := s.statusLocked(now)
		s.mu.Unlock()
		return SyncResult{Outcome: "cooldown", ErrorCode: "charts_cooldown", Status: st}
	}
	previous := cloneMeta(s.meta)
	prevManualMono := s.manualMonotonic
	s.mu.Unlock()

	// Step 1: Local writability preflight probe (writing unchanged previous meta without booking cooldown).
	if err := s.saveMetaFile(previous); err != nil {
		return SyncResult{
			Outcome:      "failed",
			ErrorCode:    "charts_cache_error",
			ErrorMessage: err.Error(),
			Status:       s.Status(),
		}
	}

	s.setProgress(Progress{InProgress: true, Channel: "manual", Phase: "connecting", ContentLength: -1})
	defer s.setProgress(Progress{InProgress: false, Channel: "", Phase: "idle", ContentLength: -1})

	// Step 2: Establish DNS + TCP + TLS BEFORE booking cooldown.
	conn, parsedURL, err := s.dialUpstream(ctx)
	if err != nil {
		return SyncResult{
			Outcome:      "failed",
			ErrorCode:    "charts_network_error",
			ErrorMessage: err.Error(),
			Status:       s.Status(),
		}
	}
	defer conn.Close()

	// Step 3: Immediately before sending HTTP bytes, atomically book the 10-minute cooldown.
	bookedAt := s.nowFunc()
	bookedMS := bookedAt.UnixMilli()
	inFlightErr := "A remote chart request did not finish."
	bookedMeta := cloneMeta(previous)
	bookedMeta.LastAttemptAt = &bookedMS
	bookedMeta.RefreshError = &inFlightErr
	if err := s.saveMetaFile(bookedMeta); err != nil {
		return SyncResult{
			Outcome:      "failed",
			ErrorCode:    "charts_cache_error",
			ErrorMessage: err.Error(),
			Status:       s.Status(),
		}
	}
	s.mu.Lock()
	s.meta = cloneMeta(bookedMeta)
	s.manualMonotonic = bookedAt.Add(ManualCooldownMS * time.Millisecond)
	s.mu.Unlock()

	// Step 4: Send POST /api/searchCharts over the established connection.
	rawData, summaries, count, fetchErrCode, fetchErr := s.exchangeCharts(ctx, conn, parsedURL, "manual")
	if fetchErr != nil {
		if fetchErrCode == "charts_access_denied" {
			// Explicit 401/403 releases manual cooldown ONLY if previous meta is safely restored.
			if restoreErr := s.saveMetaFile(previous); restoreErr == nil {
				s.mu.Lock()
				s.meta = cloneMeta(previous)
				s.manualMonotonic = prevManualMono
				st := s.statusLocked(s.nowFunc())
				s.mu.Unlock()
				return SyncResult{Outcome: "failed", ErrorCode: fetchErrCode, ErrorMessage: fetchErr.Error(), Status: st}
			}
		}
		errMsg := truncateErr(fetchErr.Error())
		failedMeta := cloneMeta(bookedMeta)
		failedMeta.RefreshError = &errMsg
		_ = s.saveMetaFile(failedMeta)
		s.mu.Lock()
		s.meta = failedMeta
		st := s.statusLocked(s.nowFunc())
		s.mu.Unlock()
		return SyncResult{Outcome: "failed", ErrorCode: fetchErrCode, ErrorMessage: errMsg, Status: st}
	}

	// Step 5: Atomically write charts-data.json first, then charts-meta.json, BEFORE publishing to memory.
	s.setProgress(Progress{InProgress: true, Channel: "manual", Phase: "saving", BytesReceived: int64(len(rawData)), ContentLength: int64(len(rawData))})
	if err := s.saveDataFile(rawData); err != nil {
		errMsg := truncateErr(err.Error())
		failedMeta := cloneMeta(bookedMeta)
		failedMeta.RefreshError = &errMsg
		_ = s.saveMetaFile(failedMeta)
		s.mu.Lock()
		s.meta = failedMeta
		st := s.statusLocked(s.nowFunc())
		s.mu.Unlock()
		return SyncResult{Outcome: "failed", ErrorCode: "charts_cache_error", ErrorMessage: errMsg, Status: st}
	}

	finishedMS := s.nowFunc().UnixMilli()
	newMeta := Meta{
		SchemaVersion: MetaSchemaVersion,
		LastAttemptAt: &bookedMS,
		FetchedAt:     &finishedMS,
		RefreshError:  nil,
		// Successful manual sync also resets automatic error/backoff state.
	}
	if err := s.saveMetaFile(newMeta); err != nil {
		errMsg := truncateErr(err.Error())
		failedMeta := cloneMeta(bookedMeta)
		failedMeta.RefreshError = &errMsg
		_ = s.saveMetaFile(failedMeta)
		s.mu.Lock()
		s.meta = failedMeta
		st := s.statusLocked(s.nowFunc())
		s.mu.Unlock()
		return SyncResult{Outcome: "failed", ErrorCode: "charts_cache_error", ErrorMessage: errMsg, Status: st}
	}

	newSum := fsguard.SHA256Bytes(rawData)
	s.mu.Lock()
	changed := newSum != s.dataSHA256
	s.meta = newMeta
	s.rawData = rawData
	s.summaries = summaries
	s.chartCount = count
	s.dataSHA256 = newSum
	s.autoMonotonic = time.Time{}
	st := s.statusLocked(s.nowFunc())
	s.mu.Unlock()

	outcome := "unchanged"
	if changed {
		outcome = "updated"
	}
	return SyncResult{Outcome: outcome, Changed: changed, Status: st}
}

// SyncAutomatic runs the background 12-hour sync channel with persistent exponential
// backoff (5m, 15m, 1h, 6h) and afterInstall 10-minute coalescing. Never writes manual cooldown
// and never bypasses an active manual cooldown.
func (s *Store) SyncAutomatic(ctx context.Context, afterInstall bool) SyncResult {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	s.mu.Lock()
	if !s.loaded {
		if err := s.loadLocked(); err != nil {
			st := s.statusLocked(s.nowFunc())
			s.mu.Unlock()
			return SyncResult{Outcome: "failed", ErrorCode: "charts_cache_error", ErrorMessage: err.Error(), Status: st}
		}
	}
	now := s.nowFunc()
	nowMS := now.UnixMilli()
	hasData := s.meta.FetchedAt != nil && s.rawData != nil
	stale := !hasData || (nowMS >= *s.meta.FetchedAt+FreshIntervalMS)

	if !afterInstall && !stale {
		st := s.statusLocked(now)
		s.mu.Unlock()
		return SyncResult{Outcome: "fresh", Status: st}
	}
	if s.manualRemainingMSLocked(now) > 0 {
		st := s.statusLocked(now)
		s.mu.Unlock()
		return SyncResult{Outcome: "manual_cooldown", Status: st}
	}
	// afterInstall coalescing: max(automaticNextAllowedAt, fetchedAt + 10m).
	if afterInstall && s.meta.FetchedAt != nil {
		nextAllowed := *s.meta.FetchedAt + AfterInstallMinMS
		if s.meta.AutomaticNextAllowedAt != nil && *s.meta.AutomaticNextAllowedAt > nextAllowed {
			nextAllowed = *s.meta.AutomaticNextAllowedAt
		}
		if nextAllowed > nowMS {
			st := s.statusLocked(now)
			st.AutomaticNextAllowedAt = &nextAllowed
			st.AutomaticRetryAfterSeconds = ceilSeconds(nextAllowed - nowMS)
			s.mu.Unlock()
			return SyncResult{Outcome: "backoff", Status: st}
		}
	}
	if s.autoRemainingMSLocked(now) > 0 {
		st := s.statusLocked(now)
		s.mu.Unlock()
		return SyncResult{Outcome: "backoff", Status: st}
	}
	previous := cloneMeta(s.meta)
	s.mu.Unlock()

	// Local writability probe.
	if err := s.saveMetaFile(previous); err != nil {
		return SyncResult{Outcome: "failed", ErrorCode: "charts_cache_error", ErrorMessage: err.Error(), Status: s.Status()}
	}

	// Book automatic backoff before connecting (auto failures always retain backoff).
	startedAt := s.nowFunc()
	startedMS := startedAt.UnixMilli()
	failures := previous.AutomaticFailureCount + 1
	if failures > len(AutomaticBackoffMS) {
		failures = len(AutomaticBackoffMS)
	}
	delayMS := AutomaticBackoffMS[failures-1]
	nextAllowedMS := startedMS + delayMS
	inFlightCode := "charts_response_incomplete"
	inFlightErr := "An automatic chart sync did not finish."
	bookedMeta := cloneMeta(previous)
	bookedMeta.AutomaticFailureCount = failures
	bookedMeta.AutomaticLastAttemptAt = &startedMS
	bookedMeta.AutomaticNextAllowedAt = &nextAllowedMS
	bookedMeta.AutomaticRefreshError = &inFlightErr
	bookedMeta.AutomaticErrorCode = &inFlightCode
	if err := s.saveMetaFile(bookedMeta); err != nil {
		return SyncResult{Outcome: "failed", ErrorCode: "charts_cache_error", ErrorMessage: err.Error(), Status: s.Status()}
	}
	s.mu.Lock()
	s.meta = cloneMeta(bookedMeta)
	s.autoMonotonic = startedAt.Add(time.Duration(delayMS) * time.Millisecond)
	s.mu.Unlock()

	s.setProgress(Progress{InProgress: true, Channel: "automatic", Phase: "connecting", ContentLength: -1})
	defer s.setProgress(Progress{InProgress: false, Channel: "", Phase: "idle", ContentLength: -1})

	conn, parsedURL, err := s.dialUpstream(ctx)
	if err != nil {
		return s.recordAutoFailure(bookedMeta, "charts_network_error", err.Error())
	}
	defer conn.Close()

	rawData, summaries, count, fetchErrCode, fetchErr := s.exchangeCharts(ctx, conn, parsedURL, "automatic")
	if fetchErr != nil {
		return s.recordAutoFailure(bookedMeta, fetchErrCode, fetchErr.Error())
	}

	s.setProgress(Progress{InProgress: true, Channel: "automatic", Phase: "saving", BytesReceived: int64(len(rawData)), ContentLength: int64(len(rawData))})
	if err := s.saveDataFile(rawData); err != nil {
		return s.recordAutoFailure(bookedMeta, "charts_cache_error", err.Error())
	}

	finishedMS := s.nowFunc().UnixMilli()
	newMeta := Meta{
		SchemaVersion: MetaSchemaVersion,
		LastAttemptAt: cloneInt64Ptr(previous.LastAttemptAt),
		FetchedAt:     &finishedMS,
		RefreshError:  nil,
	}
	if err := s.saveMetaFile(newMeta); err != nil {
		return s.recordAutoFailure(bookedMeta, "charts_cache_error", err.Error())
	}

	newSum := fsguard.SHA256Bytes(rawData)
	s.mu.Lock()
	changed := newSum != s.dataSHA256
	s.meta = newMeta
	s.rawData = rawData
	s.summaries = summaries
	s.chartCount = count
	s.dataSHA256 = newSum
	s.autoMonotonic = time.Time{}
	st := s.statusLocked(s.nowFunc())
	s.mu.Unlock()

	outcome := "unchanged"
	if changed {
		outcome = "updated"
	}
	return SyncResult{Outcome: outcome, Changed: changed, Status: st}
}

func (s *Store) recordAutoFailure(bookedMeta Meta, code, msg string) SyncResult {
	m := truncateErr(msg)
	c := code
	failedMeta := cloneMeta(bookedMeta)
	failedMeta.AutomaticRefreshError = &m
	failedMeta.AutomaticErrorCode = &c
	_ = s.saveMetaFile(failedMeta)
	s.mu.Lock()
	s.meta = failedMeta
	st := s.statusLocked(s.nowFunc())
	s.mu.Unlock()
	return SyncResult{Outcome: "failed", ErrorCode: code, ErrorMessage: m, Status: st}
}

func (s *Store) dialUpstream(ctx context.Context) (net.Conn, *url.URL, error) {
	u, err := url.Parse(s.endpoint)
	if err != nil {
		return nil, nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, ConnectTimeout)
	defer cancel()
	conn, err := winutil.DialThroughSystemProxy(dialCtx, u, s.tlsConfig)
	if err != nil {
		return nil, nil, err
	}
	return conn, u, nil
}

func (s *Store) exchangeCharts(ctx context.Context, conn net.Conn, u *url.URL, channel string) (json.RawMessage, map[string]ChartSummary, int, string, error) {
	const reqBody = `{"searchQuery":"","diffEasy":true,"diffNormal":true,"diffHard":true,"diffExpert":true,"diffXD":true,"diffRemiXD":true,"diffRatingFrom":0,"diffRatingTo":999,"showExplicit":true}`

	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(reqBody))
	if err != nil {
		return nil, nil, 0, "charts_network_error", err
	}
	req.Host = u.Host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Connection", "close")
	req.Header.Set("User-Agent", version.UserAgent())

	headerDeadline := time.Now().Add(HeaderTimeout)
	_ = conn.SetDeadline(headerDeadline)
	if err := ctx.Err(); err != nil {
		_ = conn.SetDeadline(time.Now())
		return nil, nil, 0, "charts_request_timeout", err
	}
	if err := req.Write(conn); err != nil {
		if ctx.Err() != nil || isTimeoutErr(err) {
			return nil, nil, 0, "charts_request_timeout", err
		}
		return nil, nil, 0, "charts_response_incomplete", err
	}

	br := bufio.NewReaderSize(conn, 64*1024)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		if ctx.Err() != nil || isTimeoutErr(err) {
			return nil, nil, 0, "charts_request_timeout", err
		}
		return nil, nil, 0, "charts_response_incomplete", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, nil, 0, classifyHTTPStatus(resp.StatusCode), fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}

	var expectedLen int64 = -1
	if clHeader := strings.TrimSpace(resp.Header.Get("Content-Length")); clHeader != "" {
		n, err := strconv.ParseInt(clHeader, 10, 64)
		if err != nil || n < 0 {
			return nil, nil, 0, "charts_invalid_response", errors.New("invalid Content-Length header")
		}
		if n > MaxChartBytes {
			return nil, nil, 0, "charts_response_too_large", errors.New("Content-Length exceeds 32 MiB")
		}
		expectedLen = n
	}

	s.setProgress(Progress{InProgress: true, Channel: channel, Phase: "receiving", BytesReceived: 0, ContentLength: expectedLen})

	bodyDeadline := time.Now().Add(BodyDeadline)
	var wireBuf bytes.Buffer
	chunk := make([]byte, 64*1024)
	var wireReceived int64
	var lastProgressEmit time.Time
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, 0, "charts_remote_timeout", err
		}
		remaining := time.Until(bodyDeadline)
		if remaining <= 0 {
			return nil, nil, 0, "charts_remote_timeout", errors.New("catalog transfer deadline exceeded")
		}
		stepTimeout := HeaderTimeout
		if remaining < stepTimeout {
			stepTimeout = remaining
		}
		_ = conn.SetReadDeadline(time.Now().Add(stepTimeout))
		if err := ctx.Err(); err != nil {
			_ = conn.SetDeadline(time.Now())
			return nil, nil, 0, "charts_remote_timeout", err
		}
		n, readErr := resp.Body.Read(chunk)
		if n > 0 {
			wireReceived += int64(n)
			if wireReceived > MaxChartBytes {
				return nil, nil, 0, "charts_response_too_large", errors.New("response exceeds 32 MiB limit")
			}
			wireBuf.Write(chunk[:n])
			now := time.Now()
			if lastProgressEmit.IsZero() || now.Sub(lastProgressEmit) >= 100*time.Millisecond {
				lastProgressEmit = now
				s.setProgress(Progress{InProgress: true, Channel: channel, Phase: "receiving", BytesReceived: wireReceived, ContentLength: expectedLen})
			}
		}
		if readErr == io.EOF {
			s.setProgress(Progress{InProgress: true, Channel: channel, Phase: "receiving", BytesReceived: wireReceived, ContentLength: expectedLen})
			break
		}
		if readErr != nil {
			if isTimeoutErr(readErr) {
				return nil, nil, 0, "charts_remote_timeout", readErr
			}
			return nil, nil, 0, "charts_response_incomplete", readErr
		}
	}
	if expectedLen >= 0 && wireReceived != expectedLen {
		return nil, nil, 0, "charts_response_incomplete", errors.New("truncated catalog response")
	}

	payload := wireBuf.Bytes()
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			return nil, nil, 0, "charts_invalid_response", err
		}
		defer gz.Close()
		unpacked, err := io.ReadAll(io.LimitReader(gz, MaxChartBytes+1))
		if err != nil {
			return nil, nil, 0, "charts_invalid_response", err
		}
		if len(unpacked) > MaxChartBytes {
			return nil, nil, 0, "charts_response_too_large", errors.New("decompressed catalog exceeds 32 MiB limit")
		}
		payload = unpacked
	}

	var envelope struct {
		Status int             `json:"status"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return nil, nil, 0, "charts_invalid_response", err
	}
	if envelope.Status != 200 || len(envelope.Data) == 0 {
		return nil, nil, 0, "charts_invalid_response", fmt.Errorf("unexpected API status %d", envelope.Status)
	}
	summaries, count, err := parseChartArray(envelope.Data)
	if err != nil {
		return nil, nil, 0, "charts_invalid_response", err
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, envelope.Data); err != nil {
		return nil, nil, 0, "charts_invalid_response", err
	}
	compacted.WriteByte('\n')
	if compacted.Len() > MaxChartBytes {
		return nil, nil, 0, "charts_response_too_large", errors.New("compacted catalog exceeds 32 MiB")
	}
	return compacted.Bytes(), summaries, count, "", nil
}

func classifyHTTPStatus(status int) string {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "charts_access_denied"
	case status == http.StatusTooManyRequests:
		return "charts_rate_limited"
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return "charts_request_timeout"
	case status >= 500:
		return "charts_server_error"
	default:
		return "charts_request_rejected"
	}
}

func isTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func parseChartArray(raw []byte) (map[string]ChartSummary, int, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, 0, err
	}
	summaries := make(map[string]ChartSummary, len(items))
	validObjects := 0
	for _, item := range items {
		trimmed := bytes.TrimSpace(item)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var cs ChartSummary
		if err := json.Unmarshal(trimmed, &cs); err != nil {
			continue
		}
		validObjects++
		if cs.FileReference != "" {
			summaries[strings.ToLower(cs.FileReference)] = cs
		}
	}
	if len(items) > 0 && validObjects == 0 {
		return nil, 0, errors.New("catalog array contains no valid chart objects")
	}
	return summaries, validObjects, nil
}

func parseMeta(raw []byte) (Meta, error) {
	var meta Meta
	if err := fsguard.DecodeStrictJSON(raw, &meta); err != nil {
		return Meta{}, err
	}
	if err := validateMeta(meta); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

func validateMeta(m Meta) error {
	if m.SchemaVersion != MetaSchemaVersion {
		return fmt.Errorf("unexpected meta schemaVersion %d", m.SchemaVersion)
	}
	if m.AutomaticFailureCount < 0 || m.AutomaticFailureCount > len(AutomaticBackoffMS) {
		return errors.New("automaticFailureCount out of range")
	}
	if (m.AutomaticFailureCount == 0) != (m.AutomaticNextAllowedAt == nil) {
		return errors.New("automatic backoff invariant violation")
	}
	if m.AutomaticFailureCount > 0 {
		if m.AutomaticLastAttemptAt == nil || *m.AutomaticNextAllowedAt < *m.AutomaticLastAttemptAt {
			return errors.New("automatic timestamps inconsistent")
		}
	}
	if m.RefreshError != nil && len(*m.RefreshError) > 512 {
		return errors.New("refreshError too long")
	}
	if m.AutomaticRefreshError != nil && len(*m.AutomaticRefreshError) > 512 {
		return errors.New("automaticRefreshError too long")
	}
	if m.AutomaticErrorCode != nil && !reErrorCode.MatchString(*m.AutomaticErrorCode) {
		return errors.New("invalid automaticErrorCode")
	}
	return nil
}

func (s *Store) saveMetaFile(meta Meta) error {
	raw, err := fsguard.MarshalCompactJSON(meta)
	if err != nil {
		return err
	}
	if len(raw) > MaxMetaBytes {
		return errors.New("meta exceeds limit")
	}
	return fsguard.AtomicWriteFile(filepath.Join(s.stateDir, MetaFileName), raw, s.tempDir)
}

func (s *Store) saveDataFile(raw []byte) error {
	if len(raw) > MaxChartBytes {
		return errors.New("data exceeds 32 MiB")
	}
	return fsguard.AtomicWriteFile(filepath.Join(s.stateDir, DataFileName), raw, s.tempDir)
}

func (s *Store) setProgress(p Progress) {
	s.mu.Lock()
	s.progress = p
	cb := s.onProgress
	s.mu.Unlock()
	if cb != nil {
		cb(p)
	}
}

func cloneMeta(m Meta) Meta {
	return Meta{
		SchemaVersion:          m.SchemaVersion,
		LastAttemptAt:          cloneInt64Ptr(m.LastAttemptAt),
		FetchedAt:              cloneInt64Ptr(m.FetchedAt),
		RefreshError:           cloneStrPtr(m.RefreshError),
		AutomaticFailureCount:  m.AutomaticFailureCount,
		AutomaticLastAttemptAt: cloneInt64Ptr(m.AutomaticLastAttemptAt),
		AutomaticNextAllowedAt: cloneInt64Ptr(m.AutomaticNextAllowedAt),
		AutomaticRefreshError:  cloneStrPtr(m.AutomaticRefreshError),
		AutomaticErrorCode:     cloneStrPtr(m.AutomaticErrorCode),
	}
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneStrPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func ceilSeconds(ms int64) int64 {
	if ms <= 0 {
		return 0
	}
	return int64(math.Ceil(float64(ms) / 1000.0))
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func truncateErr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 500 {
		return s
	}
	cut := 0
	for i := range s {
		if i > 500 {
			break
		}
		cut = i
	}
	return s[:cut]
}
