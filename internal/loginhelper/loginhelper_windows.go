//go:build windows

package loginhelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/session"
	"github.com/a3ho/SpinShareBrowser/internal/version"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

const (
	ExitCaptured  = 0
	ExitError     = 1
	ExitCancelled = 2

	loginURL       = "https://spinsha.re/login"
	loginTimeout   = 600 * time.Second
	pollTimerID    = 1
	pollIntervalMS = 2000

	wmDestroy    = 0x0002
	wmSize       = 0x0005
	wmClose      = 0x0010
	wmGetMinMax  = 0x0024
	wmTimer      = 0x0113
	wmDPIChanged = 0x02E0
	wmAppDone    = 0x8000 + 101

	wsOverlappedWindow = 0x00CF0000
	cwUseDefault       = 0x80000000
	swShow             = 5
	swpNoZOrder        = 0x0004
	swpNoActivate      = 0x0010
	dwmwaUseDarkMode   = 20
)

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	gdi32                = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi               = windows.NewLazySystemDLL("dwmapi.dll")
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procShowWindow       = user32.NewProc("ShowWindow")
	procUpdateWindow     = user32.NewProc("UpdateWindow")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procPostMessageW     = user32.NewProc("PostMessageW")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procSetTimer                 = user32.NewProc("SetTimer")
	procKillTimer                = user32.NewProc("KillTimer")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
	procCreateSolidBrush         = gdi32.NewProc("CreateSolidBrush")
	procDeleteObject             = gdi32.NewProc("DeleteObject")
	procDwmSetWinAttr            = dwmapi.NewProc("DwmSetWindowAttribute")
	procCoTaskMemFree            = ole32.NewProc("CoTaskMemFree")
	procSetProcessDpiAwareness   = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetDpiForSystem          = user32.NewProc("GetDpiForSystem")
	procSystemParametersInfoW    = user32.NewProc("SystemParametersInfoW")
	procLoadIconW                = user32.NewProc("LoadIconW")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
)

const (
	spiGetWorkArea = 0x0030
)

type winRect struct {
	Left, Top, Right, Bottom int32
}

// IsAllowedLoginURL enforces the strict navigation allowlist for the isolated login helper:
// strictly https:// on spinsha.re (and standard OAuth/2FA/turnstile hosts if SpinShare redirects).
// Rejects http:, javascript:, file:, data:, custom URI schemes, and unrelated origins.
func IsAllowedLoginURL(raw string) bool {
	if raw == "" || len(raw) > 4096 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	if session.IsSpinShareDomain(host) {
		return true
	}
	// Minimal OAuth / 2FA / anti-abuse verification providers only.
	allowedSuffixes := []string{
		"discord.com",
		"discordapp.com",
		"steamcommunity.com",
		"accounts.google.com",
		"github.com",
		"challenges.cloudflare.com",
		"hcaptcha.com",
	}
	for _, suf := range allowedSuffixes {
		if host == suf || strings.HasSuffix(host, "."+suf) {
			return true
		}
	}
	return false
}

// IsSpinShareOrigin strictly verifies that raw is an https://spinsha.re URL.
func IsSpinShareOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Hostname(), "spinsha.re") && (u.Port() == "" || u.Port() == "443")
}

// --- Raw COM bindings for WebView2 hardening & async GetCookies callback ---

type iCoreWebView2NavStartingArgsVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	GetURI         uintptr
	GetIsUserInit  uintptr
	GetIsRedirect  uintptr
	GetReqHeaders  uintptr
	GetCancel      uintptr
	PutCancel      uintptr
	GetNavID       uintptr
}

type iCoreWebView2NavStartingArgs struct {
	vtbl *iCoreWebView2NavStartingArgsVtbl
}

type iCoreWebView2NewWindowArgsVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	GetURI         uintptr
	PutNewWindow   uintptr
	GetNewWindow   uintptr
	PutHandled     uintptr
	GetHandled     uintptr
}

type iCoreWebView2NewWindowArgs struct {
	vtbl *iCoreWebView2NewWindowArgsVtbl
}

type iCoreWebView2ExtURISchemeArgsVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	GetURI         uintptr
	GetInitiating  uintptr
	GetIsUserInit  uintptr
	GetCancel      uintptr
	PutCancel      uintptr
}

type iCoreWebView2ExtURISchemeArgs struct {
	vtbl *iCoreWebView2ExtURISchemeArgsVtbl
}

type iCoreWebView2Settings4Vtbl struct {
	QueryInterface                      uintptr
	AddRef                              uintptr
	Release                             uintptr
	GetIsScriptEnabled                  uintptr
	PutIsScriptEnabled                  uintptr
	GetIsWebMessageEnabled              uintptr
	PutIsWebMessageEnabled              uintptr
	GetAreDefaultScriptDialogsEnabled   uintptr
	PutAreDefaultScriptDialogsEnabled   uintptr
	GetIsStatusBarEnabled               uintptr
	PutIsStatusBarEnabled               uintptr
	GetAreDevToolsEnabled               uintptr
	PutAreDevToolsEnabled               uintptr
	GetAreDefaultContextMenusEnabled    uintptr
	PutAreDefaultContextMenusEnabled    uintptr
	GetAreHostObjectsAllowed            uintptr
	PutAreHostObjectsAllowed            uintptr
	GetIsZoomControlEnabled             uintptr
	PutIsZoomControlEnabled             uintptr
	GetIsBuiltInErrorPageEnabled        uintptr
	PutIsBuiltInErrorPageEnabled        uintptr
	GetUserAgent                        uintptr
	PutUserAgent                        uintptr
	GetAreBrowserAcceleratorKeysEnabled uintptr
	PutAreBrowserAcceleratorKeysEnabled uintptr
	GetIsPasswordAutosaveEnabled        uintptr
	PutIsPasswordAutosaveEnabled        uintptr
	GetIsGeneralAutofillEnabled         uintptr
	PutIsGeneralAutofillEnabled         uintptr
}

type iCoreWebView2Settings4 struct {
	vtbl *iCoreWebView2Settings4Vtbl
}

// Generic COM object with an indexed vtable array (avoids uintptr -> unsafe.Pointer arithmetic).
type comRawObject struct {
	vtbl *[140]uintptr
}

// Generic COM event/completion handler with 3-arg Invoke(this, arg1, arg2) HRESULT.
type comHandler3Vtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	Invoke         uintptr
}

type comHandler3 struct {
	vtbl *comHandler3Vtbl
}

func newCOMHandler3(invoke func(this uintptr, arg1 uintptr, arg2 unsafe.Pointer) uintptr) *comHandler3 {
	v := &comHandler3Vtbl{
		QueryInterface: windows.NewCallback(func(this uintptr, _ unsafe.Pointer, ppv *uintptr) uintptr {
			if ppv != nil {
				*ppv = this
			}
			return 0
		}),
		AddRef:  windows.NewCallback(func(_ uintptr) uintptr { return 1 }),
		Release: windows.NewCallback(func(_ uintptr) uintptr { return 1 }),
		Invoke:  windows.NewCallback(invoke),
	}
	return &comHandler3{vtbl: v}
}

// callCookieManagerGetCookies invokes ICoreWebView2CookieManager::GetCookies(uri, handler)
// via COM vtable slot 5 (QI=0, AddRef=1, Release=2, CreateCookie=3, CopyCookie=4, GetCookies=5),
// avoiding the signature bug in go-webview2@v1.0.23's wrapper.
func callCookieManagerGetCookies(cm *edge.ICoreWebView2CookieManager, uri string, onComplete func(hr uintptr, list *edge.ICoreWebView2CookieList)) (*comHandler3, error) {
	uriPtr, err := windows.UTF16PtrFromString(uri)
	if err != nil {
		return nil, err
	}
	handler := newCOMHandler3(func(_ uintptr, hr uintptr, listPtr unsafe.Pointer) uintptr {
		var list *edge.ICoreWebView2CookieList
		if listPtr != nil {
			list = (*edge.ICoreWebView2CookieList)(listPtr)
		}
		onComplete(hr, list)
		return 0
	})
	rawCM := (*comRawObject)(unsafe.Pointer(cm))
	getCookiesProc := rawCM.vtbl[5]
	hr, _, _ := syscall.SyscallN(
		getCookiesProc,
		uintptr(unsafe.Pointer(cm)),
		uintptr(unsafe.Pointer(uriPtr)),
		uintptr(unsafe.Pointer(handler)),
	)
	if hr != 0 {
		return nil, syscall.Errno(hr)
	}
	return handler, nil
}

// attachHardeningHandlers attaches WebView2 security restrictions directly via COM vtables.
func attachHardeningHandlers(wv2 *edge.ICoreWebView2_2) (keepAlive []any) {
	if wv2 == nil {
		return nil
	}
	rawWV := (*comRawObject)(unsafe.Pointer(wv2))
	slot := func(idx int) uintptr {
		return rawWV.vtbl[idx]
	}

	// Slot 7: ICoreWebView2::add_NavigationStarting
	var navTok int64
	navHandler := newCOMHandler3(func(_ uintptr, _ uintptr, argsPtr unsafe.Pointer) uintptr {
		if argsPtr == nil {
			return 0
		}
		args := (*iCoreWebView2NavStartingArgs)(argsPtr)
		var uriPtr *uint16
		hr, _, _ := syscall.SyscallN(args.vtbl.GetURI, uintptr(argsPtr), uintptr(unsafe.Pointer(&uriPtr)))
		if hr == 0 && uriPtr != nil {
			u := windows.UTF16PtrToString(uriPtr)
			procCoTaskMemFree.Call(uintptr(unsafe.Pointer(uriPtr)))
			if !IsAllowedLoginURL(u) {
				_, _, _ = syscall.SyscallN(args.vtbl.PutCancel, uintptr(argsPtr), 1)
			}
		}
		return 0
	})
	_, _, _ = syscall.SyscallN(slot(7), uintptr(unsafe.Pointer(wv2)), uintptr(unsafe.Pointer(navHandler)), uintptr(unsafe.Pointer(&navTok)))
	keepAlive = append(keepAlive, navHandler)

	// Slot 44: ICoreWebView2::add_NewWindowRequested -> PutHandled(TRUE)
	var newWinTok int64
	newWinHandler := newCOMHandler3(func(_ uintptr, _ uintptr, argsPtr unsafe.Pointer) uintptr {
		if argsPtr != nil {
			args := (*iCoreWebView2NewWindowArgs)(argsPtr)
			_, _, _ = syscall.SyscallN(args.vtbl.PutHandled, uintptr(argsPtr), 1)
		}
		return 0
	})
	_, _, _ = syscall.SyscallN(slot(44), uintptr(unsafe.Pointer(wv2)), uintptr(unsafe.Pointer(newWinHandler)), uintptr(unsafe.Pointer(&newWinTok)))
	keepAlive = append(keepAlive, newWinHandler)

	// QueryInterface for ICoreWebView2_18 ({7A626017-28BE-49B2-B865-3BA2B3522D90}) to block LaunchingExternalUriScheme.
	// Verified COM vtable slot count across WebView2 inheritance chain:
	//   IUnknown(3) + ICoreWebView2(58) + _2(7) + _3(5) + _4(4) + _5(2) + _6(1) + _7(1)
	//   + _8(7) + _9(9) + _10(2) + _11(3) + _12(3) + _13(1) + _14(3) + _15(4) + _16(3) + _17(1) = 117.
	// Slot 117 = add_LaunchingExternalUriScheme, Slot 118 = remove_LaunchingExternalUriScheme.
	const slotAddLaunchingExternalURIScheme = 117
	iidWV18 := windows.GUID{
		Data1: 0x7A626017,
		Data2: 0x28BE,
		Data3: 0x49B2,
		Data4: [8]byte{0xB8, 0x65, 0x3B, 0xA2, 0xB3, 0x52, 0x2D, 0x90},
	}
	var wv18 *comRawObject
	hr, _, _ := syscall.SyscallN(slot(0), uintptr(unsafe.Pointer(wv2)), uintptr(unsafe.Pointer(&iidWV18)), uintptr(unsafe.Pointer(&wv18)))
	if hr == 0 && wv18 != nil {
		extHandler := newCOMHandler3(func(_ uintptr, _ uintptr, argsPtr unsafe.Pointer) uintptr {
			if argsPtr != nil {
				args := (*iCoreWebView2ExtURISchemeArgs)(argsPtr)
				_, _, _ = syscall.SyscallN(args.vtbl.PutCancel, uintptr(argsPtr), 1)
			}
			return 0
		})
		addExtProc := wv18.vtbl[slotAddLaunchingExternalURIScheme]
		var extTok int64
		if addExtProc != 0 {
			if hrExt, _, _ := syscall.SyscallN(addExtProc, uintptr(unsafe.Pointer(wv18)), uintptr(unsafe.Pointer(extHandler)), uintptr(unsafe.Pointer(&extTok))); hrExt == 0 {
				keepAlive = append(keepAlive, extHandler)
			}
		}
		_, _, _ = syscall.SyscallN(wv18.vtbl[2], uintptr(unsafe.Pointer(wv18)))
	}

	// Harden base ICoreWebView2Settings unconditionally first, then ICoreWebView2Settings4 for autofill.
	var baseSettings *iCoreWebView2Settings4
	if hr, _, _ := syscall.SyscallN(slot(3), uintptr(unsafe.Pointer(wv2)), uintptr(unsafe.Pointer(&baseSettings))); hr == 0 && baseSettings != nil {
		// Base ICoreWebView2Settings methods (slots 3..19, guaranteed on every WebView2 runtime):
		_, _, _ = syscall.SyscallN(baseSettings.vtbl.PutAreDevToolsEnabled, uintptr(unsafe.Pointer(baseSettings)), 0)
		_, _, _ = syscall.SyscallN(baseSettings.vtbl.PutAreDefaultContextMenusEnabled, uintptr(unsafe.Pointer(baseSettings)), 0)
		_, _, _ = syscall.SyscallN(baseSettings.vtbl.PutAreDefaultScriptDialogsEnabled, uintptr(unsafe.Pointer(baseSettings)), 0)
		_, _, _ = syscall.SyscallN(baseSettings.vtbl.PutIsStatusBarEnabled, uintptr(unsafe.Pointer(baseSettings)), 0)
		_, _, _ = syscall.SyscallN(baseSettings.vtbl.PutAreHostObjectsAllowed, uintptr(unsafe.Pointer(baseSettings)), 0)

		// ICoreWebView2Settings3+ (BrowserAcceleratorKeys) & Settings4 (PasswordAutosave & GeneralAutofill):
		iidSettings4 := windows.GUID{
			Data1: 0xCB56846C,
			Data2: 0x4168,
			Data3: 0x4D53,
			Data4: [8]byte{0xB0, 0x4F, 0x03, 0xB6, 0xD6, 0x79, 0x6F, 0xF2},
		}
		var s4 *iCoreWebView2Settings4
		if hr4, _, _ := syscall.SyscallN(baseSettings.vtbl.QueryInterface, uintptr(unsafe.Pointer(baseSettings)), uintptr(unsafe.Pointer(&iidSettings4)), uintptr(unsafe.Pointer(&s4))); hr4 == 0 && s4 != nil {
			_, _, _ = syscall.SyscallN(s4.vtbl.PutAreBrowserAcceleratorKeysEnabled, uintptr(unsafe.Pointer(s4)), 0)
			_, _, _ = syscall.SyscallN(s4.vtbl.PutIsPasswordAutosaveEnabled, uintptr(unsafe.Pointer(s4)), 0)
			_, _, _ = syscall.SyscallN(s4.vtbl.PutIsGeneralAutofillEnabled, uintptr(unsafe.Pointer(s4)), 0)
			_, _, _ = syscall.SyscallN(s4.vtbl.Release, uintptr(unsafe.Pointer(s4)))
		}
		_, _, _ = syscall.SyscallN(baseSettings.vtbl.Release, uintptr(unsafe.Pointer(baseSettings)))
	}
	return keepAlive
}

func getCurrentSourceURL(wv2 *edge.ICoreWebView2_2) string {
	if wv2 == nil {
		return ""
	}
	rawWV := (*comRawObject)(unsafe.Pointer(wv2))
	getSourceProc := rawWV.vtbl[4]
	var srcPtr *uint16
	hr, _, _ := syscall.SyscallN(getSourceProc, uintptr(unsafe.Pointer(wv2)), uintptr(unsafe.Pointer(&srcPtr)))
	if hr != 0 || srcPtr == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(srcPtr)))
	return windows.UTF16PtrToString(srcPtr)
}

// callControllerClose invokes ICoreWebView2Controller::Close() via COM vtable slot 24
// so msedgewebview2.exe immediately releases its UserDataFolder locks before profile removal.
func callControllerClose(ctrl *edge.ICoreWebView2Controller) {
	if ctrl == nil {
		return
	}
	const slotControllerClose = 24
	rawCtrl := (*comRawObject)(unsafe.Pointer(ctrl))
	if rawCtrl.vtbl[slotControllerClose] != 0 {
		_, _, _ = syscall.SyscallN(rawCtrl.vtbl[slotControllerClose], uintptr(unsafe.Pointer(ctrl)))
	}
}

func releaseCOMObject(ptr unsafe.Pointer) {
	if ptr == nil {
		return
	}
	raw := (*comRawObject)(ptr)
	if raw.vtbl[2] != 0 {
		_, _, _ = syscall.SyscallN(raw.vtbl[2], uintptr(ptr))
	}
}

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type winPoint struct{ X, Y int32 }
type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}
type minMaxInfo struct {
	Reserved     winPoint
	MaxSize      winPoint
	MaxPosition  winPoint
	MinTrackSize winPoint
	MaxTrackSize winPoint
}

// Run launches the isolated --login-helper process window (fallback web sign-in),
// properly Per-Monitor DPI-aware, centered on screen with the app icon, navigates strictly
// to https://spinsha.re/login in a one-shot temporary WebView2 UserDataFolder, captures
// authenticated spinsha.re cookies directly into DPAPI session.dat, wipes WebView2 cookies
// and the temporary profile directory, and returns an exit code.
func Run(stateDir, language string) int {
	runtime.LockOSThread()

	// Enable Per-Monitor DPI Awareness v2 (-4 = DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2)
	// so the window is never blurry or cramped on 125%/150%/200% Windows displays.
	if procSetProcessDpiAwareness.Find() == nil {
		const dpiAwarePerMonitorV2 = ^uintptr(3) // -4
		_, _, _ = procSetProcessDpiAwareness.Call(dpiAwarePerMonitorV2)
	}

	cleanState, err := fsguard.ValidateDirectorySyntax(stateDir)
	if err != nil {
		return ExitError
	}
	tempRoot := filepath.Join(cleanState, "Temp")
	if _, err := fsguard.EnsureOwnerMarker(tempRoot, "temp"); err != nil {
		return ExitError
	}
	randSuffix, err := fsguard.RandomHex(6)
	if err != nil {
		return ExitError
	}
	ephemeralProfile := filepath.Join(tempRoot, "login-"+randSuffix)
	if err := os.MkdirAll(ephemeralProfile, 0o700); err != nil {
		return ExitError
	}
	defer func() {
		for attempt := 0; attempt < 8; attempt++ {
			if err := os.RemoveAll(ephemeralProfile); err == nil {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()

	sessStore := session.NewStore(cleanState, tempRoot, session.StoreOptions{})

	var hInstance windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &hInstance)
	className, _ := windows.UTF16PtrFromString("SpinShareLoginHelperWindow")
	winTitle := "Sign in to SpinShare"
	if language == "zh-CN" {
		winTitle = "登录 SpinShare"
	}
	titlePtr, _ := windows.UTF16PtrFromString(winTitle)

	bgBrush, _, _ := procCreateSolidBrush.Call(0x00141110) // #101114 in BGR
	defer func() {
		if bgBrush != 0 {
			procDeleteObject.Call(bgBrush)
		}
	}()

	// Compute DPI-scaled, centered geometry (960x700 logical px, clamped to 86% of work area).
	dpi := int32(96)
	if procGetDpiForSystem.Find() == nil {
		if r, _, _ := procGetDpiForSystem.Call(); r >= 96 && r <= 480 {
			dpi = int32(r)
		}
	}
	scale := func(logical int32) int32 { return (logical * dpi) / 96 }
	winW := scale(960)
	winH := scale(700)
	minW := scale(520)
	minH := scale(580)
	posX := uintptr(cwUseDefault)
	posY := uintptr(cwUseDefault)
	var work winRect
	if r, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0); r != 0 {
		workW := work.Right - work.Left
		workH := work.Bottom - work.Top
		if maxW := (workW * 86) / 100; winW > maxW && maxW > 400 {
			winW = maxW
		}
		if maxH := (workH * 86) / 100; winH > maxH && maxH > 400 {
			winH = maxH
		}
		posX = uintptr(work.Left + (workW-winW)/2)
		posY = uintptr(work.Top + (workH-winH)/2)
	}

	var appIcon windows.Handle
	if r, _, _ := procLoadIconW.Call(uintptr(hInstance), 1); r != 0 { // MAKEINTRESOURCE(1) embedded by winres
		appIcon = windows.Handle(r)
	}

	var (
		chromium      *edge.Chromium
		wv2           *edge.ICoreWebView2_2
		keepAlive     []any
		mu            sync.Mutex
		saveMu        sync.Mutex
		capturing     bool
		closedByUser  bool
		webviewClosed bool
		exitCode      = ExitCancelled
		startTime     = time.Now()
		hwndGlobal    uintptr
	)

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	// closeWebView must run on the UI/STA thread BEFORE DestroyWindow so WebView2
	// flushes DeleteAllCookies, executes ICoreWebView2Controller::Close(), and releases
	// COM references — letting msedgewebview2.exe release ephemeralProfile immediately.
	closeWebView := func() {
		if webviewClosed || chromium == nil {
			return
		}
		webviewClosed = true
		chromium.ShuttingDown()
		if cm, err := chromium.GetCookieManager(); err == nil && cm != nil {
			_ = cm.DeleteAllCookies()
			cm.Release()
		}
		if wv2 != nil {
			wv2.Release()
			wv2 = nil
		}
		if ctrl := chromium.GetController(); ctrl != nil {
			callControllerClose(ctrl)
			ctrl.Release()
		}
		if env := chromium.Environment(); env != nil {
			releaseCOMObject(unsafe.Pointer(env))
		}
	}

	finishWith := func(code int) {
		mu.Lock()
		if closedByUser {
			mu.Unlock()
			return
		}
		exitCode = code
		mu.Unlock()
		if hwndGlobal != 0 {
			procPostMessageW.Call(hwndGlobal, wmAppDone, 0, 0)
		}
	}

	probeSession := func() {
		mu.Lock()
		if capturing || closedByUser {
			mu.Unlock()
			return
		}
		if time.Since(startTime) > loginTimeout {
			mu.Unlock()
			finishWith(ExitCancelled)
			return
		}
		mu.Unlock()

		if wv2 == nil || chromium == nil || webviewClosed {
			return
		}
		src := getCurrentSourceURL(wv2)
		if !IsSpinShareOrigin(src) {
			return
		}
		parsed, err := url.Parse(src)
		if err != nil || strings.HasPrefix(strings.ToLower(parsed.Path), "/login") {
			return
		}

		// Inspect DOM strictly on https://spinsha.re for signed-in profile link.
		const js = `(function(){try{var a=document.querySelectorAll('aside a[href^="/user/"]');for(var i=0;i<Math.min(a.length,8);i++){var m=(a[i].getAttribute('href')||'').match(/^\/user\/(\d+)(?:\/|$)/);if(m){window.chrome.webview.postMessage(JSON.stringify({type:'login_detected',userId:Number(m[1]),ua:navigator.userAgent||''}));return;}}}catch(e){}})();`
		chromium.Eval(js)
	}

	wndProc := windows.NewCallback(func(hwnd uintptr, msg uint32, wParam uintptr, lParam unsafe.Pointer) uintptr {
		switch msg {
		case wmSize:
			if chromium != nil && !webviewClosed {
				chromium.Resize()
			}
			return 0
		case wmDPIChanged:
			newDPI := int32(wParam & 0xFFFF)
			if newDPI >= 96 && newDPI <= 480 {
				dpi = newDPI
				minW = scale(520)
				minH = scale(580)
			}
			if lParam != nil {
				suggested := (*winRect)(lParam)
				_, _, _ = procSetWindowPos.Call(
					hwnd,
					0,
					uintptr(suggested.Left),
					uintptr(suggested.Top),
					uintptr(suggested.Right-suggested.Left),
					uintptr(suggested.Bottom-suggested.Top),
					swpNoZOrder|swpNoActivate,
				)
			}
			if chromium != nil && !webviewClosed {
				chromium.Resize()
			}
			return 0
		case wmGetMinMax:
			if lParam != nil {
				mmi := (*minMaxInfo)(lParam)
				mmi.MinTrackSize.X = minW
				mmi.MinTrackSize.Y = minH
			}
			return 0
		case wmTimer:
			if wParam == pollTimerID {
				probeSession()
			}
			return 0
		case wmAppDone:
			procKillTimer.Call(hwnd, pollTimerID)
			closeWebView()
			procDestroyWindow.Call(hwnd)
			return 0
		case wmClose:
			saveMu.Lock()
			mu.Lock()
			closedByUser = true
			exitCode = ExitCancelled
			mu.Unlock()
			cancelRun()
			saveMu.Unlock()
			procKillTimer.Call(hwnd, pollTimerID)
			closeWebView()
			procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			procPostQuitMessage.Call(0)
			return 0
		}
		r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, uintptr(lParam))
		return r
	})

	wc := wndClassExW{
		Size:       uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:    wndProc,
		Instance:   hInstance,
		Icon:       appIcon,
		IconSm:     appIcon,
		Background: windows.Handle(bgBrush),
		ClassName:  className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlappedWindow,
		uintptr(posX),
		uintptr(posY),
		uintptr(winW),
		uintptr(winH),
		0,
		0,
		uintptr(hInstance),
		0,
	)
	if hwnd == 0 {
		return ExitError
	}
	hwndGlobal = hwnd

	dark := int32(1)
	procDwmSetWinAttr.Call(hwnd, dwmwaUseDarkMode, uintptr(unsafe.Pointer(&dark)), unsafe.Sizeof(dark))
	procShowWindow.Call(hwnd, swShow)
	procUpdateWindow.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)

	chromium = edge.NewChromium()
	chromium.DataPath = ephemeralProfile
	chromium.Debug = false
	chromium.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)

	chromium.MessageCallback = func(message string, _ *edge.ICoreWebView2, _ *edge.ICoreWebView2WebMessageReceivedEventArgs) {
		var payload struct {
			Type   string `json:"type"`
			UserID int64  `json:"userId"`
			UA     string `json:"ua"`
		}
		if err := json.Unmarshal([]byte(message), &payload); err != nil || payload.Type != "login_detected" || payload.UserID <= 0 {
			return
		}
		// Double-check origin strictly right at capture time!
		if !IsSpinShareOrigin(getCurrentSourceURL(wv2)) {
			return
		}

		mu.Lock()
		if capturing {
			mu.Unlock()
			return
		}
		capturing = true
		mu.Unlock()

		cm, err := chromium.GetCookieManager()
		if err != nil || cm == nil {
			finishWith(ExitError)
			return
		}
		h, err := callCookieManagerGetCookies(cm, "https://spinsha.re", func(hr uintptr, list *edge.ICoreWebView2CookieList) {
			defer func() {
				_ = cm.DeleteAllCookies()
				cm.Release()
			}()
			if hr != 0 || list == nil {
				finishWith(ExitError)
				return
			}
			defer list.Release()
			count, err := list.GetCount()
			if err != nil || count == 0 {
				finishWith(ExitError)
				return
			}
			var captured []session.Cookie
			for i := uint32(0); i < count; i++ {
				ck, err := list.GetItem(i)
				if err != nil || ck == nil {
					continue
				}
				name, _ := ck.GetName()
				val, _ := ck.GetValue()
				dom, _ := ck.GetDomain()
				pth, _ := ck.GetPath()
				exp, _ := ck.GetExpires()
				sec, _ := ck.GetIsSecure()
				ck.Release()
				if !session.IsSpinShareDomain(dom) || strings.TrimSpace(name) == "" || session.IsAnalyticsCookie(name) {
					continue
				}
				var expPtr *int64
				if exp > 978307200 {
					v := int64(exp)
					expPtr = &v
				}
				captured = append(captured, session.Cookie{
					Name:    name,
					Value:   val,
					Domain:  dom,
					Path:    pth,
					Expires: expPtr,
					Secure:  sec,
				})
			}
			if len(captured) == 0 {
				finishWith(ExitError)
				return
			}
			ua := strings.TrimSpace(payload.UA)
			if ua == "" {
				ua = version.UserAgent()
			}
			go func() {
				username, err := fetchUsername(runCtx, payload.UserID, ua, captured)
				if err != nil || username == "" {
					if runCtx.Err() != nil {
						return
					}
					finishWith(ExitError)
					return
				}
				saveMu.Lock()
				mu.Lock()
				aborted := closedByUser || runCtx.Err() != nil
				mu.Unlock()
				if aborted {
					saveMu.Unlock()
					return
				}
				saveErr := sessStore.Save(session.Data{
					SchemaVersion: 1,
					Identity: session.Identity{
						UserID:      payload.UserID,
						Username:    username,
						UserAgent:   ua,
						ConnectedAt: time.Now().UTC().Format(time.RFC3339),
					},
					Cookies: captured,
				})
				saveMu.Unlock()
				if saveErr != nil {
					finishWith(ExitError)
					return
				}
				finishWith(ExitCaptured)
			}()
		})
		if err != nil {
			_ = cm.DeleteAllCookies()
			cm.Release()
			finishWith(ExitError)
			return
		}
		keepAlive = append(keepAlive, h)
	}

	chromium.NavigationCompletedCallback = func(_ *edge.ICoreWebView2, _ *edge.ICoreWebView2NavigationCompletedEventArgs) {
		probeSession()
	}

	if !chromium.Embed(hwnd) {
		return ExitError
	}
	if ctrl := chromium.GetController(); ctrl != nil {
		if coreWV, err := ctrl.GetCoreWebView2(); err == nil && coreWV != nil {
			wv2, _ = coreWV.QueryInterface2()
			coreWV.Release()
		}
	}
	_ = chromium.PutIsPasswordAutosaveEnabled(false)
	_ = chromium.PutIsGeneralAutofillEnabled(false)
	keepAlive = append(keepAlive, attachHardeningHandlers(wv2)...)
	chromium.Resize()
	chromium.Navigate(loginURL)

	procSetTimer.Call(hwnd, pollTimerID, pollIntervalMS, 0)

	var msg winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	// Ensure WebView2 is torn down even if the message loop exited abnormally.
	closeWebView()
	runtime.KeepAlive(keepAlive)

	mu.Lock()
	code := exitCode
	mu.Unlock()
	return code
}

func fetchUsername(parentCtx context.Context, userID int64, ua string, cookies []session.Cookie) (string, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("https://spinsha.re/api/user/%d", userID), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/json")
	var parts []string
	for _, c := range cookies {
		parts = append(parts, c.Name+"="+c.Value)
	}
	req.Header.Set("Cookie", strings.Join(parts, "; "))

	hc := &http.Client{Timeout: 15 * time.Second, Transport: winutil.NewHTTPTransport(nil)}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("failed fetching user profile")
	}
	var env struct {
		Status int `json:"status"`
		Data   struct {
			Username string `json:"username"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return "", err
	}
	if env.Status != 200 || strings.TrimSpace(env.Data.Username) == "" {
		return "", errors.New("empty username in profile response")
	}
	return strings.TrimSpace(env.Data.Username), nil
}
