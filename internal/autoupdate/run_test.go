package autoupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/catalog"
	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/installer"
)

func TestAutoUpdateRunPassesRevisionAndProtectsUnbaselinedCharts(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "Custom")
	_ = os.MkdirAll(gameDir, 0o700)

	cfgStore, err := config.NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatal(err)
	}
	rev := cfgStore.Revision()
	if _, err := cfgStore.ConfirmInstallDirectory(rev); err != nil {
		t.Fatal(err)
	}
	if _, err := cfgStore.SetAutoUpdateCharts(true); err != nil {
		t.Fatal(err)
	}

	oldBytes := []byte(`{"v":1}`)
	newBytes := []byte(`{"v":2}`)
	hOldSum := md5.Sum(oldBytes)
	hOld := hex.EncodeToString(hOldSum[:])
	hNewSum := md5.Sum(newBytes)
	hNew := hex.EncodeToString(hNewSum[:])

	// Plant two local charts: spinshare_1001 (baselined at hOld -> should auto-update)
	// and spinshare_1002 (NO baseline -> must be protected, NOT overwritten!).
	_ = os.WriteFile(filepath.Join(gameDir, "spinshare_1001.srtb"), oldBytes, 0o600)
	_ = os.WriteFile(filepath.Join(gameDir, "spinshare_1002.srtb"), oldBytes, 0o600)
	if err := SaveBaseline(stateDir, cfgStore.TempDir(), map[string]string{
		"spinshare_1001": hOld,
	}); err != nil {
		t.Fatal(err)
	}

	// Build replacement ZIP for song 1001.
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	wf, _ := zw.Create("spinshare_1001.srtb")
	_, _ = wf.Write(newBytes)
	_ = zw.Close()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/searchCharts":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":1,"status":200,"data":[` +
				`{"id":1001,"fileReference":"spinshare_1001","updateHash":"` + hNew + `","title":"Tracked"},` +
				`{"id":1002,"fileReference":"spinshare_1002","updateHash":"` + hNew + `","title":"Untracked"}]}`))
		case "/api/song/1001/download":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zb.Bytes())
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	catStore := catalog.NewStore(stateDir, cfgStore.TempDir(), catalog.Options{
		Endpoint:  srv.URL + "/api/searchCharts",
		TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig,
	})
	if res := catStore.SyncManual(context.Background()); res.Outcome != "updated" {
		t.Fatalf("catalog sync failed: %+v", res)
	}

	doneCh := make(chan int64, 4)
	mgr := installer.NewManager(cfgStore, installer.ManagerOptions{
		DownloadURLFmt: srv.URL + "/api/song/%d/download",
		HTTPClient:     srv.Client(),
		AllowLocalHTTP: true,
		OnInstallSuccess: func(songID int64, ref, hash string) {
			doneCh <- songID
		},
	})
	defer mgr.Close()

	svc := NewService(cfgStore, catStore, mgr)
	res := svc.Run()
	if !res.Enabled || res.Deferred || res.Updated != 1 || res.Protected != 1 || len(res.QueuedIDs) != 1 || res.QueuedIDs[0] != 1001 {
		t.Fatalf("unexpected AutoUpdate Run result: %+v", res)
	}
	select {
	case id := <-doneCh:
		if id != 1001 {
			t.Fatalf("unexpected installed songID %d", id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for auto-updated install")
	}

	// Verify 1001 was updated to newBytes and 1002 stayed untouched at oldBytes!
	b1, _ := os.ReadFile(filepath.Join(gameDir, "spinshare_1001.srtb"))
	b2, _ := os.ReadFile(filepath.Join(gameDir, "spinshare_1002.srtb"))
	if string(b1) != string(newBytes) {
		t.Fatalf("expected 1001 updated to newBytes, got %q", b1)
	}
	if string(b2) != string(oldBytes) {
		t.Fatalf("expected unbaselined 1002 protected at oldBytes, got %q", b2)
	}
}
