package installer

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"golang.org/x/sys/windows"
)

type srtbStatKey struct {
	Dev     uint64
	Ino     uint64
	Size    int64
	MtimeNS int64
}

type srtbHashCache struct {
	mu      sync.RWMutex
	entries map[srtbStatKey]string
	maxSize int
	hits    uint64
	misses  uint64
}

func newSRTBHashCache(maxSize int) *srtbHashCache {
	if maxSize <= 0 {
		maxSize = IndexMaxEntries * 2
	}
	return &srtbHashCache{
		entries: make(map[srtbStatKey]string),
		maxSize: maxSize,
	}
}

func (c *srtbHashCache) get(k srtbStatKey) (string, bool) {
	c.mu.RLock()
	h, ok := c.entries[k]
	c.mu.RUnlock()
	if ok {
		c.mu.Lock()
		c.hits++
		c.mu.Unlock()
	}
	return h, ok
}

func (c *srtbHashCache) set(k srtbStatKey, hash string) {
	c.mu.Lock()
	c.misses++
	if len(c.entries) >= c.maxSize {
		// Evict cache cleanly to stay bounded under long-running sessions.
		c.entries = make(map[srtbStatKey]string, c.maxSize/2)
	}
	c.entries[k] = hash
	c.mu.Unlock()
}

// readSRTBHash streams a safe regular .srtb file (<= 32 MiB) directly from disk
// without caching and returns its lowercase MD5 hex (matching SpinShare's md5_file).
func readSRTBHash(path string) (string, error) {
	h, _, err := fsguard.StreamSafeRegularFileMD5(path, MaxChartSRTBBytes)
	return h, err
}

// readSRTBHashCached resolves the MD5 of path using an optional (dev, ino, size, mtime_ns)
// metadata cache, falling back to streaming disk reads on cache misses.
func readSRTBHashCached(path string, cache *srtbHashCache) (string, int64, error) {
	st, err := fsguard.StatNoFollow(path)
	if err != nil {
		return "", 0, err
	}
	if st.IsReparse {
		return "", 0, fmt.Errorf("%w: %s", fsguard.ErrReparsePoint, path)
	}
	if st.IsDir {
		return "", 0, fmt.Errorf("%w: %s is a directory", fsguard.ErrUnsafePath, path)
	}
	if st.Nlink != 1 {
		return "", 0, fmt.Errorf("%w: %s (links=%d)", fsguard.ErrHardLink, path, st.Nlink)
	}
	if st.Size > MaxChartSRTBBytes {
		return "", 0, fmt.Errorf("%w: file exceeds %d bytes", fsguard.ErrUnsafePath, MaxChartSRTBBytes)
	}
	key := srtbStatKey{Dev: st.Dev, Ino: st.Ino, Size: st.Size, MtimeNS: st.MtimeNS}
	if cache != nil {
		if h, ok := cache.get(key); ok {
			return h, st.Size, nil
		}
	}
	h, readStat, err := fsguard.StreamSafeRegularFileMD5(path, MaxChartSRTBBytes)
	if err != nil {
		return "", 0, err
	}
	if cache != nil {
		cache.set(srtbStatKey{Dev: readStat.Dev, Ino: readStat.Ino, Size: readStat.Size, MtimeNS: readStat.MtimeNS}, h)
	}
	return h, readStat.Size, nil
}

// CheckCharts inspects 1..30 requested charts against targetDir after ensuring recovery.
// activeSongIDs contains currently installing song IDs which report PresenceMissing until finished.
func CheckCharts(targetDir string, reqs []ChartCheckRequest, activeSongIDs map[int64]bool) ([]ChartCheckResult, error) {
	return CheckChartsWithRecovery(targetDir, reqs, activeSongIDs, true)
}

// CheckChartsWithRecovery inspects 1..30 requested charts against targetDir, optionally
// running 2PC crash recovery when allowRecovery is true (skipped while installs are active).
func CheckChartsWithRecovery(targetDir string, reqs []ChartCheckRequest, activeSongIDs map[int64]bool, allowRecovery bool) ([]ChartCheckResult, error) {
	return checkCharts(targetDir, reqs, activeSongIDs, allowRecovery, nil)
}

func checkCharts(targetDir string, reqs []ChartCheckRequest, activeSongIDs map[int64]bool, allowRecovery bool, cache *srtbHashCache) ([]ChartCheckResult, error) {
	if len(reqs) == 0 || len(reqs) > 30 {
		return nil, newErr("invalid_request", "charts list must contain 1 to 30 entries", nil)
	}
	cleanTarget, err := fsguard.ValidateDirectorySyntax(targetDir)
	if err != nil {
		return nil, newErr("invalid_directory", err.Error(), err)
	}
	if err := fsguard.ValidateDirectory(cleanTarget); err != nil {
		return nil, newErr("invalid_directory", err.Error(), err)
	}
	if allowRecovery {
		if _, err := os.Stat(cleanTarget); err == nil {
			if err := RecoverInstallation(cleanTarget); err != nil {
				return nil, err
			}
		}
	}

	seenIDs := make(map[int64]bool, len(reqs))
	out := make([]ChartCheckResult, 0, len(reqs))
	for _, r := range reqs {
		if r.SongID <= 0 || seenIDs[r.SongID] {
			return nil, newErr("invalid_request", "duplicate or invalid songId", nil)
		}
		seenIDs[r.SongID] = true
		if !reFileRefCI.MatchString(r.FileReference) || !reMD5Hex.MatchString(r.UpdateHash) {
			out = append(out, ChartCheckResult{SongID: r.SongID, Installed: PresenceMissing})
			continue
		}
		if activeSongIDs[r.SongID] {
			out = append(out, ChartCheckResult{SongID: r.SongID, Installed: PresenceMissing})
			continue
		}
		ref := strings.ToLower(r.FileReference)
		srtbPath := filepath.Join(cleanTarget, ref+".srtb")
		localHash, _, err := readSRTBHashCached(srtbPath, cache)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				out = append(out, ChartCheckResult{SongID: r.SongID, Installed: PresenceMissing})
				continue
			}
			// Never disguise read/permission/lock errors as "not installed"!
			if errors.Is(err, fsguard.ErrReparsePoint) || errors.Is(err, fsguard.ErrHardLink) || errors.Is(err, fsguard.ErrUnsafePath) {
				out = append(out, ChartCheckResult{SongID: r.SongID, Installed: PresenceMissing})
				continue
			}
			return nil, newErr("io_error", "failed checking local chart file", err)
		}
		expected := strings.ToLower(r.UpdateHash)
		if subtle.ConstantTimeCompare([]byte(localHash), []byte(expected)) == 1 {
			out = append(out, ChartCheckResult{SongID: r.SongID, Installed: PresenceInstalled, LocalHash: localHash})
		} else {
			out = append(out, ChartCheckResult{SongID: r.SongID, Installed: PresenceDifferent, LocalHash: localHash})
		}
	}
	return out, nil
}

// IndexDirectory enumerates all safe spinshare_*.srtb files in targetDir once and returns
// sorted {fileReference, updateHash} entries. Enforces directory entry, chart count, total
// byte, and time limits. Never disguises real I/O failures as an empty list.
func IndexDirectory(targetDir string) ([]IndexedChart, error) {
	return indexDirectory(targetDir, true, nil)
}

func indexDirectory(targetDir string, allowRecovery bool, cache *srtbHashCache) ([]IndexedChart, error) {
	cleanTarget, err := fsguard.ValidateDirectorySyntax(targetDir)
	if err != nil {
		return nil, newErr("invalid_directory", err.Error(), err)
	}
	if err := fsguard.ValidateDirectory(cleanTarget); err != nil {
		return nil, newErr("invalid_directory", err.Error(), err)
	}
	if _, err := os.Stat(cleanTarget); err != nil {
		if os.IsNotExist(err) {
			return []IndexedChart{}, nil
		}
		return nil, newErr("io_error", err.Error(), err)
	}
	if allowRecovery {
		if err := RecoverInstallation(cleanTarget); err != nil {
			return nil, err
		}
	}
	guard, err := fsguard.PinDirectory(cleanTarget)
	if err != nil {
		return nil, newErr("io_error", err.Error(), err)
	}
	defer guard.Close()

	entries, err := os.ReadDir(cleanTarget)
	if err != nil {
		return nil, newErr("io_error", err.Error(), err)
	}
	if len(entries) > IndexMaxDirectoryEntries {
		return nil, newErr("index_too_many_entries", "install directory exceeds maximum entry count", nil)
	}

	deadline := time.Now().Add(IndexTimeout)
	hashes := make(map[string]string)
	collided := make(map[string]bool)
	var totalBytes int64
	chartCount := 0

	for _, entry := range entries {
		if time.Now().After(deadline) {
			return nil, newErr("index_timeout", "indexing local charts timed out", nil)
		}
		m := reSRTBFile.FindStringSubmatch(entry.Name())
		if m == nil {
			continue
		}
		ref := strings.ToLower(m[1])
		if collided[ref] {
			continue
		}
		if _, dup := hashes[ref]; dup {
			delete(hashes, ref)
			collided[ref] = true
			continue
		}
		chartCount++
		if chartCount > IndexMaxEntries {
			return nil, newErr("index_too_many_charts", "too many chart files in install directory", nil)
		}
		fullPath := filepath.Join(cleanTarget, entry.Name())
		hashHex, size, err := readSRTBHashCached(fullPath, cache)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				chartCount--
				continue
			}
			if errors.Is(err, fsguard.ErrReparsePoint) || errors.Is(err, fsguard.ErrHardLink) || errors.Is(err, fsguard.ErrUnsafePath) {
				continue
			}
			return nil, newErr("io_error", "failed reading local chart during index", err)
		}
		totalBytes += size
		if totalBytes > IndexMaxBytes {
			return nil, newErr("index_too_large", "total local chart size exceeds limit", nil)
		}
		hashes[ref] = hashHex
	}

	out := make([]IndexedChart, 0, len(hashes))
	for ref, h := range hashes {
		out = append(out, IndexedChart{FileReference: ref, UpdateHash: h})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FileReference < out[j].FileReference })
	return out, nil
}

// DeleteExactChart permanently removes an exact-hash-matched chart (.srtb, optional cover,
// and matching AudioClips/<ref>_<n>.(ogg|mp3)). Stages .srtb first and re-verifies MD5
// while staged (closing TOCTOU), then removes backups with .srtb removed LAST.
func DeleteExactChart(targetDir, fileReference, expectedHash string) (int, error) {
	if !reFileRefCI.MatchString(fileReference) || !reMD5Hex.MatchString(expectedHash) {
		return 0, newErr("invalid_request", "invalid fileReference or updateHash", nil)
	}
	cleanTarget, err := fsguard.ValidateDirectorySyntax(targetDir)
	if err != nil {
		return 0, newErr("invalid_directory", err.Error(), err)
	}
	if err := fsguard.ValidateDirectory(cleanTarget); err != nil {
		return 0, newErr("invalid_directory", err.Error(), err)
	}
	if err := RecoverInstallation(cleanTarget); err != nil {
		return 0, err
	}
	guard, err := fsguard.PinDirectory(cleanTarget)
	if err != nil {
		return 0, newErr("io_error", err.Error(), err)
	}
	defer guard.Close()

	ref := strings.ToLower(fileReference)
	wantHash := strings.ToLower(expectedHash)
	srtbPath := filepath.Join(cleanTarget, ref+".srtb")

	// Pre-check exact hash before touching anything.
	actualHash, err := readSRTBHash(srtbPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, newErr("installation_changed", "chart is no longer installed", err)
		}
		return 0, newErr("io_error", "failed reading chart before deletion", err)
	}
	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(wantHash)) != 1 {
		return 0, newErr("installation_changed", "local chart hash does not match catalog hash", nil)
	}

	// Collect exact target list: [srtb, optional cover, optional matching audio clips].
	// Validate and pin both AlbumArt and AudioClips subdirectories to block intermediate Junction traversal.
	targets := []string{srtbPath}
	albumDir := filepath.Join(cleanTarget, "AlbumArt")
	if isDir, isReparse, _, _, _, _, err := fsguard.InspectNoFollow(albumDir); err == nil {
		if !isDir || isReparse {
			return 0, newErr("unsafe_target", "unsafe AlbumArt directory", nil)
		}
		alGuard, err := fsguard.PinDirectory(albumDir)
		if err != nil {
			return 0, newErr("unsafe_target", "unsafe AlbumArt directory", err)
		}
		defer alGuard.Close()
		coverPath := filepath.Join(albumDir, ref+".png")
		if cf, _, err := fsguard.OpenSafeRegularFile(coverPath); err == nil {
			_ = cf.Close()
			targets = append(targets, coverPath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return 0, newErr("unsafe_target", "unsafe AlbumArt file", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, newErr("unsafe_target", "unsafe AlbumArt directory", err)
	}

	audioDir := filepath.Join(cleanTarget, "AudioClips")
	if isDir, isReparse, _, _, _, _, err := fsguard.InspectNoFollow(audioDir); err == nil {
		if !isDir || isReparse {
			return 0, newErr("unsafe_target", "unsafe AudioClips directory", nil)
		}
		aGuard, err := fsguard.PinDirectory(audioDir)
		if err != nil {
			return 0, newErr("unsafe_target", "unsafe AudioClips directory", err)
		}
		defer aGuard.Close()
		entries, err := os.ReadDir(audioDir)
		if err != nil {
			return 0, newErr("io_error", err.Error(), err)
		}
		reClip := regexp.MustCompile(`(?i)^` + regexp.QuoteMeta(ref) + `_[0-9]+\.(?:ogg|mp3)$`)
		var clips []string
		seenFold := make(map[string]bool)
		for _, e := range entries {
			if !reClip.MatchString(e.Name()) {
				continue
			}
			fold := strings.ToLower(e.Name())
			if seenFold[fold] {
				return 0, newErr("unsafe_target", "audio filename collision", nil)
			}
			seenFold[fold] = true
			if len(clips) >= MaxDeleteAudioFiles {
				return 0, newErr("unsafe_target", "too many matching audio files", nil)
			}
			clipFull := filepath.Join(audioDir, e.Name())
			f, _, err := fsguard.OpenSafeRegularFile(clipFull)
			if err != nil {
				return 0, newErr("unsafe_target", "unsafe audio clip file", err)
			}
			_ = f.Close()
			clips = append(clips, clipFull)
		}
		sort.Strings(clips)
		targets = append(targets, clips...)
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, newErr("unsafe_target", "unsafe AudioClips directory", err)
	}

	// Phase 1: Stage every file to .spinshare-delete-<rand>.tmp in its own parent dir.
	type stagedPair struct {
		orig string
		temp string
	}
	staged := make([]stagedPair, 0, len(targets))
	rollbackAll := func() bool {
		allRestored := true
		// Restore index 0 (.srtb) FIRST if rollback is needed!
		for _, sp := range staged {
			if sp.temp == "" {
				continue
			}
			if err := fsguard.MoveNoOverwrite(sp.temp, sp.orig); err != nil {
				allRestored = false
			}
		}
		return allRestored
	}

	for i, orig := range targets {
		randHex, err := fsguard.RandomHex(4)
		if err != nil {
			if rollbackAll() {
				return 0, newErr("delete_failed", err.Error(), err)
			}
			return 0, newErr("delete_partial", "failed generating staging name and rollback was incomplete", err)
		}
		tmp := filepath.Join(filepath.Dir(orig), ".spinshare-delete-"+randHex+".tmp")
		if err := fsguard.MoveNoOverwrite(orig, tmp); err != nil {
			// On non-NTFS volumes where read-only can block rename, retry once after clearing READONLY.
			if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				if clrErr := fsguard.ClearReadOnlyNoFollow(orig); clrErr == nil {
					err = fsguard.MoveNoOverwrite(orig, tmp)
				}
			}
			if err != nil {
				if rollbackAll() {
					return 0, newErr("delete_failed", "failed staging file for deletion", err)
				}
				return 0, newErr("delete_partial", "failed staging file for deletion and rollback was incomplete", err)
			}
		}
		staged = append(staged, stagedPair{orig: orig, temp: tmp})
		// Immediately re-verify .srtb MD5 while staged to close TOCTOU window!
		if i == 0 {
			stagedHash, err := readSRTBHash(tmp)
			if err != nil || subtle.ConstantTimeCompare([]byte(stagedHash), []byte(wantHash)) != 1 {
				if rollbackAll() {
					return 0, newErr("installation_changed", "chart changed before deletion could commit", err)
				}
				return 0, newErr("delete_partial", "chart changed and rollback was incomplete", err)
			}
		}
	}

	// Phase 2: Permanently delete staged files with .srtb (index 0) deleted LAST!
	deleteOrder := make([]int, 0, len(staged))
	for i := 1; i < len(staged); i++ {
		deleteOrder = append(deleteOrder, i)
	}
	deleteOrder = append(deleteOrder, 0)

	deletedCount := 0
	for _, idx := range deleteOrder {
		// Clear FILE_ATTRIBUTE_READONLY on staged temp before removal so legacy read-only charts
		// never fail with ERROR_ACCESS_DENIED and leave the directory partially deleted.
		_ = fsguard.ClearReadOnlyNoFollow(staged[idx].temp)
		if err := os.Remove(staged[idx].temp); err != nil {
			if deletedCount == 0 && rollbackAll() {
				return 0, newErr("delete_failed", "failed deleting staged file", err)
			}
			// Best-effort restore remaining unremoved files (starting with .srtb).
			rollbackAll()
			return deletedCount, newErr("delete_partial", "some chart files could not be removed or restored", err)
		}
		staged[idx].temp = ""
		deletedCount++
	}
	return deletedCount, nil
}
