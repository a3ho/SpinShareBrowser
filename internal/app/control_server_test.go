package app

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/maintenance"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
)

func TestControlServerHealthBusyRefusalAndAuth(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	_, _ = fsguard.EnsureOwnerMarker(tempDir, "temp")

	var activeJobs atomic.Int32
	activeJobs.Store(2)
	var woken atomic.Bool
	var quitCalled atomic.Bool

	ctrl, err := StartControlServer(stateDir, tempDir, ControlHooks{
		ActiveJobs: func() int { return int(activeJobs.Load()) },
		ShowWindow: func() { woken.Store(true) },
		TryBeginExit: func() (int, bool) {
			if n := int(activeJobs.Load()); n > 0 {
				return n, false
			}
			return 0, true
		},
		QuitNow: func() { quitCalled.Store(true) },
	})
	if err != nil {
		t.Fatalf("StartControlServer: %v", err)
	}
	defer ctrl.Close()

	// Unauthenticated request must be rejected with 403.
	resp, err := http.Get("http://127.0.0.1:" + itoa(ctrl.Port()) + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without token, got %d", resp.StatusCode)
	}

	// WakeExistingInstance must authenticate with runtime.json and invoke ShowWindow.
	if !WakeExistingInstance(stateDir) {
		t.Fatal("WakeExistingInstance failed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !woken.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !woken.Load() {
		t.Fatal("expected ShowWindow to be called by WakeExistingInstance")
	}

	rt, err := config.ReadRuntime(stateDir, "")
	if err != nil || rt.SchemaVersion != config.RuntimeSchemaVer {
		t.Fatalf("ReadRuntime failed: %+v err=%v", rt, err)
	}

	postControl := func(path string) (*http.Response, map[string]any) {
		req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+itoa(ctrl.Port())+path, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-SpinShare-Native", "1")
		req.Header.Set("X-SpinShare-Key", rt.ControlToken)
		req.Header.Set("Content-Type", "application/json")
		r, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		return r, body
	}

	// Both /v1/shutdown and /v1/desktop/exit must atomically reject with 409 Conflict when jobs are active.
	for _, ep := range []string{"/v1/shutdown", "/v1/desktop/exit"} {
		r, body := postControl(ep)
		if r.StatusCode != http.StatusConflict {
			t.Fatalf("POST %s while busy: got HTTP %d, want 409", ep, r.StatusCode)
		}
		if body["error"] != "busy" || int(body["activeJobs"].(float64)) != 2 {
			t.Fatalf("POST %s busy payload mismatch: %+v", ep, body)
		}
	}
	time.Sleep(80 * time.Millisecond)
	if quitCalled.Load() {
		t.Fatal("QuitNow must NOT be called when TryBeginExit rejects")
	}

	// Once idle, /v1/shutdown must succeed with 202 Accepted and invoke QuitNow.
	activeJobs.Store(0)
	r, body := postControl("/v1/shutdown")
	if r.StatusCode != http.StatusAccepted || body["ok"] != true {
		t.Fatalf("POST /v1/shutdown while idle: status=%d body=%+v", r.StatusCode, body)
	}
	deadline = time.Now().Add(2 * time.Second)
	for !quitCalled.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !quitCalled.Load() {
		t.Fatal("expected QuitNow to be invoked after idle /v1/shutdown")
	}

	// Verify ControlServer.Close removes runtime.json cleanly.
	ctrl.Close()
	if _, err := os.Stat(filepath.Join(stateDir, config.RuntimeFileName)); !os.IsNotExist(err) {
		t.Fatal("expected runtime.json removed on Close")
	}
	_ = maintenance.ExitBusy
	_ = winutil.InstanceMutexName(stateDir)
}

func itoa(n int) string {
	var buf [16]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
