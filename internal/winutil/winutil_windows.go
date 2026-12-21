//go:build windows

package winutil

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modOle32    = windows.NewLazySystemDLL("ole32.dll")
	modCrypt32  = windows.NewLazySystemDLL("crypt32.dll")
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modDwmapi   = windows.NewLazySystemDLL("dwmapi.dll")

	procSHGetKnownFolderPath     = modShell32.NewProc("SHGetKnownFolderPath")
	procSHQueryUserNotifState    = modShell32.NewProc("SHQueryUserNotificationState")
	procShellExecuteW            = modShell32.NewProc("ShellExecuteW")
	procCoTaskMemFree            = modOle32.NewProc("CoTaskMemFree")
	procLCMapStringEx            = modKernel32.NewProc("LCMapStringEx")
	procGetDriveTypeW            = modKernel32.NewProc("GetDriveTypeW")
	procGetSystemPowerStatus     = modKernel32.NewProc("GetSystemPowerStatus")
	procSetFileInfoByHandle      = modKernel32.NewProc("SetFileInformationByHandle")
	procGetDiskFreeSpaceExW      = modKernel32.NewProc("GetDiskFreeSpaceExW")
	procCryptProtectData         = modCrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData       = modCrypt32.NewProc("CryptUnprotectData")
	procLocalFree                = modKernel32.NewProc("LocalFree")
	procGetForegroundWindow      = modUser32.NewProc("GetForegroundWindow")
	procGetWindowRect            = modUser32.NewProc("GetWindowRect")
	procGetWindowLongPtrW        = modUser32.NewProc("GetWindowLongPtrW")
	procGetWindowLongW           = modUser32.NewProc("GetWindowLongW")
	procIsZoomed                 = modUser32.NewProc("IsZoomed")
	procGetDesktopWindow         = modUser32.NewProc("GetDesktopWindow")
	procGetShellWindow           = modUser32.NewProc("GetShellWindow")
	procMonitorFromWindow        = modUser32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW          = modUser32.NewProc("GetMonitorInfoW")
	procSystemParametersInfoW    = modUser32.NewProc("SystemParametersInfoW")
	procDwmGetWindowAttribute    = modDwmapi.NewProc("DwmGetWindowAttribute")
	procCoInitializeEx           = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize           = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance         = modOle32.NewProc("CoCreateInstance")
	procSetThreadPriority        = modKernel32.NewProc("SetThreadPriority")
	procGetCurrentThread         = modKernel32.NewProc("GetCurrentThread")
)

const (
	kfFlagDontVerify = 0x00004000
	lcMapLowercase   = 0x00000100

	DriveUnknown   = 0
	DriveNoRootDir = 1
	DriveRemovable = 2
	DriveFixed     = 3
	DriveRemote    = 4
	DriveCDROM     = 5
	DriveRAMDisk   = 6

	qunsBusy                    = 2
	qunsRunningD3DFullScreen    = 3
	qunsPresentationMode        = 4
	dwmwaExtendedFrameBounds    = 9
	monitorDefaultToNearest     = 2
	spiGetClientAreaAnimation   = 0x1042
	fileDispositionInfo         = 4
	threadPriorityBelowNormal   = -1
	cryptProtectUIForbidden     = 0x1
	gwlStyle                    = ^uintptr(15) // -16 (GWL_STYLE)
	wsCaption                   = 0x00C00000
	wsMaximize                  = 0x01000000
)

var (
	// FOLDERID_LocalAppData {F1B32785-6FBA-4FCF-9D55-7B8E7F157091}
	FolderLocalAppData = windows.GUID{
		Data1: 0xF1B32785,
		Data2: 0x6FBA,
		Data3: 0x4FCF,
		Data4: [8]byte{0x9D, 0x55, 0x7B, 0x8E, 0x7F, 0x15, 0x70, 0x91},
	}
	// FOLDERID_LocalAppDataLow {A520A1A4-1780-4FF6-BD18-167343C5AF16}
	FolderLocalAppDataLow = windows.GUID{
		Data1: 0xA520A1A4,
		Data2: 0x1780,
		Data3: 0x4FF6,
		Data4: [8]byte{0xBD, 0x18, 0x16, 0x73, 0x43, 0xC5, 0xAF, 0x16},
	}
	// CLSID_NetworkListManager {DCB00C01-570F-4A9B-8D69-199FDBA5723B}
	clsidNetworkListManager = windows.GUID{
		Data1: 0xDCB00C01,
		Data2: 0x570F,
		Data3: 0x4A9B,
		Data4: [8]byte{0x8D, 0x69, 0x19, 0x9F, 0xDB, 0xA5, 0x72, 0x3B},
	}
	// IID_INetworkCostManager {DCB00008-570F-4A9B-8D69-199FDBA5723B}
	iidINetworkCostManager = windows.GUID{
		Data1: 0xDCB00008,
		Data2: 0x570F,
		Data3: 0x4A9B,
		Data4: [8]byte{0x8D, 0x69, 0x19, 0x9F, 0xDB, 0xA5, 0x72, 0x3B},
	}
)

// KnownFolderPath resolves a Windows Known Folder GUID via SHGetKnownFolderPath.
func KnownFolderPath(folderID windows.GUID) (string, error) {
	var ptr *uint16
	r1, _, _ := procSHGetKnownFolderPath.Call(
		uintptr(unsafe.Pointer(&folderID)),
		uintptr(kfFlagDontVerify),
		0,
		uintptr(unsafe.Pointer(&ptr)),
	)
	if r1 != 0 {
		return "", fmt.Errorf("SHGetKnownFolderPath failed: 0x%x", r1)
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(ptr)))
	return windows.UTF16PtrToString(ptr), nil
}

// DefaultStateDir returns %LOCALAPPDATA%\SpinShareBrowser.
func DefaultStateDir() (string, error) {
	base, err := KnownFolderPath(FolderLocalAppData)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "SpinShareBrowser"), nil
}

// DefaultGameCustomDir returns %LOCALAPPDATA%Low\Super Spin Digital\Spin Rhythm XD\Custom.
func DefaultGameCustomDir() (string, error) {
	base, err := KnownFolderPath(FolderLocalAppDataLow)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "Super Spin Digital", "Spin Rhythm XD", "Custom"), nil
}

// InvariantLowercase maps s using Windows LCMapStringEx with LOCALE_NAME_INVARIANT
// and LCMAP_LOWERCASE (0x100), matching Inno Setup's windows.iss exactly.
func InvariantLowercase(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	src := windows.StringToUTF16(s)
	srcLen := len(src) - 1 // exclude trailing NUL
	emptyLocale := uint16(0)
	needed, _, err := procLCMapStringEx.Call(
		uintptr(unsafe.Pointer(&emptyLocale)),
		uintptr(lcMapLowercase),
		uintptr(unsafe.Pointer(&src[0])),
		uintptr(srcLen),
		0,
		0,
		0,
		0,
		0,
	)
	if needed == 0 {
		return "", fmt.Errorf("LCMapStringEx size query failed: %w", err)
	}
	dst := make([]uint16, needed)
	written, _, err := procLCMapStringEx.Call(
		uintptr(unsafe.Pointer(&emptyLocale)),
		uintptr(lcMapLowercase),
		uintptr(unsafe.Pointer(&src[0])),
		uintptr(srcLen),
		uintptr(unsafe.Pointer(&dst[0])),
		needed,
		0,
		0,
		0,
	)
	if written == 0 {
		return "", fmt.Errorf("LCMapStringEx failed: %w", err)
	}
	return windows.UTF16ToString(dst[:written]), nil
}

// MaintenanceGateName computes the shared Inno Setup / app maintenance mutex name:
// Local\SpinShareBrowserMaintenance-<sha256(utf16le(LCMapStringEx_invariant_lower(stateDir)))>.
func MaintenanceGateName(stateDir string) (string, error) {
	lowered, err := InvariantLowercase(stateDir)
	if err != nil {
		return "", err
	}
	utf16 := windows.StringToUTF16(lowered)
	// Exclude trailing NUL, matching Inno Setup's GetSHA256OfUnicodeString.
	units := utf16[:len(utf16)-1]
	buf := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[i*2:], u)
	}
	sum := sha256.Sum256(buf)
	return `Local\SpinShareBrowserMaintenance-` + hex.EncodeToString(sum[:]), nil
}

// InstanceMutexName computes the single-instance mutex name compatible with v2.4.0:
// Local\SpinShareBrowser-<sha256(utf8(normcase(stateDir)))>.
func InstanceMutexName(stateDir string) string {
	norm := strings.ToLower(filepath.Clean(stateDir))
	sum := sha256.Sum256([]byte(norm))
	return `Local\SpinShareBrowser-` + hex.EncodeToString(sum[:])
}

// DriveType returns the Windows GetDriveTypeW value for the drive anchor (e.g. "C:\").
func DriveType(anchor string) uint32 {
	p, err := windows.UTF16PtrFromString(anchor)
	if err != nil {
		return DriveUnknown
	}
	r, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(p)))
	return uint32(r)
}

// FreeDiskBytes returns available free bytes for the calling user on the volume containing dir.
func FreeDiskBytes(dir string) (uint64, error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var freeAvail uint64
	r, _, callErr := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvail)),
		0,
		0,
	)
	if r == 0 {
		return 0, callErr
	}
	return freeAvail, nil
}

// NamedMutex wraps a Windows named mutex with non-blocking acquisition.
type NamedMutex struct {
	handle windows.Handle
	owned  bool
}

// TryAcquireMutex attempts to acquire a named Windows mutex immediately (timeout = 0).
// Returns (mutex, true, nil) when acquired, (nil, false, nil) when held by another owner.
func TryAcquireMutex(name string) (*NamedMutex, bool, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateMutex(nil, false, p)
	if h == 0 {
		return nil, false, err
	}
	status, waitErr := windows.WaitForSingleObject(h, 0)
	if status == windows.WAIT_OBJECT_0 || status == windows.WAIT_ABANDONED {
		return &NamedMutex{handle: h, owned: true}, true, nil
	}
	_ = windows.CloseHandle(h)
	if status == uint32(windows.WAIT_TIMEOUT) {
		return nil, false, nil
	}
	if waitErr != nil {
		return nil, false, waitErr
	}
	return nil, false, fmt.Errorf("WaitForSingleObject returned 0x%x", status)
}

// Release releases ownership and closes the mutex handle.
func (m *NamedMutex) Release() {
	if m == nil || m.handle == 0 {
		return
	}
	if m.owned {
		_ = windows.ReleaseMutex(m.handle)
		m.owned = false
	}
	_ = windows.CloseHandle(m.handle)
	m.handle = 0
}

type dataBlob struct {
	cbData uint32
	pbData *byte
}

// DPAPIProtect encrypts plaintext with Windows DPAPI (current user) and optional entropy.
func DPAPIProtect(plaintext, entropy []byte) ([]byte, error) {
	var inBlob dataBlob
	if len(plaintext) > 0 {
		inBlob = dataBlob{cbData: uint32(len(plaintext)), pbData: &plaintext[0]}
	}
	var entropyPtr uintptr
	var entropyBlob dataBlob
	if len(entropy) > 0 {
		entropyBlob = dataBlob{cbData: uint32(len(entropy)), pbData: &entropy[0]}
		entropyPtr = uintptr(unsafe.Pointer(&entropyBlob))
	}
	var outBlob dataBlob
	r, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0,
		entropyPtr,
		0,
		0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r == 0 {
		return nil, fmt.Errorf("CryptProtectData: %w", err)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))
	out := make([]byte, outBlob.cbData)
	if outBlob.cbData > 0 {
		copy(out, unsafe.Slice(outBlob.pbData, outBlob.cbData))
	}
	return out, nil
}

// DPAPIUnprotect decrypts DPAPI ciphertext (current user) with optional entropy.
func DPAPIUnprotect(ciphertext, entropy []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, errors.New("empty DPAPI ciphertext")
	}
	inBlob := dataBlob{cbData: uint32(len(ciphertext)), pbData: &ciphertext[0]}
	var entropyPtr uintptr
	var entropyBlob dataBlob
	if len(entropy) > 0 {
		entropyBlob = dataBlob{cbData: uint32(len(entropy)), pbData: &entropy[0]}
		entropyPtr = uintptr(unsafe.Pointer(&entropyBlob))
	}
	var outBlob dataBlob
	r, _, err := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0,
		entropyPtr,
		0,
		0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r == 0 {
		return nil, fmt.Errorf("CryptUnprotectData: %w", err)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))
	out := make([]byte, outBlob.cbData)
	if outBlob.cbData > 0 {
		copy(out, unsafe.Slice(outBlob.pbData, outBlob.cbData))
	}
	return out, nil
}

// SetDeleteDisposition marks an already-opened handle (with DELETE access) for deletion
// via SetFileInformationByHandle(FileDispositionInfo), closing TOCTOU races.
func SetDeleteDisposition(handle windows.Handle) error {
	flag := byte(1)
	r, _, err := procSetFileInfoByHandle.Call(
		uintptr(handle),
		uintptr(fileDispositionInfo),
		uintptr(unsafe.Pointer(&flag)),
		1,
	)
	if r == 0 {
		return err
	}
	return nil
}

// OpenExternalURL validates and opens an http/https URL via ShellExecuteW.
func OpenExternalURL(raw string) error {
	safe, err := ValidateExternalURL(raw)
	if err != nil {
		return err
	}
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(safe)
	if err != nil {
		return err
	}
	r, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(target)),
		0,
		0,
		uintptr(windows.SW_SHOWNORMAL),
	)
	if r <= 32 {
		return fmt.Errorf("ShellExecuteW failed with code %d", r)
	}
	return nil
}

// WaitProcessExit opens the process by PID with SYNCHRONIZE access and waits up to
// timeoutMs milliseconds for it to terminate. Returns (exited, openErr).
func OpenProcessForSync(pid uint32) (windows.Handle, error) {
	return windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
}

// WaitHandle waits on a Win32 handle up to timeoutMs milliseconds.
func WaitHandle(handle windows.Handle, timeoutMs uint32) (bool, error) {
	status, err := windows.WaitForSingleObject(handle, timeoutMs)
	switch status {
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, nil
	default:
		if err != nil {
			return false, err
		}
		return false, fmt.Errorf("WaitForSingleObject failed: 0x%x", status)
	}
}

type rect struct {
	Left, Top, Right, Bottom int32
}

type monitorInfo struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
}

// IsFullscreenAppActive reports whether a fullscreen game, D3D app, or presentation
// is currently occupying the user's display.
func IsFullscreenAppActive() bool {
	var state uint32
	hr, _, _ := procSHQueryUserNotifState.Call(uintptr(unsafe.Pointer(&state)))
	if hr == 0 {
		if state == qunsBusy || state == qunsRunningD3DFullScreen || state == qunsPresentationMode {
			return true
		}
	}
	fg, _, _ := procGetForegroundWindow.Call()
	if fg == 0 {
		return false
	}
	desktop, _, _ := procGetDesktopWindow.Call()
	shell, _, _ := procGetShellWindow.Call()
	if fg == desktop || fg == shell {
		return false
	}
	// Do not misclassify a normal maximized desktop window (with WS_CAPTION) as a fullscreen game
	// when Windows auto-hide taskbar is enabled and the maximized window spans the full monitor rect.
	style := getWindowStyle(fg)
	if (style&wsCaption) == wsCaption && ((style&wsMaximize) != 0 || isWindowZoomed(fg)) {
		return false
	}
	var wr rect
	if r, _, _ := procDwmGetWindowAttribute.Call(fg, dwmwaExtendedFrameBounds, uintptr(unsafe.Pointer(&wr)), unsafe.Sizeof(wr)); r != 0 {
		if r2, _, _ := procGetWindowRect.Call(fg, uintptr(unsafe.Pointer(&wr))); r2 == 0 {
			return false
		}
	}
	mon, _, _ := procMonitorFromWindow.Call(fg, monitorDefaultToNearest)
	if mon == 0 {
		return false
	}
	var mi monitorInfo
	mi.Size = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); r == 0 {
		return false
	}
	return wr.Left <= mi.Monitor.Left+2 &&
		wr.Top <= mi.Monitor.Top+2 &&
		wr.Right >= mi.Monitor.Right-2 &&
		wr.Bottom >= mi.Monitor.Bottom-2
}

func getWindowStyle(hwnd uintptr) uintptr {
	if procGetWindowLongPtrW.Find() == nil {
		r, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlStyle)
		return r
	}
	r, _, _ := procGetWindowLongW.Call(hwnd, gwlStyle)
	return r
}

func isWindowZoomed(hwnd uintptr) bool {
	r, _, _ := procIsZoomed.Call(hwnd)
	return r != 0
}

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

// IsPowerSaverActive reports whether Windows Battery Saver is enabled.
func IsPowerSaverActive() bool {
	var status systemPowerStatus
	r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&status)))
	if r == 0 {
		return false
	}
	return status.SystemStatusFlag != 0
}

type iNetworkCostManagerVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	GetCost        uintptr
}

type iNetworkCostManager struct {
	vtbl *iNetworkCostManagerVtbl
}

// IsMeteredConnection reports whether the active network connection is metered/restricted.
func IsMeteredConnection() bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hrInit, _, _ := procCoInitializeEx.Call(0, 0) // COINIT_MULTITHREADED
	needUninit := hrInit == 0 || hrInit == 1
	if needUninit {
		defer procCoUninitialize.Call()
	}
	var mgr *iNetworkCostManager
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidNetworkListManager)),
		0,
		23, // CLSCTX_ALL
		uintptr(unsafe.Pointer(&iidINetworkCostManager)),
		uintptr(unsafe.Pointer(&mgr)),
	)
	if hr != 0 || mgr == nil {
		return false
	}
	defer syscall.SyscallN(mgr.vtbl.Release, uintptr(unsafe.Pointer(mgr)))
	var cost uint32
	hr, _, _ = syscall.SyscallN(
		mgr.vtbl.GetCost,
		uintptr(unsafe.Pointer(mgr)),
		uintptr(unsafe.Pointer(&cost)),
		0,
	)
	if hr != 0 {
		return false
	}
	const meteredMask = 0x2 | 0x4 | 0x10000 | 0x20000 | 0x40000 | 0x80000
	return (cost & meteredMask) != 0
}

// ShouldDeferBackgroundSync checks all three quiet-environment guards: fullscreen,
// battery saver, and metered network.
func ShouldDeferBackgroundSync() bool {
	return IsFullscreenAppActive() || IsPowerSaverActive() || IsMeteredConnection()
}

// AnimationsEnabled reports whether Windows client-area animations are enabled.
func AnimationsEnabled() bool {
	var enabled int32 = 1
	r, _, _ := procSystemParametersInfoW.Call(spiGetClientAreaAnimation, 0, uintptr(unsafe.Pointer(&enabled)), 0)
	if r == 0 {
		return true
	}
	return enabled != 0
}

// SetCurrentThreadBelowNormal lowers the calling OS thread priority for background syncs.
func SetCurrentThreadBelowNormal() {
	th, _, _ := procGetCurrentThread.Call()
	if th != 0 {
		prio := int32(threadPriorityBelowNormal)
		_, _, _ = procSetThreadPriority.Call(th, uintptr(prio))
	}
}

// SetCurrentThreadNormal restores the calling OS thread priority to normal (0).
func SetCurrentThreadNormal() {
	th, _, _ := procGetCurrentThread.Call()
	if th != 0 {
		_, _, _ = procSetThreadPriority.Call(th, 0)
	}
}
