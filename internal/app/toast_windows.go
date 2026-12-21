//go:build windows

package app

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/a3ho/SpinShareBrowser/internal/winutil"
	"golang.org/x/sys/windows"
)

const (
	wsPopup           = 0x80000000
	wsExTopmost       = 0x00000008
	wsExToolWindow    = 0x00000080
	wsExLayered       = 0x00080000
	wsExNoActivate    = 0x08000000
	swShowNoActivate  = 4
	lwaAlpha          = 0x2
	spiGetWorkArea    = 0x0030
	dwmwaCornerPref   = 33
	dwmwcpRound       = 2
	wmPaint           = 0x000F
	wmClose           = 0x0010
	wmLButtonUp       = 0x0202
	wmTimer           = 0x0113
	wmDestroy         = 0x0002
	dtLeft            = 0x0000
	dtWordBreak       = 0x0010
	dtEndEllipsis     = 0x8000
	transparentBkMode = 1
	logPixelsX        = 88
	mdtEffectiveDPI   = 0
	monDefToNearest   = 2

	toastLogicalWidth  = int32(340)
	toastLogicalHeight = int32(84)
)

var (
	toastUser32             = windows.NewLazySystemDLL("user32.dll")
	toastGdi32              = windows.NewLazySystemDLL("gdi32.dll")
	toastDwm                = windows.NewLazySystemDLL("dwmapi.dll")
	toastShcore             = windows.NewLazySystemDLL("shcore.dll")
	toastRegisterClassExW   = toastUser32.NewProc("RegisterClassExW")
	toastCreateWindowExW    = toastUser32.NewProc("CreateWindowExW")
	toastDefWindowProcW     = toastUser32.NewProc("DefWindowProcW")
	toastShowWindow         = toastUser32.NewProc("ShowWindow")
	toastDestroyWindow      = toastUser32.NewProc("DestroyWindow")
	toastSetLayeredAttr     = toastUser32.NewProc("SetLayeredWindowAttributes")
	toastSysParamInfoW      = toastUser32.NewProc("SystemParametersInfoW")
	toastMonitorFromPoint   = toastUser32.NewProc("MonitorFromPoint")
	toastGetDpiForSystem    = toastUser32.NewProc("GetDpiForSystem")
	toastGetDC              = toastUser32.NewProc("GetDC")
	toastReleaseDC          = toastUser32.NewProc("ReleaseDC")
	toastSetWindowRgn       = toastUser32.NewProc("SetWindowRgn")
	toastBeginPaint         = toastUser32.NewProc("BeginPaint")
	toastEndPaint           = toastUser32.NewProc("EndPaint")
	toastFillRect           = toastUser32.NewProc("FillRect")
	toastDrawTextW          = toastUser32.NewProc("DrawTextW")
	toastGetMessageW        = toastUser32.NewProc("GetMessageW")
	toastTranslateMessage   = toastUser32.NewProc("TranslateMessage")
	toastDispatchMessageW   = toastUser32.NewProc("DispatchMessageW")
	toastPostQuitMessage    = toastUser32.NewProc("PostQuitMessage")
	toastPostMessageW       = toastUser32.NewProc("PostMessageW")
	toastSetTimer           = toastUser32.NewProc("SetTimer")
	toastKillTimer          = toastUser32.NewProc("KillTimer")
	toastCreateSolidBrush   = toastGdi32.NewProc("CreateSolidBrush")
	toastCreateRoundRectRgn = toastGdi32.NewProc("CreateRoundRectRgn")
	toastCreateFontW        = toastGdi32.NewProc("CreateFontW")
	toastGetDeviceCaps      = toastGdi32.NewProc("GetDeviceCaps")
	toastSelectObject       = toastGdi32.NewProc("SelectObject")
	toastDeleteObject       = toastGdi32.NewProc("DeleteObject")
	toastSetBkMode          = toastGdi32.NewProc("SetBkMode")
	toastSetTextColor       = toastGdi32.NewProc("SetTextColor")
	toastDwmSetWinAttr      = toastDwm.NewProc("DwmSetWindowAttribute")
	toastGetDpiForMonitor   = toastShcore.NewProc("GetDpiForMonitor")
)

type toastRect struct{ Left, Top, Right, Bottom int32 }
type toastPaintStruct struct {
	HDC       uintptr
	FErase    int32
	RcPaint   toastRect
	FRestore  int32
	FIncUpd   int32
	RGBUnused [32]byte
}
type toastWndClassExW struct {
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
type toastMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

type toastMetrics struct {
	width       int32
	height      int32
	margin      int32
	cornerR     int32
	accentW     int32
	padLeft     int32
	padRight    int32
	titleTop    int32
	titleBottom int32
	bodyTop     int32
	bodyBottom  int32
	titleFontH  int32
	bodyFontH   int32
}

type toastState struct {
	titleUTF16  []uint16
	bodyUTF16   []uint16
	accentColor uintptr
	metrics     toastMetrics
	startTime   time.Time
	fadeIn      time.Duration
	hold        time.Duration
	fadeOut     time.Duration
	onClick     func()
}

var (
	toastCreateMu  sync.Mutex
	toastMu        sync.Mutex
	toastGen       uint64
	activeToastMap = map[uintptr]*toastState{}
	latestHWND     uintptr
	latestDone     chan struct{}
	toastRegOnce   sync.Once
	toastClassName *uint16
	toastFontFace  *uint16
	toastWndProcCB uintptr
)

func scaleToastDPI(logical, dpi int32) int32 {
	if dpi <= 0 {
		dpi = 96
	}
	v := (logical*dpi + 48) / 96
	if v < 1 && logical > 0 {
		return 1
	}
	return v
}

func computeToastMetrics(dpi int32) toastMetrics {
	if dpi < 96 || dpi > 480 {
		dpi = 96
	}
	w := scaleToastDPI(toastLogicalWidth, dpi)
	h := scaleToastDPI(toastLogicalHeight, dpi)
	return toastMetrics{
		width:       w,
		height:      h,
		margin:      scaleToastDPI(18, dpi),
		cornerR:     scaleToastDPI(8, dpi),
		accentW:     scaleToastDPI(4, dpi),
		padLeft:     scaleToastDPI(16, dpi),
		padRight:    scaleToastDPI(14, dpi),
		titleTop:    scaleToastDPI(12, dpi),
		titleBottom: scaleToastDPI(34, dpi),
		bodyTop:     scaleToastDPI(36, dpi),
		bodyBottom:  h - scaleToastDPI(10, dpi),
		titleFontH:  scaleToastDPI(14, dpi),
		bodyFontH:   scaleToastDPI(13, dpi),
	}
}

func queryToastDPI(work toastRect) int32 {
	if toastGetDpiForMonitor.Find() == nil && toastMonitorFromPoint.Find() == nil {
		// On 64-bit Windows, POINT{X, Y} is passed by value packed into a single 64-bit register.
		ptX := work.Right - 1
		ptY := work.Bottom - 1
		packedPt := uintptr(uint64(uint32(ptX)) | (uint64(uint32(ptY)) << 32))
		hMon, _, _ := toastMonitorFromPoint.Call(packedPt, monDefToNearest)
		if hMon != 0 {
			var dpiX, dpiY uint32
			hr, _, _ := toastGetDpiForMonitor.Call(hMon, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY)))
			if hr == 0 && dpiX >= 96 && dpiX <= 480 {
				return int32(dpiX)
			}
		}
	}
	if toastGetDpiForSystem.Find() == nil {
		if r, _, _ := toastGetDpiForSystem.Call(); r >= 96 && r <= 480 {
			return int32(r)
		}
	}
	if hdc, _, _ := toastGetDC.Call(0); hdc != 0 {
		dpi, _, _ := toastGetDeviceCaps.Call(hdc, logPixelsX)
		toastReleaseDC.Call(0, hdc)
		if dpi >= 96 && dpi <= 480 {
			return int32(dpi)
		}
	}
	return 96
}

func ensureToastClass(hInstance windows.Handle) {
	toastRegOnce.Do(func() {
		toastClassName, _ = windows.UTF16PtrFromString("SpinShareQuietToastClass")
		toastFontFace, _ = windows.UTF16PtrFromString("Segoe UI")
		toastWndProcCB = windows.NewCallback(toastStaticWndProc)
		wc := toastWndClassExW{
			Size:      uint32(unsafe.Sizeof(toastWndClassExW{})),
			WndProc:   toastWndProcCB,
			Instance:  hInstance,
			ClassName: toastClassName,
		}
		toastRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func getToastState(hwnd uintptr) *toastState {
	toastMu.Lock()
	st := activeToastMap[hwnd]
	toastMu.Unlock()
	return st
}

func toastStaticWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmPaint:
		var ps toastPaintStruct
		hdc, _, _ := toastBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if hdc != 0 {
			st := getToastState(hwnd)
			m := computeToastMetrics(96)
			if st != nil {
				m = st.metrics
			}
			bgBrush, _, _ := toastCreateSolidBrush.Call(0x00312A29) // #292a31 in BGR
			full := toastRect{0, 0, m.width, m.height}
			toastFillRect.Call(hdc, uintptr(unsafe.Pointer(&full)), bgBrush)
			toastDeleteObject.Call(bgBrush)

			if st != nil {
				barBrush, _, _ := toastCreateSolidBrush.Call(st.accentColor)
				bar := toastRect{0, 0, m.accentW, m.height}
				toastFillRect.Call(hdc, uintptr(unsafe.Pointer(&bar)), barBrush)
				toastDeleteObject.Call(barBrush)

				toastSetBkMode.Call(hdc, transparentBkMode)

				titleFont, _, _ := toastCreateFontW.Call(
					uintptr(^uint32(m.titleFontH)+1), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0,
					uintptr(unsafe.Pointer(toastFontFace)),
				)
				oldFont, _, _ := toastSelectObject.Call(hdc, titleFont)
				toastSetTextColor.Call(hdc, 0x00F7F3F2) // #f2f3f7
				tr := toastRect{m.padLeft, m.titleTop, m.width - m.padRight, m.titleBottom}
				if len(st.titleUTF16) > 1 {
					toastDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&st.titleUTF16[0])), uintptr(len(st.titleUTF16)-1), uintptr(unsafe.Pointer(&tr)), dtLeft|dtEndEllipsis)
				}
				toastSelectObject.Call(hdc, oldFont)
				toastDeleteObject.Call(titleFont)

				bodyFont, _, _ := toastCreateFontW.Call(
					uintptr(^uint32(m.bodyFontH)+1), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0,
					uintptr(unsafe.Pointer(toastFontFace)),
				)
				oldFont2, _, _ := toastSelectObject.Call(hdc, bodyFont)
				toastSetTextColor.Call(hdc, 0x00D5CBC8) // #c8cbd5
				br := toastRect{m.padLeft, m.bodyTop, m.width - m.padRight, m.bodyBottom}
				if len(st.bodyUTF16) > 1 {
					toastDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&st.bodyUTF16[0])), uintptr(len(st.bodyUTF16)-1), uintptr(unsafe.Pointer(&br)), dtLeft|dtWordBreak|dtEndEllipsis)
				}
				toastSelectObject.Call(hdc, oldFont2)
				toastDeleteObject.Call(bodyFont)
			}
			toastEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		}
		return 0
	case wmLButtonUp:
		st := getToastState(hwnd)
		toastKillTimer.Call(hwnd, 1)
		toastDestroyWindow.Call(hwnd)
		if st != nil && st.onClick != nil {
			go st.onClick()
		}
		return 0
	case wmTimer:
		st := getToastState(hwnd)
		if st == nil {
			toastKillTimer.Call(hwnd, 1)
			toastDestroyWindow.Call(hwnd)
			return 0
		}
		elapsed := time.Since(st.startTime)
		var alpha byte = 245
		switch {
		case elapsed < st.fadeIn:
			alpha = byte(float64(elapsed) / float64(st.fadeIn) * 245.0)
		case elapsed < st.fadeIn+st.hold:
			alpha = 245
		case elapsed < st.fadeIn+st.hold+st.fadeOut:
			rem := st.fadeIn + st.hold + st.fadeOut - elapsed
			alpha = byte(float64(rem) / float64(st.fadeOut) * 245.0)
		default:
			toastKillTimer.Call(hwnd, 1)
			toastDestroyWindow.Call(hwnd)
			return 0
		}
		toastSetLayeredAttr.Call(hwnd, 0, uintptr(alpha), lwaAlpha)
		return 0
	case wmClose:
		toastKillTimer.Call(hwnd, 1)
		toastDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		toastPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := toastDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

// ShowQuietToast displays a borderless, non-activating, taskbar-free dark toast in the
// bottom-right work area corner (matching DESIGN.md & v2.4.0 tray toast behavior).
// Clicking the toast calls onClick (typically surfacing the main window).
func ShowQuietToast(title, body string, isError bool, onClick func()) {
	if winutil.IsFullscreenAppActive() {
		return
	}
	toastMu.Lock()
	toastGen++
	gen := toastGen
	oldHWND := latestHWND
	toastMu.Unlock()
	if oldHWND != 0 {
		toastPostMessageW.Call(oldHWND, wmClose, 0, 0)
	}
	go runToastWindow(gen, title, body, isError, onClick)
}

// DismissQuietToast closes any active quiet toast immediately (e.g. when main window opens).
func DismissQuietToast() {
	toastMu.Lock()
	toastGen++
	hwnd := latestHWND
	toastMu.Unlock()
	if hwnd != 0 {
		toastPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
}

func runToastWindow(gen uint64, title, body string, isError bool, onClick func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Serialize teardown of any prior toast and creation of the new HWND so concurrent
	// toasts never overwrite latestHWND or overlap on screen.
	toastCreateMu.Lock()
	toastMu.Lock()
	if gen != toastGen {
		toastMu.Unlock()
		toastCreateMu.Unlock()
		return
	}
	prevHWND := latestHWND
	prevDone := latestDone
	toastMu.Unlock()

	if prevHWND != 0 {
		toastPostMessageW.Call(prevHWND, wmClose, 0, 0)
	}
	if prevDone != nil {
		select {
		case <-prevDone:
		case <-time.After(500 * time.Millisecond):
		}
	}

	toastMu.Lock()
	if gen != toastGen {
		toastMu.Unlock()
		toastCreateMu.Unlock()
		return
	}
	toastMu.Unlock()

	var hInstance windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &hInstance)
	ensureToastClass(hInstance)

	var work toastRect
	toastSysParamInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0)
	dpi := queryToastDPI(work)
	metrics := computeToastMetrics(dpi)
	x := work.Right - metrics.width - metrics.margin
	y := work.Bottom - metrics.height - metrics.margin

	animate := winutil.AnimationsEnabled()
	fadeIn := 420 * time.Millisecond
	hold := 4200 * time.Millisecond
	fadeOut := 360 * time.Millisecond
	if !animate {
		fadeIn = 1 * time.Millisecond
		fadeOut = 1 * time.Millisecond
	}

	accentColor := uintptr(0x00A15BEB) // #eb5ba1 in BGR
	if isError {
		accentColor = 0x00B9ABFF // #ffabb9 in BGR
	}

	st := &toastState{
		titleUTF16:  windows.StringToUTF16(title),
		bodyUTF16:   windows.StringToUTF16(body),
		accentColor: accentColor,
		metrics:     metrics,
		startTime:   time.Now(),
		fadeIn:      fadeIn,
		hold:        hold,
		fadeOut:     fadeOut,
		onClick:     onClick,
	}

	hwnd, _, _ := toastCreateWindowExW.Call(
		wsExTopmost|wsExToolWindow|wsExLayered|wsExNoActivate,
		uintptr(unsafe.Pointer(toastClassName)),
		0,
		wsPopup,
		uintptr(x),
		uintptr(y),
		uintptr(metrics.width),
		uintptr(metrics.height),
		0,
		0,
		uintptr(hInstance),
		0,
	)
	if hwnd == 0 {
		toastCreateMu.Unlock()
		return
	}

	doneCh := make(chan struct{})
	toastMu.Lock()
	activeToastMap[hwnd] = st
	latestHWND = hwnd
	latestDone = doneCh
	staleAfterCreate := gen != toastGen
	toastMu.Unlock()
	toastCreateMu.Unlock()

	defer func() {
		toastMu.Lock()
		delete(activeToastMap, hwnd)
		if latestHWND == hwnd {
			latestHWND = 0
			latestDone = nil
		}
		toastMu.Unlock()
		close(doneCh)
	}()

	if staleAfterCreate {
		toastDestroyWindow.Call(hwnd)
		// Drain WM_QUIT posted by wmDestroy before returning the OS thread to Go's M pool.
		var drain toastMsg
		for {
			r, _, _ := toastGetMessageW.Call(uintptr(unsafe.Pointer(&drain)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			toastTranslateMessage.Call(uintptr(unsafe.Pointer(&drain)))
			toastDispatchMessageW.Call(uintptr(unsafe.Pointer(&drain)))
		}
		return
	}

	pref := int32(dwmwcpRound)
	hrCorner, _, _ := toastDwmSetWinAttr.Call(hwnd, dwmwaCornerPref, uintptr(unsafe.Pointer(&pref)), unsafe.Sizeof(pref))
	if hrCorner != 0 && metrics.cornerR > 0 {
		// Windows 10 fallback: apply DPI-scaled rounded region when DWMWA_WINDOW_CORNER_PREFERENCE is unsupported.
		rgn, _, _ := toastCreateRoundRectRgn.Call(
			0, 0,
			uintptr(metrics.width+1), uintptr(metrics.height+1),
			uintptr(metrics.cornerR*2), uintptr(metrics.cornerR*2),
		)
		if rgn != 0 {
			if ok, _, _ := toastSetWindowRgn.Call(hwnd, rgn, 1); ok == 0 {
				toastDeleteObject.Call(rgn)
			}
		}
	}

	initAlpha := uintptr(0)
	if !animate {
		initAlpha = 245
	}
	toastSetLayeredAttr.Call(hwnd, 0, initAlpha, lwaAlpha)
	toastShowWindow.Call(hwnd, swShowNoActivate)
	toastSetTimer.Call(hwnd, 1, 16, 0)

	var m toastMsg
	for {
		r, _, _ := toastGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		toastTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		toastDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}
