package autoupdate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/a3ho/SpinShareBrowser/internal/catalog"
	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/installer"
	"golang.org/x/sys/windows"
)

func TestPlanProtectedByDefaultAndUnmodifiedUpdate(t *testing.T) {
	hOld := strings.Repeat("1", 32)
	hNew := strings.Repeat("2", 32)
	hEdit := strings.Repeat("3", 32)

	installed := map[string]string{
		"spinshare_01": hNew,  // matches catalog -> up to date, record baseline
		"spinshare_02": hOld,  // matches baseline, catalog moved to hNew -> UPDATE
		"spinshare_03": hEdit, // baseline is hOld, user edited locally -> PROTECT
		"spinshare_04": hOld,  // no baseline, differs from catalog hNew -> PROTECT (v3 default!)
		"spinshare_05": hOld,  // removed upstream -> NEVER touch, retain baseline
	}
	cat := map[string]catalog.ChartSummary{
		"spinshare_01": {ID: 1, FileReference: "spinshare_01", UpdateHash: hNew, Title: "One"},
		"spinshare_02": {ID: 2, FileReference: "spinshare_02", UpdateHash: hNew, Title: "Two"},
		"spinshare_03": {ID: 3, FileReference: "spinshare_03", UpdateHash: hNew, Title: "Three"},
		"spinshare_04": {ID: 4, FileReference: "spinshare_04", UpdateHash: hNew, Title: "Four"},
	}
	baseline := map[string]string{
		"spinshare_02": hOld,
		"spinshare_03": hOld,
		"spinshare_05": hOld,
		"spinshare_06": hOld, // deleted locally even though still in catalog -> MUST be pruned!
		"spinshare_99": hOld, // orphan (neither local nor catalog) -> pruned
	}
	cat["spinshare_06"] = catalog.ChartSummary{ID: 6, FileReference: "spinshare_06", UpdateHash: hOld, Title: "DeletedLocally"}

	plan := Plan(installed, cat, baseline)
	if len(plan.ToUpdate) != 1 || plan.ToUpdate[0].ID != 2 {
		t.Fatalf("expected only spinshare_02 to update, got %+v", plan.ToUpdate)
	}
	if len(plan.ProtectedLocal) != 2 || plan.ProtectedLocal[0] != "spinshare_03" || plan.ProtectedLocal[1] != "spinshare_04" {
		t.Fatalf("expected spinshare_03 and spinshare_04 protected, got %+v", plan.ProtectedLocal)
	}
	if plan.NextBaseline["spinshare_01"] != hNew {
		t.Fatalf("expected spinshare_01 recorded in next baseline")
	}
	if plan.NextBaseline["spinshare_05"] != hOld {
		t.Fatalf("expected removed-upstream spinshare_05 baseline kept")
	}
	if _, exists := plan.NextBaseline["spinshare_06"]; exists {
		t.Fatalf("expected locally-deleted chart spinshare_06 pruned even though present in catalog")
	}
	if _, exists := plan.NextBaseline["spinshare_99"]; exists {
		t.Fatalf("expected orphan baseline spinshare_99 pruned")
	}
}

func TestBaselineTargetIsolationRemoveAndLockSafety(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	dirA := filepath.Join(root, "CustomA")
	dirB := filepath.Join(root, "CustomB")
	_ = os.MkdirAll(dirA, 0o700)
	_ = os.MkdirAll(dirB, 0o700)

	cfgStore, err := config.NewStore(stateDir, "", dirA)
	if err != nil {
		t.Fatal(err)
	}
	catStore := catalog.NewStore(stateDir, cfgStore.TempDir(), catalog.Options{})
	instMgr := installer.NewManager(cfgStore, installer.ManagerOptions{})
	defer instMgr.Close()
	svc := NewService(cfgStore, catStore, instMgr)

	// Missing file -> LoadBaseline returns empty map with nil error.
	empty, err := LoadBaseline(stateDir)
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty baseline on ErrNotExist, got %+v err=%v", empty, err)
	}

	hA := strings.Repeat("a", 32)
	hB := strings.Repeat("b", 32)
	if err := svc.RecordInstalled("spinshare_a1", hA); err != nil {
		t.Fatalf("RecordInstalled dirA: %v", err)
	}
	// Switch custom directory to dirB and record a chart there.
	if _, err := cfgStore.SetCustomDirectory(cfgStore.Revision(), &dirB); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordInstalled("spinshare_b1", hB); err != nil {
		t.Fatalf("RecordInstalled dirB: %v", err)
	}

	// Partitions must be isolated and pass ValidateBaselineFile!
	baseA, err := LoadBaselineForTarget(stateDir, dirA)
	if err != nil || len(baseA) != 1 || baseA["spinshare_a1"] != hA {
		t.Fatalf("unexpected dirA partition: %+v err=%v", baseA, err)
	}
	baseB, err := LoadBaselineForTarget(stateDir, dirB)
	if err != nil || len(baseB) != 1 || baseB["spinshare_b1"] != hB {
		t.Fatalf("unexpected dirB partition: %+v err=%v", baseB, err)
	}
	if err := ValidateBaselineFile(filepath.Join(stateDir, BaselineFileName)); err != nil {
		t.Fatalf("ValidateBaselineFile failed on v2 partitioned file: %v", err)
	}

	// RemoveBaseline cleans only the current targetDir's entry.
	if err := svc.RemoveBaseline("spinshare_b1"); err != nil {
		t.Fatalf("RemoveBaseline: %v", err)
	}
	baseB2, err := LoadBaselineForTarget(stateDir, dirB)
	if err != nil || len(baseB2) != 0 {
		t.Fatalf("expected spinshare_b1 removed from dirB, got %+v err=%v", baseB2, err)
	}
	baseA2, err := LoadBaselineForTarget(stateDir, dirA)
	if err != nil || baseA2["spinshare_a1"] != hA {
		t.Fatalf("dirA partition should remain untouched, got %+v err=%v", baseA2, err)
	}

	// Locked update-baseline.json must return error from LoadBaseline and NEVER be overwritten!
	basePath := filepath.Join(stateDir, BaselineFileName)
	beforeRaw, _ := os.ReadFile(basePath)
	pUTF16, _ := windows.UTF16PtrFromString(basePath)
	h, err := windows.CreateFile(pUTF16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, loadErr := LoadBaseline(stateDir)
	recErr := svc.RecordInstalled("spinshare_c1", hA)
	_ = windows.CloseHandle(h)
	if loadErr == nil || recErr == nil {
		t.Fatalf("expected errors on locked baseline file: loadErr=%v recErr=%v", loadErr, recErr)
	}
	afterRaw, _ := os.ReadFile(basePath)
	if string(beforeRaw) != string(afterRaw) {
		t.Fatal("update-baseline.json must never be overwritten on lock/IO error")
	}
}

func TestDeferredRunSetsPendingAndRunIfPendingResumes(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "Custom")
	_ = os.MkdirAll(gameDir, 0o700)

	cfgStore, err := config.NewStore(stateDir, "", gameDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfgStore.SetAutoUpdateCharts(true); err != nil {
		t.Fatal(err)
	}
	catStore := catalog.NewStore(stateDir, cfgStore.TempDir(), catalog.Options{})
	instMgr := installer.NewManager(cfgStore, installer.ManagerOptions{})
	defer instMgr.Close()
	svc := NewService(cfgStore, catStore, instMgr)

	// Unconfirmed directory -> Run returns Deferred=true and records pending.
	r1 := svc.Run()
	if !r1.Enabled || !r1.Deferred {
		t.Fatalf("expected Deferred=true when unconfirmed, got %+v", r1)
	}

	// Confirm directory -> RunIfPending executes and clears pending.
	if _, err := cfgStore.ConfirmInstallDirectory(cfgStore.Revision()); err != nil {
		t.Fatal(err)
	}
	r2 := svc.RunIfPending()
	if !r2.Enabled || r2.Deferred || r2.Error != "" {
		t.Fatalf("expected RunIfPending to complete cleanly, got %+v", r2)
	}
	// Second RunIfPending with no pending flag is a fast no-op.
	r3 := svc.RunIfPending()
	if !r3.Enabled || r3.Deferred || r3.Updated != 0 {
		t.Fatalf("expected no-op RunIfPending when pending=false, got %+v", r3)
	}
}
