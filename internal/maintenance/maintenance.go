package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/autoupdate"
	"github.com/a3ho/SpinShareBrowser/internal/catalog"
	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/session"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
	"golang.org/x/sys/windows"
)

const (
	ExitOK           = 0
	ExitError        = 1
	ExitBusy         = 10
	ExitUnsafe       = 11
	ExitIO           = 12
	ExitTimeout      = 13
	ExitParentExited = 14

	AppExitWaitTimeout   = 5 * time.Second
	MaintenanceTimeout   = 120 * time.Second
	MaxComponentEntries  = 100000
	MaxStateTempFiles    = 128
	MaxLegacyBrowserHTML = 4 * 1024 * 1024
)

var (
	reStateTempName = regexp.MustCompile(`^\.spinshare-(?:(config\.json|runtime\.json|browser\.html|charts-cache\.json|charts-meta\.json|charts-data\.json|session\.dat|credentials\.dat|update-baseline\.json)-)?[a-f0-9_]{8}\.tmp$`)
	reGameTempOrZip = regexp.MustCompile(`(?i)(?:spinshare_[a-f0-9]{1,64}|spinshare-download-[0-9]+)(?:-[a-f0-9]{32})?\.zip|\.spinshare-(?:stage|rollback|download)-[^/\\]+\.tmp$`)
)

// Options configures a --maintenance execution.
type Options struct {
	Mode                  string // "prepare" | "prepare-uninstall" | "cleanup"
	StateDir              string
	InstallDir            string
	Language              string
	ParentPID             uint32
	SkipDefaultStateCheck bool // test-only override
	DefaultGameDir        string
}

// Run executes the requested maintenance mode without showing any UI and returns
// the exact installer exit code contract (0/10/11/12/13/14).
func Run(opts Options) int {
	if opts.Mode != "prepare" && opts.Mode != "prepare-uninstall" && opts.Mode != "cleanup" {
		return ExitError
	}

	// Start bounded watchdog (120s hard ceiling + parent PID exit monitor).
	doneCh := make(chan struct{})
	defer close(doneCh)
	if !opts.SkipDefaultStateCheck {
		startWatchdog(opts.ParentPID, doneCh)
	}

	stateDir, err := fsguard.ValidateDirectorySyntax(opts.StateDir)
	if err != nil {
		return ExitUnsafe
	}
	if err := fsguard.ValidateDirectory(stateDir); err != nil {
		return ExitUnsafe
	}
	if !opts.SkipDefaultStateCheck {
		defState, err := winutil.DefaultStateDir()
		if err != nil {
			return ExitUnsafe
		}
		g1, err1 := winutil.MaintenanceGateName(stateDir)
		g2, err2 := winutil.MaintenanceGateName(defState)
		if err1 != nil || err2 != nil || g1 != g2 {
			return ExitUnsafe
		}
	}

	var installDir string
	if opts.InstallDir != "" {
		installDir, err = fsguard.ValidateDirectorySyntax(opts.InstallDir)
		if err != nil {
			return ExitUnsafe
		}
		if err := fsguard.ValidateDirectory(installDir); err != nil {
			return ExitUnsafe
		}
	}

	defaultGame := opts.DefaultGameDir
	if defaultGame == "" {
		defaultGame, _ = winutil.DefaultGameCustomDir()
	}

	// Overlap validation (matches v2.4.0 _locations contract).
	if installDir != "" {
		if fsguard.PathsOverlap(stateDir, installDir) {
			return ExitUnsafe
		}
		if defaultGame != "" && fsguard.PathsOverlap(installDir, defaultGame) {
			return ExitUnsafe
		}
	}
	if opts.Mode != "cleanup" && defaultGame != "" && fsguard.PathsOverlap(stateDir, defaultGame) {
		return ExitUnsafe
	}

	// Check saved customDirectory for overlap with installDir (and stateDir when not cleanup).
	var customGame string
	if rawCfg, err := fsguard.ReadSafeRegularFile(filepath.Join(stateDir, config.ConfigFileName), config.MaxConfigBytes); err == nil {
		if parsed, err := config.ParseConfigBytes(rawCfg); err == nil && parsed.CustomDirectory != nil {
			customGame = *parsed.CustomDirectory
		} else if err != nil {
			return ExitUnsafe
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return classifyFSErr(err)
	}
	if customGame != "" {
		if installDir != "" && fsguard.PathsOverlap(installDir, customGame) {
			return ExitUnsafe
		}
		if opts.Mode != "cleanup" && fsguard.PathsOverlap(stateDir, customGame) {
			return ExitUnsafe
		}
	}

	// Ensure no active app instance is running; gracefully stop an idle instance if found.
	if code := stopIdleInstance(stateDir); code != ExitOK {
		return code
	}

	switch opts.Mode {
	case "prepare-uninstall":
		return ExitOK
	case "prepare":
		// Remove legacy verified browser.html if upgrading from v2.4.0.
		if code := cleanLegacyBrowserHTML(stateDir); code != ExitOK {
			return code
		}
		return ExitOK
	case "cleanup":
		return cleanupStateDir(stateDir, defaultGame, customGame)
	default:
		return ExitError
	}
}

func startWatchdog(parentPID uint32, done <-chan struct{}) {
	go func() {
		timer := time.NewTimer(MaintenanceTimeout)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
			os.Exit(ExitTimeout)
		}
	}()
	if parentPID > 0 {
		go func() {
			h, err := winutil.OpenProcessForSync(parentPID)
			if err != nil {
				os.Exit(ExitParentExited)
			}
			defer windows.CloseHandle(h)
			for {
				select {
				case <-done:
					return
				default:
				}
				exited, err := winutil.WaitHandle(h, 200)
				if err != nil {
					os.Exit(ExitTimeout)
				}
				if exited {
					os.Exit(ExitParentExited)
				}
			}
		}()
	}
}

// stopIdleInstance checks the single-instance mutex; if held, queries /v1/health
// (supporting both v3 schemaVersion 2 and v2.4.0 schemaVersion 1 runtime.json),
// refuses with ExitBusy (10) if activeJobs != 0, otherwise requests graceful
// /v1/shutdown and waits on the original PID SYNCHRONIZE handle (<= 5s).
func stopIdleInstance(stateDir string) int {
	lockName := winutil.InstanceMutexName(stateDir)
	m, acquired, err := winutil.TryAcquireMutex(lockName)
	if err != nil {
		return ExitBusy
	}
	if acquired {
		m.Release()
		return ExitOK
	}

	// Instance lock is held: read runtime.json (and legacy config token if v1).
	legacyTok, _ := config.ReadLegacyToken(stateDir)
	rt, err := config.ReadRuntime(stateDir, legacyTok)
	if err != nil {
		return ExitBusy
	}

	// Open the original process handle BEFORE requesting shutdown so PID reuse cannot fool us.
	procHandle, err := winutil.OpenProcessForSync(uint32(rt.PID))
	if err != nil {
		return ExitBusy
	}
	defer windows.CloseHandle(procHandle)

	health, err := queryControlHealth(rt)
	if err != nil || !health.OK || health.PID != rt.PID || health.InstanceID != rt.InstanceID || health.ActiveJobs != 0 {
		return ExitBusy
	}

	if err := requestControlShutdown(rt); err != nil {
		return ExitBusy
	}

	exited, err := winutil.WaitHandle(procHandle, uint32(AppExitWaitTimeout.Milliseconds()))
	if err != nil || !exited {
		return ExitBusy
	}

	// Confirm the instance mutex is genuinely released after process termination.
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		m2, ok, err := winutil.TryAcquireMutex(lockName)
		if err == nil && ok {
			m2.Release()
			return ExitOK
		}
		time.Sleep(50 * time.Millisecond)
	}
	return ExitBusy
}

type controlHealth struct {
	OK         bool   `json:"ok"`
	PID        int    `json:"pid"`
	InstanceID string `json:"instanceId"`
	ActiveJobs int    `json:"activeJobs"`
}

func queryControlHealth(rt config.RuntimeInfo) (controlHealth, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/v1/health", rt.Port), nil)
	if err != nil {
		return controlHealth{}, err
	}
	req.Header.Set("Origin", "null")
	req.Header.Set("X-SpinShare-Native", "1")
	req.Header.Set("X-SpinShare-Key", rt.ControlToken)

	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return controlHealth{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return controlHealth{}, fmt.Errorf("health status %d", resp.StatusCode)
	}
	var h controlHealth
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		return controlHealth{}, err
	}
	return h, nil
}

func requestControlShutdown(rt config.RuntimeInfo) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/v1/shutdown", rt.Port), strings.NewReader(`{}`))
	if err != nil {
		return err
	}
	req.Header.Set("Origin", "null")
	req.Header.Set("X-SpinShare-Native", "1")
	req.Header.Set("X-SpinShare-Key", rt.ControlToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("shutdown returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func cleanLegacyBrowserHTML(stateDir string) int {
	p := filepath.Join(stateDir, "browser.html")
	if _, err := os.Lstat(p); os.IsNotExist(err) {
		return ExitOK
	}
	raw, err := fsguard.ReadSafeRegularFile(p, MaxLegacyBrowserHTML)
	if err != nil {
		return classifyFSErr(err)
	}
	text := string(raw)
	if !strings.Contains(text, "function validateRuntimeConfig(") || !strings.Contains(text, "<title>SpinShare") {
		return ExitUnsafe
	}
	id, err := fsguard.ComputeFileIdentity(p)
	if err != nil {
		return classifyFSErr(err)
	}
	if err := fsguard.DeleteVerifiedFile(p, id.Size, id.SHA256, id.Dev, id.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
		return classifyFSErr(err)
	}
	return ExitOK
}

type verifiedFilePlan struct {
	path string
	id   fsguard.FileIdentity
}

type verifiedDirPlan struct {
	path  string
	dirID fsguard.DirID
	depth int
}

// cleanupStateDir removes all recognized app-owned state files and inode-verified
// WebView2/Temp directories while preserving any unknown user files and game charts.
func cleanupStateDir(stateDir, defaultGame, customGame string) int {
	if _, err := os.Stat(stateDir); os.IsNotExist(err) {
		return ExitOK
	}
	guard, err := fsguard.PinDirectory(stateDir)
	if err != nil {
		return classifyFSErr(err)
	}
	defer guard.Close()

	legacyTok, _ := config.ReadLegacyToken(stateDir)

	var filesToDelete []verifiedFilePlan
	var deferredLast []verifiedFilePlan // config.json removed last

	planVerifiedFile := func(name string, validator func(string, []byte) error, maxBytes int64, deferLast bool) int {
		p := filepath.Join(stateDir, name)
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			return ExitOK
		}
		raw, err := fsguard.ReadSafeRegularFile(p, maxBytes)
		if err != nil {
			return classifyFSErr(err)
		}
		if validator != nil {
			if err := validator(p, raw); err != nil {
				return ExitUnsafe
			}
		}
		id, err := fsguard.ComputeFileIdentity(p)
		if err != nil {
			return classifyFSErr(err)
		}
		entry := verifiedFilePlan{path: p, id: id}
		if deferLast {
			deferredLast = append(deferredLast, entry)
		} else {
			filesToDelete = append(filesToDelete, entry)
		}
		return ExitOK
	}

	// 1. config.json (v1 or v2) — deleted last so other validations stay consistent.
	if code := planVerifiedFile(config.ConfigFileName, func(_ string, raw []byte) error {
		_, err := config.ParseConfigBytes(raw)
		return err
	}, config.MaxConfigBytes, true); code != ExitOK {
		return code
	}

	// 2. runtime.json (v1 or v2)
	if code := planVerifiedFile(config.RuntimeFileName, func(_ string, raw []byte) error {
		_, err := config.ParseRuntimeBytes(raw, legacyTok)
		return err
	}, config.MaxRuntimeBytes, false); code != ExitOK {
		return code
	}

	// 3. legacy browser.html
	if code := planVerifiedFile("browser.html", func(_ string, raw []byte) error {
		t := string(raw)
		if !strings.Contains(t, "function validateRuntimeConfig(") || !strings.Contains(t, "<title>SpinShare") {
			return errors.New("unrecognized browser.html")
		}
		return nil
	}, MaxLegacyBrowserHTML, false); code != ExitOK {
		return code
	}

	// 4. legacy charts-cache.json
	if code := planVerifiedFile(catalog.LegacyCacheFileName, func(_ string, raw []byte) error {
		var obj map[string]json.RawMessage
		if err := fsguard.DecodeStrictJSON(raw, &obj); err != nil {
			return err
		}
		var ver int
		if v, ok := obj["schemaVersion"]; !ok || json.Unmarshal(v, &ver) != nil || ver < 1 || ver > 3 {
			return errors.New("invalid legacy charts-cache schemaVersion")
		}
		return nil
	}, catalog.MaxLegacyCacheBytes, false); code != ExitOK {
		return code
	}

	// 5. v3 charts-meta.json & charts-data.json
	if code := planVerifiedFile(catalog.MetaFileName, func(_ string, raw []byte) error {
		var m catalog.Meta
		if err := fsguard.DecodeStrictJSON(raw, &m); err != nil {
			return err
		}
		if m.SchemaVersion != catalog.MetaSchemaVersion {
			return errors.New("invalid charts-meta schemaVersion")
		}
		return nil
	}, catalog.MaxMetaBytes, false); code != ExitOK {
		return code
	}
	if code := planVerifiedFile(catalog.DataFileName, func(_ string, raw []byte) error {
		var arr []json.RawMessage
		return json.Unmarshal(raw, &arr)
	}, catalog.MaxChartBytes, false); code != ExitOK {
		return code
	}

	// 6. DPAPI session.dat & credentials.dat
	if code := planVerifiedFile(session.SessionFileName, func(p string, _ []byte) error {
		return session.ValidateSessionFile(p)
	}, session.MaxSessionBytes, false); code != ExitOK {
		return code
	}
	if code := planVerifiedFile(session.CredentialsFileName, func(p string, _ []byte) error {
		return session.ValidateCredentialsFile(p)
	}, session.MaxCredentialsBytes, false); code != ExitOK {
		return code
	}

	// 7. update-baseline.json
	if code := planVerifiedFile(autoupdate.BaselineFileName, func(p string, _ []byte) error {
		return autoupdate.ValidateBaselineFile(p)
	}, autoupdate.MaxBaselineBytes, false); code != ExitOK {
		return code
	}

	// 8. State-level app temp files (.spinshare-*.tmp, max 128)
	topEntries, err := os.ReadDir(stateDir)
	if err != nil {
		return classifyFSErr(err)
	}
	tempCount := 0
	for _, e := range topEntries {
		if !reStateTempName.MatchString(e.Name()) {
			continue
		}
		tempCount++
		if tempCount > MaxStateTempFiles {
			return ExitUnsafe
		}
		p := filepath.Join(stateDir, e.Name())
		id, err := fsguard.ComputeFileIdentity(p)
		if err != nil {
			return classifyFSErr(err)
		}
		filesToDelete = append(filesToDelete, verifiedFilePlan{path: p, id: id})
	}

	// 9. App-owned component trees: WebView2/ and Temp/
	type componentPlan struct {
		name      string
		rootDir   string
		rootID    fsguard.DirID
		marker    verifiedFilePlan
		files     []verifiedFilePlan
		subDirs   []verifiedDirPlan
		keepRoot  bool // true if overlapping with game dir: only remove marker
	}
	var compPlans []componentPlan
	for _, comp := range []struct{ dir, kind string }{
		{"WebView2", "webview2"},
		{"Temp", "temp"},
	} {
		compDir := filepath.Join(stateDir, comp.dir)
		if _, err := os.Lstat(compDir); os.IsNotExist(err) {
			continue
		}
		dirID, err := fsguard.ReadOwnerMarker(compDir, comp.kind)
		if err != nil {
			return ExitUnsafe
		}
		markerPath := filepath.Join(compDir, fsguard.OwnerMarkerName)
		markerID, err := fsguard.ComputeFileIdentity(markerPath)
		if err != nil {
			return classifyFSErr(err)
		}

		overlapsGame := (defaultGame != "" && fsguard.PathsOverlap(compDir, defaultGame)) ||
			(customGame != "" && fsguard.PathsOverlap(compDir, customGame))
		cp := componentPlan{
			name:     comp.kind,
			rootDir:  compDir,
			rootID:   dirID,
			marker:   verifiedFilePlan{path: markerPath, id: markerID},
			keepRoot: overlapsGame,
		}
		if !overlapsGame {
			files, dirs, code := scanComponentTree(compDir, comp.kind)
			if code != ExitOK {
				return code
			}
			cp.files = files
			cp.subDirs = dirs
		}
		compPlans = append(compPlans, cp)
	}

	// Execute verified deletions:
	// First component children -> component subdirs bottom-up -> marker -> component root.
	for _, cp := range compPlans {
		for _, f := range cp.files {
			if err := fsguard.DeleteVerifiedFile(f.path, f.id.Size, f.id.SHA256, f.id.Dev, f.id.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
				return classifyFSErr(err)
			}
		}
		sort.Slice(cp.subDirs, func(i, j int) bool { return cp.subDirs[i].depth > cp.subDirs[j].depth })
		for _, d := range cp.subDirs {
			if err := fsguard.DeleteVerifiedEmptyDir(d.path, d.dirID.Dev, d.dirID.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
				return classifyFSErr(err)
			}
		}
		if err := fsguard.DeleteVerifiedFile(cp.marker.path, cp.marker.id.Size, cp.marker.id.SHA256, cp.marker.id.Dev, cp.marker.id.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
			return classifyFSErr(err)
		}
		if !cp.keepRoot {
			if err := fsguard.DeleteVerifiedEmptyDir(cp.rootDir, cp.rootID.Dev, cp.rootID.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
				// Restore owner marker if component root could not be removed.
				_, _ = fsguard.EnsureOwnerMarker(cp.rootDir, cp.name)
				return classifyFSErr(err)
			}
		}
	}

	// Delete verified state files, then config.json last.
	for _, f := range filesToDelete {
		if err := fsguard.DeleteVerifiedFile(f.path, f.id.Size, f.id.SHA256, f.id.Dev, f.id.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
			return classifyFSErr(err)
		}
	}
	for _, f := range deferredLast {
		if err := fsguard.DeleteVerifiedFile(f.path, f.id.Size, f.id.SHA256, f.id.Dev, f.id.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
			return classifyFSErr(err)
		}
	}

	// Remove stateDir itself ONLY if completely empty (preserves any unknown user files!).
	if remEntries, err := os.ReadDir(stateDir); err == nil && len(remEntries) == 0 {
		guard.Close()
		_ = os.Remove(stateDir)
	}
	return ExitOK
}

func scanComponentTree(root, kind string) ([]verifiedFilePlan, []verifiedDirPlan, int) {
	var files []verifiedFilePlan
	var dirs []verifiedDirPlan
	count := 0

	var walk func(cur string, depth int) int
	walk = func(cur string, depth int) int {
		if depth > 256 {
			return ExitUnsafe
		}
		entries, err := os.ReadDir(cur)
		if err != nil {
			return classifyFSErr(err)
		}
		for _, e := range entries {
			name := e.Name()
			if depth == 0 && name == fsguard.OwnerMarkerName {
				continue
			}
			// WebView2 top-level only permits .spinshare-owner.json and profile (or EBWebView).
			if depth == 0 && kind == "webview2" {
				low := strings.ToLower(name)
				if low != "profile" && low != "ebwebview" {
					return ExitUnsafe
				}
			}
			count++
			if count > MaxComponentEntries {
				return ExitUnsafe
			}
			lowName := strings.ToLower(name)
			if strings.HasSuffix(lowName, ".srtb") || lowName == "albumart" || lowName == "audioclips" || lowName == "custom" || reGameTempOrZip.MatchString(name) {
				return ExitUnsafe
			}
			full := filepath.Join(cur, name)
			isDir, isReparse, nlink, dev, ino, _, err := fsguard.InspectNoFollow(full)
			if err != nil {
				return classifyFSErr(err)
			}
			if isReparse {
				return ExitUnsafe
			}
			if isDir {
				dirs = append(dirs, verifiedDirPlan{path: full, dirID: fsguard.DirID{Dev: dev, Ino: ino}, depth: depth + 1})
				if code := walk(full, depth+1); code != ExitOK {
					return code
				}
			} else {
				if nlink != 1 {
					return ExitUnsafe
				}
				id, err := fsguard.ComputeFileIdentity(full)
				if err != nil {
					return classifyFSErr(err)
				}
				files = append(files, verifiedFilePlan{path: full, id: id})
			}
		}
		return ExitOK
	}

	if code := walk(root, 0); code != ExitOK {
		return nil, nil, code
	}
	return files, dirs, ExitOK
}

func classifyFSErr(err error) int {
	if errors.Is(err, fsguard.ErrUnsafePath) ||
		errors.Is(err, fsguard.ErrReparsePoint) ||
		errors.Is(err, fsguard.ErrHardLink) ||
		errors.Is(err, fsguard.ErrDisallowedDrive) ||
		errors.Is(err, fsguard.ErrFileChanged) ||
		errors.Is(err, fsguard.ErrInvalidJSON) ||
		errors.Is(err, fsguard.ErrDuplicateKey) {
		return ExitUnsafe
	}
	return ExitIO
}
