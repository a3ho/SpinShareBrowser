package maintenance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/a3ho/SpinShareBrowser/internal/autoupdate"
	"github.com/a3ho/SpinShareBrowser/internal/catalog"
	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/session"
)

func TestCleanupRemovesAllAppStateIncludingSessionAndBaselineWhilePreservingUserFiles(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	installDir := filepath.Join(root, "Program")
	gameDir := filepath.Join(root, "GameCustom")
	for _, d := range []string{stateDir, installDir, gameDir} {
		_ = os.MkdirAll(d, 0o700)
	}

	// Populate every recognized v3 + legacy state file.
	cfgStore, err := config.NewStore(stateDir, installDir, gameDir)
	if err != nil {
		t.Fatal(err)
	}
	// charts-meta.json & charts-data.json
	catStore := catalog.NewStore(stateDir, cfgStore.TempDir(), catalog.Options{})
	_ = fsguard.AtomicWriteFile(filepath.Join(stateDir, catalog.MetaFileName), []byte(`{"schemaVersion":4,"lastAttemptAt":null,"fetchedAt":1000,"refreshError":null,"automaticFailureCount":0,"automaticLastAttemptAt":null,"automaticNextAllowedAt":null,"automaticRefreshError":null,"automaticErrorCode":null}`+"\n"), cfgStore.TempDir())
	_ = fsguard.AtomicWriteFile(filepath.Join(stateDir, catalog.DataFileName), []byte("[]\n"), cfgStore.TempDir())
	_ = catStore.Load()

	// session.dat (DPAPI)
	sessStore := session.NewStore(stateDir, cfgStore.TempDir(), session.StoreOptions{})
	if err := sessStore.Save(session.Data{
		SchemaVersion: 1,
		Identity:      session.Identity{UserID: 1, Username: "User", UserAgent: "SpinShareBrowser/3.0.0", ConnectedAt: "2026-12-14T00:00:00Z"},
		Cookies:       []session.Cookie{{Name: "PHPSESSID", Value: "tok", Domain: "spinsha.re", Path: "/"}},
	}); err != nil {
		t.Fatal(err)
	}

	// update-baseline.json
	if err := autoupdate.SaveBaseline(stateDir, cfgStore.TempDir(), map[string]string{
		"spinshare_abcd": strings.Repeat("a", 32),
	}); err != nil {
		t.Fatal(err)
	}

	// WebView2 component with owner marker
	wv2Dir := filepath.Join(stateDir, "WebView2")
	if _, err := fsguard.EnsureOwnerMarker(wv2Dir, "webview2"); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(wv2Dir, "profile"), 0o700)
	_ = os.WriteFile(filepath.Join(wv2Dir, "profile", "cache.dat"), []byte("cached"), 0o600)

	// Unknown user file MUST survive!
	userNote := filepath.Join(stateDir, "user-note.txt")
	_ = os.WriteFile(userNote, []byte("keep me"), 0o600)
	// Game chart MUST survive!
	gameChart := filepath.Join(gameDir, "spinshare_abcd.srtb")
	_ = os.WriteFile(gameChart, []byte("{}"), 0o600)

	code := Run(Options{
		Mode:                  "cleanup",
		StateDir:              stateDir,
		InstallDir:            installDir,
		DefaultGameDir:        gameDir,
		SkipDefaultStateCheck: true,
	})
	if code != ExitOK {
		t.Fatalf("cleanup returned %d, want %d", code, ExitOK)
	}

	// Verify ALL recognized app state files and component dirs are gone.
	for _, gone := range []string{
		config.ConfigFileName,
		catalog.MetaFileName,
		catalog.DataFileName,
		session.SessionFileName,
		autoupdate.BaselineFileName,
		"WebView2",
		"Temp",
	} {
		if _, err := os.Stat(filepath.Join(stateDir, gone)); !os.IsNotExist(err) {
			t.Errorf("expected %s to be deleted by cleanup", gone)
		}
	}

	// Verify unknown user file and game chart remain intact.
	if b, err := os.ReadFile(userNote); err != nil || string(b) != "keep me" {
		t.Fatalf("unknown user file damaged or deleted: %q err=%v", b, err)
	}
	if b, err := os.ReadFile(gameChart); err != nil || string(b) != "{}" {
		t.Fatalf("game chart damaged or deleted: %q err=%v", b, err)
	}
}

func TestCleanupRefusesGameFilesInsideComponentDir(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	installDir := filepath.Join(root, "Program")
	gameDir := filepath.Join(root, "GameCustom")
	for _, d := range []string{stateDir, installDir, gameDir} {
		_ = os.MkdirAll(d, 0o700)
	}
	_, err := config.NewStore(stateDir, installDir, gameDir)
	if err != nil {
		t.Fatal(err)
	}
	// Plant an .srtb file inside Temp/ -> cleanup MUST refuse with ExitUnsafe (11).
	_ = os.WriteFile(filepath.Join(stateDir, "Temp", "unexpected.srtb"), []byte("{}"), 0o600)
	code := Run(Options{
		Mode:                  "cleanup",
		StateDir:              stateDir,
		InstallDir:            installDir,
		DefaultGameDir:        gameDir,
		SkipDefaultStateCheck: true,
	})
	if code != ExitUnsafe {
		t.Fatalf("expected ExitUnsafe (11) when game file in Temp/, got %d", code)
	}
}
