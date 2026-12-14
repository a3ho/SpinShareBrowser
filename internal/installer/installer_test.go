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
	"testing"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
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
}
