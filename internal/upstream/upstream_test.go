package upstream

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/session"
)

func setupUpstreamTest(t *testing.T, handler http.Handler) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	_, _ = fsguard.EnsureOwnerMarker(tempDir, "temp")

	sess := session.NewStore(stateDir, tempDir, session.StoreOptions{
		Origin:   srv.URL,
		WriteGap: 5 * time.Millisecond,
	})
	if err := sess.Save(session.Data{
		SchemaVersion: 1,
		Identity:      session.Identity{UserID: 7, Username: "Alice", UserAgent: "SpinShareBrowser/3.0.0", ConnectedAt: "2026-12-14T00:00:00Z"},
		Cookies:       []session.Cookie{{Name: "PHPSESSID", Value: "ok", Domain: "spinsha.re", Path: "/"}},
	}); err != nil {
		t.Fatal(err)
	}
	return NewClient(sess, srv.Client()), srv
}

func TestZeroViewPlaylistRemovalAndExactReviewDelete(t *testing.T) {
	var mu sync.Mutex
	var songPageHits atomic.Int32
	playlistSongs := map[int64][]int64{10: {100, 200}}
	reviews := []map[string]any{
		{"id": 501, "recommended": true, "comment": "First review", "reviewDate": "2026-12-01", "user": map[string]any{"id": 7, "username": "Alice"}},
		{"id": 502, "recommended": false, "comment": "Second review", "reviewDate": "2026-12-02", "user": map[string]any{"id": 7, "username": "Alice"}},
	}

	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/user/7/playlists":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": []map[string]any{{"id": 10, "title": "Favs", "songs": len(playlistSongs[10])}}})
		case "/api/playlist/10":
			songs := make([]map[string]any, 0)
			for _, sid := range playlistSongs[10] {
				songs = append(songs, map[string]any{"id": sid})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"id": 10, "title": "Favs", "songs": songs}})
		case "/playlist/10/song/100/delete":
			playlistSongs[10] = []int64{200}
			w.WriteHeader(200)
		case "/song/100":
			songPageHits.Add(1)
			w.WriteHeader(200)
		case "/api/song/100/reviews":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"average": 0.5, "reviews": reviews}})
		case "/song/100/review/501/delete":
			// Remove ONLY review 501; review 502 by same user remains!
			reviews = reviews[1:]
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))

	// Pure removal must use zero-view route and NEVER hit /song/100!
	if err := client.SetSongMembership(context.Background(), 100, []int64{}); err != nil {
		t.Fatalf("SetSongMembership pure removal failed: %v", err)
	}
	if songPageHits.Load() != 0 {
		t.Fatalf("expected 0 hits to /song/100 on pure removal, got %d", songPageHits.Load())
	}

	// Exact reviewId deletion must succeed even though user still has review 502 on song 100!
	if err := client.DeleteReview(context.Background(), 100, 501); err != nil {
		t.Fatalf("DeleteReview exact id 501 failed: %v", err)
	}
	// Deleting already-gone 501 must fail with review_not_found.
	if err := client.DeleteReview(context.Background(), 100, 501); ErrorCode(err) != "review_not_found" {
		t.Fatalf("expected review_not_found, got %v", err)
	}
}

func TestUploadOptionsHTMLParsingAndStreamingUpload(t *testing.T) {
	var mu sync.Mutex
	userCharts := []map[string]any{{"id": 1}}
	var uploadedFileLen int

	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/upload":
			_, _ = w.Write([]byte(`<html><form>
				<input type="hidden" name="form[_token]" value="tok_upload_123">
				<select name="form[dlc]"><option value="0">None</option><option value="1">Supporter</option></select>
				<select name="form[publicationStatus]"><option value="0">Public</option><option value="2">Unlisted</option></select>
			</form></html>`))
		case r.Method == http.MethodPost && r.URL.Path == "/upload":
			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(400)
				return
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					w.WriteHeader(400)
					return
				}
				if p.FormName() == "form[backupPath]" {
					b, _ := io.ReadAll(p)
					uploadedFileLen = len(b)
				}
			}
			userCharts = append(userCharts, map[string]any{"id": 999})
			w.WriteHeader(200)
		case r.URL.Path == "/api/user/7/charts":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": userCharts})
		default:
			w.WriteHeader(404)
		}
	}))

	opts, err := client.GetUploadOptions(context.Background())
	if err != nil || len(opts.DLC) != 2 || len(opts.Publication) != 2 {
		t.Fatalf("GetUploadOptions mismatch: %+v err=%v", opts, err)
	}

	// Build a valid local ZIP and register via PickerRegistry.
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	wf, _ := zw.Create("spinshare_aa11.srtb")
	_, _ = wf.Write([]byte(`{}`))
	_ = zw.Close()

	zipPath := filepath.Join(t.TempDir(), "chart.zip")
	if err := os.WriteFile(zipPath, zb.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	handle, err := client.RegisterPickedZip(zipPath)
	if err != nil {
		t.Fatalf("RegisterPickedZip: %v", err)
	}
	songID, err := client.UploadChart(context.Background(), UploadRequest{
		FileToken:         handle.Token,
		Description:       "Test upload",
		Tags:              "test",
		DLC:               0,
		PublicationStatus: 0,
		IsExplicit:        false,
	})
	if err != nil || songID != 999 || uploadedFileLen != zb.Len() {
		t.Fatalf("UploadChart unexpected: songID=%d uploadedLen=%d want=%d err=%v", songID, uploadedFileLen, zb.Len(), err)
	}
}
