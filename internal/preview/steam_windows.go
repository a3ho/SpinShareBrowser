//go:build windows

package preview

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	steamAppID                = "1058830"
	maxVDFBytes               = 256 * 1024
	fileAttributeReparsePoint = 0x00000400
	fileAttributeDirectory    = 0x00000010
	fileFlagOpenReparsePoint  = 0x00200000
)

var (
	reVDFPath        = regexp.MustCompile(`(?i)"path"\s*"((?:\\.|[^"\\])*)"`)
	reVDFLegacyEntry = regexp.MustCompile(`(?m)^\s*"\d+"\s+"((?:\\.|[^"\\])*)"`)
	reACFAppID       = regexp.MustCompile(`(?i)"appid"\s*"([^"]*)"`)
	reACFInstallDir  = regexp.MustCompile(`(?i)"installdir"\s*"([^"]*)"`)
)

// DiscoverGameRoots locates valid Steam installations of Spin Rhythm XD (AppID 1058830)
// by inspecting targetDir parents, Steam registry keys, libraryfolders.vdf, and appmanifest_1058830.acf.
func DiscoverGameRoots(targetDir string) []string {
	var candidates []string
	if targetDir != "" {
		cur := filepath.Clean(targetDir)
		for i := 0; i <= 6 && cur != ""; i++ {
			candidates = append(candidates, cur)
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}

	steamDirs := discoverSteamRoots()
	var libraries []string
	seenLib := make(map[string]bool)
	addLib := func(p string) {
		p = filepath.Clean(strings.TrimSpace(p))
		if p == "" {
			return
		}
		k := strings.ToLower(p)
		if !seenLib[k] {
			seenLib[k] = true
			libraries = append(libraries, p)
		}
	}

	for _, sd := range steamDirs {
		addLib(sd)
		for _, vdfRel := range []string{
			filepath.Join("config", "libraryfolders.vdf"),
			filepath.Join("steamapps", "libraryfolders.vdf"),
		} {
			vdfPath := filepath.Join(sd, vdfRel)
			for _, lib := range parseLibraryFoldersVDF(vdfPath) {
				addLib(lib)
			}
		}
	}

	for _, lib := range libraries {
		acfPath := filepath.Join(lib, "steamapps", "appmanifest_"+steamAppID+".acf")
		if installDir, ok := parseAppManifestACF(acfPath); ok {
			candidates = append(candidates, filepath.Join(lib, "steamapps", "common", installDir))
		}
	}

	var valid []string
	seenValid := make(map[string]bool)
	for _, c := range candidates {
		resolved, err := filepath.EvalSymlinks(c)
		if err != nil {
			continue
		}
		abs, err := filepath.Abs(resolved)
		if err != nil {
			continue
		}
		key := strings.ToLower(abs)
		if seenValid[key] {
			continue
		}
		if isValidGameRoot(abs) {
			seenValid[key] = true
			valid = append(valid, abs)
		}
	}
	return valid
}

func discoverSteamRoots() []string {
	var roots []string
	readReg := func(root registry.Key, subkey, valName string, access uint32) {
		k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE|access)
		if err != nil {
			return
		}
		defer k.Close()
		if val, _, err := k.GetStringValue(valName); err == nil && strings.TrimSpace(val) != "" {
			roots = append(roots, val)
		}
	}
	readReg(registry.CURRENT_USER, `Software\Valve\Steam`, "SteamPath", 0)
	readReg(registry.LOCAL_MACHINE, `SOFTWARE\Valve\Steam`, "InstallPath", registry.WOW64_32KEY)
	readReg(registry.LOCAL_MACHINE, `SOFTWARE\Valve\Steam`, "InstallPath", registry.WOW64_64KEY)

	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles"} {
		if base := os.Getenv(env); base != "" {
			roots = append(roots, filepath.Join(base, "Steam"))
		}
	}
	return roots
}

// readSharedSteamFile reads a Steam VDF/ACF file read-only without following reparse points,
// permitting shared access (FILE_SHARE_READ|WRITE|DELETE) while Steam is running and allowing
// hard links (Steam hard-links config\libraryfolders.vdf and steamapps\libraryfolders.vdf).
func readSharedSteamFile(path string, maxBytes int64) ([]byte, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		fileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	if (info.FileAttributes & fileAttributeReparsePoint) != 0 {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%w: %s", fsguard.ErrReparsePoint, path)
	}
	if (info.FileAttributes & fileAttributeDirectory) != 0 {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%w: %s is a directory", fsguard.ErrUnsafePath, path)
	}
	size := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	if size > maxBytes {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%w: file exceeds %d bytes", fsguard.ErrUnsafePath, maxBytes)
	}
	f := os.NewFile(uintptr(h), path)
	if f == nil {
		_ = windows.CloseHandle(h)
		return nil, errors.New("os.NewFile failed")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: file exceeds %d bytes", fsguard.ErrUnsafePath, maxBytes)
	}
	return data, nil
}

func isWindowsDrivePath(s string) bool {
	if len(s) < 3 {
		return false
	}
	c := s[0]
	isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
	return isAlpha && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
}

func unescapeVDFValue(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, `\\`, `\`), `\"`, `"`)
}

func parseLibraryFoldersVDF(path string) []string {
	raw, err := readSharedSteamFile(path, maxVDFBytes)
	if err != nil {
		return nil
	}
	text := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	seen := make(map[string]bool)
	var out []string
	add := func(rawVal string) {
		unescaped := strings.TrimSpace(unescapeVDFValue(rawVal))
		if unescaped == "" {
			return
		}
		key := strings.ToLower(filepath.Clean(unescaped))
		if !seen[key] {
			seen[key] = true
			out = append(out, unescaped)
		}
	}
	for _, m := range reVDFPath.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	for _, m := range reVDFLegacyEntry.FindAllStringSubmatch(text, -1) {
		candidate := strings.TrimSpace(unescapeVDFValue(m[1]))
		if isWindowsDrivePath(candidate) {
			add(m[1])
		}
	}
	return out
}

func parseAppManifestACF(path string) (string, bool) {
	raw, err := readSharedSteamFile(path, maxVDFBytes)
	if err != nil {
		return "", false
	}
	text := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	appIDs := reACFAppID.FindAllStringSubmatch(text, -1)
	if len(appIDs) != 1 || appIDs[0][1] != steamAppID {
		return "", false
	}
	dirs := reACFInstallDir.FindAllStringSubmatch(text, -1)
	if len(dirs) != 1 {
		return "", false
	}
	d := strings.TrimSpace(dirs[0][1])
	if d == "" || d == "." || d == ".." || strings.ContainsAny(d, `/\:`+"\x00") {
		return "", false
	}
	return d, true
}

func isValidGameRoot(dir string) bool {
	exeInfo, err := os.Stat(filepath.Join(dir, "SpinRhythm.exe"))
	if err != nil || exeInfo.IsDir() {
		return false
	}
	dataInfo, err := os.Stat(filepath.Join(dir, "SpinRhythm_Data"))
	return err == nil && dataInfo.IsDir()
}
