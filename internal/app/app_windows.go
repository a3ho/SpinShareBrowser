//go:build windows

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/a3ho/SpinShareBrowser/internal/autoupdate"
	"github.com/a3ho/SpinShareBrowser/internal/catalog"
	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/installer"
	"github.com/a3ho/SpinShareBrowser/internal/preview"
	"github.com/a3ho/SpinShareBrowser/internal/session"
	"github.com/a3ho/SpinShareBrowser/internal/upstream"
	"github.com/a3ho/SpinShareBrowser/internal/version"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const (
	// Strict CSP banning inline scripts and eval completely.
	strictCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' https://spinshare.b-cdn.net https://spinsha.re https://i.ytimg.com data:; " +
		"media-src 'self' https://spinshare.b-cdn.net; " +
		"connect-src 'self' https://spinsha.re https://spinshare.b-cdn.net; " +
		"font-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

	bgSyncPollInterval       = 60 * time.Second
	focusEventDebounceWindow = 300 * time.Millisecond
	resizeSaveDebounceWindow = 350 * time.Millisecond

	winSWShowMaximized       = 3
	winWPFRestoreToMaximized = 0x0002
	winMonitorDefaultNearest = 2
	winMDTEffectiveDPI       = 0
)

var (
	appUser32              = windows.NewLazySystemDLL("user32.dll")
	appShcore              = windows.NewLazySystemDLL("shcore.dll")
	procGetWindowPlacement = appUser32.NewProc("GetWindowPlacement")
	procMonitorFromRect    = appUser32.NewProc("MonitorFromRect")
	procGetDpiForWindow    = appUser32.NewProc("GetDpiForWindow")
	procGetDpiForSystem    = appUser32.NewProc("GetDpiForSystem")
	procGetDpiForMonitor   = appShcore.NewProc("GetDpiForMonitor")

	renewBackoffSchedule = [...]time.Duration{
		5 * time.Minute,
		15 * time.Minute,
		60 * time.Minute,
		6 * time.Hour,
	}
)

type win32Point struct {
	X, Y int32
}

type win32Rect struct {
	Left, Top, Right, Bottom int32
}

type win32WindowPlacement struct {
	Length           uint32
	Flags            uint32
	ShowCmd          uint32
	PtMinPosition    win32Point
	PtMaxPosition    win32Point
	RcNormalPosition win32Rect
}

// RunOptions holds startup arguments & embedded assets for the desktop/service runtime.
type RunOptions struct {
	StateDir   string
	NoBrowser  bool
	FrontendFS fs.FS
	IconICO    []byte
	IconPNG    []byte
}

func showStartupError(noBrowser bool, detail string) {
	if noBrowser {
		fmt.Fprintf(os.Stderr, "SpinShare Browser startup error: %s\n", detail)
		return
	}
	msgBox := appUser32.NewProc("MessageBoxW")
	titlePtr, _ := windows.UTF16PtrFromString("SpinShare Browser")
	bodyPtr, _ := windows.UTF16PtrFromString("SpinShare Browser failed to start.\n\n" + detail)
	_, _, _ = msgBox.Call(0, uintptr(unsafe.Pointer(bodyPtr)), uintptr(unsafe.Pointer(titlePtr)), 0x10) // MB_ICONERROR
}

func queryDPIForPlacement(hwnd uintptr, rc win32Rect) uint32 {
	if procMonitorFromRect.Find() == nil && procGetDpiForMonitor.Find() == nil {
		if hMon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&rc)), winMonitorDefaultNearest); hMon != 0 {
			var dpiX, dpiY uint32
			hr, _, _ := procGetDpiForMonitor.Call(hMon, winMDTEffectiveDPI, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY)))
			if hr == 0 && dpiX >= 96 && dpiX <= 480 {
				return dpiX
			}
		}
	}
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if r, _, _ := procGetDpiForWindow.Call(hwnd); r >= 96 && r <= 480 {
			return uint32(r)
		}
	}
	if procGetDpiForSystem.Find() == nil {
		if r, _, _ := procGetDpiForSystem.Call(); r >= 96 && r <= 480 {
			return uint32(r)
		}
	}
	return 96
}

func readWindowPlacementDIP(hwnd uintptr) (dipW, dipH int, maximized bool, ok bool) {
	if hwnd == 0 {
		return 0, 0, false, false
	}
	var wp win32WindowPlacement
	wp.Length = uint32(unsafe.Sizeof(wp))
	r, _, _ := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
	if r == 0 {
		return 0, 0, false, false
	}
	maximized = wp.ShowCmd == winSWShowMaximized || (wp.Flags&winWPFRestoreToMaximized) != 0
	physW := wp.RcNormalPosition.Right - wp.RcNormalPosition.Left
	physH := wp.RcNormalPosition.Bottom - wp.RcNormalPosition.Top
	dpi := queryDPIForPlacement(hwnd, wp.RcNormalPosition)
	if physW > 0 && physH > 0 && dpi > 0 {
		dipW = int(math.Round(float64(physW) * 96.0 / float64(dpi)))
		dipH = int(math.Round(float64(physH) * 96.0 / float64(dpi)))
	}
	return dipW, dipH, maximized, true
}

// newAssetMiddleware serves /media/preview/<token> read-only OGG streams, zero-copy
// /local/catalog.json (GET/HEAD/Content-Length/ETag/304) for cached charts, and attaches
// strict CSP to all HTML/UI assets.
func newAssetMiddleware(catStore *catalog.Store, prevSvc *preview.Service) func(http.Handler) http.Handler {
	var (
		etagMu  sync.Mutex
		lastRaw []byte
		lastTag string
	)
	computeETag := func(body []byte) string {
		etagMu.Lock()
		defer etagMu.Unlock()
		if lastTag != "" && len(body) == len(lastRaw) && (len(body) == 0 || &body[0] == &lastRaw[0]) {
			return lastTag
		}
		sum := sha256.Sum256(body)
		tag := `"` + hex.EncodeToString(sum[:16]) + `"`
		lastRaw = body
		lastTag = tag
		return tag
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if prevSvc != nil && strings.HasPrefix(r.URL.Path, preview.MediaPrefix) {
				prevSvc.ServeHTTP(w, r)
				return
			}
			if r.URL.Path == "/local/catalog.json" {
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					w.Header().Set("Allow", "GET, HEAD")
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				var body []byte
				if catStore != nil {
					body = catStore.RawData()
				}
				if len(body) == 0 {
					body = []byte("[]")
				}
				etag := computeETag(body)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("ETag", etag)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				if ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusOK)
					return
				}
				_, _ = w.Write(body)
				return
			}
			w.Header().Set("Content-Security-Policy", strictCSP)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			next.ServeHTTP(w, r)
		})
	}
}

func ifNoneMatchMatches(header, etag string) bool {
	if strings.TrimSpace(header) == "" {
		return false
	}
	norm := func(s string) string {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "W/") || strings.HasPrefix(s, "w/") {
			s = strings.TrimSpace(s[2:])
		}
		return s
	}
	target := norm(etag)
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(part)
		if p == "*" || norm(p) == target {
			return true
		}
	}
	return false
}

// Run boots SpinShare Browser with single-instance coordination, maintenance control server,
// optional headless mode (--no-browser), or full Wails v3 desktop host + system tray.
func Run(opts RunOptions) int {
	stateDir := opts.StateDir
	if stateDir == "" {
		var err error
		stateDir, err = winutil.DefaultStateDir()
		if err != nil {
			showStartupError(opts.NoBrowser, "Could not locate local app data folder: "+err.Error())
			return 1
		}
	}
	cleanState, err := fsguard.ValidateDirectorySyntax(stateDir)
	if err != nil {
		showStartupError(opts.NoBrowser, "Invalid state directory: "+err.Error())
		return 1
	}

	// Single-instance & maintenance gate handshake (10s retry window, matching v2.4.0 launch contract).
	gateName, err := winutil.MaintenanceGateName(cleanState)
	if err != nil {
		showStartupError(opts.NoBrowser, "Could not compute maintenance lock: "+err.Error())
		return 1
	}
	instanceName := winutil.InstanceMutexName(cleanState)

	var gateMutex *winutil.NamedMutex
	var instMutex *winutil.NamedMutex
	deadline := time.Now().Add(10 * time.Second)
	for {
		var ok bool
		gateMutex, ok, err = winutil.TryAcquireMutex(gateName)
		if err == nil && ok {
			instMutex, ok, err = winutil.TryAcquireMutex(instanceName)
			if err == nil && ok {
				break
			}
			// Another instance owns the instance mutex: release gate immediately and wake it!
			gateMutex.Release()
			gateMutex = nil
			if WakeExistingInstance(cleanState) {
				return 0
			}
		}
		if time.Now().After(deadline) {
			showStartupError(opts.NoBrowser, "Another instance or installer operation is holding the application lock.")
			return 1
		}
		time.Sleep(150 * time.Millisecond)
	}
	defer instMutex.Release()
	// Release gateMutex exactly once after application/main window startup (or on error).
	var releaseGateOnce sync.Once
	releaseGate := func() {
		releaseGateOnce.Do(func() {
			if gateMutex != nil {
				gateMutex.Release()
				gateMutex = nil
			}
		})
	}
	defer releaseGate()

	var installDir string
	if exe, err := os.Executable(); err == nil {
		installDir = filepath.Dir(exe)
	}

	cfgStore, err := config.NewStore(cleanState, installDir, "")
	if err != nil {
		showStartupError(opts.NoBrowser, "Failed to initialize settings store: "+err.Error())
		return 1
	}

	// Ensure WebView2 directory has valid .spinshare-owner.json before WebView2 initializes.
	wv2Root := filepath.Join(cleanState, "WebView2")
	if _, err := fsguard.EnsureOwnerMarker(wv2Root, "webview2"); err != nil {
		showStartupError(opts.NoBrowser, "Failed to verify WebView2 data folder: "+err.Error())
		return 1
	}
	wv2Profile := filepath.Join(wv2Root, "profile")
	_ = os.MkdirAll(wv2Profile, 0o700)

	var (
		svc        *BackendService
		auSvc      *autoupdate.Service
		instMgr    *installer.Manager
		exitingMu  sync.Mutex
		exiting    bool
		quitOnce   sync.Once
		quitSignal = make(chan struct{})
	)

	catStore := catalog.NewStore(cleanState, cfgStore.TempDir(), catalog.Options{
		OnProgress: func(p catalog.Progress) {
			if svc != nil {
				svc.emit("catalog:progress", p)
			}
		},
	})
	_ = catStore.Load()

	instMgr = installer.NewManager(cfgStore, installer.ManagerOptions{
		OnJobUpdate: func(snap installer.JobSnapshot) {
			if svc != nil {
				svc.emit("job:updated", snap)
			}
			if !snap.State.IsActive() && auSvc != nil && instMgr != nil && instMgr.ActiveCount() == 0 {
				go func() { _ = auSvc.RunIfPending() }()
			}
		},
		OnInstallSuccess: func(songID int64, ref, srtbHash string) {
			if auSvc != nil {
				_ = auSvc.RecordInstalled(ref, srtbHash)
			}
			if svc != nil {
				svc.emit("install:completed", map[string]any{
					"songId":        songID,
					"fileReference": ref,
					"installedHash": srtbHash,
				})
			}
			if auSvc != nil {
				go func() { _ = auSvc.RunIfPending() }()
			}
		},
	})
	defer instMgr.Close()

	auSvc = autoupdate.NewService(cfgStore, catStore, instMgr)
	prevSvc := preview.NewService(cfgStore, preview.Options{})
	sessStore := session.NewStore(cleanState, cfgStore.TempDir(), session.StoreOptions{
		OnChange: func(st session.Status) {
			if svc != nil {
				svc.emit("session:updated", st)
			}
		},
	})
	upClient := upstream.NewClient(sessStore, nil)

	svc = NewBackendService(cfgStore, catStore, instMgr, auSvc, prevSvc, sessStore, upClient)

	// Silently renew saved DPAPI credentials when the 7-day REMEMBERME cookie is expired
	// or approaching expiration, so users normally only need to sign in once.
	if sessStore.NeedsProactiveRenew(time.Now().Unix()) {
		go func() {
			_ = sessStore.TryAutoRenew(context.Background(), false, 0)
		}()
	}

	// Headless --no-browser mode (used by hosted installer upgrade/uninstall smoke tests).
	if opts.NoBrowser {
		ctrl, err := StartControlServer(cleanState, cfgStore.TempDir(), ControlHooks{
			ActiveJobs: instMgr.ActiveCount,
			WindowState: func() WindowState {
				return WindowState{CustomChrome: false, Visible: false}
			},
			TryBeginExit: func() (int, bool) {
				active, ok := instMgr.TryBeginExitIfIdle()
				if !ok {
					return active, false
				}
				exitingMu.Lock()
				already := exiting
				exiting = true
				exitingMu.Unlock()
				if !already {
					prevSvc.SetExiting()
				}
				return 0, true
			},
			QuitNow: func() {
				quitOnce.Do(func() { close(quitSignal) })
			},
		})
		if err != nil {
			return 1
		}
		defer ctrl.Close()
		releaseGate()

		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		select {
		case <-quitSignal:
		case <-sigCh:
		}
		return 0
	}

	// Build Wails v3 desktop application.
	var (
		wailsApp        *application.App
		mainWin         *application.WebviewWindow
		tray            *application.SystemTray
		trayOpenItem    *application.MenuItem
		trayQuitItem    *application.MenuItem
		dialogMu        sync.Mutex
		pendingDialog   *HostDialog
		forceClose      bool
		lastFailKey     string
		bgStop          = make(chan struct{})
		bgStopOnce      sync.Once
		winStateMu      sync.Mutex
		hasLastWinState bool
		lastWinState    WindowState
		focusMu         sync.Mutex
		lastFocusEmit   time.Time
		resizeMu        sync.Mutex
		resizeTimer     *time.Timer
		startupDone     atomic.Bool
		revealOnce      sync.Once
	)

	getWindowState := func() WindowState {
		if mainWin == nil {
			return WindowState{CustomChrome: true}
		}
		return WindowState{
			CustomChrome: true,
			Visible:      mainWin.IsVisible(),
			Maximized:    mainWin.IsMaximised(),
			Minimized:    mainWin.IsMinimised(),
		}
	}

	emitWindowState := func() {
		st := getWindowState()
		winStateMu.Lock()
		if hasLastWinState && lastWinState == st {
			winStateMu.Unlock()
			return
		}
		lastWinState = st
		hasLastWinState = true
		winStateMu.Unlock()
		svc.emit("window:state", st)
	}

	saveWindowGeometry := func() {
		if mainWin == nil {
			return
		}
		cur := cfgStore.Snapshot().WindowSize
		w, h := 1320, 860
		if cur != nil && cur.Width >= 600 && cur.Height >= 400 {
			w, h = cur.Width, cur.Height
		}

		var maxed bool
		var gotPlacement bool
		if native := mainWin.NativeWindow(); native != nil {
			dipW, dipH, plMaxed, ok := readWindowPlacementDIP(uintptr(native))
			if ok {
				gotPlacement = true
				maxed = plMaxed || mainWin.IsMaximised()
				if dipW >= 600 && dipH >= 400 && dipW <= 32768 && dipH <= 32768 {
					w, h = dipW, dipH
				}
			}
		}
		if !gotPlacement {
			maxed = mainWin.IsMaximised()
			if !maxed && !mainWin.IsMinimised() && mainWin.IsVisible() {
				sw, sh := mainWin.Size()
				if sw >= 600 && sh >= 400 && sw <= 32768 && sh <= 32768 {
					w, h = sw, sh
				}
			}
		}

		if cur != nil && cur.Width == w && cur.Height == h && cur.Maximized == maxed {
			return
		}
		_, _ = cfgStore.SetWindowSize(&config.WindowSize{Width: w, Height: h, Maximized: maxed})
	}

	scheduleSaveWindowGeometry := func() {
		if !startupDone.Load() {
			return
		}
		resizeMu.Lock()
		if resizeTimer != nil {
			resizeTimer.Stop()
		}
		resizeTimer = time.AfterFunc(resizeSaveDebounceWindow, func() {
			saveWindowGeometry()
		})
		resizeMu.Unlock()
	}

	stopPendingResizeSave := func() {
		resizeMu.Lock()
		if resizeTimer != nil {
			resizeTimer.Stop()
			resizeTimer = nil
		}
		resizeMu.Unlock()
	}

	// Atomically claim exit state when idle (zero-force-kill maintenance & exit contract).
	// Always verify instMgr.TryBeginExitIfIdle() even when exiting==true (e.g. during "wait for
	// active downloads to finish then quit") so maintenance shutdown never cancels live jobs!
	tryBeginIdleExit := func() (int, bool) {
		active, ok := instMgr.TryBeginExitIfIdle()
		if !ok {
			return active, false
		}
		exitingMu.Lock()
		already := exiting
		exiting = true
		exitingMu.Unlock()
		if !already {
			prevSvc.SetExiting()
			if trayQuitItem != nil {
				trayQuitItem.SetEnabled(false)
			}
			svc.emit("app:exiting", true)
		}
		return 0, true
	}

	quitAppAsync := func() {
		go func() {
			stopPendingResizeSave()
			if startupDone.Load() {
				saveWindowGeometry()
			}
			exitingMu.Lock()
			forceClose = true
			exitingMu.Unlock()
			if wailsApp != nil {
				wailsApp.Quit()
			}
		}()
	}

	beginGracefulExit := func() {
		exitingMu.Lock()
		if exiting {
			exitingMu.Unlock()
			return
		}
		exiting = true
		exitingMu.Unlock()
		instMgr.BeginExit()
		prevSvc.SetExiting()
		if trayQuitItem != nil {
			trayQuitItem.SetEnabled(false)
		}
		svc.emit("app:exiting", true)

		go func() {
			// Wait for any active download/install jobs to finish before closing!
			for instMgr.ActiveCount() > 0 {
				time.Sleep(150 * time.Millisecond)
			}
			stopPendingResizeSave()
			if startupDone.Load() {
				saveWindowGeometry()
			}
			exitingMu.Lock()
			forceClose = true
			exitingMu.Unlock()
			if wailsApp != nil {
				wailsApp.Quit()
			}
		}()
	}

	// Determine initial window size & maximized state (fresh install starts maximized!).
	savedWS := cfgStore.Snapshot().WindowSize
	initW, initH := 1320, 860
	startState := application.WindowStateMaximised
	if savedWS != nil {
		if savedWS.Width >= 600 {
			initW = savedWS.Width
		}
		if savedWS.Height >= 400 {
			initH = savedWS.Height
		}
		if !savedWS.Maximized {
			startState = application.WindowStateNormal
		}
	}
	wantMaximised := startState == application.WindowStateMaximised

	revealInitialWindow := func() {
		revealOnce.Do(func() {
			if wantMaximised && mainWin != nil {
				mainWin.Maximise()
				mainWin.Show()
				mainWin.Focus()
			}
			startupDone.Store(true)
			emitWindowState()
			releaseGate()
		})
	}

	showMainWindow := func() {
		DismissQuietToast()
		if mainWin == nil {
			return
		}
		if !startupDone.Load() {
			revealInitialWindow()
		}
		if mainWin.IsMinimised() {
			mainWin.UnMinimise()
		}
		if !mainWin.IsVisible() {
			mainWin.Show()
		}
		mainWin.Focus()
		emitWindowState()
	}

	hideToTray := func() {
		if mainWin == nil {
			return
		}
		stopPendingResizeSave()
		if startupDone.Load() {
			saveWindowGeometry()
		}
		mainWin.Hide()
		emitWindowState()
		cfg := cfgStore.Snapshot()
		if !cfg.TrayNoticeShown {
			_, _ = cfgStore.SetTrayNoticeShown(true)
			title, body := "SpinShare Browser", "Minimized to the system tray. Click the tray icon to reopen."
			if cfg.Language == "zh-CN" {
				body = "已最小化到系统托盘，点击托盘图标可重新打开"
			}
			ShowQuietToast(title, body, false, showMainWindow)
		}
	}

	showHostDialog := func(kind, message string) *HostDialog {
		id, _ := fsguard.RandomHex(8)
		dlg := &HostDialog{
			ID:         id,
			Kind:       kind,
			ActiveJobs: instMgr.ActiveCount(),
			Message:    message,
		}
		dialogMu.Lock()
		pendingDialog = dlg
		cp := *dlg
		dialogMu.Unlock()
		svc.emit("app:dialog", &cp)
		return &cp
	}

	requestExit := func(surfaceWindowIfBusy bool) *HostDialog {
		exitingMu.Lock()
		alreadyExiting := exiting
		exitingMu.Unlock()
		if alreadyExiting {
			return nil
		}
		if _, ok := tryBeginIdleExit(); ok {
			quitAppAsync()
			return nil
		}
		if surfaceWindowIfBusy {
			showMainWindow()
		}
		return showHostDialog("exit", "")
	}

	requestClose := func() {
		exitingMu.Lock()
		alreadyExiting := exiting
		exitingMu.Unlock()
		if alreadyExiting {
			return
		}
		cfg := cfgStore.Snapshot()
		switch cfg.CloseBehavior {
		case "tray":
			hideToTray()
		case "exit":
			requestExit(false)
		default: // "ask"
			showHostDialog("close", "")
		}
	}

	windowAction := func(action string) error {
		switch action {
		case "minimize":
			if mainWin != nil {
				mainWin.Minimise()
			}
		case "maximize":
			if mainWin != nil {
				if mainWin.IsMaximised() {
					mainWin.UnMaximise()
				} else {
					mainWin.Maximise()
				}
			}
		case "close":
			requestClose()
		case "show":
			showMainWindow()
		case "hide":
			hideToTray()
		case "exit":
			requestExit(false)
		default:
			return errors.New("unknown window action: " + action)
		}
		return nil
	}

	// Start internal loopback control server for --maintenance and single-instance wake.
	ctrl, err := StartControlServer(cleanState, cfgStore.TempDir(), ControlHooks{
		ActiveJobs:   instMgr.ActiveCount,
		WindowState:  getWindowState,
		WindowAction: windowAction,
		ShowWindow:   showMainWindow,
		TryBeginExit: tryBeginIdleExit,
		QuitNow: func() {
			stopPendingResizeSave()
			if startupDone.Load() {
				saveWindowGeometry()
			}
			exitingMu.Lock()
			forceClose = true
			exitingMu.Unlock()
			if wailsApp != nil {
				wailsApp.Quit()
			}
		},
	})
	if err != nil {
		return 1
	}
	defer ctrl.Close()

	assetMiddleware := newAssetMiddleware(catStore, prevSvc)

	wailsApp = application.New(application.Options{
		Name:        version.AppName,
		Description: "Desktop SpinShare chart browser for Spin Rhythm XD",
		Icon:        opts.IconPNG,
		Services: []application.Service{
			application.NewService(svc),
		},
		Assets: application.AssetOptions{
			Handler:        application.AssetFileServerFS(opts.FrontendFS),
			Middleware:     assetMiddleware,
			DisableLogging: true,
		},
		Windows: application.WindowsOptions{
			DisableQuitOnLastWindowClosed: true,
			WebviewUserDataPath:           wv2Profile,
		},
		OnShutdown: func() {
			bgStopOnce.Do(func() { close(bgStop) })
			stopPendingResizeSave()
			svc.killLoginHelper()
			DismissQuietToast()
			instMgr.Close()
			ctrl.Close()
		},
	})

	// For maximized startup, create the window hidden in normal centered state so Wails does NOT
	// clobber the maximized placement with WindowCentered/setPosition during w.run(), and so the
	// unmaximized restore rect (rcNormalPosition) stays cleanly centered on screen.
	winOpts := application.WebviewWindowOptions{
		Name:                       "main",
		Title:                      version.AppName,
		Width:                      initW,
		Height:                     initH,
		MinWidth:                   600,
		MinHeight:                  400,
		Frameless:                  true,
		StartState:                 application.WindowStateNormal,
		InitialPosition:            application.WindowCentered,
		Hidden:                     wantMaximised,
		BackgroundColour:           application.NewRGB(16, 17, 20), // #101114
		DevToolsEnabled:            false,
		DefaultContextMenuDisabled: true,
		Windows: application.WindowsWindow{
			Theme:                      application.Dark,
			DisableMenu:                true,
			NonClientRegionSupport:     true,
			WebView2CompositionHosting: true,
			GeneralAutofillEnabled:     false,
			PasswordAutosaveEnabled:    false,
			Permissions: map[application.CoreWebView2PermissionKind]application.CoreWebView2PermissionState{
				application.CoreWebView2PermissionKindUnknownPermission: application.CoreWebView2PermissionStateDeny,
				application.CoreWebView2PermissionKindMicrophone:        application.CoreWebView2PermissionStateDeny,
				application.CoreWebView2PermissionKindCamera:            application.CoreWebView2PermissionStateDeny,
				application.CoreWebView2PermissionKindGeolocation:       application.CoreWebView2PermissionStateDeny,
				application.CoreWebView2PermissionKindNotifications:     application.CoreWebView2PermissionStateDeny,
				application.CoreWebView2PermissionKindOtherSensors:      application.CoreWebView2PermissionStateDeny,
				application.CoreWebView2PermissionKindClipboardRead:     application.CoreWebView2PermissionStateDeny,
			},
		},
	}
	mainWin = wailsApp.Window.NewWithOptions(winOpts)

	mainWin.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		exitingMu.Lock()
		allowClose := forceClose
		exitingMu.Unlock()
		if allowClose {
			return
		}
		e.Cancel()
		requestClose()
	})
	mainWin.OnWindowEvent(events.Common.WindowMaximise, func(_ *application.WindowEvent) {
		emitWindowState()
		if startupDone.Load() {
			saveWindowGeometry()
		}
	})
	mainWin.OnWindowEvent(events.Common.WindowUnMaximise, func(_ *application.WindowEvent) {
		emitWindowState()
		if startupDone.Load() {
			saveWindowGeometry()
		}
	})
	mainWin.OnWindowEvent(events.Common.WindowMinimise, func(_ *application.WindowEvent) {
		emitWindowState()
	})
	mainWin.OnWindowEvent(events.Common.WindowRestore, func(_ *application.WindowEvent) {
		emitWindowState()
		if startupDone.Load() {
			saveWindowGeometry()
		}
	})
	mainWin.OnWindowEvent(events.Common.WindowDidResize, func(_ *application.WindowEvent) {
		scheduleSaveWindowGeometry()
	})
	mainWin.OnWindowEvent(events.Common.WindowFocus, func(_ *application.WindowEvent) {
		DismissQuietToast()
		now := time.Now()
		focusMu.Lock()
		if !lastFocusEmit.IsZero() && now.Sub(lastFocusEmit) < focusEventDebounceWindow {
			focusMu.Unlock()
			return
		}
		lastFocusEmit = now
		focusMu.Unlock()
		svc.emit("window:focus", true)
	})
	mainWin.OnWindowEvent(events.Common.WindowRuntimeReady, func(_ *application.WindowEvent) {
		revealInitialWindow()
	})
	// Fallback after WebView2 navigation completes (guaranteed after setupChromium() + w.center()),
	// so revealInitialWindow() never re-enters pumpUntilInited() on slow cold boots.
	mainWin.OnWindowEvent(events.Windows.WebViewNavigationCompleted, func(_ *application.WindowEvent) {
		revealInitialWindow()
	})

	// Release single-instance / maintenance gate only after Wails ApplicationStarted so rapid
	// second-instance launches never race ahead of the main window being ready to wake.
	wailsApp.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(_ *application.ApplicationEvent) {
		if !wantMaximised {
			revealInitialWindow()
		}
	})

	// Build System Tray with 2 localized menu items matching v2.4.0.
	trayMenu := wailsApp.NewMenu()
	trayOpenItem = trayMenu.Add("Open SpinShare Browser").OnClick(func(_ *application.Context) {
		showMainWindow()
	})
	trayMenu.AddSeparator()
	trayQuitItem = trayMenu.Add("Quit app").OnClick(func(_ *application.Context) {
		requestExit(true)
	})
	updateTrayLabels := func(lang string) {
		if lang == "zh-CN" {
			trayOpenItem.SetLabel("打开 SpinShare Browser")
			trayQuitItem.SetLabel("退出应用")
		} else {
			trayOpenItem.SetLabel("Open SpinShare Browser")
			trayQuitItem.SetLabel("Quit app")
		}
		trayMenu.Update()
	}
	updateTrayLabels(cfgStore.Snapshot().Language)

	tray = wailsApp.SystemTray.New()
	if len(opts.IconICO) > 0 {
		tray.SetIcon(opts.IconICO)
	} else if len(opts.IconPNG) > 0 {
		tray.SetIcon(opts.IconPNG)
	}
	tray.SetTooltip(version.AppName)
	tray.SetMenu(trayMenu)
	tray.OnClick(showMainWindow)

	svc.setHostCallbacks(HostCallbacks{
		EmitEvent: func(name string, payload any) {
			wailsApp.Event.Emit(name, payload)
		},
		WindowState:  getWindowState,
		WindowAction: windowAction,
		PromptFolder: func(title, initialDir string) (string, error) {
			d := wailsApp.Dialog.OpenFile().
				SetTitle(title).
				CanChooseDirectories(true).
				CanChooseFiles(false).
				AttachToWindow(mainWin)
			if initialDir != "" {
				d.SetDirectory(initialDir)
			}
			chosen, err := d.PromptForSingleSelection()
			if err != nil {
				if isDialogCancelledError(err) {
					return "", nil
				}
				return "", err
			}
			return chosen, nil
		},
		PromptZipFile: func(title string) (string, error) {
			chosen, err := wailsApp.Dialog.OpenFile().
				SetTitle(title).
				CanChooseFiles(true).
				CanChooseDirectories(false).
				AddFilter("SpinShare Chart Archive (*.zip)", "*.zip").
				AttachToWindow(mainWin).
				PromptForSingleSelection()
			if err != nil {
				if isDialogCancelledError(err) {
					return "", nil
				}
				return "", err
			}
			return chosen, nil
		},
		PendingDialog: func() *HostDialog {
			dialogMu.Lock()
			defer dialogMu.Unlock()
			if pendingDialog == nil {
				return nil
			}
			cp := *pendingDialog
			return &cp
		},
		ResolveHostDialog: func(id, action string, remember bool) (*HostDialog, error) {
			dialogMu.Lock()
			dlg := pendingDialog
			if dlg == nil || dlg.ID != id {
				var cur *HostDialog
				if dlg != nil {
					cp := *dlg
					cur = &cp
				}
				dialogMu.Unlock()
				return cur, nil
			}
			pendingDialog = nil
			dialogMu.Unlock()

			switch dlg.Kind {
			case "close":
				switch action {
				case "tray":
					svc.emit("app:dialog", nil)
					if remember {
						if updated, err := cfgStore.SetCloseBehavior("tray"); err == nil {
							svc.emit("config:updated", updated)
						}
					}
					hideToTray()
					return nil, nil
				case "exit":
					if remember {
						if updated, err := cfgStore.SetCloseBehavior("exit"); err == nil {
							svc.emit("config:updated", updated)
						}
					}
					if nextDlg := requestExit(false); nextDlg != nil {
						return nextDlg, nil
					}
					svc.emit("app:dialog", nil)
					return nil, nil
				default:
					svc.emit("app:dialog", nil)
					return nil, nil
				}
			case "exit":
				svc.emit("app:dialog", nil)
				if action == "wait_exit" || action == "exit" {
					beginGracefulExit()
				}
				return nil, nil
			default:
				svc.emit("app:dialog", nil)
				return nil, nil
			}
		},
		UpdateTrayLang: updateTrayLabels,
	})

	// Background low-priority 12-hour catalog sync + periodic session renew + auto-update + quiet tray toast loop.
	go func() {
		ticker := time.NewTicker(bgSyncPollInterval)
		defer ticker.Stop()
		var (
			nextRenewAttempt time.Time
			renewFailCount   int
		)
		for {
			select {
			case <-bgStop:
				return
			case <-ticker.C:
				exitingMu.Lock()
				isExiting := exiting
				exitingMu.Unlock()
				if isExiting {
					continue
				}

				// Periodic proactive session renewal with backoff for long-running tray sessions (>7d).
				now := time.Now()
				if (nextRenewAttempt.IsZero() || !now.Before(nextRenewAttempt)) &&
					sessStore.NeedsProactiveRenew(now.Unix()) &&
					!winutil.ShouldDeferBackgroundSync() {
					if sessStore.TryAutoRenew(context.Background(), false, 0) {
						renewFailCount = 0
						nextRenewAttempt = time.Now().Add(10 * time.Minute)
					} else {
						idx := renewFailCount
						if idx >= len(renewBackoffSchedule) {
							idx = len(renewBackoffSchedule) - 1
						}
						renewFailCount++
						nextRenewAttempt = time.Now().Add(renewBackoffSchedule[idx])
					}
				}

				st := catStore.Status()
				if !st.Stale || st.RetryAfterSeconds > 0 || st.AutomaticRetryAfterSeconds > 0 {
					continue
				}
				if winutil.ShouldDeferBackgroundSync() {
					continue
				}
				res := func() catalog.SyncResult {
					runtime.LockOSThread()
					winutil.SetCurrentThreadBelowNormal()
					defer func() {
						winutil.SetCurrentThreadNormal()
						runtime.UnlockOSThread()
					}()
					return catStore.SyncAutomatic(context.Background(), false)
				}()
				if res.Outcome == "updated" {
					svc.emit("catalog:updated", res)
					_ = auSvc.Run()
					if mainWin != nil && !mainWin.IsVisible() {
						lang := cfgStore.Snapshot().Language
						body := "Chart library updated in the background."
						if lang == "zh-CN" {
							body = "谱面库已在后台自动更新"
						}
						ShowQuietToast(version.AppName, body, false, showMainWindow)
					}
				} else if res.Outcome == "failed" && mainWin != nil && !mainWin.IsVisible() {
					failKey := res.ErrorCode
					if res.Status.AutomaticLastAttemptAt != nil {
						failKey = strconv.FormatInt(*res.Status.AutomaticLastAttemptAt, 10) + ":" + res.ErrorCode
					}
					if failKey != lastFailKey {
						lastFailKey = failKey
						lang := cfgStore.Snapshot().Language
						body := "Automatic chart library sync failed. Open app for details."
						if lang == "zh-CN" {
							body = "后台自动同步谱面库失败，打开应用查看详情"
						}
						ShowQuietToast(version.AppName, body, true, showMainWindow)
					}
				}
			}
		}
	}()

	if err := wailsApp.Run(); err != nil {
		showStartupError(opts.NoBrowser, "Desktop window host failed: "+err.Error())
		return 1
	}
	return 0
}
