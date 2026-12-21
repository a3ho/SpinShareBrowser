package fsguard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestValidateDirectorySyntax(t *testing.T) {
	okDir := filepath.Join(t.TempDir(), "Custom")
	if got, err := ValidateDirectorySyntax(okDir); err != nil || got == "" {
		t.Fatalf("expected valid path %q, got %q err=%v", okDir, got, err)
	}

	bad := []string{
		"",
		"relative\\path",
		`\\server\share\charts`,
		`\\?\C:\foo`,
		`\\.\C:\foo`,
		`C:\`,
		`C:\foo\..\bar`,
		`C:\foo\.\bar`,
		`C:\foo\CON`,
		`C:\foo\com1.txt`,
		"C:\\foo\\COM\u00b9",
		`C:\foo\trailing `,
		`C:\foo\trailing.`,
		"C:\\foo\\bad\x01char",
		`C:\foo\bad|name`,
		`C:\foo\\double`,
	}
	for _, p := range bad {
		if _, err := ValidateDirectorySyntax(p); err == nil {
			t.Errorf("expected invalid path %q to be rejected", p)
		}
	}
}

func TestPathsOverlap(t *testing.T) {
	if !PathsOverlap(`C:\App\State`, `c:\app\state\sub`) {
		t.Error("expected parent/child overlap")
	}
	if !PathsOverlap(`C:\App\State\Sub`, `C:\App\State`) {
		t.Error("expected child/parent overlap")
	}
	if PathsOverlap(`C:\App\State`, `C:\App\State2`) {
		t.Error("State and State2 must not overlap")
	}
}

func TestAtomicWriteIdentityAndVerifiedDelete(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sample.json")
	payload := []byte(`{"ok":true}` + "\n")

	if err := AtomicWriteFile(target, payload, ""); err != nil {
		t.Fatalf("AtomicWriteFile: %v", err)
	}
	id, err := ComputeFileIdentity(target)
	if err != nil {
		t.Fatalf("ComputeFileIdentity: %v", err)
	}
	if id.Size != int64(len(payload)) || id.SHA256 != SHA256Bytes(payload) {
		t.Fatalf("unexpected identity: %+v", id)
	}

	// Hard link must be rejected by OpenSafeRegularFile and ComputeFileIdentity.
	hardLink := filepath.Join(dir, "hardlink.json")
	if err := os.Link(target, hardLink); err != nil {
		t.Fatalf("os.Link: %v", err)
	}
	if _, err := ComputeFileIdentity(target); !errors.Is(err, ErrHardLink) {
		t.Fatalf("expected ErrHardLink when link count is 2, got %v", err)
	}
	if err := os.Remove(hardLink); err != nil {
		t.Fatalf("remove hardlink: %v", err)
	}

	// Recompute after removing link and delete via verified handle.
	id2, err := ComputeFileIdentity(target)
	if err != nil {
		t.Fatalf("ComputeFileIdentity after unlink: %v", err)
	}
	if err := DeleteVerifiedFile(target, id2.Size, "0000000000000000000000000000000000000000000000000000000000000000", id2.Dev, id2.Ino); !errors.Is(err, ErrFileChanged) {
		t.Fatalf("expected ErrFileChanged on wrong SHA256, got %v", err)
	}
	if err := DeleteVerifiedFile(target, id2.Size, id2.SHA256, id2.Dev, id2.Ino); err != nil {
		t.Fatalf("DeleteVerifiedFile: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected file to be deleted, stat err=%v", err)
	}
}

func TestStrictJSONRejectsDuplicates(t *testing.T) {
	var m map[string]any
	if err := DecodeStrictJSON([]byte(`{"a":1,"a":2}`), &m); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("expected ErrDuplicateKey, got %v", err)
	}
	if err := DecodeStrictJSON([]byte(`{"a":1}{"b":2}`), &m); !errors.Is(err, ErrInvalidJSON) {
		t.Fatalf("expected ErrInvalidJSON for trailing data, got %v", err)
	}
}

func TestOwnerMarkerRoundTrip(t *testing.T) {
	sub := filepath.Join(t.TempDir(), "Temp")
	id1, err := EnsureOwnerMarker(sub, "temp")
	if err != nil {
		t.Fatalf("EnsureOwnerMarker: %v", err)
	}
	id2, err := ReadOwnerMarker(sub, "temp")
	if err != nil {
		t.Fatalf("ReadOwnerMarker: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("DirID mismatch: %+v vs %+v", id1, id2)
	}
	if _, err := ReadOwnerMarker(sub, "webview2"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("expected mismatch error for wrong component, got %v", err)
	}
	// Verify backwards compatibility when marker stores the low 32-bit volume serial.
	low32Marker := OwnerMarker{
		SchemaVersion: 1,
		AppID:         "SpinShareBrowser",
		Component:     "temp",
		DirectoryID:   DirID{Dev: uint64(uint32(id1.Dev)), Ino: id1.Ino},
	}
	raw, _ := MarshalCompactJSON(low32Marker)
	if err := AtomicWriteFile(filepath.Join(sub, OwnerMarkerName), raw, ""); err != nil {
		t.Fatalf("write low32 marker: %v", err)
	}
	if _, err := ReadOwnerMarker(sub, "temp"); err != nil {
		t.Fatalf("ReadOwnerMarker must accept low-32 volume serial compatibility: %v", err)
	}
}

func TestDeleteVerifiedFileClearsReadOnly(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "readonly.srtb")
	payload := []byte(`{"readonly":true}`)
	if err := os.WriteFile(target, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	pUTF16, err := windows.UTF16PtrFromString(target)
	if err != nil {
		t.Fatal(err)
	}
	attrs, err := windows.GetFileAttributes(pUTF16)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetFileAttributes(pUTF16, attrs|windows.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatal(err)
	}

	id, err := ComputeFileIdentity(target)
	if err != nil {
		t.Fatalf("ComputeFileIdentity on readonly file: %v", err)
	}
	// Wrong SHA256 must fail and preserve the read-only attribute.
	if err := DeleteVerifiedFile(target, id.Size, "0000000000000000000000000000000000000000000000000000000000000000", id.Dev, id.Ino); !errors.Is(err, ErrFileChanged) {
		t.Fatalf("expected ErrFileChanged, got %v", err)
	}
	afterAttrs, err := windows.GetFileAttributes(pUTF16)
	if err != nil || (afterAttrs&windows.FILE_ATTRIBUTE_READONLY) == 0 {
		t.Fatalf("readonly attribute must remain intact on failed verification: attrs=0x%x err=%v", afterAttrs, err)
	}
	// Exact identity must clear READONLY and delete cleanly.
	if err := DeleteVerifiedFile(target, id.Size, id.SHA256, id.Dev, id.Ino); err != nil {
		t.Fatalf("DeleteVerifiedFile on readonly file failed: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected readonly file deleted, stat err=%v", err)
	}
}

func TestAtomicWriteAndMoveRetryTransientSharingViolation(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "locked.json")
	if err := os.WriteFile(target, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Hold an exclusive Windows handle (share=0) for 60ms to trigger transient ERROR_SHARING_VIOLATION.
	pUTF16, _ := windows.UTF16PtrFromString(target)
	h, err := windows.CreateFile(pUTF16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatalf("CreateFile exclusive lock: %v", err)
	}
	go func() {
		time.Sleep(60 * time.Millisecond)
		_ = windows.CloseHandle(h)
	}()

	if err := AtomicWriteFile(target, []byte(`{"v":2}`), ""); err != nil {
		t.Fatalf("AtomicWriteFile should succeed after transient sharing violation clears: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"v":2}` {
		t.Fatalf("unexpected content after transient retry: %q err=%v", got, err)
	}
}

func TestPathsOverlapNormalizesShort83Paths(t *testing.T) {
	root := t.TempDir()
	longDir := filepath.Join(root, "Very Long Directory Name With Spaces")
	if err := os.MkdirAll(longDir, 0o700); err != nil {
		t.Fatal(err)
	}
	src, _ := windows.UTF16PtrFromString(longDir)
	buf := make([]uint16, 260)
	n, err := windows.GetShortPathName(src, &buf[0], uint32(len(buf)))
	if err == nil && n > 0 && int(n) < len(buf) {
		shortDir := windows.UTF16ToString(buf[:n])
		if !PathsOverlap(shortDir, filepath.Join(longDir, "NotYetCreated")) {
			t.Fatalf("expected PathsOverlap(%q, %q) = true", shortDir, filepath.Join(longDir, "NotYetCreated"))
		}
		if !PathsOverlap(filepath.Join(shortDir, "Sub"), longDir) {
			t.Fatalf("expected PathsOverlap(%q, %q) = true", filepath.Join(shortDir, "Sub"), longDir)
		}
	}
}

func TestValidateFilePathAllowsDriveRootAndRejectsUnsafe(t *testing.T) {
	vol := filepath.VolumeName(t.TempDir())
	if len(vol) == 2 {
		rootFile := vol + `\backup.zip`
		clean, err := ValidateFilePath(rootFile)
		if err != nil || clean != rootFile {
			t.Fatalf("expected drive-root file %q to pass ValidateFilePath, got clean=%q err=%v", rootFile, clean, err)
		}
	}
	for _, bad := range []string{
		"",
		`relative.zip`,
		`\\server\share\backup.zip`,
		`\\?\C:\backup.zip`,
		`C:\dir\..\backup.zip`,
		`C:\CON.zip`,
		`C:\dir\`,
	} {
		if _, err := ValidateFilePath(bad); err == nil {
			t.Errorf("expected ValidateFilePath(%q) to fail", bad)
		}
	}
	// Reject file inside a directory junction (reparse ancestor).
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	juncDir := filepath.Join(root, "junc")
	_ = os.MkdirAll(realDir, 0o700)
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", juncDir, realDir).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}
	if _, err := ValidateFilePath(filepath.Join(juncDir, "chart.zip")); !errors.Is(err, ErrReparsePoint) {
		t.Fatalf("expected ErrReparsePoint for junction ancestor, got %v", err)
	}
}
