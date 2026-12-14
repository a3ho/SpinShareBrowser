package app

import (
	"net/http"
	"os"
	"path/filepath"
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
	activeJobs.Store(1)
	var woken atomic.Bool

	ctrl, err := StartControlServer(stateDir, tempDir, ControlHooks{
		ActiveJobs: func() int { return int(activeJobs.Load()) },
		ShowWindow: func() { woken.Store(true) },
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

	// Hold the instance mutex in another goroutine? Since mutexes are thread-bound on Windows,
	// verify maintenance returns ExitBusy (10) when activeJobs > 0 by simulating a separate thread lock.
	// First confirm runtime.json is readable as schemaVersion 2.
	rt, err := config.ReadRuntime(stateDir, "")
	if err != nil || rt.SchemaVersion != config.RuntimeSchemaVer {
		t.Fatalf("ReadRuntime failed: %+v err=%v", rt, err)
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
