package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/a3ho/SpinShareBrowser/internal/autoupdate"
	"github.com/a3ho/SpinShareBrowser/internal/catalog"
	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/installer"
	"github.com/a3ho/SpinShareBrowser/internal/loginhelper"
	"github.com/a3ho/SpinShareBrowser/internal/preview"
	"github.com/a3ho/SpinShareBrowser/internal/session"
	"github.com/a3ho/SpinShareBrowser/internal/upstream"
	"github.com/a3ho/SpinShareBrowser/internal/version"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
)

// WindowState represents the native window's chrome & visibility status.
type WindowState struct {
	CustomChrome bool `json:"customChrome"`
	Visible      bool `json:"visible"`
	Maximized    bool `json:"maximized"`
	Minimized    bool `json:"minimized"`
}

// HostDialog describes a host-requested confirmation dialog shown inside the React UI.
type HostDialog struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // "close" | "exit" | "message"
	ActiveJobs int    `json:"activeJobs"`
	Message    string `json:"message,omitempty"`
}

// BootstrapState is the single strongly-typed initial payload loaded by the frontend on startup.
type BootstrapState struct {
	Version        string                     `json:"version"`
	Config         config.Config              `json:"config"`
	TargetDir      string                     `json:"targetDir"`
	DefaultGameDir string                     `json:"defaultGameDir"`
	CatalogStatus  catalog.StatusSnapshot     `json:"catalogStatus"`
	Session        session.Status             `json:"session"`
	Activity       installer.ActivitySnapshot `json:"activity"`
	Window         WindowState                `json:"window"`
	PendingDialog  *HostDialog                `json:"pendingDialog,omitempty"`
}

// CatalogPayload bundles the current catalog sync status and cached JSON chart array.
type CatalogPayload struct {
	Status catalog.StatusSnapshot `json:"status"`
	Charts []json.RawMessage      `json:"charts"`
}

// ChooseDirectoryResult reports the result of the native OS folder picker.
type ChooseDirectoryResult struct {
	Cancelled bool          `json:"cancelled"`
	Config    config.Config `json:"config"`
	TargetDir string        `json:"targetDir"`
}

// PickZipResult reports the result of the native OS ZIP picker.
type PickZipResult struct {
	Cancelled bool                       `json:"cancelled"`
	Handle    *upstream.PickedFileHandle `json:"handle,omitempty"`
}

// HostCallbacks decouples BackendService from Wails window/dialog/tray internals so
// BackendService remains 100% testable and cleanly bound for AST TypeScript generation.
type HostCallbacks struct {
	EmitEvent         func(name string, payload any)
	WindowState       func() WindowState
	WindowAction      func(action string) error
	PromptFolder      func(title, initialDir string) (string, error)
	PromptZipFile     func(title string) (string, error)
	PendingDialog     func() *HostDialog
	ResolveHostDialog func(id, action string, remember bool) (*HostDialog, error)
	UpdateTrayLang    func(lang string)
}

// BackendService is registered with Wails v3 to generate strict TypeScript bindings.
// Every method is safe to call concurrently and performs all I/O off the UI thread.
type BackendService struct {
	cfg        *config.Store
	catalog    *catalog.Store
	installer  *installer.Manager
	autoupdate *autoupdate.Service
	preview    *preview.Service
	session    *session.Store
	upstream   *upstream.Client

	mu    sync.RWMutex
	hooks HostCallbacks

	loginMu   sync.Mutex
	loginBusy bool
	loginCmd  *exec.Cmd
	loginDone chan struct{}
	loginJob  windows.Handle
}

// NewBackendService creates the strongly-typed service layer wired to all Go core modules.
func NewBackendService(
	cfg *config.Store,
	cat *catalog.Store,
	inst *installer.Manager,
	au *autoupdate.Service,
	prev *preview.Service,
	sess *session.Store,
	up *upstream.Client,
) *BackendService {
	return &BackendService{
		cfg:        cfg,
		catalog:    cat,
		installer:  inst,
		autoupdate: au,
		preview:    prev,
		session:    sess,
		upstream:   up,
	}
}

// setHostCallbacks attaches Wails runtime hooks after the App is created.
func (s *BackendService) setHostCallbacks(hooks HostCallbacks) {
	s.mu.Lock()
	s.hooks = hooks
	s.mu.Unlock()
}

func (s *BackendService) getHooks() HostCallbacks {
	s.mu.RLock()
	h := s.hooks
	s.mu.RUnlock()
	return h
}

func (s *BackendService) emit(name string, payload any) {
	h := s.getHooks()
	if h.EmitEvent != nil {
		h.EmitEvent(name, payload)
	}
}

// --- Bootstrap & Settings ---

func (s *BackendService) GetBootstrap() BootstrapState {
	h := s.getHooks()
	var win WindowState
	if h.WindowState != nil {
		win = h.WindowState()
	}
	var dlg *HostDialog
	if h.PendingDialog != nil {
		dlg = h.PendingDialog()
	}
	return BootstrapState{
		Version:        version.String(),
		Config:         s.cfg.Snapshot(),
		TargetDir:      s.cfg.TargetDir(),
		DefaultGameDir: s.cfg.DefaultGameDir(),
		CatalogStatus:  s.catalog.Status(),
		Session:        s.session.Status(),
		Activity:       s.installer.Activity(),
		Window:         win,
		PendingDialog:  dlg,
	}
}

func (s *BackendService) SetLanguage(lang string) (config.Config, error) {
	updated, err := s.cfg.SetLanguage(lang)
	if err != nil {
		return config.Config{}, err
	}
	h := s.getHooks()
	if h.UpdateTrayLang != nil {
		h.UpdateTrayLang(updated.Language)
	}
	return updated, nil
}

func (s *BackendService) SetCloseBehavior(behavior string) (config.Config, error) {
	return s.cfg.SetCloseBehavior(behavior)
}

func (s *BackendService) SetPlayerVolume(vol float64) (config.Config, error) {
	return s.cfg.SetPlayerVolume(vol)
}

func (s *BackendService) SetPlayerShortcutHintShown() (config.Config, error) {
	return s.cfg.SetPlayerShortcutHintShown(true)
}

func (s *BackendService) SetAutoUpdateCharts(enabled bool) (config.Config, error) {
	updated, err := s.cfg.SetAutoUpdateCharts(enabled)
	if err != nil {
		return config.Config{}, err
	}
	if enabled {
		go func() {
			_ = s.autoupdate.Run()
		}()
	}
	return updated, nil
}

func (s *BackendService) DismissLoginPrompt(dismissed bool) (config.Config, error) {
	return s.cfg.SetLoginPromptDismissed(dismissed)
}

func isDialogCancelledError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, windows.ERROR_CANCELLED) ||
		errors.Is(err, syscall.Errno(0x800704C7)) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "cancelled") || strings.Contains(msg, "canceled")
}

func (s *BackendService) ChooseInstallDirectory(expectedRevision string) (ChooseDirectoryResult, error) {
	if s.installer.ActiveCount() > 0 {
		return ChooseDirectoryResult{}, errors.New("installer_busy")
	}
	h := s.getHooks()
	if h.PromptFolder == nil {
		return ChooseDirectoryResult{}, errors.New("folder picker unavailable")
	}
	chosen, err := h.PromptFolder("Choose Spin Rhythm XD Custom charts folder", s.cfg.TargetDir())
	if err != nil {
		if isDialogCancelledError(err) {
			return ChooseDirectoryResult{Cancelled: true, Config: s.cfg.Snapshot(), TargetDir: s.cfg.TargetDir()}, nil
		}
		return ChooseDirectoryResult{}, err
	}
	if chosen == "" {
		return ChooseDirectoryResult{Cancelled: true, Config: s.cfg.Snapshot(), TargetDir: s.cfg.TargetDir()}, nil
	}
	if s.installer.ActiveCount() > 0 {
		return ChooseDirectoryResult{}, errors.New("installer_busy")
	}
	updated, err := s.cfg.SetCustomDirectory(expectedRevision, &chosen)
	if err != nil {
		return ChooseDirectoryResult{}, err
	}
	s.emit("config:updated", updated)
	return ChooseDirectoryResult{Cancelled: false, Config: updated, TargetDir: s.cfg.TargetDir()}, nil
}

func (s *BackendService) RestoreDefaultDirectory(expectedRevision string) (config.Config, error) {
	if s.installer.ActiveCount() > 0 {
		return config.Config{}, errors.New("installer_busy")
	}
	updated, err := s.cfg.SetCustomDirectory(expectedRevision, nil)
	if err != nil {
		return config.Config{}, err
	}
	s.emit("config:updated", updated)
	return updated, nil
}

func (s *BackendService) ConfirmInstallDirectory(expectedRevision string) (config.Config, error) {
	updated, err := s.cfg.ConfirmInstallDirectory(expectedRevision)
	if err != nil {
		return config.Config{}, err
	}
	s.emit("config:updated", updated)
	return updated, nil
}

// --- Window & External Links ---

func (s *BackendService) WindowAction(action string) error {
	h := s.getHooks()
	if h.WindowAction == nil {
		return nil
	}
	return h.WindowAction(action)
}

func (s *BackendService) GetWindowState() WindowState {
	h := s.getHooks()
	if h.WindowState == nil {
		return WindowState{}
	}
	return h.WindowState()
}

func (s *BackendService) ResolveDialog(id, action string, remember bool) (*HostDialog, error) {
	h := s.getHooks()
	if h.ResolveHostDialog == nil {
		return nil, nil
	}
	return h.ResolveHostDialog(id, action, remember)
}

func (s *BackendService) OpenExternalURL(raw string) error {
	return winutil.OpenExternalURL(raw)
}

// --- Catalog ---

func (s *BackendService) GetCatalog() CatalogPayload {
	st := s.catalog.Status()
	raw := s.catalog.RawData()
	var charts []json.RawMessage
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &charts)
	}
	if charts == nil {
		charts = []json.RawMessage{}
	}
	return CatalogPayload{Status: st, Charts: charts}
}

func (s *BackendService) GetCatalogStatus() catalog.StatusSnapshot {
	return s.catalog.Status()
}

func (s *BackendService) SyncCatalogManual(ctx context.Context) catalog.SyncResult {
	res := s.catalog.SyncManual(ctx)
	if res.Outcome == "updated" || res.Outcome == "unchanged" {
		s.emit("catalog:updated", res)
		if res.Changed {
			go func() { _ = s.autoupdate.Run() }()
		}
	}
	return res
}

func (s *BackendService) SyncCatalogAutomatic(ctx context.Context, afterInstall bool) catalog.SyncResult {
	res := s.catalog.SyncAutomatic(ctx, afterInstall)
	if res.Outcome == "updated" || res.Outcome == "unchanged" {
		s.emit("catalog:updated", res)
		if res.Changed {
			go func() { _ = s.autoupdate.Run() }()
		}
	}
	return res
}

// --- Installer & Local Charts ---

func (s *BackendService) SubmitInstall(songID int64, title, requestID, settingsRevision string) (installer.JobSnapshot, error) {
	return s.installer.Submit(songID, title, requestID, settingsRevision)
}

func (s *BackendService) GetActivity() installer.ActivitySnapshot {
	return s.installer.Activity()
}

func (s *BackendService) GetJob(jobID string) (installer.JobSnapshot, bool) {
	return s.installer.GetJob(jobID)
}

func (s *BackendService) CheckInstallations(expectedRevision string, charts []installer.ChartCheckRequest) ([]installer.ChartCheckResult, error) {
	return s.installer.CheckInstallations(expectedRevision, charts)
}

func (s *BackendService) IndexInstallations(expectedRevision string) (installer.IndexResponse, error) {
	return s.installer.IndexInstallations(expectedRevision)
}

func (s *BackendService) DeleteChart(expectedRevision string, songID int64, fileReference, updateHash string) (installer.DeleteResult, error) {
	res, err := s.installer.DeleteChart(expectedRevision, songID, fileReference, updateHash)
	if err != nil {
		return installer.DeleteResult{}, err
	}
	if s.autoupdate != nil {
		s.autoupdate.RemoveBaseline(fileReference)
	}
	return res, nil
}

func (s *BackendService) RunAutoUpdate() autoupdate.RunResult {
	return s.autoupdate.Run()
}

// --- Read-Only Local Steam Audio Preview ---

func (s *BackendService) ResolvePreviewAudio(ctx context.Context, fileReference, updateHash string) (preview.ResolveResult, error) {
	return s.preview.Resolve(ctx, fileReference, updateHash)
}

// --- Session, Direct Native Auth & Fallback Isolated Login Child Process ---

func (s *BackendService) GetSessionStatus() session.Status {
	return s.session.Status()
}

func (s *BackendService) LoginWithPassword(ctx context.Context, username, password string, keepSignedIn bool) (session.Status, error) {
	s.loginMu.Lock()
	if s.loginBusy || s.loginCmd != nil {
		s.loginMu.Unlock()
		return s.session.Status(), session.ErrLoginInProgress
	}
	s.loginBusy = true
	s.loginMu.Unlock()
	defer func() {
		s.loginMu.Lock()
		s.loginBusy = false
		s.loginMu.Unlock()
	}()

	st, err := s.session.LoginWithCredentials(ctx, username, password, keepSignedIn)
	if err == nil && st.Connected {
		_, _ = s.cfg.SetLoginPromptDismissed(true)
	}
	return st, err
}

func (s *BackendService) CancelLogin() error {
	s.session.CancelDirectLogin()

	s.loginMu.Lock()
	cmd := s.loginCmd
	done := s.loginDone
	s.loginMu.Unlock()
	if cmd != nil && cmd.Process != nil {
		pid := uint32(cmd.Process.Pid)
		// Send graceful WM_CLOSE first so the child cleans up cookies and temp profile cleanly.
		sendCloseToPID(pid)
		go func(c *exec.Cmd, d chan struct{}) {
			timer := time.NewTimer(1500 * time.Millisecond)
			defer timer.Stop()
			if d != nil {
				select {
				case <-d:
					return
				case <-timer.C:
				}
			} else {
				<-timer.C
			}
			s.loginMu.Lock()
			stillSame := s.loginCmd == c
			s.loginMu.Unlock()
			if stillSame && c.Process != nil {
				_ = c.Process.Kill()
			}
		}(cmd, done)
	}
	return nil
}

func (s *BackendService) FocusWebLogin() error {
	s.loginMu.Lock()
	cmd := s.loginCmd
	s.loginMu.Unlock()
	if cmd != nil && cmd.Process != nil {
		focusProcessWindow(uint32(cmd.Process.Pid))
	}
	return nil
}

func (s *BackendService) StartLogin() error {
	s.loginMu.Lock()
	if s.loginCmd != nil {
		pid := uint32(s.loginCmd.Process.Pid)
		s.loginMu.Unlock()
		focusProcessWindow(pid)
		return nil
	}
	if s.loginBusy || s.session.Status().LoginActive {
		s.loginMu.Unlock()
		return session.ErrLoginInProgress
	}
	exe, err := os.Executable()
	if err != nil {
		s.loginMu.Unlock()
		return err
	}
	lang := s.cfg.Snapshot().Language
	cmd := exec.Command(exe, "--login-helper", "--state-dir", s.cfg.StateDir(), "--language", lang)
	if err := cmd.Start(); err != nil {
		s.loginMu.Unlock()
		return err
	}
	jobHandle := bindProcessKillOnJobClose(uint32(cmd.Process.Pid))
	doneCh := make(chan struct{})
	s.loginCmd = cmd
	s.loginDone = doneCh
	s.loginJob = jobHandle
	s.session.SetWebLoginActive(true)
	s.loginMu.Unlock()

	go func() {
		err := cmd.Wait()
		s.loginMu.Lock()
		var jobToClose windows.Handle
		if s.loginCmd == cmd {
			s.loginCmd = nil
			s.loginDone = nil
			jobToClose = s.loginJob
			s.loginJob = 0
		}
		noActiveHelper := s.loginCmd == nil
		s.loginMu.Unlock()

		if jobToClose != 0 {
			_ = windows.CloseHandle(jobToClose)
		}
		close(doneCh)
		if noActiveHelper {
			cleanupStaleLoginProfiles(s.cfg.TempDir())
		}

		s.session.SetWebLoginActive(false)
		captured := err == nil
		if !captured {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == loginhelper.ExitCaptured {
				captured = true
			}
		}
		if captured {
			_ = s.session.Load()
			s.session.ClearNeedsReauth()
			s.session.ClearCredentialsForWebLogin()
			if s.session.Status().Connected {
				_, _ = s.cfg.SetLoginPromptDismissed(true)
			}
		}
		s.emit("session:updated", s.session.Status())
	}()
	return nil
}

func bindProcessKillOnJobClose(pid uint32) windows.Handle {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil || job == 0 {
		return 0
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	defer windows.CloseHandle(proc)
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	return job
}

func cleanupStaleLoginProfiles(tempDir string) {
	if tempDir == "" {
		return
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "login-") {
			continue
		}
		p := filepath.Join(tempDir, e.Name())
		for attempt := 0; attempt < 4; attempt++ {
			if err := os.RemoveAll(p); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

var (
	svcUser32              = windows.NewLazySystemDLL("user32.dll")
	svcEnumWindows         = svcUser32.NewProc("EnumWindows")
	svcGetWindowThreadPID  = svcUser32.NewProc("GetWindowThreadProcessId")
	svcIsWindowVisible     = svcUser32.NewProc("IsWindowVisible")
	svcShowWindow          = svcUser32.NewProc("ShowWindow")
	svcSetForegroundWindow = svcUser32.NewProc("SetForegroundWindow")
	svcPostMessageW        = svcUser32.NewProc("PostMessageW")
)

type enumWindowCtx struct {
	targetPID uint32
	found     uintptr
}

var enumWindowCallback = windows.NewCallback(func(hwnd uintptr, lParam unsafe.Pointer) uintptr {
	if lParam == nil {
		return 1
	}
	ctx := (*enumWindowCtx)(lParam)
	var pid uint32
	_, _, _ = svcGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == ctx.targetPID {
		if vis, _, _ := svcIsWindowVisible.Call(hwnd); vis != 0 {
			ctx.found = hwnd
			return 0 // stop enumeration
		}
	}
	return 1
})

func findWindowForPID(targetPID uint32) uintptr {
	ctx := enumWindowCtx{targetPID: targetPID}
	_, _, _ = svcEnumWindows.Call(enumWindowCallback, uintptr(unsafe.Pointer(&ctx)))
	runtime.KeepAlive(&ctx)
	return ctx.found
}

func focusProcessWindow(targetPID uint32) {
	if hwnd := findWindowForPID(targetPID); hwnd != 0 {
		const swRestore = 9
		_, _, _ = svcShowWindow.Call(hwnd, swRestore)
		_, _, _ = svcSetForegroundWindow.Call(hwnd)
	}
}

func sendCloseToPID(targetPID uint32) {
	if hwnd := findWindowForPID(targetPID); hwnd != 0 {
		const wmClose = 0x0010
		_, _, _ = svcPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
}

// killLoginHelper gracefully closes (WM_CLOSE + up to 1.5s wait) and falls back to killing
// any dangling isolated login child process when the main app exits, then cleans Temp/login-*.
func (s *BackendService) killLoginHelper() {
	s.loginMu.Lock()
	cmd := s.loginCmd
	done := s.loginDone
	s.loginMu.Unlock()

	if cmd != nil && cmd.Process != nil {
		sendCloseToPID(uint32(cmd.Process.Pid))
		if done != nil {
			select {
			case <-done:
			case <-time.After(1500 * time.Millisecond):
				_ = cmd.Process.Kill()
				select {
				case <-done:
				case <-time.After(500 * time.Millisecond):
				}
			}
		} else {
			time.Sleep(1500 * time.Millisecond)
			_ = cmd.Process.Kill()
		}
	}
	cleanupStaleLoginProfiles(s.cfg.TempDir())
}

func (s *BackendService) Logout() error {
	return s.session.Clear()
}

// --- Upstream Public API & Signed-In Actions ---

func (s *BackendService) GetUser(ctx context.Context, userID int64) (string, error) {
	raw, err := s.upstream.GetUser(ctx, userID)
	return string(raw), err
}

func (s *BackendService) SearchUsers(ctx context.Context, query string) (string, error) {
	raw, err := s.upstream.SearchUsers(ctx, query)
	return string(raw), err
}

func (s *BackendService) GetUserTab(ctx context.Context, userID int64, tab string) (string, error) {
	raw, err := s.upstream.GetUserTab(ctx, userID, tab)
	return string(raw), err
}

func (s *BackendService) GetSongReviews(ctx context.Context, songID int64) (upstream.ReviewsResponse, error) {
	return s.upstream.GetSongReviews(ctx, songID)
}

func (s *BackendService) PostReview(ctx context.Context, songID int64, recommended bool, comment string) (upstream.ReviewItem, error) {
	return s.upstream.PostReview(ctx, songID, recommended, comment)
}

func (s *BackendService) DeleteReview(ctx context.Context, songID, reviewID int64) error {
	return s.upstream.DeleteReview(ctx, songID, reviewID)
}

func (s *BackendService) ListMyPlaylists(ctx context.Context) ([]upstream.PlaylistSummary, error) {
	return s.upstream.ListMyPlaylists(ctx)
}

func (s *BackendService) ListUserPlaylists(ctx context.Context, userID int64) ([]upstream.PlaylistSummary, error) {
	return s.upstream.ListUserPlaylists(ctx, userID)
}

func (s *BackendService) GetPlaylistDetail(ctx context.Context, playlistID int64) (upstream.PlaylistDetail, error) {
	return s.upstream.GetPlaylistDetail(ctx, playlistID)
}

func (s *BackendService) CreatePlaylist(ctx context.Context, title, description string) (upstream.PlaylistSummary, error) {
	return s.upstream.CreatePlaylist(ctx, title, description)
}

func (s *BackendService) DeletePlaylist(ctx context.Context, playlistID int64) error {
	return s.upstream.DeletePlaylist(ctx, playlistID)
}

func (s *BackendService) RemoveSongFromPlaylist(ctx context.Context, playlistID, songID int64) error {
	return s.upstream.RemoveSongFromPlaylist(ctx, playlistID, songID)
}

func (s *BackendService) SetSongMembership(ctx context.Context, songID int64, playlistIDs []int64) error {
	return s.upstream.SetSongMembership(ctx, songID, playlistIDs)
}

func (s *BackendService) FetchNotifications(ctx context.Context) (upstream.NotificationsResponse, error) {
	return s.upstream.FetchNotifications(ctx)
}

func (s *BackendService) ClearNotification(ctx context.Context, notifID int64) (int, error) {
	return s.upstream.ClearNotification(ctx, notifID)
}

func (s *BackendService) ClearAllNotifications(ctx context.Context) (int, error) {
	return s.upstream.ClearAllNotifications(ctx)
}

func (s *BackendService) GetUploadOptions(ctx context.Context) (upstream.UploadOptions, error) {
	return s.upstream.GetUploadOptions(ctx)
}

func (s *BackendService) PickUploadZip() (PickZipResult, error) {
	h := s.getHooks()
	if h.PromptZipFile == nil {
		return PickZipResult{}, errors.New("file picker unavailable")
	}
	chosen, err := h.PromptZipFile("Choose SpinShare chart backup (.zip)")
	if err != nil {
		if isDialogCancelledError(err) {
			return PickZipResult{Cancelled: true}, nil
		}
		return PickZipResult{}, err
	}
	if chosen == "" {
		return PickZipResult{Cancelled: true}, nil
	}
	handle, err := s.upstream.RegisterPickedZip(chosen)
	if err != nil {
		return PickZipResult{}, err
	}
	return PickZipResult{Cancelled: false, Handle: &handle}, nil
}

func (s *BackendService) UploadChart(ctx context.Context, req upstream.UploadRequest) (int64, error) {
	return s.upstream.UploadChart(ctx, req)
}

func (s *BackendService) UpdateChart(ctx context.Context, req upstream.UpdateChartRequest) error {
	return s.upstream.UpdateChart(ctx, req)
}

func (s *BackendService) DeleteOwnChart(ctx context.Context, songID int64) error {
	return s.upstream.DeleteOwnChart(ctx, songID)
}
