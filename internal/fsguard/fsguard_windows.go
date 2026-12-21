//go:build windows

package fsguard

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/a3ho/SpinShareBrowser/internal/winutil"
	"golang.org/x/sys/windows"
)

const (
	fileAttributeReadOnly     = 0x00000001
	fileAttributeNormal       = 0x00000080
	fileAttributeReparsePoint = 0x00000400
	fileAttributeDirectory    = 0x00000010
	fileFlagOpenReparsePoint  = 0x00200000
	fileFlagBackupSemantics   = 0x02000000
	moveFileReplaceExisting   = 0x00000001
	moveFileWriteThrough      = 0x00000008
	fileBasicInfoClass        = 0  // FILE_INFO_BY_HANDLE_CLASS.FileBasicInfo
	fileIDInfoClass           = 18 // FILE_INFO_BY_HANDLE_CLASS.FileIdInfo
)

type winFileBasicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	FileAttributes uint32
	_              uint32
}

type winFileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

var (
	modKernel32                      = windows.NewLazySystemDLL("kernel32.dll")
	procMoveFileW                    = modKernel32.NewProc("MoveFileExW")
	procGetFileInformationByHandleEx = modKernel32.NewProc("GetFileInformationByHandleEx")
	procSetFileInfoByHandle          = modKernel32.NewProc("SetFileInformationByHandle")

	// Bounded retry schedule for transient Windows sharing/access locks (AV/indexer):
	// max 6 retries, 290ms total wait (<= 300ms).
	transientWinFSBackoffs = []time.Duration{
		10 * time.Millisecond,
		20 * time.Millisecond,
		35 * time.Millisecond,
		55 * time.Millisecond,
		75 * time.Millisecond,
		95 * time.Millisecond,
	}
)

type transientBudget struct {
	idx int
}

func isTransientWinFSErr(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

func (b *transientBudget) do(fn func() error) error {
	for {
		err := fn()
		if err == nil || !isTransientWinFSErr(err) || b.idx >= len(transientWinFSBackoffs) {
			return err
		}
		time.Sleep(transientWinFSBackoffs[b.idx])
		b.idx++
	}
}

func retryTransientWinFS(fn func() error) error {
	var b transientBudget
	return b.do(fn)
}

func getLongPathExact(p string) (string, bool) {
	src, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, 260)
	n, err := windows.GetLongPathName(src, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return "", false
	}
	if int(n) >= len(buf) {
		buf = make([]uint16, n+1)
		n, err = windows.GetLongPathName(src, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || int(n) >= len(buf) {
			return "", false
		}
	}
	return windows.UTF16ToString(buf[:n]), true
}

func normalizeOverlapPath(p string) string {
	clean := filepath.Clean(p)
	if clean == "" {
		return ""
	}
	if long, ok := getLongPathExact(clean); ok {
		return strings.ToLower(filepath.Clean(long))
	}
	// Resolve the longest existing ancestor prefix (handles 8.3 short aliases in parent dirs
	// even when the leaf directory has not been created yet).
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if long, ok := getLongPathExact(cur); ok {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, long)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return strings.ToLower(filepath.Clean(filepath.Join(parts...)))
		}
	}
	return strings.ToLower(clean)
}

// volumeSerial64 returns the full 64-bit NTFS/ReFS VolumeSerialNumber via FileIdInfo
// (matching Python 3.12's os.stat().st_dev so v2.4.0 .spinshare-owner.json markers and
// 5-tuple crash recovery journals interoperate identically), falling back to the 32-bit
// ByHandleFileInformation.VolumeSerialNumber on filesystems without FileIdInfo support.
func volumeSerial64(h windows.Handle, fallback uint32) uint64 {
	var fid winFileIDInfo
	r, _, _ := procGetFileInformationByHandleEx.Call(
		uintptr(h),
		fileIDInfoClass,
		uintptr(unsafe.Pointer(&fid)),
		unsafe.Sizeof(fid),
	)
	if r != 0 && fid.VolumeSerialNumber != 0 {
		return fid.VolumeSerialNumber
	}
	return uint64(fallback)
}

// ValidateDirectorySyntax performs strict pre-normalization syntax checks on a Windows directory path.
// Rejects relative paths, UNC paths, device paths (\\?\ and \\.\), drive roots (C:\),
// illegal characters, reserved device names, and disallowed drive types (network/CDROM/unknown).
func ValidateDirectorySyntax(raw string) (string, error) {
	if raw == "" || len(raw) > MaxPathLength || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: invalid length or NUL byte", ErrUnsafePath)
	}
	if strings.HasPrefix(raw, `\`) || strings.HasPrefix(raw, `/`) {
		return "", fmt.Errorf("%w: UNC, device, or rooted-relative path rejected", ErrUnsafePath)
	}
	if len(raw) < 3 || !isASCIIAlpha(raw[0]) || raw[1] != ':' || (raw[2] != '\\' && raw[2] != '/') {
		return "", fmt.Errorf("%w: must start with drive letter anchor (e.g. C:\\)", ErrUnsafePath)
	}
	anchor := strings.ToUpper(raw[:1]) + `:\`
	rest := raw[3:]
	// Split by \ or / and strip trailing empty segments (trailing slashes).
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' })
	// However, detect internal empty segments (e.g. "C:\foo\\bar") by manual split.
	rawParts := splitPathSeparators(rest)
	for len(rawParts) > 0 && rawParts[len(rawParts)-1] == "" {
		rawParts = rawParts[:len(rawParts)-1]
	}
	if len(rawParts) == 0 || len(parts) == 0 {
		return "", fmt.Errorf("%w: drive root directory rejected", ErrUnsafePath)
	}
	for _, seg := range rawParts {
		if err := ValidateSegment(seg); err != nil {
			return "", err
		}
	}
	dt := winutil.DriveType(anchor)
	if dt == winutil.DriveUnknown || dt == winutil.DriveNoRootDir || dt == winutil.DriveRemote || dt == winutil.DriveCDROM {
		return "", fmt.Errorf("%w: drive %s type %d", ErrDisallowedDrive, anchor, dt)
	}
	return anchor + strings.Join(rawParts, `\`), nil
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func splitPathSeparators(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' || s[i] == '/' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

// ValidateDirectory verifies without creating any directory that path and every
// existing ancestor up to the volume root are safe non-reparse directories.
func ValidateDirectory(raw string) error {
	clean, err := ValidateDirectorySyntax(raw)
	if err != nil {
		return err
	}
	ancestors := ancestorChain(clean)
	for _, anc := range ancestors {
		info, _, err := statNoFollow(anc)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return err
		}
		if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
			return fmt.Errorf("%w: %s", ErrReparsePoint, anc)
		}
		if (info.FileAttributes & fileAttributeDirectory) == 0 {
			return fmt.Errorf("%w: %s is not a directory", ErrUnsafePath, anc)
		}
	}
	return nil
}

// ValidateFilePath validates a Windows regular file path (allowing files directly under
// a drive root such as D:\backup.zip) while rejecting UNC/device/relative paths, traversal,
// reserved names, disallowed drive types (network/CDROM/unknown), and any reparse-point ancestor.
func ValidateFilePath(raw string) (string, error) {
	if raw == "" || len(raw) > MaxPathLength || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: invalid length or NUL byte", ErrUnsafePath)
	}
	if strings.HasPrefix(raw, `\`) || strings.HasPrefix(raw, `/`) {
		return "", fmt.Errorf("%w: UNC, device, or rooted-relative path rejected", ErrUnsafePath)
	}
	if len(raw) < 4 || !isASCIIAlpha(raw[0]) || raw[1] != ':' || (raw[2] != '\\' && raw[2] != '/') {
		return "", fmt.Errorf("%w: must start with drive letter anchor (e.g. C:\\)", ErrUnsafePath)
	}
	anchor := strings.ToUpper(raw[:1]) + `:\`
	rest := raw[3:]
	if strings.HasSuffix(rest, `\`) || strings.HasSuffix(rest, `/`) {
		return "", fmt.Errorf("%w: file path must not end with separator", ErrUnsafePath)
	}
	rawParts := splitPathSeparators(rest)
	if len(rawParts) == 0 {
		return "", fmt.Errorf("%w: missing file name", ErrUnsafePath)
	}
	for _, seg := range rawParts {
		if err := ValidateSegment(seg); err != nil {
			return "", err
		}
	}
	dt := winutil.DriveType(anchor)
	if dt == winutil.DriveUnknown || dt == winutil.DriveNoRootDir || dt == winutil.DriveRemote || dt == winutil.DriveCDROM {
		return "", fmt.Errorf("%w: drive %s type %d", ErrDisallowedDrive, anchor, dt)
	}
	clean := anchor + strings.Join(rawParts, `\`)

	// Verify every ancestor directory (from drive root down to parent directory) is a non-reparse directory.
	parentDir := filepath.Dir(clean)
	ancestors := ancestorChain(parentDir)
	for _, anc := range ancestors {
		info, _, err := statNoFollow(anc)
		if err != nil {
			return "", err
		}
		if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
			return "", fmt.Errorf("%w: %s", ErrReparsePoint, anc)
		}
		if (info.FileAttributes & fileAttributeDirectory) == 0 {
			return "", fmt.Errorf("%w: %s is not a directory", ErrUnsafePath, anc)
		}
	}
	return clean, nil
}

func ancestorChain(clean string) []string {
	// clean is "X:\a\b\c"
	anchor := clean[:3]
	rest := clean[3:]
	if rest == "" {
		return []string{anchor}
	}
	segs := strings.Split(rest, `\`)
	chain := make([]string, 0, len(segs)+1)
	chain = append(chain, anchor)
	cur := anchor
	for _, seg := range segs {
		cur = filepath.Join(cur, seg)
		chain = append(chain, cur)
	}
	return chain
}

func statNoFollow(path string) (windows.ByHandleFileInformation, uint64, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.ByHandleFileInformation{}, 0, err
	}
	h, err := windows.CreateFile(
		p,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		fileFlagOpenReparsePoint|fileFlagBackupSemantics,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return windows.ByHandleFileInformation{}, 0, os.ErrNotExist
		}
		return windows.ByHandleFileInformation{}, 0, err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return windows.ByHandleFileInformation{}, 0, err
	}
	return info, volumeSerial64(h, info.VolumeSerialNumber), nil
}

// GetDirID returns the volume serial + file index pair of a verified non-reparse directory.
func GetDirID(dir string) (DirID, error) {
	info, dev64, err := statNoFollow(dir)
	if err != nil {
		return DirID{}, err
	}
	if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
		return DirID{}, fmt.Errorf("%w: %s", ErrReparsePoint, dir)
	}
	if (info.FileAttributes & fileAttributeDirectory) == 0 {
		return DirID{}, fmt.Errorf("%w: not a directory: %s", ErrUnsafePath, dir)
	}
	ino := (uint64(info.FileIndexHigh) << 32) | uint64(info.FileIndexLow)
	return DirID{Dev: dev64, Ino: ino}, nil
}

// DirGuard holds open Windows directory handles pinning every ancestor from the volume
// anchor down to the target directory (without FILE_SHARE_DELETE) to prevent rename/symlink swaps.
type DirGuard struct {
	handles []windows.Handle
}

// PinDirectory pins every directory in the ancestor chain of dir.
func PinDirectory(dir string) (*DirGuard, error) {
	clean, err := ValidateDirectorySyntax(dir)
	if err != nil {
		return nil, err
	}
	chain := ancestorChain(clean)
	guard := &DirGuard{handles: make([]windows.Handle, 0, len(chain))}
	for _, anc := range chain {
		p, err := windows.UTF16PtrFromString(anc)
		if err != nil {
			guard.Close()
			return nil, err
		}
		h, err := windows.CreateFile(
			p,
			windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, // omit FILE_SHARE_DELETE to pin path
			nil,
			windows.OPEN_EXISTING,
			fileFlagOpenReparsePoint|fileFlagBackupSemantics,
			0,
		)
		if err != nil {
			guard.Close()
			if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
				return nil, os.ErrNotExist
			}
			return nil, err
		}
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			_ = windows.CloseHandle(h)
			guard.Close()
			return nil, err
		}
		if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
			_ = windows.CloseHandle(h)
			guard.Close()
			return nil, fmt.Errorf("%w: %s", ErrReparsePoint, anc)
		}
		if (info.FileAttributes & fileAttributeDirectory) == 0 {
			_ = windows.CloseHandle(h)
			guard.Close()
			return nil, fmt.Errorf("%w: %s is not a directory", ErrUnsafePath, anc)
		}
		guard.handles = append(guard.handles, h)
	}
	return guard, nil
}

// Close releases all pinned directory handles in reverse order.
func (g *DirGuard) Close() {
	if g == nil {
		return
	}
	for i := len(g.handles) - 1; i >= 0; i-- {
		_ = windows.CloseHandle(g.handles[i])
	}
	g.handles = nil
}

// OpenSafeRegularFile opens an existing regular file without following reparse points,
// rejecting directories, reparse points, and hard links (NumberOfLinks != 1).
func OpenSafeRegularFile(path string) (*os.File, windows.ByHandleFileInformation, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, windows.ByHandleFileInformation{}, err
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		fileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, windows.ByHandleFileInformation{}, os.ErrNotExist
		}
		return nil, windows.ByHandleFileInformation{}, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return nil, windows.ByHandleFileInformation{}, err
	}
	if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
		_ = windows.CloseHandle(h)
		return nil, windows.ByHandleFileInformation{}, fmt.Errorf("%w: %s", ErrReparsePoint, path)
	}
	if (info.FileAttributes & fileAttributeDirectory) != 0 {
		_ = windows.CloseHandle(h)
		return nil, windows.ByHandleFileInformation{}, fmt.Errorf("%w: %s is a directory", ErrUnsafePath, path)
	}
	if info.NumberOfLinks != 1 {
		_ = windows.CloseHandle(h)
		return nil, windows.ByHandleFileInformation{}, fmt.Errorf("%w: %s (links=%d)", ErrHardLink, path, info.NumberOfLinks)
	}
	f := os.NewFile(uintptr(h), path)
	if f == nil {
		_ = windows.CloseHandle(h)
		return nil, windows.ByHandleFileInformation{}, errors.New("os.NewFile failed")
	}
	return f, info, nil
}

// ReadSafeRegularFile reads a verified non-reparse, single-link regular file up to maxBytes.
func ReadSafeRegularFile(path string, maxBytes int64) ([]byte, error) {
	f, info, err := OpenSafeRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	if size > maxBytes {
		return nil, fmt.Errorf("%w: file exceeds %d bytes", ErrUnsafePath, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: file exceeds %d bytes", ErrUnsafePath, maxBytes)
	}
	return data, nil
}

// StreamSafeRegularFileMD5 opens a verified single-link non-reparse regular file, streams it
// with a bounded buffer up to maxBytes, confirms metadata invariance, and returns lowercase MD5 + FileStat.
func StreamSafeRegularFileMD5(path string, maxBytes int64) (string, FileStat, error) {
	f, before, err := OpenSafeRegularFile(path)
	if err != nil {
		return "", FileStat{}, err
	}
	defer f.Close()

	size := (int64(before.FileSizeHigh) << 32) | int64(before.FileSizeLow)
	if size > maxBytes {
		return "", FileStat{}, fmt.Errorf("%w: file exceeds %d bytes", ErrUnsafePath, maxBytes)
	}
	h := md5.New()
	buf := make([]byte, 64*1024)
	n, err := io.CopyBuffer(h, io.LimitReader(f, maxBytes+1), buf)
	if err != nil {
		return "", FileStat{}, err
	}
	if n > maxBytes {
		return "", FileStat{}, fmt.Errorf("%w: file exceeds %d bytes", ErrUnsafePath, maxBytes)
	}
	if n != size {
		return "", FileStat{}, ErrFileChanged
	}
	var after windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &after); err != nil {
		return "", FileStat{}, err
	}
	if after.VolumeSerialNumber != before.VolumeSerialNumber ||
		after.FileIndexHigh != before.FileIndexHigh ||
		after.FileIndexLow != before.FileIndexLow ||
		after.FileSizeHigh != before.FileSizeHigh ||
		after.FileSizeLow != before.FileSizeLow ||
		after.LastWriteTime != before.LastWriteTime ||
		after.NumberOfLinks != 1 {
		return "", FileStat{}, ErrFileChanged
	}
	dev64 := volumeSerial64(windows.Handle(f.Fd()), before.VolumeSerialNumber)
	st := FileStat{
		IsDir:     false,
		IsReparse: false,
		Nlink:     before.NumberOfLinks,
		Dev:       dev64,
		Ino:       (uint64(before.FileIndexHigh) << 32) | uint64(before.FileIndexLow),
		Size:      size,
		MtimeNS:   before.LastWriteTime.Nanoseconds(),
	}
	return hex.EncodeToString(h.Sum(nil)), st, nil
}

// ComputeFileIdentity computes the 5-tuple [dev, ino, size, mtime_ns, sha256] of path,
// verifying metadata invariance before and after reading the entire file.
func ComputeFileIdentity(path string) (FileIdentity, error) {
	f, before, err := OpenSafeRegularFile(path)
	if err != nil {
		return FileIdentity{}, err
	}
	defer f.Close()

	size := (int64(before.FileSizeHigh) << 32) | int64(before.FileSizeLow)
	if size > MaxIdentityFileBytes {
		return FileIdentity{}, fmt.Errorf("%w: file exceeds 512 MiB limit", ErrUnsafePath)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxIdentityFileBytes+1))
	if err != nil {
		return FileIdentity{}, err
	}
	if n != size {
		return FileIdentity{}, ErrFileChanged
	}
	var after windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &after); err != nil {
		return FileIdentity{}, err
	}
	if after.VolumeSerialNumber != before.VolumeSerialNumber ||
		after.FileIndexHigh != before.FileIndexHigh ||
		after.FileIndexLow != before.FileIndexLow ||
		after.FileSizeHigh != before.FileSizeHigh ||
		after.FileSizeLow != before.FileSizeLow ||
		after.LastWriteTime != before.LastWriteTime ||
		after.NumberOfLinks != 1 {
		return FileIdentity{}, ErrFileChanged
	}
	dev64 := volumeSerial64(windows.Handle(f.Fd()), before.VolumeSerialNumber)
	return FileIdentity{
		Dev:     dev64,
		Ino:     (uint64(before.FileIndexHigh) << 32) | uint64(before.FileIndexLow),
		Size:    size,
		MtimeNS: before.LastWriteTime.Nanoseconds(),
		SHA256:  hex.EncodeToString(h.Sum(nil)),
	}, nil
}

// MoveReplaceWriteThrough atomically replaces dst with src using Windows MoveFileExW
// with MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH, retrying transient sharing/access locks.
func MoveReplaceWriteThrough(src, dst string) error {
	srcPtr, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return retryTransientWinFS(func() error {
		return moveFileExOnce(srcPtr, dstPtr, moveFileReplaceExisting|moveFileWriteThrough)
	})
}

// MoveNoOverwrite moves src to dst only if dst does not exist (refuses to clobber),
// retrying transient Windows sharing/access locks.
func MoveNoOverwrite(src, dst string) error {
	srcPtr, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return retryTransientWinFS(func() error {
		return moveFileExOnce(srcPtr, dstPtr, moveFileWriteThrough)
	})
}

func moveFileExOnce(srcPtr, dstPtr *uint16, flags uint32) error {
	r, _, callErr := procMoveFileW.Call(
		uintptr(unsafe.Pointer(srcPtr)),
		uintptr(unsafe.Pointer(dstPtr)),
		uintptr(flags),
	)
	if r == 0 {
		return callErr
	}
	return nil
}

// AtomicWriteFile writes data to path safely with parent directory pinning, fsync,
// single-link verification, and write-through atomic replace. If tempDir is non-empty,
// temporary files are staged in tempDir (which must live on the same volume).
func AtomicWriteFile(path string, data []byte, tempDir string) error {
	var budget transientBudget
	parent := filepath.Dir(path)
	var guard *DirGuard
	if err := budget.do(func() error {
		var err error
		guard, err = PinDirectory(parent)
		return err
	}); err != nil {
		return err
	}
	defer guard.Close()

	// Ensure existing target (if present) is a safe regular single-link file.
	var existingInfo windows.ByHandleFileInformation
	var existingErr error
	_ = budget.do(func() error {
		existingInfo, _, existingErr = statNoFollow(path)
		return existingErr
	})
	if existingErr == nil {
		if (existingInfo.FileAttributes & fileAttributeReparsePoint) != 0 {
			return fmt.Errorf("%w: %s", ErrReparsePoint, path)
		}
		if (existingInfo.FileAttributes & fileAttributeDirectory) != 0 {
			return fmt.Errorf("%w: target is directory: %s", ErrUnsafePath, path)
		}
		if existingInfo.NumberOfLinks != 1 {
			return fmt.Errorf("%w: %s", ErrHardLink, path)
		}
	} else if !errors.Is(existingErr, os.ErrNotExist) {
		return existingErr
	}

	stageDir := parent
	if tempDir != "" {
		stageDir = tempDir
		var tGuard *DirGuard
		if err := budget.do(func() error {
			var err error
			tGuard, err = PinDirectory(stageDir)
			return err
		}); err != nil {
			return err
		}
		defer tGuard.Close()
	}

	randSuffix, err := RandomHex(4)
	if err != nil {
		return err
	}
	base := filepath.Base(path)
	tmpPath := filepath.Join(stageDir, fmt.Sprintf(".spinshare-%s-%s.tmp", base, randSuffix))

	var f *os.File
	if err := budget.do(func() error {
		var err error
		f, err = os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		return err
	}); err != nil {
		return err
	}
	cleanedUp := false
	cleanup := func() {
		if !cleanedUp {
			cleanedUp = true
			_ = os.Remove(tmpPath)
		}
	}
	defer cleanup()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if (info.FileAttributes&fileAttributeReparsePoint) != 0 || info.NumberOfLinks != 1 {
		return fmt.Errorf("%w: staged temp file compromised", ErrUnsafePath)
	}
	srcPtr, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := budget.do(func() error {
		return moveFileExOnce(srcPtr, dstPtr, moveFileReplaceExisting|moveFileWriteThrough)
	}); err != nil {
		return err
	}
	cleanedUp = true
	return nil
}

func clearReadOnlyOnHandle(h windows.Handle, currentAttrs uint32) error {
	if (currentAttrs & fileAttributeReadOnly) == 0 {
		return nil
	}
	newAttrs := currentAttrs &^ fileAttributeReadOnly
	if newAttrs == 0 {
		newAttrs = fileAttributeNormal
	}
	bi := winFileBasicInfo{FileAttributes: newAttrs}
	r, _, callErr := procSetFileInfoByHandle.Call(
		uintptr(h),
		uintptr(fileBasicInfoClass),
		uintptr(unsafe.Pointer(&bi)),
		unsafe.Sizeof(bi),
	)
	if r == 0 {
		return callErr
	}
	return nil
}

// ClearReadOnlyNoFollow clears FILE_ATTRIBUTE_READONLY on a verified non-reparse,
// single-link regular file without following reparse points.
func ClearReadOnlyNoFollow(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		p,
		windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		fileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return os.ErrNotExist
		}
		return err
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
		return fmt.Errorf("%w: %s", ErrReparsePoint, path)
	}
	if (info.FileAttributes & fileAttributeDirectory) != 0 {
		return fmt.Errorf("%w: expected file, got directory: %s", ErrUnsafePath, path)
	}
	if info.NumberOfLinks != 1 {
		return fmt.Errorf("%w: %s", ErrHardLink, path)
	}
	return clearReadOnlyOnHandle(h, info.FileAttributes)
}

// DeleteVerifiedFile opens path with DELETE|GENERIC_READ|FILE_READ_ATTRIBUTES|FILE_WRITE_ATTRIBUTES
// (no reparse follow, single-link), verifies the exact 5-tuple identity, clears FILE_ATTRIBUTE_READONLY
// if set, and deletes the opened handle atomically via SetDeleteDisposition.
func DeleteVerifiedFile(path string, expectedSize int64, expectedSHA256 string, expectedDev, expectedIno uint64) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		p,
		windows.DELETE|windows.GENERIC_READ|windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		fileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return os.ErrNotExist
		}
		return err
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
		return fmt.Errorf("%w: %s", ErrReparsePoint, path)
	}
	if (info.FileAttributes & fileAttributeDirectory) != 0 {
		return fmt.Errorf("%w: expected file, got directory: %s", ErrUnsafePath, path)
	}
	if info.NumberOfLinks != 1 {
		return fmt.Errorf("%w: %s", ErrHardLink, path)
	}
	dev := volumeSerial64(h, info.VolumeSerialNumber)
	ino := (uint64(info.FileIndexHigh) << 32) | uint64(info.FileIndexLow)
	size := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	if dev != expectedDev || ino != expectedIno || size != expectedSize {
		return ErrFileChanged
	}
	// Read the full exact byte count from the SAME handle using a complete read loop.
	hasher := sha256.New()
	remaining := size
	buf := make([]byte, 64*1024)
	for remaining > 0 {
		toRead := len(buf)
		if int64(toRead) > remaining {
			toRead = int(remaining)
		}
		var got uint32
		if err := windows.ReadFile(h, buf[:toRead], &got, nil); err != nil {
			return err
		}
		if got == 0 {
			return ErrFileChanged
		}
		hasher.Write(buf[:got])
		remaining -= int64(got)
	}
	// Ensure EOF (no trailing growth).
	var extra [1]byte
	var extraGot uint32
	if err := windows.ReadFile(h, extra[:], &extraGot, nil); err != nil && !errors.Is(err, windows.ERROR_HANDLE_EOF) {
		return err
	}
	if extraGot != 0 {
		return ErrFileChanged
	}
	if hex.EncodeToString(hasher.Sum(nil)) != expectedSHA256 {
		return ErrFileChanged
	}
	if err := clearReadOnlyOnHandle(h, info.FileAttributes); err != nil {
		return err
	}
	return winutil.SetDeleteDisposition(h)
}

// DeleteVerifiedEmptyDir deletes an empty non-reparse directory matching [expectedDev, expectedIno]
// via its open handle using SetDeleteDisposition.
func DeleteVerifiedEmptyDir(path string, expectedDev, expectedIno uint64) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		p,
		windows.DELETE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		fileFlagOpenReparsePoint|fileFlagBackupSemantics,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return os.ErrNotExist
		}
		return err
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
		return fmt.Errorf("%w: %s", ErrReparsePoint, path)
	}
	if (info.FileAttributes & fileAttributeDirectory) == 0 {
		return fmt.Errorf("%w: expected directory: %s", ErrUnsafePath, path)
	}
	dev := volumeSerial64(h, info.VolumeSerialNumber)
	ino := (uint64(info.FileIndexHigh) << 32) | uint64(info.FileIndexLow)
	if dev != expectedDev || ino != expectedIno {
		return ErrFileChanged
	}
	return winutil.SetDeleteDisposition(h)
}

// StatNoFollow inspects path without following reparse points and returns FileStat.
func StatNoFollow(path string) (FileStat, error) {
	info, dev64, err := statNoFollow(path)
	if err != nil {
		return FileStat{}, err
	}
	return FileStat{
		IsDir:     (info.FileAttributes & fileAttributeDirectory) != 0,
		IsReparse: (info.FileAttributes & fileAttributeReparsePoint) != 0,
		Nlink:     info.NumberOfLinks,
		Dev:       dev64,
		Ino:       (uint64(info.FileIndexHigh) << 32) | uint64(info.FileIndexLow),
		Size:      (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow),
		MtimeNS:   info.LastWriteTime.Nanoseconds(),
	}, nil
}

// CheckEntryNoFollow inspects path without following reparse points and returns
// (isDir, isReparse, nlink, dev, ino, size, err).
func InspectNoFollow(path string) (isDir, isReparse bool, nlink uint32, dev, ino uint64, size int64, err error) {
	st, err := StatNoFollow(path)
	if err != nil {
		return false, false, 0, 0, 0, 0, err
	}
	return st.IsDir, st.IsReparse, st.Nlink, st.Dev, st.Ino, st.Size, nil
}
