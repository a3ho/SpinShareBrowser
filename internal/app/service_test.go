//go:build windows

package app

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/a3ho/SpinShareBrowser/internal/autoupdate"
	"github.com/a3ho/SpinShareBrowser/internal/catalog"
	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/installer"
	"github.com/a3ho/SpinShareBrowser/internal/preview"
	"github.com/a3ho/SpinShareBrowser/internal/session"
	"github.com/a3ho/SpinShareBrowser/internal/upstream"
)

func newTestBackendService(t *testing.T) (*BackendService, *config.Store, *catalog.Store, string) {
	t.Helper()
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "GameCustom")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(gameDir, 0o700); err != nil {
		t.Fatal(err)
	}

	cfgStore, err := config.NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	catStore := catalog.NewStore(stateDir, cfgStore.TempDir(), catalog.Options{})
	instMgr := installer.NewManager(cfgStore, installer.ManagerOptions{})
	t.Cleanup(func() { instMgr.Close() })
	auSvc := autoupdate.NewService(cfgStore, catStore, instMgr)
	prevSvc := preview.NewService(cfgStore, preview.Options{})
	sessStore := session.NewStore(stateDir, cfgStore.TempDir(), session.StoreOptions{})
	upClient := upstream.NewClient(sessStore, nil)

	svc := NewBackendService(cfgStore, catStore, instMgr, auSvc, prevSvc, sessStore, upClient)
	return svc, cfgStore, catStore, gameDir
}

func TestBackendServiceResolveDialogReturnsNextDialog(t *testing.T) {
	svc, _, _, _ := newTestBackendService(t)

	nextExit := &HostDialog{ID: "dlg-exit-2", Kind: "exit", ActiveJobs: 1}
	svc.setHostCallbacks(HostCallbacks{
		ResolveHostDialog: func(id, action string, remember bool) (*HostDialog, error) {
			if id == "dlg-close-1" && action == "exit" {
				cp := *nextExit
				return &cp, nil
			}
			return nil, nil
		},
	})

	got, err := svc.ResolveDialog("dlg-close-1", "exit", true)
	if err != nil {
		t.Fatalf("ResolveDialog returned error: %v", err)
	}
	if got == nil || got.ID != "dlg-exit-2" || got.Kind != "exit" || got.ActiveJobs != 1 {
		t.Fatalf("ResolveDialog(close->exit) = %+v, want %+v", got, nextExit)
	}

	gotNil, err := svc.ResolveDialog("dlg-exit-2", "cancel", false)
	if err != nil {
		t.Fatalf("ResolveDialog cancel error: %v", err)
	}
	if gotNil != nil {
		t.Fatalf("expected nil pending dialog after cancel, got %+v", gotNil)
	}
}

func TestBackendServiceDialogCancellationAndDirectoryUpdates(t *testing.T) {
	svc, cfgStore, _, _ := newTestBackendService(t)

	var (
		mu             sync.Mutex
		emittedConfigs []config.Config
	)
	cancelErrors := []error{
		errors.New("cancelled by user"),
		errors.New("operation canceled"),
		windows.ERROR_CANCELLED,
	}

	// Cancel errors on both folder picker and ZIP picker must return Cancelled=true with nil error.
	for _, cancelErr := range cancelErrors {
		ce := cancelErr
		svc.setHostCallbacks(HostCallbacks{
			PromptFolder: func(_, _ string) (string, error) {
				return "", ce
			},
			PromptZipFile: func(_ string) (string, error) {
				return "", ce
			},
		})
		resDir, err := svc.ChooseInstallDirectory(cfgStore.Revision())
		if err != nil || !resDir.Cancelled {
			t.Fatalf("ChooseInstallDirectory(%v) = (%+v, %v), want Cancelled=true, err=nil", ce, resDir, err)
		}
		resZip, err := svc.PickUploadZip()
		if err != nil || !resZip.Cancelled {
			t.Fatalf("PickUploadZip(%v) = (%+v, %v), want Cancelled=true, err=nil", ce, resZip, err)
		}
	}

	// Successful directory selection, confirmation, and restore must emit config:updated.
	customDir := filepath.Join(t.TempDir(), "CustomCharts")
	if err := os.MkdirAll(customDir, 0o700); err != nil {
		t.Fatal(err)
	}
	svc.setHostCallbacks(HostCallbacks{
		EmitEvent: func(name string, payload any) {
			if name == "config:updated" {
				if cfg, ok := payload.(config.Config); ok {
					mu.Lock()
					emittedConfigs = append(emittedConfigs, cfg)
					mu.Unlock()
				}
			}
		},
		PromptFolder: func(_, _ string) (string, error) {
			return customDir, nil
		},
	})

	chosenRes, err := svc.ChooseInstallDirectory(cfgStore.Revision())
	if err != nil || chosenRes.Cancelled || chosenRes.TargetDir != customDir {
		t.Fatalf("ChooseInstallDirectory failed: res=%+v err=%v", chosenRes, err)
	}

	confirmed, err := svc.ConfirmInstallDirectory(chosenRes.Config.Revision)
	if err != nil || !confirmed.InstallDirectoryConfirmed {
		t.Fatalf("ConfirmInstallDirectory failed: cfg=%+v err=%v", confirmed, err)
	}

	restored, err := svc.RestoreDefaultDirectory(confirmed.Revision)
	if err != nil || restored.CustomDirectory != nil {
		t.Fatalf("RestoreDefaultDirectory failed: cfg=%+v err=%v", restored, err)
	}

	mu.Lock()
	count := len(emittedConfigs)
	mu.Unlock()
	if count != 3 {
		t.Fatalf("expected 3 config:updated emissions (choose, confirm, restore), got %d", count)
	}
}

func TestBackendServiceDeleteChartRemovesAutoUpdateBaseline(t *testing.T) {
	svc, cfgStore, _, gameDir := newTestBackendService(t)

	const fileRef = "spinshare_1a2b3c4d"
	srtbContent := []byte(`{"unityObjectValues":[]}`)
	sum := md5.Sum(srtbContent)
	hashHex := hex.EncodeToString(sum[:])

	srtbPath := filepath.Join(gameDir, fileRef+".srtb")
	if err := os.WriteFile(srtbPath, srtbContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := autoupdate.SaveBaseline(cfgStore.StateDir(), cfgStore.TempDir(), map[string]string{
		fileRef: hashHex,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.DeleteChart(cfgStore.Revision(), 42, fileRef, hashHex)
	if err != nil || !res.Deleted {
		t.Fatalf("DeleteChart failed: res=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(srtbPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected %s deleted, statErr=%v", srtbPath, statErr)
	}

	base, err := autoupdate.LoadBaseline(cfgStore.StateDir())
	if err != nil {
		t.Fatalf("LoadBaseline failed: %v", err)
	}
	if _, stillPresent := base[fileRef]; stillPresent {
		t.Fatalf("expected baseline entry %q to be removed after DeleteChart, still present: %+v", fileRef, base)
	}
}

func TestAssetMiddlewareCatalogHeadersETagAndCSP(t *testing.T) {
	_, cfgStore, catStore, _ := newTestBackendService(t)

	// Seed valid charts-meta.json and charts-data.json so catStore.RawData() is non-empty.
	rawCharts := []byte(`[{"id":1,"title":"Test Song","fileReference":"spinshare_0001","updateHash":"0123456789abcdef0123456789abcdef"}]`)
	if err := fsguard.AtomicWriteFile(filepath.Join(cfgStore.StateDir(), catalog.MetaFileName),
		[]byte(`{"schemaVersion":4,"lastAttemptAt":null,"fetchedAt":1700000000000,"refreshError":null,"automaticFailureCount":0,"automaticLastAttemptAt":null,"automaticNextAllowedAt":null,"automaticRefreshError":null,"automaticErrorCode":null}`+"\n"),
		cfgStore.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := fsguard.AtomicWriteFile(filepath.Join(cfgStore.StateDir(), catalog.DataFileName), rawCharts, cfgStore.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := catStore.Load(); err != nil {
		t.Fatalf("catStore.Load: %v", err)
	}

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body>ok</body></html>"))
	})
	handler := newAssetMiddleware(catStore, nil)(next)

	// 1. GET /local/catalog.json returns 200, exact Content-Length, ETag, and JSON body.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/local/catalog.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /local/catalog.json status = %d, want 200", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected non-empty ETag header on /local/catalog.json")
	}
	if gotCL := rec.Header().Get("Content-Length"); gotCL != strconv.Itoa(len(rawCharts)) {
		t.Fatalf("Content-Length = %q, want %q", gotCL, strconv.Itoa(len(rawCharts)))
	}
	if rec.Body.String() != string(rawCharts) {
		t.Fatalf("body mismatch: got %q", rec.Body.String())
	}

	// 2. HEAD /local/catalog.json returns 200, matching ETag & Content-Length, empty body.
	recHead := httptest.NewRecorder()
	handler.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, "/local/catalog.json", nil))
	if recHead.Code != http.StatusOK {
		t.Fatalf("HEAD /local/catalog.json status = %d, want 200", recHead.Code)
	}
	if recHead.Header().Get("ETag") != etag {
		t.Fatalf("HEAD ETag = %q, want %q", recHead.Header().Get("ETag"), etag)
	}
	if recHead.Header().Get("Content-Length") != strconv.Itoa(len(rawCharts)) {
		t.Fatalf("HEAD Content-Length = %q, want %q", recHead.Header().Get("Content-Length"), strconv.Itoa(len(rawCharts)))
	}
	if recHead.Body.Len() != 0 {
		t.Fatalf("HEAD must return empty body, got %d bytes", recHead.Body.Len())
	}

	// 3. GET with matching If-None-Match (exact and weak) returns 304 Not Modified with empty body.
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag} {
		rec304 := httptest.NewRecorder()
		req304 := httptest.NewRequest(http.MethodGet, "/local/catalog.json", nil)
		req304.Header.Set("If-None-Match", inm)
		handler.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q status = %d, want 304", inm, rec304.Code)
		}
		if rec304.Body.Len() != 0 {
			t.Fatalf("304 response must have empty body, got %d bytes", rec304.Body.Len())
		}
	}

	// 4. Unsupported method returns 405 Method Not Allowed.
	recPost := httptest.NewRecorder()
	handler.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/local/catalog.json", nil))
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /local/catalog.json status = %d, want 405", recPost.Code)
	}

	// 5. Frontend HTML assets receive strict CSP (no script-src 'unsafe-inline') and nosniff.
	recHTML := httptest.NewRecorder()
	handler.ServeHTTP(recHTML, httptest.NewRequest(http.MethodGet, "/index.html", nil))
	if recHTML.Code != http.StatusOK {
		t.Fatalf("GET /index.html status = %d, want 200", recHTML.Code)
	}
	csp := recHTML.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("unexpected CSP header: %q", csp)
	}
	if recHTML.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options=nosniff, got %q", recHTML.Header().Get("X-Content-Type-Options"))
	}
}
