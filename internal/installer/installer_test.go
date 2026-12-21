package installer

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"golang.org/x/sys/windows"
)

func buildTestZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func md5Hex(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

func TestZipWhitelistAnd2PCInstallCheckIndexDelete(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "Custom")
	_ = os.MkdirAll(gameDir, 0o700)

	store, err := config.NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatal(err)
	}
	rev := store.Revision()

	ref := "spinshare_1234abcd"
	srtbContent := []byte(`{"title":"Sample Chart"}`)
	expectedHash := md5Hex(srtbContent)
	zipData := buildTestZip(t, map[string][]byte{
		ref + ".srtb":                 srtbContent,
		"AlbumArt/" + ref + ".png":    []byte("\x89PNG\r\n\x1a\nfake"),
		"AudioClips/" + ref + "_0.ogg": []byte("OggS\x00\x01vorbis"),
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipData)
	}))
	defer srv.Close()

	doneCh := make(chan JobSnapshot, 8)
	mgr := NewManager(store, ManagerOptions{
		DownloadURLFmt: srv.URL + "/api/song/%d/download",
		AllowLocalHTTP: true,
		OnJobUpdate: func(s JobSnapshot) {
			if !s.State.IsActive() {
				doneCh <- s
			}
		},
	})
	defer mgr.Close()

	// Unconfirmed directory must be rejected.
	reqID1 := strings.Repeat("1", 32)
	if _, err := mgr.Submit(42, "Sample Chart", reqID1, rev); ErrorCode(err) != "directory_confirmation_required" {
		t.Fatalf("expected directory_confirmation_required, got %v", err)
	}
	if _, err := store.ConfirmInstallDirectory(rev); err != nil {
		t.Fatal(err)
	}

	// Submit and wait for completion.
	job, err := mgr.Submit(42, "Sample Chart", reqID1, rev)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// Duplicate requestId must return the exact same job idempotently.
	jobDup, err := mgr.Submit(42, "Sample Chart", reqID1, rev)
	if err != nil || jobDup.ID != job.ID {
		t.Fatalf("idempotent Submit failed: %+v err=%v", jobDup, err)
	}

	select {
	case fin := <-doneCh:
		if fin.State != JobComplete || fin.FileReference != ref || fin.InstalledHash != expectedHash {
			t.Fatalf("unexpected finished job: %+v", fin)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for install job")
	}

	// Verify check & index report exact match.
	checks, err := mgr.CheckInstallations(rev, []ChartCheckRequest{{SongID: 42, FileReference: ref, UpdateHash: expectedHash}})
	if err != nil || len(checks) != 1 || checks[0].Installed != PresenceInstalled {
		t.Fatalf("CheckInstallations unexpected: %+v err=%v", checks, err)
	}
	idx, err := mgr.IndexInstallations(rev)
	if err != nil || len(idx.Installations) != 1 || idx.Installations[0].UpdateHash != expectedHash {
		t.Fatalf("IndexInstallations unexpected: %+v err=%v", idx, err)
	}

	// Local modification must report "different" and refuse deletion!
	srtbPath := filepath.Join(gameDir, ref+".srtb")
	if err := os.WriteFile(srtbPath, []byte(`{"title":"Locally Edited"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	checks2, err := mgr.CheckInstallations(rev, []ChartCheckRequest{{SongID: 42, FileReference: ref, UpdateHash: expectedHash}})
	if err != nil || checks2[0].Installed != PresenceDifferent {
		t.Fatalf("expected PresenceDifferent, got %+v err=%v", checks2, err)
	}
	if _, err := mgr.DeleteChart(rev, 42, ref, expectedHash); ErrorCode(err) != "installation_changed" {
		t.Fatalf("expected installation_changed when deleting modified chart, got %v", err)
	}

	// Restore exact bytes and delete cleanly (all 3 files: .srtb, cover, audio).
	if err := os.WriteFile(srtbPath, srtbContent, 0o600); err != nil {
		t.Fatal(err)
	}
	delRes, err := mgr.DeleteChart(rev, 42, ref, expectedHash)
	if err != nil || !delRes.Deleted || delRes.FilesDeleted != 3 {
		t.Fatalf("DeleteChart unexpected: %+v err=%v", delRes, err)
	}
	if _, err := os.Stat(srtbPath); !os.IsNotExist(err) {
		t.Fatal("expected .srtb to be deleted")
	}
	if _, err := os.Stat(filepath.Join(gameDir, "AlbumArt", ref+".png")); !os.IsNotExist(err) {
		t.Fatal("expected cover to be deleted")
	}
	if _, err := os.Stat(filepath.Join(gameDir, "AudioClips", ref+"_0.ogg")); !os.IsNotExist(err) {
		t.Fatal("expected audio clip to be deleted")
	}
}

func TestZipRejectsTraversalAndUnexpectedMembers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Custom")
	_ = os.MkdirAll(dir, 0o700)

	cases := []struct {
		name    string
		entries map[string][]byte
	}{
		{"traversal", map[string][]byte{"spinshare_aa.srtb": []byte("{}"), "../evil.txt": []byte("x")}},
		{"extra-exe", map[string][]byte{"spinshare_aa.srtb": []byte("{}"), "payload.exe": []byte("MZ")}},
		{"wrong-ref-art", map[string][]byte{"spinshare_aa.srtb": []byte("{}"), "AlbumArt/spinshare_bb.png": []byte("x")}},
		{"two-srtb", map[string][]byte{"spinshare_aa.srtb": []byte("{}"), "spinshare_bb.srtb": []byte("{}")}},
		{"reserved-name", map[string][]byte{"spinshare_aa.srtb": []byte("{}"), "CON.txt": []byte("x")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			zipPath := filepath.Join(dir, tc.name+".zip")
			if err := os.WriteFile(zipPath, buildTestZip(t, tc.entries), 0o600); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(zipPath)
			if _, _, _, err := InstallZipArchive(dir, zipPath, DefaultLimits(), nil); err == nil {
				t.Fatalf("expected case %s to be rejected", tc.name)
			}
		})
	}
}

func TestCrashRecoveryRollsBackInterruptedInstallAndProtectsExternalEdits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Custom")
	_ = os.MkdirAll(dir, 0o700)

	ref := "spinshare_cafe"
	target := filepath.Join(dir, ref+".srtb")
	bakRel := ".spinshare-rollback-11223344.tmp"
	bakFull := filepath.Join(dir, bakRel)
	tempRel := ".spinshare-stage-55667788.tmp"
	archPath := filepath.Join(dir, "dl.zip")

	oldBytes := []byte(`{"version":"old"}`)
	newBytes := []byte(`{"version":"new"}`)
	_ = os.WriteFile(bakFull, oldBytes, 0o600)
	_ = os.WriteFile(target, newBytes, 0o600)
	_ = os.WriteFile(archPath, []byte("zip"), 0o600)

	oldID, _ := fsguard.ComputeFileIdentity(bakFull)
	newID, _ := fsguard.ComputeFileIdentity(target)
	archID, _ := fsguard.ComputeFileIdentity(archPath)
	mode := uint32(0o600)

	tx := InstallTransaction{
		SchemaVersion: 1,
		Phase:         "installing",
		Archive:       TransactionArchive{Path: "dl.zip", Identity: archID},
		Files: []TransactionFile{{
			Target:  ref + ".srtb",
			Temp:    tempRel,
			Backup:  &bakRel,
			Old:     &oldID,
			New:     newID,
			OldMode: &mode,
		}},
	}
	if err := writeTransaction(dir, tx); err != nil {
		t.Fatal(err)
	}

	// Simulate an external modification after crash -> recovery MUST refuse and preserve backup!
	_ = os.WriteFile(target, []byte(`{"version":"externally-edited"}`), 0o600)
	if err := RecoverInstallation(dir); ErrorCode(err) != "installation_recovery_required" {
		t.Fatalf("expected recovery refusal on external edit, got %v", err)
	}
	if _, err := os.Stat(bakFull); err != nil {
		t.Fatal("backup must be preserved when recovery refuses")
	}

	// Now simulate clean interrupted state (target holds exact newBytes matching newID).
	_ = os.WriteFile(target, newBytes, 0o600)
	// Update tx.New to match fresh target inode/mtime so preflight recognizes it as our exact staged write.
	newID2, _ := fsguard.ComputeFileIdentity(target)
	tx.Files[0].New = newID2
	if err := writeTransaction(dir, tx); err != nil {
		t.Fatal(err)
	}

	if err := RecoverInstallation(dir); err != nil {
		t.Fatalf("RecoverInstallation rollback failed: %v", err)
	}
	restored, err := os.ReadFile(target)
	if err != nil || string(restored) != string(oldBytes) {
		t.Fatalf("expected original oldBytes restored, got %q err=%v", restored, err)
	}
	if _, err := os.Stat(bakFull); !os.IsNotExist(err) {
		t.Fatal("expected rollback backup cleaned after recovery")
	}
	if _, err := os.Stat(archPath); err != nil {
		t.Fatal("expected original archive preserved on rollback")
	}
}

func TestDeleteExactChartRejectsUnsafeAlbumArtJunction(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	ref := "spinshare_9999cafe"
	srtbBytes := []byte(`{"chart":"junction-test"}`)
	if err := os.WriteFile(filepath.Join(dir, ref+".srtb"), srtbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	outsidePng := filepath.Join(outside, ref+".png")
	if err := os.WriteFile(outsidePng, []byte("precious-outside-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Replace AlbumArt with a regular file (non-directory) -> must fail with unsafe_target.
	albumPath := filepath.Join(dir, "AlbumArt")
	if err := os.WriteFile(albumPath, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := md5.Sum(srtbBytes)
	hash := hex.EncodeToString(sum[:])

	if _, err := DeleteExactChart(dir, ref, hash); ErrorCode(err) != "unsafe_target" {
		t.Fatalf("expected unsafe_target when AlbumArt is not a directory, got %v", err)
	}
	if err := os.Remove(albumPath); err != nil {
		t.Fatal(err)
	}

	// Replace AlbumArt with a real Windows directory junction pointing to outside -> must fail with unsafe_target
	// and never touch outsidePng!
	cmd := exec.Command("cmd", "/c", "mklink", "/J", albumPath, outside)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}
	if _, err := DeleteExactChart(dir, ref, hash); ErrorCode(err) != "unsafe_target" {
		t.Fatalf("expected unsafe_target when AlbumArt is a junction, got %v", err)
	}
	if got, err := os.ReadFile(outsidePng); err != nil || string(got) != "precious-outside-file" {
		t.Fatalf("outside file behind junction was altered or removed: err=%v", err)
	}

	// AudioClips junction must also fail with unsafe_target (and InspectNoFollow error branch handled).
	_ = os.Remove(albumPath)
	audioPath := filepath.Join(dir, "AudioClips")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", audioPath, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J AudioClips failed: %v (%s)", err, string(out))
	}
	if _, err := DeleteExactChart(dir, ref, hash); ErrorCode(err) != "unsafe_target" {
		t.Fatalf("expected unsafe_target when AudioClips is a junction, got %v", err)
	}
}

func TestDomainErrorFormatIncludesCode(t *testing.T) {
	err := newErr("installation_changed", "local hash differs", nil)
	if got := err.Error(); got != "installation_changed: local hash differs" {
		t.Fatalf("DomainError.Error() = %q, want %q", got, "installation_changed: local hash differs")
	}
}

func TestDeleteDifferentChartWithLocalHashAndNonUTF8SRTB(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "Custom")
	_ = os.MkdirAll(filepath.Join(gameDir, "AlbumArt"), 0o700)
	_ = os.MkdirAll(filepath.Join(gameDir, "AudioClips"), 0o700)

	store, err := config.NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatal(err)
	}
	rev := store.Revision()
	mgr := NewManager(store, ManagerOptions{})
	defer mgr.Close()

	ref := "spinshare_deadbeef"
	// Include invalid UTF-8 bytes (\xff\xfe) to verify readSRTBHash & IndexDirectory match md5_file.
	editedBytes := []byte("{\"title\":\"Edited\xff\xfe\"}")
	localHash := md5Hex(editedBytes)
	catalogHash := strings.Repeat("a", 32)
	_ = os.WriteFile(filepath.Join(gameDir, ref+".srtb"), editedBytes, 0o600)
	_ = os.WriteFile(filepath.Join(gameDir, "AlbumArt", ref+".png"), []byte("png"), 0o600)
	_ = os.WriteFile(filepath.Join(gameDir, "AudioClips", ref+"_0.ogg"), []byte("ogg"), 0o600)

	checks, err := mgr.CheckInstallations(rev, []ChartCheckRequest{{SongID: 77, FileReference: ref, UpdateHash: catalogHash}})
	if err != nil || len(checks) != 1 || checks[0].Installed != PresenceDifferent || checks[0].LocalHash != localHash {
		t.Fatalf("expected PresenceDifferent with localHash=%s, got %+v err=%v", localHash, checks, err)
	}

	// IndexInstallations must also include the non-UTF-8 chart and populate MD5 cache.
	idx1, err := mgr.IndexInstallations(rev)
	if err != nil || len(idx1.Installations) != 1 || idx1.Installations[0].UpdateHash != localHash {
		t.Fatalf("IndexInstallations 1 unexpected: %+v err=%v", idx1, err)
	}
	idx2, err := mgr.IndexInstallations(rev)
	if err != nil || len(idx2.Installations) != 1 {
		t.Fatalf("IndexInstallations 2 unexpected: %+v err=%v", idx2, err)
	}
	mgr.hashCache.mu.RLock()
	cacheHits := mgr.hashCache.hits
	mgr.hashCache.mu.RUnlock()
	if cacheHits == 0 {
		t.Fatal("expected second IndexInstallations to hit incremental (dev, ino, size, mtime_ns) MD5 cache")
	}

	// Catalog hash must be refused, while LocalHash deletes the different chart cleanly!
	if _, err := mgr.DeleteChart(rev, 77, ref, catalogHash); ErrorCode(err) != "installation_changed" {
		t.Fatalf("expected installation_changed with catalog hash, got %v", err)
	}
	delRes, err := mgr.DeleteChart(rev, 77, ref, checks[0].LocalHash)
	if err != nil || !delRes.Deleted || delRes.FilesDeleted != 3 {
		t.Fatalf("expected delete with localHash to succeed (3 files), got %+v err=%v", delRes, err)
	}
}

func TestLowercaseZip2PCAndLegacyCaseInsensitiveJournalRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Custom")
	_ = os.MkdirAll(dir, 0o700)

	ref := "spinshare_aa55bb66"
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// Duplicate / lowercase directory entries + lowercase member prefixes!
	for _, dirName := range []string{"albumart/", "AlbumArt/", "audioclips/"} {
		if _, err := zw.CreateHeader(&zip.FileHeader{Name: dirName, Method: zip.Store}); err != nil {
			t.Fatal(err)
		}
	}
	writeEntry := func(name string, data []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
	}
	srtb := []byte(`{"chart":"lowercase-zip"}`)
	writeEntry(ref+".srtb", srtb)
	writeEntry("albumart/"+ref+".png", []byte("png-data"))
	writeEntry("audioclips/"+ref+"_0.ogg", []byte("ogg-data"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	zipPath := filepath.Join(dir, "lowercase.zip")
	if err := os.WriteFile(zipPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	gotRef, gotHash, count, err := InstallZipArchive(dir, zipPath, DefaultLimits(), nil)
	if err != nil || gotRef != ref || gotHash != md5Hex(srtb) || count != 3 {
		t.Fatalf("InstallZipArchive lowercase ZIP failed: ref=%q hash=%q count=%d err=%v", gotRef, gotHash, count, err)
	}
	if _, err := os.Stat(filepath.Join(dir, TransactionFileName)); !os.IsNotExist(err) {
		t.Fatalf("transaction journal should be removed cleanly after lowercase ZIP install")
	}

	// Verify already-on-disk legacy lowercase transaction journal recovers cleanly too!
	artDir := filepath.Join(dir, "AlbumArt")
	targetArt := filepath.Join(artDir, ref+".png")
	bakRel := "albumart/.spinshare-rollback-aabbccdd.tmp"
	bakFull := filepath.Join(dir, filepath.FromSlash(bakRel))
	tempRel := "albumart/.spinshare-stage-11223344.tmp"
	archPath := filepath.Join(dir, "legacy-case.zip")
	_ = os.WriteFile(archPath, []byte("zip"), 0o600)
	_ = os.WriteFile(bakFull, []byte("old-png"), 0o600)
	_ = os.WriteFile(targetArt, []byte("new-png"), 0o600)

	srtbFull := filepath.Join(dir, ref+".srtb")
	srtbTempRel := ".spinshare-stage-99887766.tmp"
	srtbID, _ := fsguard.ComputeFileIdentity(srtbFull)
	oldArtID, _ := fsguard.ComputeFileIdentity(bakFull)
	newArtID, _ := fsguard.ComputeFileIdentity(targetArt)
	archID, _ := fsguard.ComputeFileIdentity(archPath)
	mode := uint32(0o600)
	tx := InstallTransaction{
		SchemaVersion: 1,
		Phase:         "installing",
		Archive:       TransactionArchive{Path: "legacy-case.zip", Identity: archID},
		Files: []TransactionFile{
			{Target: ref + ".srtb", Temp: srtbTempRel, New: srtbID},
			{Target: "albumart/" + ref + ".png", Temp: tempRel, Backup: &bakRel, Old: &oldArtID, New: newArtID, OldMode: &mode},
		},
	}
	if err := writeTransaction(dir, tx); err != nil {
		t.Fatal(err)
	}
	if err := RecoverInstallation(dir); err != nil {
		t.Fatalf("RecoverInstallation failed on legacy lowercase journal: %v", err)
	}
	restoredArt, err := os.ReadFile(targetArt)
	if err != nil || string(restoredArt) != "old-png" {
		t.Fatalf("expected old-png restored, got %q err=%v", restoredArt, err)
	}
}

func setReadOnlyAttr(t *testing.T, p string) {
	t.Helper()
	u, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	attrs, err := windows.GetFileAttributes(u)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetFileAttributes(u, attrs|windows.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatal(err)
	}
}

func TestReadOnlyChartOverwriteAndDelete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Custom")
	_ = os.MkdirAll(dir, 0o700)

	ref := "spinshare_70707070"
	v1SRTB := []byte(`{"v":1}`)
	v2SRTB := []byte(`{"v":2}`)
	zipV1 := filepath.Join(dir, "v1.zip")
	zipV2 := filepath.Join(dir, "v2.zip")
	_ = os.WriteFile(zipV1, buildTestZip(t, map[string][]byte{
		ref + ".srtb":                  v1SRTB,
		"AlbumArt/" + ref + ".png":     []byte("cover-v1"),
		"AudioClips/" + ref + "_0.ogg": []byte("audio-v1"),
	}), 0o600)
	_ = os.WriteFile(zipV2, buildTestZip(t, map[string][]byte{
		ref + ".srtb":                  v2SRTB,
		"AlbumArt/" + ref + ".png":     []byte("cover-v2"),
		"AudioClips/" + ref + "_0.ogg": []byte("audio-v2"),
	}), 0o600)

	if _, _, _, err := InstallZipArchive(dir, zipV1, DefaultLimits(), nil); err != nil {
		t.Fatalf("install v1: %v", err)
	}
	files := []string{
		filepath.Join(dir, ref+".srtb"),
		filepath.Join(dir, "AlbumArt", ref+".png"),
		filepath.Join(dir, "AudioClips", ref+"_0.ogg"),
	}
	for _, f := range files {
		setReadOnlyAttr(t, f)
	}

	// Overwriting read-only v1 with v2 must clean read-only rollback backups cleanly in Step 4!
	_, hashV2, _, err := InstallZipArchive(dir, zipV2, DefaultLimits(), nil)
	if err != nil {
		t.Fatalf("InstallZipArchive overwriting read-only files failed: %v", err)
	}
	if got, _ := os.ReadFile(files[0]); string(got) != string(v2SRTB) {
		t.Fatalf("expected v2 installed, got %q", got)
	}

	// Mark v2 files read-only and verify DeleteExactChart deletes all 3 without leaving partial state!
	for _, f := range files {
		setReadOnlyAttr(t, f)
	}
	removed, err := DeleteExactChart(dir, ref, hashV2)
	if err != nil || removed != 3 {
		t.Fatalf("DeleteExactChart on read-only files failed: removed=%d err=%v", removed, err)
	}
	for _, f := range files {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("expected %s deleted, stat err=%v", f, err)
		}
	}
}

func TestConcurrentCheckInstallationsSkipsRecoveryWhileInstalling(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "Custom")
	_ = os.MkdirAll(gameDir, 0o700)

	store, err := config.NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatal(err)
	}
	rev := store.Revision()
	if _, err := store.ConfirmInstallDirectory(rev); err != nil {
		t.Fatal(err)
	}

	ref1, ref2 := "spinshare_1111aaaa", "spinshare_2222bbbb"
	srtb1, srtb2 := []byte(`{"id":1}`), []byte(`{"id":2}`)
	zip1 := buildTestZip(t, map[string][]byte{ref1 + ".srtb": srtb1})
	zip2 := buildTestZip(t, map[string][]byte{ref2 + ".srtb": srtb2})

	song2Started := make(chan struct{})
	song2Release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		if strings.Contains(r.URL.Path, "/song/1/") {
			_, _ = w.Write(zip1)
			return
		}
		select {
		case <-song2Started:
		default:
			close(song2Started)
		}
		<-song2Release
		_, _ = w.Write(zip2)
	}))
	defer srv.Close()

	var seqMu sync.Mutex
	var seenSeqs []uint64
	var seenStates []JobState
	doneCh := make(chan JobSnapshot, 8)
	mgr := NewManager(store, ManagerOptions{
		DownloadURLFmt: srv.URL + "/api/song/%d/download",
		AllowLocalHTTP: true,
		OnJobUpdate: func(s JobSnapshot) {
			seqMu.Lock()
			seenSeqs = append(seenSeqs, s.Seq)
			if s.SongID == 1 {
				seenStates = append(seenStates, s.State)
			}
			seqMu.Unlock()
			if !s.State.IsActive() {
				doneCh <- s
			}
		},
	})
	defer mgr.Close()

	if _, err := mgr.Submit(1, "Song 1", strings.Repeat("a", 32), rev); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(2, "Song 2", strings.Repeat("b", 32), rev); err != nil {
		t.Fatal(err)
	}

	// Wait until song 1 finishes while song 2 is still active in download.
	select {
	case fin := <-doneCh:
		if fin.SongID != 1 || fin.State != JobComplete {
			t.Fatalf("expected song 1 complete first, got %+v", fin)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for song 1")
	}
	<-song2Started

	// TryBeginExitIfIdle MUST refuse while song 2 is active!
	if active, ok := mgr.TryBeginExitIfIdle(); ok || active < 1 {
		t.Fatalf("expected TryBeginExitIfIdle to fail while song 2 active, got active=%d ok=%v", active, ok)
	}

	// Plant a synthetic transaction file to prove CheckInstallations skips RecoverInstallation
	// while song 2 is active (would otherwise fail/rollback if recovery ran!).
	txPath := filepath.Join(gameDir, TransactionFileName)
	_ = os.WriteFile(txPath, []byte(`{"schemaVersion":999}`), 0o600)

	checks, err := mgr.CheckInstallations(rev, []ChartCheckRequest{
		{SongID: 1, FileReference: ref1, UpdateHash: md5Hex(srtb1)},
		{SongID: 2, FileReference: ref2, UpdateHash: md5Hex(srtb2)},
	})
	if err != nil {
		t.Fatalf("CheckInstallations during active install should skip recovery and succeed, got %v", err)
	}
	if checks[0].Installed != PresenceInstalled || checks[1].Installed != PresenceMissing {
		t.Fatalf("unexpected active-install check results: %+v", checks)
	}
	// Remove synthetic bad journal before releasing song 2 to finish cleanly.
	_ = os.Remove(txPath)

	// Hammer CheckInstallations concurrently while song 2 finishes its 2PC install!
	var wg sync.WaitGroup
	var checkErrs atomic.Int32
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, err := mgr.CheckInstallations(rev, []ChartCheckRequest{
					{SongID: 1, FileReference: ref1, UpdateHash: md5Hex(srtb1)},
					{SongID: 2, FileReference: ref2, UpdateHash: md5Hex(srtb2)},
				}); err != nil {
					checkErrs.Add(1)
				}
			}
		}()
	}
	close(song2Release)

	select {
	case fin := <-doneCh:
		if fin.SongID != 2 || fin.State != JobComplete {
			t.Fatalf("expected song 2 complete cleanly, got %+v", fin)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for song 2")
	}
	wg.Wait()
	if checkErrs.Load() != 0 {
		t.Fatalf("concurrent CheckInstallations saw %d errors", checkErrs.Load())
	}

	// Verify strictly monotonic Seq delivery and JobQueued arrived before JobComplete!
	seqMu.Lock()
	for i := 1; i < len(seenSeqs); i++ {
		if seenSeqs[i] <= seenSeqs[i-1] {
			t.Fatalf("non-monotonic job event Seq: %v", seenSeqs)
		}
	}
	if len(seenStates) < 2 || seenStates[0] != JobQueued || seenStates[len(seenStates)-1] != JobComplete {
		t.Fatalf("expected JobQueued first and JobComplete last for song 1, got %v", seenStates)
	}
	seqMu.Unlock()

	// Verify TryBeginExitIfIdle blocks when deleting == true, and atomically exits when idle!
	mgr.mu.Lock()
	mgr.deleting = true
	mgr.mu.Unlock()
	if active, ok := mgr.TryBeginExitIfIdle(); ok || active < 1 {
		t.Fatalf("expected TryBeginExitIfIdle to refuse while deleting=true, got active=%d ok=%v", active, ok)
	}
	mgr.mu.Lock()
	mgr.deleting = false
	mgr.mu.Unlock()

	if active, ok := mgr.TryBeginExitIfIdle(); !ok || active != 0 {
		t.Fatalf("expected TryBeginExitIfIdle to succeed when idle, got active=%d ok=%v", active, ok)
	}
	if _, err := mgr.Submit(3, "Song 3", strings.Repeat("c", 32), rev); ErrorCode(err) != "shutting_down" {
		t.Fatalf("expected shutting_down after TryBeginExitIfIdle, got %v", err)
	}
}

func TestRequestHistoryFIFOEvictionAndCloseDrainsInstallCh(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "Custom")
	_ = os.MkdirAll(gameDir, 0o700)

	store, err := config.NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatal(err)
	}
	rev := store.Revision()
	_, _ = store.ConfirmInstallDirectory(rev)

	mgr := NewManager(store, ManagerOptions{})
	mgr.maxRequestHistory = 3
	mgr.mu.Lock()
	mgr.recordRequestLocked(strings.Repeat("1", 32), 1, "j1")
	mgr.recordRequestLocked(strings.Repeat("2", 32), 2, "j2")
	mgr.recordRequestLocked(strings.Repeat("3", 32), 3, "j3")
	mgr.recordRequestLocked(strings.Repeat("4", 32), 4, "j4")
	_, hasOldest := mgr.acceptedRequests[strings.Repeat("1", 32)]
	_, hasNewest := mgr.acceptedRequests[strings.Repeat("4", 32)]
	count := len(mgr.acceptedRequests)
	mgr.mu.Unlock()
	if hasOldest || !hasNewest || count != 3 {
		t.Fatalf("expected FIFO eviction of oldest requestId: hasOldest=%v hasNewest=%v count=%d", hasOldest, hasNewest, count)
	}

	// Stage an unconsumed readyArchive in installCh and verify Close() removes the temp file!
	orphanZip := filepath.Join(gameDir, "orphan-staged.zip")
	if err := os.WriteFile(orphanZip, []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Cancel first so installWorker exits before picking up our injected readyArchive.
	mgr.cancel()
	mgr.wg.Wait()
	mgr.installCh <- readyArchive{jobID: "missing", songID: 99, targetDir: gameDir, archivePath: orphanZip}
	mgr.Close()
	if _, err := os.Stat(orphanZip); !os.IsNotExist(err) {
		t.Fatalf("expected Close() to drain installCh and remove unconsumed archive, stat err=%v", err)
	}
}
