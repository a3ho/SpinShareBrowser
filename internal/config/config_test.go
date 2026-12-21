package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
)

func TestLegacyMigrationRemovesPlaintextToken(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "GameCustom")
	customDir := filepath.Join(root, "MyCharts")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(customDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyToken := strings.Repeat("a", 64)
	legacyRev := strings.Repeat("b", 32)
	legacyJSON := `{"schemaVersion":1,"token":"` + legacyToken + `","customDirectory":` +
		`"` + strings.ReplaceAll(customDir, `\`, `\\`) + `","revision":"` + legacyRev + `",` +
		`"language":"en","closeBehavior":"tray","trayNoticeShown":true,"playerShortcutHintShown":true,` +
		`"installDirectoryConfirmed":true,"playerVolume":0.42,"windowSize":{"width":1400,"height":900,"maximized":false},` +
		`"autoUpdateCharts":true}` + "\n"
	if err := os.WriteFile(filepath.Join(stateDir, ConfigFileName), []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatalf("NewStore migration failed: %v", err)
	}
	cfg := store.Snapshot()
	if cfg.SchemaVersion != CurrentSchemaVer {
		t.Fatalf("SchemaVersion = %d, want %d", cfg.SchemaVersion, CurrentSchemaVer)
	}
	if cfg.Revision == legacyRev || !fsguard.IsHex32(cfg.Revision) {
		t.Fatalf("expected startup revision rotation, got %q", cfg.Revision)
	}
	if cfg.CustomDirectory == nil || *cfg.CustomDirectory != customDir {
		t.Fatalf("CustomDirectory lost during migration: %v", cfg.CustomDirectory)
	}
	if cfg.Language != "en" || cfg.CloseBehavior != "tray" || !cfg.TrayNoticeShown ||
		!cfg.PlayerShortcutHintShown || !cfg.InstallDirectoryConfirmed ||
		cfg.PlayerVolume != 0.42 || !cfg.AutoUpdateCharts ||
		cfg.WindowSize == nil || cfg.WindowSize.Width != 1400 {
		t.Fatalf("migrated settings mismatch: %+v", cfg)
	}

	raw, err := os.ReadFile(filepath.Join(stateDir, ConfigFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"token"`) || strings.Contains(string(raw), legacyToken) {
		t.Fatalf("plaintext token still present in migrated config.json: %s", raw)
	}
}

func TestRevisionAndOverlapEnforcement(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	installDir := filepath.Join(root, "App")
	gameDir := filepath.Join(root, "Game")
	newDir := filepath.Join(root, "OtherCharts")
	for _, d := range []string{stateDir, installDir, gameDir, newDir} {
		_ = os.MkdirAll(d, 0o700)
	}

	store, err := NewStore(stateDir, installDir, gameDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rev := store.Revision()

	// Overlapping target with stateDir or installDir must fail.
	badOverlap := filepath.Join(stateDir, "sub")
	if _, err := store.SetCustomDirectory(rev, &badOverlap); !errors.Is(err, ErrDirectoryOverlap) {
		t.Fatalf("expected ErrDirectoryOverlap for state subdir, got %v", err)
	}
	if _, err := store.SetCustomDirectory(rev, &installDir); !errors.Is(err, ErrDirectoryOverlap) {
		t.Fatalf("expected ErrDirectoryOverlap for installDir, got %v", err)
	}

	// Wrong revision must fail.
	wrongRev := strings.Repeat("0", 32)
	if _, err := store.ConfirmInstallDirectory(wrongRev); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("expected ErrSettingsChanged, got %v", err)
	}

	// Valid change rotates revision.
	updated, err := store.SetCustomDirectory(rev, &newDir)
	if err != nil {
		t.Fatalf("SetCustomDirectory: %v", err)
	}
	if updated.Revision == rev {
		t.Fatal("expected revision to rotate after directory change")
	}
	// Old revision is now stale for confirmation.
	if _, err := store.ConfirmInstallDirectory(rev); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("expected ErrSettingsChanged on stale revision, got %v", err)
	}
	confirmed, err := store.ConfirmInstallDirectory(updated.Revision)
	if err != nil || !confirmed.InstallDirectoryConfirmed {
		t.Fatalf("ConfirmInstallDirectory failed: cfg=%+v err=%v", confirmed, err)
	}
}

func TestRuntimeV1AndV2Parsing(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		t.Fatal(err)
	}

	// v3 runtime
	id := strings.Repeat("c", 32)
	tok := strings.Repeat("d", 64)
	rt := RuntimeInfo{SchemaVersion: RuntimeSchemaVer, Port: 45123, PID: 1234, InstanceID: id, ControlToken: tok}
	if err := WriteRuntime(stateDir, tempDir, rt); err != nil {
		t.Fatalf("WriteRuntime: %v", err)
	}
	got, err := ReadRuntime(stateDir, "")
	if err != nil || got.ControlToken != tok || got.Port != 45123 {
		t.Fatalf("ReadRuntime v2 mismatch: %+v err=%v", got, err)
	}

	// Legacy v2.4.0 signed runtime
	sig := SignLegacyRuntime(1, 51234, 5678, id, tok)
	legacyRaw := `{"schemaVersion":1,"port":51234,"pid":5678,"instanceId":"` + id + `","signature":"` + sig + `"}` + "\n"
	parsed, err := ParseRuntimeBytes([]byte(legacyRaw), tok)
	if err != nil || parsed.Port != 51234 || parsed.ControlToken != tok {
		t.Fatalf("ParseRuntimeBytes v1 failed: %+v err=%v", parsed, err)
	}
	// Tampered signature must fail.
	if _, err := ParseRuntimeBytes([]byte(legacyRaw), strings.Repeat("e", 64)); !errors.Is(err, ErrInvalidRuntime) {
		t.Fatalf("expected ErrInvalidRuntime for bad legacy token, got %v", err)
	}
}

func TestOfflineCustomDirectoryDoesNotBlockParseOrStartup(t *testing.T) {
	// Pick a drive letter that does not exist on the host to simulate an unplugged external drive.
	offlineDrive := ""
	for letter := 'Z'; letter >= 'D'; letter-- {
		cand := string(letter) + `:\`
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			offlineDrive = string(letter) + `:\UnpluggedDrive\SpinRhythmCharts`
			break
		}
	}
	if offlineDrive == "" {
		t.Skip("all drive letters D..Z appear mounted")
	}

	rev := strings.Repeat("f", 32)
	cfgJSON := `{"schemaVersion":2,"customDirectory":"` + strings.ReplaceAll(offlineDrive, `\`, `\\`) + `","revision":"` + rev + `","language":"zh-CN","closeBehavior":"ask"}` + "\n"

	// ParseConfigBytes must only validate syntax so unplugged drives never block load/uninstall.
	parsed, err := ParseConfigBytes([]byte(cfgJSON))
	if err != nil {
		t.Fatalf("ParseConfigBytes rejected offline customDirectory: %v", err)
	}
	if parsed.CustomDirectory == nil || *parsed.CustomDirectory != offlineDrive {
		t.Fatalf("parsed.CustomDirectory = %v, want %q", parsed.CustomDirectory, offlineDrive)
	}

	// NewStore must also boot cleanly with the offline customDirectory preserved.
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "GameCustom")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, ConfigFileName), []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatalf("NewStore failed with offline customDirectory: %v", err)
	}
	if got := store.TargetDir(); got != offlineDrive {
		t.Fatalf("TargetDir = %q, want %q", got, offlineDrive)
	}

	// Real-time operation guard (ValidateTarget) must still reject the unplugged drive.
	if _, err := store.ValidateTarget(offlineDrive); err == nil {
		t.Fatal("expected ValidateTarget to reject unplugged drive on real operation")
	}
}
