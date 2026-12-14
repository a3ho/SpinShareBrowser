package upstream

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/session"
)

// TestLiveSpinShareOpenAPIContracts verifies our Go client against real production
// spinsha.re Open API responses (strictly read-only, zero view-count inflation).
// Opt-in via SPINSHARE_LIVE_TEST=1 so standard offline `go test ./...` never hits the network.
func TestLiveSpinShareOpenAPIContracts(t *testing.T) {
	if os.Getenv("SPINSHARE_LIVE_TEST") != "1" {
		t.Skip("set SPINSHARE_LIVE_TEST=1 to run live spinsha.re read-only API contract checks")
	}

	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	_, _ = fsguard.EnsureOwnerMarker(tempDir, "temp")

	sess := session.NewStore(stateDir, tempDir, session.StoreOptions{})
	client := NewClient(sess, nil) // Uses real Windows system proxy transport!

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// 1. Wonder (15545): average:false WITH 1 review + Symfony DateTime reviewDate object.
	revWonder, err := client.GetSongReviews(ctx, 15545)
	if err != nil {
		t.Fatalf("GetSongReviews(15545 Wonder) failed: %v", err)
	}
	if len(revWonder.Reviews) == 0 || revWonder.Reviews[0].ReviewDate == "" {
		t.Fatalf("expected non-empty review + reviewDate for Wonder, got %+v", revWonder)
	}
	t.Logf("Wonder (15545): %d reviews, first=%q date=%q", len(revWonder.Reviews), revWonder.Reviews[0].Username, revWonder.Reviews[0].ReviewDate)

	// 2. Closer (15547): non-false average + multiple reviews.
	revCloser, err := client.GetSongReviews(ctx, 15547)
	if err != nil {
		t.Fatalf("GetSongReviews(15547 Closer) failed: %v", err)
	}
	if len(revCloser.Reviews) == 0 {
		t.Fatalf("expected reviews for Closer, got %+v", revCloser)
	}
	t.Logf("Closer (15547): %d reviews, avg=%v", len(revCloser.Reviews), revCloser.Average)

	// 3. Popular chart (5652): many reviews.
	revPop, err := client.GetSongReviews(ctx, 5652)
	if err != nil {
		t.Fatalf("GetSongReviews(5652) failed: %v", err)
	}
	if len(revPop.Reviews) == 0 {
		t.Fatalf("expected >= 1 reviews for 5652, got %d", len(revPop.Reviews))
	}
	t.Logf("Song 5652: %d reviews parsed cleanly", len(revPop.Reviews))

	// 4. User profile, uploader search, all 4 profile tabs, and playlist detail.
	userRaw, err := client.GetUser(ctx, 1146)
	if err != nil {
		t.Fatalf("GetUser(1146) failed: %v", err)
	}
	var uObj map[string]any
	if err := json.Unmarshal(userRaw, &uObj); err != nil || uObj["username"] == "" {
		t.Fatalf("GetUser(1146) invalid JSON: %v", err)
	}

	searchRaw, err := client.SearchUsers(ctx, "Schroeder")
	if err != nil {
		t.Fatalf("SearchUsers failed: %v", err)
	}
	var users []map[string]any
	if err := json.Unmarshal(searchRaw, &users); err != nil || len(users) == 0 {
		t.Fatalf("SearchUsers returned empty/invalid: %v", err)
	}

	for _, tab := range []string{"charts", "playlists", "reviews", "spinplays"} {
		tabRaw, err := client.GetUserTab(ctx, 1146, tab)
		if err != nil {
			t.Fatalf("GetUserTab(1146, %s) failed: %v", tab, err)
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(tabRaw, &arr); err != nil {
			t.Fatalf("GetUserTab(1146, %s) not array: %v", tab, err)
		}
		t.Logf("User 1146 tab %s: %d items", tab, len(arr))
	}

	pls, err := client.ListUserPlaylists(ctx, 1146)
	if err != nil || len(pls) == 0 {
		t.Fatalf("ListUserPlaylists(1146) failed: len=%d err=%v", len(pls), err)
	}
	det, err := client.GetPlaylistDetail(ctx, pls[0].ID)
	if err != nil || det.ID != pls[0].ID {
		t.Fatalf("GetPlaylistDetail(%d) failed: %+v err=%v", pls[0].ID, det, err)
	}
	t.Logf("Playlist %d (%q): %d songs", det.ID, det.Title, len(det.SongIDs))
}
