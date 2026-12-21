package installer

import (
	"archive/zip"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
)

type validatedMember struct {
	info    *zip.File
	relPath string // normalized POSIX path inside targetDir
	isSRTB  bool
}

// InstallZipArchive validates archivePath against the strict SpinShare ZIP whitelist
// and bomb limits, then installs its members atomically into targetDir using 2PC
// crash-recoverable transactions. Returns (fileReference, srtbMD5, filesInstalled, error).
func InstallZipArchive(targetDir, archivePath string, limits InstallLimits, onProgress func(extracted, total int)) (string, string, int, error) {
	if limits.MaxArchiveBytes <= 0 {
		limits = DefaultLimits()
	}
	cleanTarget, err := fsguard.ValidateDirectorySyntax(targetDir)
	if err != nil {
		return "", "", 0, newErr("invalid_directory", err.Error(), err)
	}
	if err := fsguard.ValidateDirectory(cleanTarget); err != nil {
		return "", "", 0, newErr("invalid_directory", err.Error(), err)
	}
	if err := os.MkdirAll(cleanTarget, 0o700); err != nil {
		return "", "", 0, newErr("io_error", err.Error(), err)
	}

	// Step 0: Recover any interrupted prior 2PC transaction before modifying anything.
	if err := RecoverInstallation(cleanTarget); err != nil {
		return "", "", 0, err
	}

	rootGuard, err := fsguard.PinDirectory(cleanTarget)
	if err != nil {
		return "", "", 0, newErr("invalid_directory", err.Error(), err)
	}
	defer rootGuard.Close()

	// Verify archive identity (must be regular single-link non-reparse file under targetDir or staged path).
	archiveID, err := fsguard.ComputeFileIdentity(archivePath)
	if err != nil {
		return "", "", 0, newErr("invalid_archive", err.Error(), err)
	}
	if archiveID.Size <= 0 || archiveID.Size > limits.MaxArchiveBytes {
		return "", "", 0, newErr("archive_too_large", "archive exceeds size limit", nil)
	}

	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", "", 0, newErr("invalid_archive", "archive is not a valid ZIP file", err)
	}
	defer zr.Close()

	reference, members, totalUnpacked, err := validateZipMembers(zr.File, limits)
	if err != nil {
		return "", "", 0, err
	}

	// Free space check before unpacking.
	if free, err := winutil.FreeDiskBytes(cleanTarget); err == nil && free < uint64(totalUnpacked) {
		return "", "", 0, newErr("insufficient_disk_space", "not enough free disk space to extract chart", nil)
	}

	// Ensure AlbumArt / AudioClips subdirectories exist safely if needed.
	needDirs := make(map[string]bool)
	for _, m := range members {
		if dir := path.Dir(m.relPath); dir != "." {
			needDirs[dir] = true
		}
	}
	var subGuards []*fsguard.DirGuard
	defer func() {
		for _, g := range subGuards {
			g.Close()
		}
	}()
	for dir := range needDirs {
		fullSub := filepath.Join(cleanTarget, filepath.FromSlash(dir))
		if err := fsguard.ValidateDirectory(fullSub); err != nil {
			return "", "", 0, newErr("invalid_directory", err.Error(), err)
		}
		if err := os.MkdirAll(fullSub, 0o700); err != nil {
			return "", "", 0, newErr("io_error", err.Error(), err)
		}
		sg, err := fsguard.PinDirectory(fullSub)
		if err != nil {
			return "", "", 0, newErr("invalid_directory", err.Error(), err)
		}
		subGuards = append(subGuards, sg)
	}

	// Sort members so .srtb is always first (matching recovery priority).
	sort.Slice(members, func(i, j int) bool {
		if members[i].isSRTB != members[j].isSRTB {
			return members[i].isSRTB
		}
		return strings.ToLower(members[i].relPath) < strings.ToLower(members[j].relPath)
	})

	// Step 1: Extract every member into a fresh .spinshare-stage-<rand>.tmp file with fsync.
	var stagedPaths []string
	cleanupStaged := func() {
		for _, p := range stagedPaths {
			_ = os.Remove(p)
		}
	}

	txFiles := make([]TransactionFile, 0, len(members))
	var srtbMD5 string
	var totalExtractedBytes int64
	for idx, m := range members {
		targetFull := filepath.Join(cleanTarget, filepath.FromSlash(m.relPath))
		parentDir := filepath.Dir(targetFull)
		randHex, err := fsguard.RandomHex(4)
		if err != nil {
			cleanupStaged()
			return "", "", 0, newErr("io_error", err.Error(), err)
		}
		tempRel := ".spinshare-stage-" + randHex + ".tmp"
		if dir := path.Dir(m.relPath); dir != "." {
			tempRel = dir + "/" + tempRel
		}
		tempFull := filepath.Join(cleanTarget, filepath.FromSlash(tempRel))

		extractedHashMD5, written, err := extractMemberToTemp(m.info, tempFull, limits, &totalExtractedBytes)
		if err != nil {
			cleanupStaged()
			return "", "", 0, err
		}
		stagedPaths = append(stagedPaths, tempFull)
		if m.isSRTB {
			srtbMD5 = extractedHashMD5
		}
		if written != int64(m.info.UncompressedSize64) {
			cleanupStaged()
			return "", "", 0, newErr("invalid_archive", "ZIP member size mismatch (possible zip bomb)", nil)
		}
		newID, err := fsguard.ComputeFileIdentity(tempFull)
		if err != nil {
			cleanupStaged()
			return "", "", 0, newErr("io_error", err.Error(), err)
		}

		tf := TransactionFile{
			Target: m.relPath,
			Temp:   tempRel,
			New:    newID,
		}
		// Inspect existing target if present.
		if _, statErr := os.Lstat(targetFull); statErr == nil {
			oldID, err := fsguard.ComputeFileIdentity(targetFull)
			if err != nil {
				cleanupStaged()
				return "", "", 0, newErr("unsafe_target", err.Error(), err)
			}
			fi, err := os.Stat(targetFull)
			if err != nil {
				cleanupStaged()
				return "", "", 0, newErr("io_error", err.Error(), err)
			}
			mode := uint32(fi.Mode().Perm())
			bakHex, err := fsguard.RandomHex(4)
			if err != nil {
				cleanupStaged()
				return "", "", 0, newErr("io_error", err.Error(), err)
			}
			bakRel := ".spinshare-rollback-" + bakHex + ".tmp"
			if dir := path.Dir(m.relPath); dir != "." {
				bakRel = dir + "/" + bakRel
			}
			// Guarantee backup slot does not exist.
			if _, existsErr := os.Lstat(filepath.Join(parentDir, filepath.Base(bakRel))); !os.IsNotExist(existsErr) {
				cleanupStaged()
				return "", "", 0, newErr("io_error", "rollback temp collision", nil)
			}
			tf.Old = &oldID
			tf.Backup = &bakRel
			tf.OldMode = &mode
		} else if !os.IsNotExist(statErr) {
			cleanupStaged()
			return "", "", 0, newErr("io_error", statErr.Error(), statErr)
		}
		txFiles = append(txFiles, tf)
		if onProgress != nil {
			onProgress(idx+1, len(members))
		}
	}

	// Close ZIP reader BEFORE transaction commit so archive can be removed cleanly after commit.
	_ = zr.Close()

	relArchive, err := filepath.Rel(cleanTarget, archivePath)
	if err != nil || strings.HasPrefix(relArchive, "..") {
		cleanupStaged()
		return "", "", 0, newErr("invalid_archive", "archive must reside inside target directory for 2PC journal", err)
	}
	relArchivePosix := filepath.ToSlash(relArchive)

	// Step 2: Persist phase="installing" journal BEFORE touching any existing game file.
	tx := InstallTransaction{
		SchemaVersion: 1,
		Phase:         "installing",
		Archive: TransactionArchive{
			Path:     relArchivePosix,
			Identity: archiveID,
		},
		Files: txFiles,
	}
	if err := writeTransaction(cleanTarget, tx); err != nil {
		cleanupStaged()
		return "", "", 0, newErr("io_error", "failed to write install transaction journal", err)
	}

	// Step 3: Re-verify each target identity, move old -> backup (no overwrite), move temp -> target (no overwrite).
	replaceErr := func() error {
		for _, tf := range tx.Files {
			targetFull := filepath.Join(cleanTarget, filepath.FromSlash(tf.Target))
			tempFull := filepath.Join(cleanTarget, filepath.FromSlash(tf.Temp))
			if tf.Old != nil {
				curID, err := fsguard.ComputeFileIdentity(targetFull)
				if err != nil || !curID.Equal(*tf.Old) {
					return newErr("target_changed", "target file changed during install", err)
				}
				bakFull := filepath.Join(cleanTarget, filepath.FromSlash(*tf.Backup))
				if err := fsguard.MoveNoOverwrite(targetFull, bakFull); err != nil {
					return newErr("io_error", "failed to move existing file to rollback backup", err)
				}
			} else {
				if _, err := os.Lstat(targetFull); !os.IsNotExist(err) {
					return newErr("target_changed", "unexpected file appeared at target during install", err)
				}
			}
			if err := fsguard.MoveNoOverwrite(tempFull, targetFull); err != nil {
				return newErr("io_error", "failed to move staged file into target", err)
			}
		}
		return nil
	}()
	if replaceErr != nil {
		// Roll back via the exact same crash-recovery engine!
		if recErr := RecoverInstallation(cleanTarget); recErr != nil {
			return "", "", 0, recErr
		}
		return "", "", 0, replaceErr
	}

	// Step 4: Mark phase="committed" and run recovery/cleanup to delete backups, staging, archive, and journal.
	tx.Phase = "committed"
	if err := writeTransaction(cleanTarget, tx); err != nil {
		return "", "", 0, newErr("installation_recovery_required", "failed to persist committed journal", err)
	}
	if err := RecoverInstallation(cleanTarget); err != nil {
		return "", "", 0, err
	}
	return reference, srtbMD5, len(txFiles), nil
}

func validateZipMembers(files []*zip.File, limits InstallLimits) (string, []validatedMember, int64, error) {
	if len(files) == 0 {
		return "", nil, 0, newErr("invalid_archive", "ZIP archive is empty", nil)
	}
	if len(files) > limits.MaxEntries {
		return "", nil, 0, newErr("archive_too_many_entries", "ZIP archive exceeds entry limit", nil)
	}

	seenFold := make(map[string]struct{}, len(files))
	var rawMembers []struct {
		f       *zip.File
		relPath string
		isDir   bool
	}
	var reference string
	var srtbCount int
	var totalUnpacked int64

	for _, f := range files {
		if (f.Flags & 1) != 0 {
			return "", nil, 0, newErr("invalid_archive", "encrypted ZIP entries are not allowed", nil)
		}
		// Reject symlinks/special POSIX modes & Windows reparse attribute (0x400).
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 || mode&(os.ModeDevice|os.ModeNamedPipe|os.ModeSocket|os.ModeCharDevice) != 0 {
			return "", nil, 0, newErr("invalid_archive", "special or symlink ZIP entry rejected", nil)
		}
		if (f.ExternalAttrs & 0x400) != 0 {
			return "", nil, 0, newErr("invalid_archive", "reparse-point ZIP entry rejected", nil)
		}
		name := f.Name
		if name == "" || strings.ContainsRune(name, '\\') || strings.HasPrefix(name, "/") || strings.ContainsRune(name, 0) {
			return "", nil, 0, newErr("invalid_archive", "unsafe ZIP entry path", nil)
		}
		isDir := strings.HasSuffix(name, "/") || mode.IsDir()
		trimmed := strings.TrimSuffix(name, "/")
		if trimmed == "" {
			return "", nil, 0, newErr("invalid_archive", "empty ZIP entry path", nil)
		}
		segs := strings.Split(trimmed, "/")
		for _, seg := range segs {
			if seg == "" || seg == "." || seg == ".." {
				return "", nil, 0, newErr("invalid_archive", "path traversal in ZIP entry", nil)
			}
			if seg[len(seg)-1] == ' ' || seg[len(seg)-1] == '.' {
				return "", nil, 0, newErr("invalid_archive", "trailing dot or space in ZIP entry", nil)
			}
			for _, r := range seg {
				if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
					return "", nil, 0, newErr("invalid_archive", "illegal character in ZIP entry", nil)
				}
			}
			if reZipReservedWin.MatchString(seg) {
				return "", nil, 0, newErr("invalid_archive", "reserved Windows filename in ZIP entry", nil)
			}
		}

		if isDir {
			if !strings.EqualFold(trimmed, "AlbumArt") && !strings.EqualFold(trimmed, "AudioClips") {
				return "", nil, 0, newErr("invalid_archive", "disallowed directory in ZIP: "+trimmed, nil)
			}
			continue
		}

		foldKey := strings.ToLower(trimmed)
		if _, dup := seenFold[foldKey]; dup {
			return "", nil, 0, newErr("invalid_archive", "case-insensitive path collision in ZIP", nil)
		}
		seenFold[foldKey] = struct{}{}

		if f.UncompressedSize64 > uint64(limits.MaxSingleFileBytes) {
			return "", nil, 0, newErr("archive_too_large", "ZIP member exceeds single-file limit", nil)
		}
		totalUnpacked += int64(f.UncompressedSize64)
		if totalUnpacked > limits.MaxUnpackedBytes {
			return "", nil, 0, newErr("archive_too_large", "ZIP unpacked total exceeds limit", nil)
		}

		if len(segs) == 1 {
			if m := reSRTBFile.FindStringSubmatch(segs[0]); m != nil {
				srtbCount++
				reference = strings.ToLower(m[1])
			}
		}
		rawMembers = append(rawMembers, struct {
			f       *zip.File
			relPath string
			isDir   bool
		}{f: f, relPath: trimmed, isDir: false})
	}

	if srtbCount != 1 || reference == "" {
		return "", nil, 0, newErr("invalid_archive", "ZIP must contain exactly one root spinshare_<ref>.srtb file", nil)
	}

	reArt := regexp.MustCompile(`(?i)^AlbumArt/` + regexp.QuoteMeta(reference) + `\.png$`)
	reAudio := regexp.MustCompile(`(?i)^AudioClips/` + regexp.QuoteMeta(reference) + `_[0-9]+\.(?:ogg|mp3)$`)
	reRootSRTB := regexp.MustCompile(`(?i)^` + regexp.QuoteMeta(reference) + `\.srtb$`)

	out := make([]validatedMember, 0, len(rawMembers))
	for _, rm := range rawMembers {
		switch {
		case reRootSRTB.MatchString(rm.relPath):
			out = append(out, validatedMember{info: rm.f, relPath: rm.relPath, isSRTB: true})
		case reArt.MatchString(rm.relPath):
			out = append(out, validatedMember{info: rm.f, relPath: "AlbumArt/" + path.Base(rm.relPath), isSRTB: false})
		case reAudio.MatchString(rm.relPath):
			out = append(out, validatedMember{info: rm.f, relPath: "AudioClips/" + path.Base(rm.relPath), isSRTB: false})
		default:
			return "", nil, 0, newErr("invalid_archive", "unexpected ZIP member: "+rm.relPath, nil)
		}
	}
	return reference, out, totalUnpacked, nil
}

func extractMemberToTemp(zf *zip.File, dstPath string, limits InstallLimits, runningTotal *int64) (string, int64, error) {
	rc, err := zf.Open()
	if err != nil {
		return "", 0, newErr("invalid_archive", "failed to open ZIP entry", err)
	}
	defer rc.Close()

	out, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, newErr("io_error", err.Error(), err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = out.Close()
			_ = os.Remove(dstPath)
		}
	}()

	hasher := md5.New()
	buf := make([]byte, StreamChunkBytes)
	var written int64
	for {
		n, readErr := rc.Read(buf)
		if n > 0 {
			written += int64(n)
			*runningTotal += int64(n)
			if written > limits.MaxSingleFileBytes || written > int64(zf.UncompressedSize64) {
				return "", written, newErr("archive_too_large", "decompressed ZIP member exceeded declared or maximum size", nil)
			}
			if *runningTotal > limits.MaxUnpackedBytes {
				return "", written, newErr("archive_too_large", "decompressed ZIP total exceeded maximum size", nil)
			}
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return "", written, newErr("io_error", wErr.Error(), wErr)
			}
			hasher.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", written, newErr("invalid_archive", "ZIP stream read error", readErr)
		}
	}
	if err := out.Sync(); err != nil {
		return "", written, newErr("io_error", err.Error(), err)
	}
	if err := out.Close(); err != nil {
		return "", written, newErr("io_error", err.Error(), err)
	}
	ok = true
	return hex.EncodeToString(hasher.Sum(nil)), written, nil
}

func writeTransaction(targetDir string, tx InstallTransaction) error {
	raw, err := fsguard.MarshalCompactJSON(tx)
	if err != nil {
		return err
	}
	if len(raw) > MaxTransactionBytes {
		return errors.New("transaction journal too large")
	}
	txPath := filepath.Join(targetDir, TransactionFileName)
	return fsguard.AtomicWriteFile(txPath, raw, "")
}

// RecoverInstallation inspects targetDir/.spinshare-install-transaction.json and
// safely rolls back interrupted ("installing") installs or finishes cleanup of
// "committed" installs. Refuses to overwrite externally modified files.
func RecoverInstallation(targetDir string) error {
	txPath := filepath.Join(targetDir, TransactionFileName)
	raw, err := fsguard.ReadSafeRegularFile(txPath, MaxTransactionBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return newErr("installation_recovery_required", "cannot read install transaction journal", err)
	}

	var tx InstallTransaction
	if err := fsguard.DecodeStrictJSON(raw, &tx); err != nil {
		return newErr("installation_recovery_required", "corrupt install transaction journal", err)
	}
	if err := validateTransaction(tx); err != nil {
		return newErr("installation_recovery_required", err.Error(), err)
	}

	guard, err := fsguard.PinDirectory(targetDir)
	if err != nil {
		return newErr("installation_recovery_required", err.Error(), err)
	}
	defer guard.Close()

	// Pin any existing AlbumArt / AudioClips subdirectories referenced by the transaction.
	pinnedSubs := map[string]*fsguard.DirGuard{}
	defer func() {
		for _, sg := range pinnedSubs {
			sg.Close()
		}
	}()
	for _, tf := range tx.Files {
		sub := path.Dir(tf.Target)
		subKey := strings.ToLower(sub)
		if sub == "." || pinnedSubs[subKey] != nil {
			continue
		}
		fullSub := filepath.Join(targetDir, filepath.FromSlash(sub))
		if isDir, isReparse, _, _, _, _, err := fsguard.InspectNoFollow(fullSub); err == nil {
			if !isDir || isReparse {
				return newErr("installation_recovery_required", "unsafe subdirectory during recovery: "+sub, nil)
			}
			sg, err := fsguard.PinDirectory(fullSub)
			if err != nil {
				return newErr("installation_recovery_required", err.Error(), err)
			}
			pinnedSubs[subKey] = sg
		} else if !errors.Is(err, os.ErrNotExist) {
			return newErr("installation_recovery_required", err.Error(), err)
		}
	}

	// Sort recovery order so .srtb is ALWAYS processed first!
	files := append([]TransactionFile(nil), tx.Files...)
	sort.Slice(files, func(i, j int) bool {
		iSRTB := strings.HasSuffix(strings.ToLower(files[i].Target), ".srtb")
		jSRTB := strings.HasSuffix(strings.ToLower(files[j].Target), ".srtb")
		if iSRTB != jSRTB {
			return iSRTB
		}
		return strings.ToLower(files[i].Target) < strings.ToLower(files[j].Target)
	})

	// Phase A: Zero-mutation preflight verification across all 5-tuple identities.
	type fileState struct {
		tf      TransactionFile
		current *fsguard.FileIdentity
		staged  *fsguard.FileIdentity
		backup  *fsguard.FileIdentity
	}
	states := make([]fileState, 0, len(files))
	for _, tf := range files {
		curID, err := optionalIdentity(filepath.Join(targetDir, filepath.FromSlash(tf.Target)))
		if err != nil {
			return newErr("installation_recovery_required", "failed inspecting target during recovery", err)
		}
		stgID, err := optionalIdentity(filepath.Join(targetDir, filepath.FromSlash(tf.Temp)))
		if err != nil {
			return newErr("installation_recovery_required", "failed inspecting staged temp during recovery", err)
		}
		var bakID *fsguard.FileIdentity
		if tf.Backup != nil {
			bakID, err = optionalIdentity(filepath.Join(targetDir, filepath.FromSlash(*tf.Backup)))
			if err != nil {
				return newErr("installation_recovery_required", "failed inspecting rollback backup during recovery", err)
			}
		}

		if stgID != nil && !stgID.Equal(tf.New) {
			return newErr("installation_recovery_required", "staged temp file was externally modified", nil)
		}
		if bakID != nil && (tf.Old == nil || !bakID.Equal(*tf.Old)) {
			return newErr("installation_recovery_required", "rollback backup was externally modified", nil)
		}

		switch tx.Phase {
		case "committed":
			if curID == nil || !curID.Equal(tf.New) {
				return newErr("installation_recovery_required", "committed target missing or modified", nil)
			}
			if stgID != nil {
				return newErr("installation_recovery_required", "unexpected staged temp remains after commit", nil)
			}
		case "installing":
			if curID != nil && curID.Equal(tf.New) && stgID != nil {
				return newErr("installation_recovery_required", "both target and staged temp hold new file", nil)
			}
			if curID != nil {
				matchesNew := curID.Equal(tf.New)
				matchesOld := tf.Old != nil && curID.Equal(*tf.Old)
				if !matchesNew && !matchesOld {
					return newErr("installation_recovery_required", "target was externally modified after interruption", nil)
				}
			}
			if tf.Old != nil {
				targetIsOld := curID != nil && curID.Equal(*tf.Old)
				if !targetIsOld && bakID == nil {
					return newErr("installation_recovery_required", "missing rollback backup for interrupted replacement", nil)
				}
			}
		}
		states = append(states, fileState{tf: tf, current: curID, staged: stgID, backup: bakID})
	}

	// Phase B: Execute recovery (.srtb first).
	for _, st := range states {
		targetFull := filepath.Join(targetDir, filepath.FromSlash(st.tf.Target))
		tempFull := filepath.Join(targetDir, filepath.FromSlash(st.tf.Temp))
		var bakFull string
		if st.tf.Backup != nil {
			bakFull = filepath.Join(targetDir, filepath.FromSlash(*st.tf.Backup))
		}

		if tx.Phase == "installing" {
			if st.current != nil && st.current.Equal(st.tf.New) {
				if err := fsguard.MoveNoOverwrite(targetFull, tempFull); err != nil {
					return newErr("installation_recovery_required", "failed moving partial new file back to staging", err)
				}
				st.current = nil
				st.staged = &st.tf.New
			}
			if st.current == nil && st.backup != nil {
				if err := fsguard.MoveNoOverwrite(bakFull, targetFull); err != nil {
					return newErr("installation_recovery_required", "failed restoring original file from backup", err)
				}
				if st.tf.OldMode != nil {
					_ = os.Chmod(targetFull, os.FileMode(*st.tf.OldMode))
				}
				st.backup = nil
			}
		}

		// Clean verified staged temp and backup files.
		if st.staged != nil {
			if err := fsguard.DeleteVerifiedFile(tempFull, st.staged.Size, st.staged.SHA256, st.staged.Dev, st.staged.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
				return newErr("installation_recovery_required", "failed cleaning staged temp", err)
			}
		}
		if st.backup != nil && bakFull != "" {
			if err := fsguard.DeleteVerifiedFile(bakFull, st.backup.Size, st.backup.SHA256, st.backup.Dev, st.backup.Ino); err != nil && !errors.Is(err, os.ErrNotExist) {
				return newErr("installation_recovery_required", "failed cleaning rollback backup", err)
			}
		}
	}

	// Only remove the original archive on committed phase (keep archive intact on rollback).
	if tx.Phase == "committed" && tx.Archive.Path != "" {
		archFull := filepath.Join(targetDir, filepath.FromSlash(tx.Archive.Path))
		if archID, err := optionalIdentity(archFull); err == nil && archID != nil && archID.Equal(tx.Archive.Identity) {
			_ = fsguard.DeleteVerifiedFile(archFull, archID.Size, archID.SHA256, archID.Dev, archID.Ino)
		}
	}

	// Finally remove the transaction journal itself.
	if err := os.Remove(txPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return newErr("installation_recovery_required", "failed removing completed transaction journal", err)
	}
	return nil
}

func optionalIdentity(p string) (*fsguard.FileIdentity, error) {
	id, err := fsguard.ComputeFileIdentity(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return &id, nil
}

func validateTransaction(tx InstallTransaction) error {
	if tx.SchemaVersion != 1 {
		return errors.New("unsupported transaction schemaVersion")
	}
	if tx.Phase != "installing" && tx.Phase != "committed" {
		return errors.New("invalid transaction phase")
	}
	if len(tx.Files) == 0 || len(tx.Files) > MaxZipEntries {
		return errors.New("invalid transaction file count")
	}
	if tx.Archive.Path == "" || strings.Contains(tx.Archive.Path, "..") || strings.ContainsRune(tx.Archive.Path, '\\') {
		return errors.New("invalid transaction archive path")
	}
	seenFold := make(map[string]struct{})
	var ref string
	var srtbCount int
	for _, tf := range tx.Files {
		if (tf.Old == nil) != (tf.Backup == nil) || (tf.Old == nil) != (tf.OldMode == nil) {
			return errors.New("inconsistent old/backup/oldMode fields in transaction")
		}
		if tf.OldMode != nil && *tf.OldMode > 0xFFFF {
			return errors.New("invalid oldMode in transaction")
		}
		if !reStageTemp.MatchString(tf.Temp) {
			return errors.New("invalid staged temp path in transaction")
		}
		if !strings.EqualFold(path.Dir(tf.Temp), path.Dir(tf.Target)) {
			return errors.New("staged temp must share target parent directory")
		}
		if tf.Backup != nil {
			if !reRollbackTemp.MatchString(*tf.Backup) || !strings.EqualFold(path.Dir(*tf.Backup), path.Dir(tf.Target)) {
				return errors.New("invalid rollback backup path in transaction")
			}
		}
		for _, p := range []string{tf.Target, tf.Temp} {
			fold := strings.ToLower(p)
			if _, dup := seenFold[fold]; dup {
				return errors.New("path collision in transaction")
			}
			seenFold[fold] = struct{}{}
		}
		if tf.Backup != nil {
			fold := strings.ToLower(*tf.Backup)
			if _, dup := seenFold[fold]; dup {
				return errors.New("backup collision in transaction")
			}
			seenFold[fold] = struct{}{}
		}
		if m := reSRTBFile.FindStringSubmatch(tf.Target); m != nil {
			srtbCount++
			ref = strings.ToLower(m[1])
		}
	}
	if srtbCount != 1 || ref == "" {
		return errors.New("transaction must reference exactly one .srtb file")
	}
	reArt := regexp.MustCompile(`(?i)^AlbumArt/` + regexp.QuoteMeta(ref) + `\.png$`)
	reAudio := regexp.MustCompile(`(?i)^AudioClips/` + regexp.QuoteMeta(ref) + `_[0-9]+\.(?:ogg|mp3)$`)
	reRootSRTB := regexp.MustCompile(`(?i)^` + regexp.QuoteMeta(ref) + `\.srtb$`)
	for _, tf := range tx.Files {
		if !reRootSRTB.MatchString(tf.Target) && !reArt.MatchString(tf.Target) && !reAudio.MatchString(tf.Target) {
			return errors.New("transaction target outside chart reference whitelist")
		}
	}
	return nil
}
