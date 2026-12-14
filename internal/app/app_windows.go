//go:build windows

package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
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

	bgSyncPollInterval = 60 * time.Second
)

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
	u32 := windows.NewLazySystemDLL("user32.dll")
	msgBox := u32.NewProc("MessageBoxW")
	titlePtr, _ := windows.UTF16PtrFromString("SpinShare Browser")
	bodyPtr, _ := windows.UTF16PtrFromString("SpinShare Browser failed to start.\n\n" + detail)
	_, _, _ = msgBox.Call(0, uintptr(unsafe.Pointer(bodyPtr)), uintptr(unsafe.Pointer(titlePtr)), 0x10) // MB_ICONERROR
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
	// Ensure gateMutex is released once runtime.json is published (or on error).
	releaseGate := func() {
		if gateMutex != nil {
			gateMutex.Release()
			gateMutex = nil
		}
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

	instMgr := installer.NewManager(cfgStore, installer.ManagerOptions{
		OnJobUpdate: func(snap installer.JobSnapshot) {
			if svc != nil {
				svc.emit("job:updated", snap)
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
			BeginExit: func() {
				exitingMu.Lock()
				exiting = true
				exitingMu.Unlock()
				instMgr.BeginExit()
				prevSvc.SetExiting()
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
		wailsApp      *application.App
		mainWin       *application.WebviewWindow
		tray          *application.SystemTray
		trayOpenItem  *application.MenuItem
		trayQuitItem  *application.MenuItem
		dialogMu      sync.Mutex
		pendingDialog *HostDialog
		forceClose    bool
		lastFailKey   string
		bgStop        = make(chan struct{})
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
		svc.emit("window:state", getWindowState())
	}

	saveWindowGeometry := func() {
		if mainWin == nil {
			return
		}
		maxed := mainWin.IsMaximised()
		cur := cfgStore.Snapshot().WindowSize
		if maxed {
			w, h := 1320, 860
			if cur != nil {
				w, h = cur.Width, cur.Height
			}
			_, _ = cfgStore.SetWindowSize(&config.WindowSize{Width: w, Height: h, Maximized: true})
		} else if !mainWin.IsMinimised() && mainWin.IsVisible() {
			w, h := mainWin.Size()
			if w >= 600 && h >= 400 {
				_, _ = cfgStore.SetWindowSize(&config.WindowSize{Width: w, Height: h, Maximized: false})
			}
		}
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
			saveWindowGeometry()
			exitingMu.Lock()
			forceClose = true
			exitingMu.Unlock()
			if wailsApp != nil {
				wailsApp.Quit()
			}
		}()
	}

	showMainWindow := func() {
		DismissQuietToast()
		if mainWin == nil {
			return
		}
		if mainWin.IsMinimised() {
			mainWin.UnMinimise()
		}
		mainWin.Show()
		mainWin.Focus()
		emitWindowState()
	}

	hideToTray := func() {
		if mainWin == nil {
			return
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

	showHostDialog := func(kind, message string) {
		id, _ := fsguard.RandomHex(8)
		dlg := &HostDialog{
			ID:         id,
			Kind:       kind,
			ActiveJobs: instMgr.ActiveCount(),
			Message:    message,
		}
		dialogMu.Lock()
		pendingDialog = dlg
		dialogMu.Unlock()
		svc.emit("app:dialog", dlg)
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
			if instMgr.ActiveCount() > 0 {
				showHostDialog("exit", "")
			} else {
				beginGracefulExit()
			}
		default: // "ask"
			showHostDialog("close", "")
		}
	}

	windowAction := func(action string) error {
		switch action {
		case "minimize":
			if mainWin != nil {
				mainWin.Minimise()
				emitWindowState()
			}
		case "maximize":
			if mainWin != nil {
				if mainWin.IsMaximised() {
					mainWin.UnMaximise()
				} else {
					mainWin.Maximise()
				}
				emitWindowState()
			}
		case "close":
			requestClose()
		case "show":
			showMainWindow()
		case "hide":
			hideToTray()
		case "exit":
			if instMgr.ActiveCount() > 0 {
				showHostDialog("exit", "")
			} else {
				beginGracefulExit()
			}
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
		BeginExit: func() {
			instMgr.BeginExit()
			prevSvc.SetExiting()
		},
		QuitNow: func() {
			exitingMu.Lock()
			forceClose = true
			exitingMu.Unlock()
			saveWindowGeometry()
			if wailsApp != nil {
				wailsApp.Quit()
			}
		},
	})
	if err != nil {
		return 1
	}
	defer ctrl.Close()

	// Asset middleware: serves /media/preview/<token> read-only OGG streams, zero-copy
	// /local/catalog.json for cached charts, and attaches strict CSP to all HTML/UI assets.
	assetMiddleware := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, preview.MediaPrefix) {
				prevSvc.ServeHTTP(w, r)
				return
			}
			if r.URL.Path == "/local/catalog.json" && r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				raw := catStore.RawData()
				if len(raw) == 0 {
					_, _ = w.Write([]byte("[]"))
					return
				}
				_, _ = w.Write(raw)
				return
			}
			w.Header().Set("Content-Security-Policy", strictCSP)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			next.ServeHTTP(w, r)
		})
	}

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
			close(bgStop)
			svc.killLoginHelper()
			DismissQuietToast()
			instMgr.Close()
			ctrl.Close()
		},
	})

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

	mainWin = wailsApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:                       "main",
		Title:                      version.AppName,
		Width:                      initW,
		Height:                     initH,
		MinWidth:                   600,
		MinHeight:                  400,
		Frameless:                  true,
		StartState:                 startState,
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
	})

	mainWin.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		exitingMu.Lock()
		fc := forceClose
		exitingMu.Unlock()
		if fc {
			return
		}
		e.Cancel()
		requestClose()
	})
	mainWin.OnWindowEvent(events.Common.WindowMaximise, func(_ *application.WindowEvent) { emitWindowState() })
	mainWin.OnWindowEvent(events.Common.WindowUnMaximise, func(_ *application.WindowEvent) { emitWindowState() })
	mainWin.OnWindowEvent(events.Common.WindowMinimise, func(_ *application.WindowEvent) { emitWindowState() })
	mainWin.OnWindowEvent(events.Common.WindowRestore, func(_ *application.WindowEvent) { emitWindowState() })
	mainWin.OnWindowEvent(events.Common.WindowFocus, func(_ *application.WindowEvent) {
		DismissQuietToast()
		svc.emit("window:focus", true)
	})

	// Build System Tray with 2 localized menu items matching v2.4.0.
	trayMenu := wailsApp.NewMenu()
	trayOpenItem = trayMenu.Add("Open SpinShare Browser").OnClick(func(_ *application.Context) {
		showMainWindow()
	})
	trayMenu.AddSeparator()
	trayQuitItem = trayMenu.Add("Quit app").OnClick(func(_ *application.Context) {
		if instMgr.ActiveCount() > 0 {
			showMainWindow()
			showHostDialog("exit", "")
		} else {
			beginGracefulExit()
		}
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
	tray.OnDoubleClick(showMainWindow)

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
			return d.PromptForSingleSelection()
		},
		PromptZipFile: func(title string) (string, error) {
			return wailsApp.Dialog.OpenFile().
				SetTitle(title).
				CanChooseFiles(true).
				CanChooseDirectories(false).
				AddFilter("SpinShare Chart Archive (*.zip)", "*.zip").
				AttachToWindow(mainWin).
				PromptForSingleSelection()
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
		ResolveHostDialog: func(id, action string, remember bool) error {
			dialogMu.Lock()
			dlg := pendingDialog
			if dlg == nil || dlg.ID != id {
				dialogMu.Unlock()
				return nil
			}
			pendingDialog = nil
			dialogMu.Unlock()
			svc.emit("app:dialog", nil)

			switch dlg.Kind {
			case "close":
				switch action {
				case "tray":
					if remember {
						if updated, err := cfgStore.SetCloseBehavior("tray"); err == nil {
							svc.emit("config:updated", updated)
						}
					}
					hideToTray()
				case "exit":
					if remember {
						if updated, err := cfgStore.SetCloseBehavior("exit"); err == nil {
							svc.emit("config:updated", updated)
						}
					}
					if instMgr.ActiveCount() > 0 {
						showHostDialog("exit", "")
					} else {
						beginGracefulExit()
					}
				}
			case "exit":
				if action == "wait_exit" || action == "exit" {
					beginGracefulExit()
				}
			}
			return nil
		},
		UpdateTrayLang: updateTrayLabels,
	})

	// Background low-priority 12-hour catalog sync + auto-update + quiet tray toast loop.
	go func() {
		ticker := time.NewTicker(bgSyncPollInterval)
		defer ticker.Stop()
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

	// Startup handshake complete — release maintenance gate before entering GUI message loop.
	releaseGate()

	if err := wailsApp.Run(); err != nil {
		showStartupError(opts.NoBrowser, "Desktop window host failed: "+err.Error())
		return 1
	}
	return 0
}
