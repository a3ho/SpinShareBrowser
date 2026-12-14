package fsguard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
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
