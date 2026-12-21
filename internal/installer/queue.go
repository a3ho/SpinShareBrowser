package installer

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/version"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
)

// JobCallback is invoked whenever a job changes state or progress.
type JobCallback func(JobSnapshot)

// CompleteCallback is invoked when a chart finishes installing cleanly.
type CompleteCallback func(songID int64, fileReference, installedHash string)

// ManagerOptions customizes download endpoints, HTTP transport, or limits (for tests).
type ManagerOptions struct {
	DownloadURLFmt   string
	HTTPClient       *http.Client
	AllowLocalHTTP   bool // test-only: allow httptest loopback servers
	Limits           InstallLimits
	OnJobUpdate      JobCallback
	OnInstallSuccess CompleteCallback
}

type readyArchive struct {
	jobID       string
	songID      int64
	targetDir   string
	archivePath string
}

type jobRecord struct {
	snap      JobSnapshot
	targetDir string
	reqID     string
}

// Manager coordinates bounded download/install workers, serial file replacement,
// idempotent requestId deduplication, deletion mutual exclusion, and graceful shutdown.
type Manager struct {
	cfgStore       *config.Store
	downloadURLFmt string
	httpClient     *http.Client
	allowLocalHTTP bool
	limits         InstallLimits
	onJobUpdate    JobCallback
	onSuccess      CompleteCallback

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// Lock ordering hierarchy (acyclic): deleteMu -> fsMu -> mu.
	// fsMu serializes directory-mutating 2PC transactions (InstallZipArchive, DeleteExactChart,
	// RecoverInstallation) under write lock while allowing concurrent read-only checks/indexing under read lock.
	deleteMu sync.Mutex
	fsMu     sync.RWMutex

	// Mutex protecting queue state; NEVER held during network or disk I/O or callbacks.
	mu                sync.Mutex
	exiting           bool
	deleting          bool
	seq               uint64
	eventQueue        []JobSnapshot
	flushingEvents    bool
	jobs              map[string]*jobRecord // jobID -> record
	jobOrder          []string              // FIFO insertion order
	activeBySong      map[int64]string      // songID -> active jobID
	requestToJob      map[string]string     // requestId -> jobID
	acceptedRequests  map[string]int64      // requestId -> songID (bounded FIFO)
	acceptedOrder     []string
	maxRequestHistory int

	hashCache     *srtbHashCache
	downloadCh    chan string
	prefetchSlots chan struct{}
	installCh     chan readyArchive
}

// NewManager creates and starts the background download (2) and serial install (1) workers.
func NewManager(cfgStore *config.Store, opts ManagerOptions) *Manager {
	urlFmt := opts.DownloadURLFmt
	if urlFmt == "" {
		urlFmt = DefaultDownloadURLFmt
	}
	lim := opts.Limits
	if lim.MaxArchiveBytes <= 0 {
		lim = DefaultLimits()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		cfgStore:         cfgStore,
		downloadURLFmt:   urlFmt,
		allowLocalHTTP:   opts.AllowLocalHTTP,
		limits:           lim,
		onJobUpdate:      opts.OnJobUpdate,
		onSuccess:        opts.OnInstallSuccess,
		ctx:              ctx,
		cancel:           cancel,
		jobs:              make(map[string]*jobRecord),
		activeBySong:      make(map[int64]string),
		requestToJob:      make(map[string]string),
		acceptedRequests:  make(map[string]int64),
		maxRequestHistory: MaxRequestHistory,
		hashCache:         newSRTBHashCache(IndexMaxEntries * 2),
		downloadCh:        make(chan string, MaxActiveJobs),
		prefetchSlots:     make(chan struct{}, MaxReadyArchives),
		installCh:         make(chan readyArchive, MaxReadyArchives),
	}
	if opts.HTTPClient != nil {
		m.httpClient = opts.HTTPClient
	} else {
		m.httpClient = m.defaultHTTPClient()
	}

	for i := 0; i < DownloadWorkers; i++ {
		m.wg.Add(1)
		go m.downloadWorker()
	}
	m.wg.Add(1)
	go m.installWorker()
	return m
}

func (m *Manager) defaultHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: winutil.SystemProxyURL,
		DialContext: (&net.Dialer{
			Timeout:   DownloadConnectTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   DownloadConnectTimeout,
		ResponseHeaderTimeout: DownloadConnectTimeout,
		MaxConnsPerHost:       4,
	}
	return &http.Client{
		Transport:     transport,
		CheckRedirect: m.checkRedirect,
	}
}

func (m *Manager) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > MaxRedirects {
		return newErr("too_many_redirects", "too many redirects while downloading chart", nil)
	}
	if err := m.validateDownloadURL(req.URL); err != nil {
		return err
	}
	// Preserve User-Agent across allowlisted CDN hops.
	req.Header.Set("User-Agent", version.UserAgent())
	return nil
}

func (m *Manager) validateDownloadURL(u *url.URL) error {
	if u == nil {
		return newErr("disallowed_redirect", "empty redirect URL", nil)
	}
	if u.User != nil {
		return newErr("disallowed_redirect", "credentials in download URL are forbidden", nil)
	}
	if m.allowLocalHTTP && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost") {
		return nil
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return newErr("disallowed_redirect", "download URL must use HTTPS", nil)
	}
	host := strings.ToLower(u.Hostname())
	if host != "spinsha.re" && host != "spinshare.b-cdn.net" {
		return newErr("disallowed_redirect", "download redirect host not allowlisted: "+host, nil)
	}
	if p := u.Port(); p != "" && p != "443" {
		return newErr("disallowed_redirect", "download redirect port must be 443", nil)
	}
	return nil
}

// Close stops accepting new jobs, waits for workers, and drains any unconsumed staged archives.
func (m *Manager) Close() {
	m.BeginExit()
	m.cancel()
	m.wg.Wait()
	for {
		select {
		case item := <-m.installCh:
			if item.archivePath != "" {
				_ = os.Remove(item.archivePath)
			}
			select {
			case <-m.prefetchSlots:
			default:
			}
			m.failJob(item.jobID, newErr("shutting_down", "cancelled during exit", nil))
		default:
			m.flushEvents()
			return
		}
	}
}

// BeginExit marks the manager as exiting (no new jobs accepted; active jobs finish normally).
func (m *Manager) BeginExit() {
	m.mu.Lock()
	m.exiting = true
	m.mu.Unlock()
}

// TryBeginExitIfIdle atomically verifies that zero install jobs are active and no
// chart deletion is in progress, transitioning the manager into exiting state if idle.
// If any job or deletion is active, returns (active >= 1, false) without changing exiting state.
func (m *Manager) TryBeginExitIfIdle() (active int, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, r := range m.jobs {
		if r.snap.State.IsActive() {
			count++
		}
	}
	if m.deleting {
		count++
	}
	if count > 0 {
		return count, false
	}
	m.exiting = true
	return 0, true
}

// ActiveCount returns the number of currently active install jobs plus any active deletion.
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, r := range m.jobs {
		if r.snap.State.IsActive() {
			count++
		}
	}
	if m.deleting {
		count++
	}
	return count
}

// Activity returns a snapshot of active and recent jobs for UI display.
func (m *Manager) Activity() ActivitySnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	active := 0
	list := make([]JobSnapshot, 0, len(m.jobOrder))
	for i := len(m.jobOrder) - 1; i >= 0; i-- {
		r := m.jobs[m.jobOrder[i]]
		if r == nil {
			continue
		}
		if r.snap.State.IsActive() {
			active++
		}
		list = append(list, r.snap)
	}
	return ActivitySnapshot{ActiveJobs: active, Exiting: m.exiting, Jobs: list}
}

// GetJob returns a single job snapshot by ID.
func (m *Manager) GetJob(jobID string) (JobSnapshot, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.jobs[jobID]
	if !ok {
		return JobSnapshot{}, false
	}
	return r.snap, true
}

// Submit queues a chart download & 2PC install. Enforces settingsRevision,
// installDirectoryConfirmed, bounded queue (128 active / 256 stored), and requestId idempotency.
func (m *Manager) Submit(songID int64, title, requestID, settingsRevision string) (JobSnapshot, error) {
	if songID < 1 || songID > 9007199254740991 {
		return JobSnapshot{}, newErr("invalid_song_id", "songId out of valid range", nil)
	}
	if !fsguard.IsHex32(requestID) {
		return JobSnapshot{}, newErr("invalid_request_id", "requestId must be 32 lowercase hex chars", nil)
	}
	if !fsguard.IsHex32(settingsRevision) {
		return JobSnapshot{}, newErr("invalid_revision", "missing or invalid settingsRevision", nil)
	}

	cfg := m.cfgStore.Snapshot()
	if cfg.Revision != settingsRevision {
		return JobSnapshot{}, newErr("settings_changed", "settings changed; refresh and retry", config.ErrSettingsChanged)
	}
	if !cfg.InstallDirectoryConfirmed {
		return JobSnapshot{}, newErr("directory_confirmation_required", "confirm the install directory before installing", config.ErrConfirmRequired)
	}
	targetDir, err := m.cfgStore.ValidateTarget(m.cfgStore.TargetDir())
	if err != nil {
		return JobSnapshot{}, newErr("invalid_directory", err.Error(), err)
	}

	m.mu.Lock()

	if m.exiting {
		m.mu.Unlock()
		return JobSnapshot{}, newErr("shutting_down", "application is exiting", nil)
	}
	if m.deleting {
		m.mu.Unlock()
		return JobSnapshot{}, newErr("deletion_active", "wait for chart deletion to finish", nil)
	}

	// Idempotent requestId lookup.
	if prevSong, seen := m.acceptedRequests[requestID]; seen {
		if prevSong != songID {
			m.mu.Unlock()
			return JobSnapshot{}, newErr("request_conflict", "requestId was already used for another chart", nil)
		}
		if jid, ok := m.requestToJob[requestID]; ok {
			if rec, ok := m.jobs[jid]; ok {
				snap := rec.snap
				m.mu.Unlock()
				return snap, nil
			}
		}
		m.mu.Unlock()
		return JobSnapshot{}, newErr("request_expired", "previous job result has been evicted", nil)
	}

	// Deduplicate concurrent submissions for the same active songId.
	if existingID, active := m.activeBySong[songID]; active {
		if rec, ok := m.jobs[existingID]; ok && rec.snap.State.IsActive() {
			m.recordRequestLocked(requestID, songID, existingID)
			snap := rec.snap
			m.mu.Unlock()
			return snap, nil
		}
	}

	activeCount := 0
	for _, r := range m.jobs {
		if r.snap.State.IsActive() {
			activeCount++
		}
	}
	if activeCount >= MaxActiveJobs {
		m.mu.Unlock()
		return JobSnapshot{}, newErr("queue_full", "install queue is full (max 128 active jobs)", nil)
	}

	jobID, err := fsguard.RandomHex(16)
	if err != nil {
		m.mu.Unlock()
		return JobSnapshot{}, newErr("io_error", err.Error(), err)
	}
	m.recordRequestLocked(requestID, songID, jobID)

	nowMS := time.Now().UnixMilli()
	m.seq++
	rec := &jobRecord{
		targetDir: targetDir,
		reqID:     requestID,
		snap: JobSnapshot{
			ID:          jobID,
			Seq:         m.seq,
			SongID:      songID,
			Title:       title,
			State:       JobQueued,
			TotalBytes:  -1,
			CreatedAtMS: nowMS,
			UpdatedAtMS: nowMS,
		},
	}
	m.jobs[jobID] = rec
	m.jobOrder = append(m.jobOrder, jobID)
	m.activeBySong[songID] = jobID
	m.evictCompletedLocked()

	snap := rec.snap
	m.enqueueEventLocked(snap)
	m.downloadCh <- jobID
	m.mu.Unlock()

	m.flushEvents()
	return snap, nil
}

func (m *Manager) recordRequestLocked(requestID string, songID int64, jobID string) {
	limit := m.maxRequestHistory
	if limit <= 0 {
		limit = MaxRequestHistory
	}
	for len(m.acceptedRequests) >= limit && len(m.acceptedOrder) > 0 {
		oldest := m.acceptedOrder[0]
		m.acceptedOrder[0] = ""
		m.acceptedOrder = m.acceptedOrder[1:]
		delete(m.acceptedRequests, oldest)
		delete(m.requestToJob, oldest)
	}
	if cap(m.acceptedOrder) > limit*2 && len(m.acceptedOrder) < limit {
		compacted := make([]string, len(m.acceptedOrder), limit)
		copy(compacted, m.acceptedOrder)
		m.acceptedOrder = compacted
	}
	m.acceptedRequests[requestID] = songID
	m.acceptedOrder = append(m.acceptedOrder, requestID)
	m.requestToJob[requestID] = jobID
}

func (m *Manager) evictCompletedLocked() {
	if len(m.jobOrder) <= MaxStoredJobs {
		return
	}
	keep := make([]string, 0, len(m.jobOrder))
	excess := len(m.jobOrder) - MaxStoredJobs
	for _, jid := range m.jobOrder {
		r := m.jobs[jid]
		if excess > 0 && r != nil && !r.snap.State.IsActive() {
			delete(m.jobs, jid)
			for req, mapped := range m.requestToJob {
				if mapped == jid {
					delete(m.requestToJob, req)
				}
			}
			excess--
			continue
		}
		keep = append(keep, jid)
	}
	m.jobOrder = keep
}

func (m *Manager) snapshotActiveSongs() (map[int64]bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	activeSongs := make(map[int64]bool, len(m.activeBySong))
	for sid, jid := range m.activeBySong {
		if r := m.jobs[jid]; r != nil && r.snap.State.IsActive() {
			activeSongs[sid] = true
		}
	}
	return activeSongs, m.deleting
}

// CheckInstallations performs targeted local verification for 1..30 charts.
// When no installation or deletion is active, runs recovery + verification under fsMu write lock;
// when an install or deletion is active, acquires fsMu read lock, skips recovery, and performs
// read-only hash verification for non-active songIDs only.
func (m *Manager) CheckInstallations(expectedRevision string, charts []ChartCheckRequest) ([]ChartCheckResult, error) {
	if !fsguard.IsHex32(expectedRevision) {
		return nil, newErr("invalid_revision", "invalid expectedRevision", nil)
	}
	if m.cfgStore.Revision() != expectedRevision {
		return nil, newErr("settings_changed", "settings revision mismatch", config.ErrSettingsChanged)
	}
	targetDir, err := m.cfgStore.ValidateTarget(m.cfgStore.TargetDir())
	if err != nil {
		return nil, newErr("invalid_directory", err.Error(), err)
	}

	activeSongs, deleting := m.snapshotActiveSongs()
	if len(activeSongs) == 0 && !deleting {
		m.fsMu.Lock()
		activeSongs, deleting = m.snapshotActiveSongs()
		if len(activeSongs) == 0 && !deleting {
			res, err := checkCharts(targetDir, charts, activeSongs, true, m.hashCache)
			m.fsMu.Unlock()
			return res, err
		}
		m.fsMu.Unlock()
	}

	m.fsMu.RLock()
	defer m.fsMu.RUnlock()
	activeSongs, _ = m.snapshotActiveSongs()
	return checkCharts(targetDir, charts, activeSongs, false, m.hashCache)
}

// IndexInstallations enumerates all local .srtb charts in one pass. Requires no active installs.
// Recovers any interrupted 2PC transaction under fsMu write lock first, then scans under fsMu read lock.
func (m *Manager) IndexInstallations(expectedRevision string) (IndexResponse, error) {
	if !fsguard.IsHex32(expectedRevision) {
		return IndexResponse{}, newErr("invalid_revision", "invalid expectedRevision", nil)
	}
	if m.cfgStore.Revision() != expectedRevision {
		return IndexResponse{}, newErr("settings_changed", "settings revision mismatch", config.ErrSettingsChanged)
	}
	if m.ActiveCount() > 0 {
		return IndexResponse{}, newErr("installer_busy", "cannot index while installations are active", nil)
	}
	targetDir, err := m.cfgStore.ValidateTarget(m.cfgStore.TargetDir())
	if err != nil {
		return IndexResponse{}, newErr("invalid_directory", err.Error(), err)
	}

	txPath := filepath.Join(targetDir, TransactionFileName)
	for attempt := 0; attempt < 2; attempt++ {
		if _, statErr := os.Lstat(txPath); statErr == nil || !os.IsNotExist(statErr) {
			m.fsMu.Lock()
			if m.ActiveCount() > 0 {
				m.fsMu.Unlock()
				return IndexResponse{}, newErr("installer_busy", "cannot index while installations are active", nil)
			}
			recErr := RecoverInstallation(targetDir)
			m.fsMu.Unlock()
			if recErr != nil {
				return IndexResponse{}, recErr
			}
		}

		m.fsMu.RLock()
		if m.ActiveCount() > 0 {
			m.fsMu.RUnlock()
			return IndexResponse{}, newErr("installer_busy", "cannot index while installations are active", nil)
		}
		// If a transaction file appeared between recovery and RLock, retry write-locked recovery once.
		if _, statErr := os.Lstat(txPath); statErr == nil && attempt == 0 {
			m.fsMu.RUnlock()
			continue
		}
		list, err := indexDirectory(targetDir, false, m.hashCache)
		m.fsMu.RUnlock()
		if err != nil {
			return IndexResponse{}, err
		}
		return IndexResponse{SettingsRevision: expectedRevision, Installations: list}, nil
	}
	return IndexResponse{}, newErr("installer_busy", "cannot index while installations are active", nil)
}

// DeleteChart deletes an exact-hash-matched chart serially, mutually exclusive with active installs.
func (m *Manager) DeleteChart(expectedRevision string, songID int64, fileReference, updateHash string) (DeleteResult, error) {
	if !fsguard.IsHex32(expectedRevision) {
		return DeleteResult{}, newErr("invalid_revision", "invalid expectedRevision", nil)
	}
	m.deleteMu.Lock()
	defer m.deleteMu.Unlock()

	if m.cfgStore.Revision() != expectedRevision {
		return DeleteResult{}, newErr("settings_changed", "settings revision mismatch", config.ErrSettingsChanged)
	}

	m.fsMu.Lock()
	defer m.fsMu.Unlock()

	m.mu.Lock()
	if m.exiting {
		m.mu.Unlock()
		return DeleteResult{}, newErr("shutting_down", "application is exiting", nil)
	}
	for _, r := range m.jobs {
		if r.snap.State.IsActive() {
			m.mu.Unlock()
			return DeleteResult{}, newErr("installer_busy", "cannot delete while installations are active", nil)
		}
	}
	m.deleting = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.deleting = false
		m.mu.Unlock()
	}()

	targetDir, err := m.cfgStore.ValidateTarget(m.cfgStore.TargetDir())
	if err != nil {
		return DeleteResult{}, newErr("invalid_directory", err.Error(), err)
	}
	removed, err := DeleteExactChart(targetDir, fileReference, updateHash)
	if err != nil {
		return DeleteResult{}, err
	}
	return DeleteResult{
		SettingsRevision: expectedRevision,
		SongID:           songID,
		Deleted:          true,
		FilesDeleted:     removed,
	}, nil
}

func (m *Manager) enqueueEventLocked(snap JobSnapshot) {
	if m.onJobUpdate == nil {
		return
	}
	m.eventQueue = append(m.eventQueue, snap)
}

func (m *Manager) flushEvents() {
	if m.onJobUpdate == nil {
		return
	}
	m.mu.Lock()
	if m.flushingEvents {
		m.mu.Unlock()
		return
	}
	m.flushingEvents = true
	for len(m.eventQueue) > 0 {
		snap := m.eventQueue[0]
		m.eventQueue[0] = JobSnapshot{}
		m.eventQueue = m.eventQueue[1:]
		cb := m.onJobUpdate
		m.mu.Unlock()
		cb(snap)
		m.mu.Lock()
	}
	m.eventQueue = nil
	m.flushingEvents = false
	m.mu.Unlock()
}

func (m *Manager) updateJob(jobID string, mut func(*JobSnapshot)) {
	m.mu.Lock()
	rec, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return
	}
	mut(&rec.snap)
	m.seq++
	rec.snap.Seq = m.seq
	rec.snap.UpdatedAtMS = time.Now().UnixMilli()
	if !rec.snap.State.IsActive() {
		if m.activeBySong[rec.snap.SongID] == jobID {
			delete(m.activeBySong, rec.snap.SongID)
		}
	}
	m.enqueueEventLocked(rec.snap)
	m.mu.Unlock()
	m.flushEvents()
}

func (m *Manager) failJob(jobID string, err error) {
	code := ErrorCode(err)
	if code == "" {
		code = "install_failed"
	}
	msg := err.Error()
	m.updateJob(jobID, func(s *JobSnapshot) {
		s.State = JobError
		s.ErrorCode = code
		s.ErrorMessage = msg
	})
}

func (m *Manager) downloadWorker() {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case jobID := <-m.downloadCh:
			m.handleDownload(jobID)
		}
	}
}

func (m *Manager) handleDownload(jobID string) {
	m.mu.Lock()
	rec, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return
	}
	songID := rec.snap.SongID
	targetDir := rec.targetDir
	m.mu.Unlock()

	// Acquire a prefetch archive slot so disk staging stays bounded at 2 ready archives.
	select {
	case m.prefetchSlots <- struct{}{}:
	case <-m.ctx.Done():
		m.failJob(jobID, newErr("shutting_down", "cancelled during exit", nil))
		return
	}

	m.updateJob(jobID, func(s *JobSnapshot) { s.State = JobDownloading })

	dlCtx, cancel := context.WithTimeout(m.ctx, JobDownloadTimeout)
	archivePath, err := m.downloadArchive(dlCtx, jobID, songID, targetDir)
	cancel()
	if err != nil {
		<-m.prefetchSlots
		m.failJob(jobID, err)
		return
	}

	m.updateJob(jobID, func(s *JobSnapshot) { s.State = JobValidating })

	select {
	case m.installCh <- readyArchive{jobID: jobID, songID: songID, targetDir: targetDir, archivePath: archivePath}:
	case <-m.ctx.Done():
		_ = os.Remove(archivePath)
		<-m.prefetchSlots
		m.failJob(jobID, newErr("shutting_down", "cancelled during exit", nil))
	}
}

func (m *Manager) installWorker() {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case item := <-m.installCh:
			m.handleInstall(item)
		}
	}
}

func (m *Manager) handleInstall(item readyArchive) {
	defer func() { <-m.prefetchSlots }()

	m.updateJob(item.jobID, func(s *JobSnapshot) { s.State = JobExtracting })

	m.fsMu.Lock()
	ref, srtbHash, totalFiles, err := InstallZipArchive(item.targetDir, item.archivePath, m.limits, func(extracted, total int) {
		m.updateJob(item.jobID, func(s *JobSnapshot) {
			s.FilesExtracted = extracted
			s.TotalFiles = total
		})
	})
	m.fsMu.Unlock()

	if err != nil {
		_ = os.Remove(item.archivePath)
		m.failJob(item.jobID, err)
		return
	}

	m.updateJob(item.jobID, func(s *JobSnapshot) {
		s.State = JobComplete
		s.FileReference = ref
		s.InstalledHash = srtbHash
		s.FilesExtracted = totalFiles
		s.TotalFiles = totalFiles
	})
	if m.onSuccess != nil {
		m.onSuccess(item.songID, ref, srtbHash)
	}
}

func (m *Manager) downloadArchive(ctx context.Context, jobID string, songID int64, targetDir string) (string, error) {
	if err := fsguard.ValidateDirectory(targetDir); err != nil {
		return "", newErr("invalid_directory", err.Error(), err)
	}
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		return "", newErr("io_error", err.Error(), err)
	}
	dlGuard, err := fsguard.PinDirectory(targetDir)
	if err != nil {
		return "", newErr("io_error", err.Error(), err)
	}
	defer dlGuard.Close()
	rawURL := fmt.Sprintf(m.downloadURLFmt, songID)
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", newErr("invalid_url", err.Error(), err)
	}
	if err := m.validateDownloadURL(parsed); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", newErr("download_failed", err.Error(), err)
	}
	req.Header.Set("User-Agent", version.UserAgent())
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Pragma", "no-cache")
	req.Header.Set("Accept", "application/zip")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		if ErrorCode(err) != "" {
			return "", err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", newErr("download_timeout", "chart download timed out", err)
		}
		return "", newErr("download_failed", err.Error(), err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", newErr("download_http_error", fmt.Sprintf("download returned HTTP %d", resp.StatusCode), nil)
	}

	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if ct != "" {
		mediaType, _, parseErr := mime.ParseMediaType(ct)
		if parseErr != nil {
			return "", newErr("invalid_content_type", "malformed Content-Type header", parseErr)
		}
		switch strings.ToLower(mediaType) {
		case "application/zip", "application/x-zip-compressed", "application/octet-stream":
		default:
			return "", newErr("invalid_content_type", "unexpected Content-Type: "+mediaType, nil)
		}
	}

	var expectedTotal int64 = -1
	if cl := strings.TrimSpace(resp.Header.Get("Content-Length")); cl != "" {
		n, err := strconv.ParseInt(cl, 10, 64)
		if err != nil || n <= 0 || n > m.limits.MaxArchiveBytes {
			return "", newErr("archive_too_large", "invalid or oversized Content-Length", err)
		}
		expectedTotal = n
	}

	baseName := fmt.Sprintf("spinshare-download-%d", songID)
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if fn := strings.TrimSpace(params["filename"]); reZipFilename.MatchString(fn) {
				baseName = strings.TrimSuffix(fn, filepath.Ext(fn))
			}
		}
	}
	randTag, err := fsguard.RandomHex(16)
	if err != nil {
		return "", newErr("io_error", err.Error(), err)
	}
	finalPath := filepath.Join(targetDir, fmt.Sprintf("%s-%s.zip", baseName, randTag))
	tmpPath := filepath.Join(targetDir, fmt.Sprintf(".spinshare-download-%s.tmp", randTag[:8]))

	out, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", newErr("io_error", err.Error(), err)
	}
	cleanupTmp := func() {
		_ = out.Close()
		_ = os.Remove(tmpPath)
	}

	buf := make([]byte, StreamChunkBytes)
	var received int64
	lastReport := time.Now()
	m.updateJob(jobID, func(s *JobSnapshot) {
		s.TotalBytes = expectedTotal
		s.DownloadedBytes = 0
	})

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			received += int64(n)
			if received > m.limits.MaxArchiveBytes {
				cleanupTmp()
				return "", newErr("archive_too_large", "downloaded archive exceeds 512 MiB limit", nil)
			}
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				cleanupTmp()
				return "", newErr("io_error", wErr.Error(), wErr)
			}
			if time.Since(lastReport) >= 200*time.Millisecond {
				lastReport = time.Now()
				dl := received
				m.updateJob(jobID, func(s *JobSnapshot) { s.DownloadedBytes = dl })
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanupTmp()
			if errors.Is(readErr, context.DeadlineExceeded) {
				return "", newErr("download_timeout", "chart download timed out", readErr)
			}
			return "", newErr("download_incomplete", readErr.Error(), readErr)
		}
	}

	if received <= 0 || (expectedTotal > 0 && received != expectedTotal) {
		cleanupTmp()
		return "", newErr("download_incomplete", "downloaded byte count mismatch", nil)
	}
	if err := out.Sync(); err != nil {
		cleanupTmp()
		return "", newErr("io_error", err.Error(), err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", newErr("io_error", err.Error(), err)
	}

	// Verify it is actually a readable ZIP archive before moving to finalPath.
	if zr, err := zip.OpenReader(tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", newErr("invalid_archive", "downloaded file is not a valid ZIP archive", err)
	} else {
		_ = zr.Close()
	}

	if err := fsguard.MoveReplaceWriteThrough(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", newErr("io_error", err.Error(), err)
	}
	m.updateJob(jobID, func(s *JobSnapshot) {
		s.DownloadedBytes = received
		if s.TotalBytes < 0 {
			s.TotalBytes = received
		}
	})
	return finalPath, nil
}
