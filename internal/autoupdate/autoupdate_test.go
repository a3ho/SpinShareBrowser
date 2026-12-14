package autoupdate

import (
	"strings"
	"testing"

	"github.com/a3ho/SpinShareBrowser/internal/catalog"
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
		"spinshare_99": hOld, // orphan (neither local nor catalog) -> pruned
	}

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
	if _, exists := plan.NextBaseline["spinshare_99"]; exists {
		t.Fatalf("expected orphan baseline spinshare_99 pruned")
	}
}
