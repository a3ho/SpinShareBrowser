package upstream

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/session"
)

func TestCreatePlaylistGeneratesPNGAndNotificationsParse(t *testing.T) {
	var mu sync.Mutex
	var gotPNG []byte
	playlists := []map[string]any{}
	notifsHTML := `<html><body>
		<a class="notification-item" href="/notification/clear/42?returnUrl=https://spinsha.re/">
			<div class="cover" style="background-image: url('https://spinshare.b-cdn.net/uploads/thumbnail/spinshare_abcd.jpg')"></div>
			<div class="notification-text">  New   review  on  Test Chart </div>
		</a>
	</body></html>`

	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			_, _ = w.Write([]byte(notifsHTML))
		case r.Method == http.MethodGet && r.URL.Path == "/notification/clear/42":
			notifsHTML = `<html><body></body></html>`
			_, _ = w.Write([]byte(notifsHTML))
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/7/playlists":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": playlists})
		case r.Method == http.MethodGet && r.URL.Path == "/playlist/create":
			_, _ = w.Write([]byte(`<html><form><input name="form[_token]" value="csrf_pl_1"></form></html>`))
		case r.Method == http.MethodPost && r.URL.Path == "/playlist/create":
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
				if p.FormName() == "form[coverPath]" {
					gotPNG, _ = io.ReadAll(p)
				}
			}
			playlists = append(playlists, map[string]any{"id": 77, "title": "My List", "songs": 0})
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))

	created, err := client.CreatePlaylist(context.Background(), "My List", "Desc")
	if err != nil || created.ID != 77 {
		t.Fatalf("CreatePlaylist failed: %+v err=%v", created, err)
	}
	img, err := png.Decode(bytes.NewReader(gotPNG))
	if err != nil || img.Bounds().Dx() != 512 || img.Bounds().Dy() != 512 {
		t.Fatalf("expected valid 512x512 PNG cover, got err=%v", err)
	}

	// Notifications fetch & clear.
	notifs, err := client.FetchNotifications(context.Background())
	if err != nil || notifs.Unread != 1 || notifs.Notifications[0].ID != 42 {
		t.Fatalf("FetchNotifications mismatch: %+v err=%v", notifs, err)
	}
	if notifs.Notifications[0].Text != "New review on Test Chart" {
		t.Fatalf("notification whitespace collapse failed: %q", notifs.Notifications[0].Text)
	}
	if notifs.Notifications[0].Icon == nil || !strings.Contains(*notifs.Notifications[0].Icon, "spinshare_abcd.jpg") {
		t.Fatalf("notification icon parse failed: %v", notifs.Notifications[0].Icon)
	}
	rem, err := client.ClearNotification(context.Background(), 42)
	if err != nil || rem != 0 {
		t.Fatalf("ClearNotification failed: rem=%d err=%v", rem, err)
	}
}

func TestPostReviewWarmsGetAndDetectsExpiredSession(t *testing.T) {
	var mu sync.Mutex
	var seq []string
	var reviews []map[string]any

	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/song/15548/reviews":
			if len(reviews) == 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"average": false}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"average": 1, "reviews": reviews}})
		case r.URL.Path == "/song/15548" && r.Method == http.MethodGet:
			seq = append(seq, "GET:"+r.URL.RawQuery)
			_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a href="/user/7">Alice</a></nav></aside><form><textarea name="reviewComment"></textarea></form></html>`))
		case r.URL.Path == "/song/15548" && r.Method == http.MethodPost:
			seq = append(seq, "POST:"+r.URL.RawQuery)
			_ = r.ParseForm()
			reviews = append(reviews, map[string]any{
				"id":          801,
				"recommended": r.FormValue("reviewRecommended") == "yes",
				"comment":     r.FormValue("reviewComment"),
				"reviewDate":  "2026-12-14",
				"user":        map[string]any{"id": 7, "username": "Alice"},
			})
			_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a href="/user/7">Alice</a></nav></aside></html>`))
		default:
			w.WriteHeader(404)
		}
	}))

	rev, err := client.PostReview(context.Background(), 15548, true, "Great flow!")
	if err != nil || rev.ID != 801 || rev.Comment != "Great flow!" {
		t.Fatalf("PostReview failed: %+v err=%v", rev, err)
	}
	if len(seq) != 2 || seq[0] != "GET:tab=reviews&action=add" || seq[1] != "POST:tab=reviews&action=add" {
		t.Fatalf("expected GET then POST on review route, got %v", seq)
	}

	// Now test anonymous response on public song page: must return session_expired BEFORE POST!
	var postCount int
	anonClient, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/song/15548/reviews":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"average": false}})
		case r.URL.Path == "/song/15548" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a class="item" href="/login"></a></nav></aside><form><textarea name="reviewComment"></textarea></form></html>`))
		case r.URL.Path == "/song/15548" && r.Method == http.MethodPost:
			postCount++
			w.WriteHeader(200)
		case r.URL.Path == "/" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a class="item" href="/login"></a></nav></aside></html>`))
		default:
			w.WriteHeader(404)
		}
	}))

	_, err = anonClient.PostReview(context.Background(), 15548, true, "Should detect expired")
	if ErrorCode(err) != "session_expired" {
		t.Fatalf("expected session_expired on anonymous review page, got %v (code=%q)", err, ErrorCode(err))
	}
	if postCount != 0 {
		t.Fatalf("expected 0 POST calls when GET already revealed expired session, got %d", postCount)
	}
	if anonClient.sess.Status().Connected {
		t.Fatal("expected session store to be expired after anonymous song page")
	}

	// FetchNotifications on anonymous home page must also return session_expired.
	anonClient2, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a class="item" href="/login"></a></nav></aside></html>`))
	}))
	if _, err := anonClient2.FetchNotifications(context.Background()); ErrorCode(err) != "session_expired" {
		t.Fatalf("expected session_expired on anonymous home notifications, got %v", err)
	}
}

func TestGetSongReviewsParsesProductionSymfonyDateTimeObjects(t *testing.T) {
	// Mirrors exact live spinsha.re payload for /api/song/15545/reviews (average:false + non-empty reviews + Symfony DateTime object).
	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/song/15545/reviews" {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(`{
			"version": 1,
			"status": 200,
			"data": {
				"average": false,
				"reviews": [
					{
						"id": 22558,
						"user": {"id": 739, "username": "groggo", "avatar": "https://spinsha.re/uploads/avatar/671b0e5a7eab9.png"},
						"recommended": true,
						"comment": "hello",
						"reviewDate": {"date": "2026-12-13 19:33:22.000000", "timezone_type": 3, "timezone": "UTC"}
					},
					{
						"id": 22559,
						"user": {"id": 740, "username": "ratingOnly", "avatar": null},
						"recommended": false,
						"comment": null,
						"reviewDate": "2026-12-14T00:00:00Z"
					}
				]
			}
		}`))
	}))

	res, err := client.GetSongReviews(context.Background(), 15545)
	if err != nil {
		t.Fatalf("GetSongReviews failed on production DateTime payload: %v", err)
	}
	if res.Average != nil {
		t.Fatalf("expected nil average for average:false, got %v", *res.Average)
	}
	if len(res.Reviews) != 2 {
		t.Fatalf("expected 2 reviews, got %d", len(res.Reviews))
	}
	if res.Reviews[0].ReviewDate != "2026-12-13 19:33:22.000000" || res.Reviews[0].Username != "groggo" {
		t.Fatalf("unexpected review[0]: %+v", res.Reviews[0])
	}
	if res.Reviews[1].Comment != "" || res.Reviews[1].Avatar != "" || res.Reviews[1].ReviewDate != "2026-12-14T00:00:00Z" {
		t.Fatalf("unexpected review[1]: %+v", res.Reviews[1])
	}
}

func TestUploadUpdateOmitIsExplicitFalseDynamicDLCAndUnlistedLifecycle(t *testing.T) {
	var mu sync.Mutex
	var lastUploadFields map[string]string
	var lastUpdateFields map[string]string
	var updateRedirectToSong atomic.Bool
	updateRedirectToSong.Store(true)
	var deletedUnlisted atomic.Bool

	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/upload":
			_, _ = w.Write([]byte(`<html><form>
				<input type="hidden" name="form[_token]" value="csrf_u1">
				<select name="form[dlc]"><option value="0">None</option><option value="5">New DLC 5</option></select>
				<select name="form[publicationStatus]"><option value="0">Public</option><option value="1">Private</option><option value="2">Unlisted</option></select>
			</form></html>`))
		case r.Method == http.MethodPost && r.URL.Path == "/upload":
			fields := map[string]string{}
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
				b, _ := io.ReadAll(p)
				fields[p.FormName()] = string(b)
			}
			lastUploadFields = fields
			http.Redirect(w, r, "/song/7777", http.StatusFound)
		case r.Method == http.MethodGet && r.URL.Path == "/song/7777":
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside></html>`))
		case r.Method == http.MethodGet && r.URL.Path == "/song/7777/update":
			_, _ = w.Write([]byte(`<html><form>
				<input type="hidden" name="form[_token]" value="csrf_upd">
				<select name="form[dlc]"><option value="0">None</option><option value="5">New DLC 5</option></select>
				<select name="form[publicationStatus]"><option value="0">Public</option><option value="2">Unlisted</option></select>
			</form></html>`))
		case r.Method == http.MethodPost && r.URL.Path == "/song/7777/update":
			fields := map[string]string{}
			mr, _ := r.MultipartReader()
			for {
				p, err := mr.NextPart()
				if err != nil {
					break
				}
				b, _ := io.ReadAll(p)
				fields[p.FormName()] = string(b)
			}
			lastUpdateFields = fields
			if updateRedirectToSong.Load() {
				http.Redirect(w, r, "/song/7777", http.StatusFound)
				return
			}
			// Stay on /song/7777/update to simulate Symfony validation error!
			_, _ = w.Write([]byte(`<html><form>validation failed</form></html>`))
		case r.Method == http.MethodGet && r.URL.Path == "/song/7777/delete":
			deletedUnlisted.Store(true)
			http.Redirect(w, r, "/", http.StatusFound)
		case r.Method == http.MethodGet && r.URL.Path == "/":
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside></html>`))
		case r.URL.Path == "/api/user/7/charts":
			// Public API NEVER returns Unlisted/Private chart 7777!
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": []any{}})
		default:
			w.WriteHeader(404)
		}
	}))

	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	wf, _ := zw.Create("spinshare_u777.srtb")
	_, _ = wf.Write([]byte(`{}`))
	_ = zw.Close()
	zipPath := filepath.Join(t.TempDir(), "unlisted.zip")
	_ = os.WriteFile(zipPath, zb.Bytes(), 0o600)
	handle, err := client.RegisterPickedZip(zipPath)
	if err != nil {
		t.Fatalf("RegisterPickedZip: %v", err)
	}

	// 1. Out-of-options DLC 9 must be rejected dynamically.
	if _, err := client.UploadChart(context.Background(), UploadRequest{
		FileToken: handle.Token, DLC: 9, PublicationStatus: 2, IsExplicit: false,
	}); ErrorCode(err) != "invalid_dlc" {
		t.Fatalf("expected invalid_dlc for DLC=9, got %v", err)
	}

	// 2. Unlisted upload with DLC=5 (>3!) and IsExplicit=false MUST succeed via finalURL /song/7777
	//    AND completely OMIT form[isExplicit]!
	songID, err := client.UploadChart(context.Background(), UploadRequest{
		FileToken: handle.Token, Description: "Unlisted chart", Tags: "tag", DLC: 5, PublicationStatus: 2, IsExplicit: false,
	})
	if err != nil || songID != 7777 {
		t.Fatalf("Unlisted UploadChart failed: songID=%d err=%v", songID, err)
	}
	if _, present := lastUploadFields["form[isExplicit]"]; present {
		t.Fatalf("form[isExplicit] MUST be completely omitted when IsExplicit=false, got %q", lastUploadFields["form[isExplicit]"])
	}

	// 3. IsExplicit=true MUST send form[isExplicit]="1".
	if _, err := client.UploadChart(context.Background(), UploadRequest{
		FileToken: handle.Token, DLC: 5, PublicationStatus: 2, IsExplicit: true,
	}); err != nil {
		t.Fatalf("UploadChart IsExplicit=true failed: %v", err)
	}
	if lastUploadFields["form[isExplicit]"] != "1" {
		t.Fatalf("expected form[isExplicit]=1 when IsExplicit=true, got %q", lastUploadFields["form[isExplicit]"])
	}

	// 4. UpdateChart on unlisted 7777 (absent from public /api/user/7/charts!) succeeds and omits form[isExplicit].
	if err := client.UpdateChart(context.Background(), UpdateChartRequest{
		SongID: 7777, Description: "Updated", Tags: "t", DLC: 5, PublicationStatus: 2, IsExplicit: false,
	}); err != nil {
		t.Fatalf("UpdateChart on unlisted chart failed: %v", err)
	}
	if _, present := lastUpdateFields["form[isExplicit]"]; present {
		t.Fatalf("UpdateChart MUST omit form[isExplicit] when IsExplicit=false")
	}

	// 5. UpdateChart staying on /song/7777/update MUST fail with update_rejected!
	updateRedirectToSong.Store(false)
	if err := client.UpdateChart(context.Background(), UpdateChartRequest{
		SongID: 7777, Description: "Fail", Tags: "t", DLC: 5, PublicationStatus: 2, IsExplicit: false,
	}); ErrorCode(err) != "update_rejected" {
		t.Fatalf("expected update_rejected when staying on /song/7777/update, got %v", err)
	}

	// 6. DeleteOwnChart on unlisted 7777 (absent from public list) succeeds!
	if err := client.DeleteOwnChart(context.Background(), 7777); err != nil || !deletedUnlisted.Load() {
		t.Fatalf("DeleteOwnChart on unlisted chart failed: deleted=%v err=%v", deletedUnlisted.Load(), err)
	}
}

func TestSetSongMembershipDuplicateTitlesReverseAlignment(t *testing.T) {
	var mu sync.Mutex
	var gotForm url.Values
	membership := map[int64][]int64{10: {}, 20: {}, 30: {}}

	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/user/7/playlists":
			// Newest-first from SpinShare API: two playlists share identical title "Favs"!
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 200,
				"data": []map[string]any{
					{"id": 30, "title": "Favs", "songs": len(membership[30])},
					{"id": 20, "title": "Chill", "songs": len(membership[20])},
					{"id": 10, "title": "Favs", "songs": len(membership[10])},
				},
			})
		case r.URL.Path == "/api/playlist/10":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"id": 10, "title": "Favs", "songs": membership[10]}})
		case r.URL.Path == "/api/playlist/20":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"id": 20, "title": "Chill", "songs": membership[20]}})
		case r.URL.Path == "/api/playlist/30":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"id": 30, "title": "Favs", "songs": membership[30]}})
		case r.URL.Path == "/song/500" && r.Method == http.MethodGet:
			// Oldest-first checkboxes: index 0 -> id 10 ("Favs"), index 1 -> id 20 ("Chill"), index 2 -> id 30 ("Favs")!
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside><form>
				<label><input type="checkbox" name="playlist_0"><span>Favs</span></label>
				<label><input type="checkbox" name="playlist_1"><span>Chill</span></label>
				<label><input type="checkbox" name="playlist_2"><span>Favs</span></label>
			</form></html>`))
		case r.URL.Path == "/song/500" && r.Method == http.MethodPost:
			_ = r.ParseForm()
			gotForm = r.PostForm
			membership[10] = nil
			membership[20] = nil
			membership[30] = nil
			if gotForm.Get("playlist_0") == "on" {
				membership[10] = []int64{500}
			}
			if gotForm.Get("playlist_1") == "on" {
				membership[20] = []int64{500}
			}
			if gotForm.Get("playlist_2") == "on" {
				membership[30] = []int64{500}
			}
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside></html>`))
		default:
			w.WriteHeader(404)
		}
	}))

	// Target ONLY newest "Favs" (ID 30) -> MUST select playlist_2 and NOT playlist_0!
	if err := client.SetSongMembership(context.Background(), 500, []int64{30}); err != nil {
		t.Fatalf("SetSongMembership duplicate titles failed: %v", err)
	}
	if gotForm.Get("playlist_2") != "on" || gotForm.Get("playlist_0") != "" {
		t.Fatalf("expected playlist_2=on and playlist_0 unset, got %v", gotForm)
	}
}

func TestCSRFPostDoesNotBlindlyReplayAfterAutoRenew(t *testing.T) {
	var postCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login":
			_, _ = w.Write([]byte(`<html><form action="/login_check"><input name="_username"><input name="_password"><input name="_csrf_token" value="ltok"></form></html>`))
		case r.URL.Path == "/login_check":
			http.SetCookie(w, &http.Cookie{Name: "REMEMBERME", Value: "r_new", Domain: "spinsha.re", Path: "/", MaxAge: 86400})
			http.Redirect(w, r, "/", http.StatusFound)
		case r.URL.Path == "/":
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside></html>`))
		case r.URL.Path == "/api/user/7":
			_, _ = w.Write([]byte(`{"status":200,"data":{"id":7,"username":"Alice"}}`))
		case r.URL.Path == "/api/user/7/playlists":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": []any{}})
		case r.URL.Path == "/playlist/create" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside><form><input name="form[_token]" value="csrf_1"></form></html>`))
		case r.URL.Path == "/playlist/create" && r.Method == http.MethodPost:
			postCount.Add(1)
			// Simulate session expiry between GET and POST -> bounces to /login.
			http.Redirect(w, r, "/login", http.StatusFound)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	_, _ = fsguard.EnsureOwnerMarker(tempDir, "temp")
	sess := session.NewStore(stateDir, tempDir, session.StoreOptions{Origin: srv.URL, WriteGap: 5 * time.Millisecond})
	if _, err := sess.LoginWithCredentials(context.Background(), "alice", "pw", true); err != nil {
		t.Fatal(err)
	}
	client := NewClient(sess, srv.Client())

	_, err := client.CreatePlaylist(context.Background(), "Test", "Desc")
	if ErrorCode(err) != "session_expired" {
		t.Fatalf("expected session_expired on expired CSRF POST, got %v", err)
	}
	if postCount.Load() != 1 {
		t.Fatalf("CSRF POST must NEVER blindly replay stale _token; got %d POST attempts", postCount.Load())
	}
}

func TestRuneLengthValidationHTTPStatusAndPHPQuirks(t *testing.T) {
	// 1. Rune count: 64 CJK characters (192 UTF-8 bytes) must be accepted; 65 rejected.
	cjk64 := strings.Repeat("谱", 64)
	cjk65 := strings.Repeat("谱", 65)
	var statusMode atomic.Int32
	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if statusMode.Load() != 0 {
			w.WriteHeader(int(statusMode.Load()))
			return
		}
		switch r.URL.Path {
		case "/api/song/10/reviews":
			// PHP false + associative object {"0": ..., "2": ...}!
			_, _ = w.Write([]byte(`{"status":200,"data":{"average":false,"reviews":{"2":{"id":"20","user":{"id":"8","username":"B","avatar":false},"recommended":1,"comment":"Second","reviewDate":"2026-12-02"},"0":{"id":10,"user":false,"recommended":false,"comment":false,"reviewDate":null}}}}`))
		case "/api/user/7/playlists":
			_, _ = w.Write([]byte(`{"status":200,"data":{"1":{"id":"11","title":"P1","songs":{"0":{"id":1},"2":{"id":2}},"cover":false}}}`))
		case "/api/playlist/11":
			_, _ = w.Write([]byte(`{"status":200,"data":{"id":"11","title":"P1","description":false,"cover":false,"songs":{"0":{"id":100},"5":{"id":"200"}}}}`))
		case "/api/song/11/reviews":
			_, _ = w.Write([]byte(`{"status":200,"data":{"average":false,"reviews":false}}`))
		case "/api/user/8/playlists":
			_, _ = w.Write([]byte(`{"status":200,"data":false}`))
		default:
			w.WriteHeader(404)
		}
	}))

	if _, err := client.CreatePlaylist(context.Background(), cjk65, ""); ErrorCode(err) != "invalid_title" {
		t.Fatalf("expected invalid_title for 65-rune title, got %v", err)
	}
	if _, err := client.PostReview(context.Background(), 1, true, strings.Repeat("赞", 2001)); ErrorCode(err) != "invalid_comment" {
		t.Fatalf("expected invalid_comment for 2001-rune comment, got %v", err)
	}
	// Verify 64-rune CJK title passes length validation (fails later at mock 404 on /api/user/7/playlists or /playlist/create).
	if _, err := client.CreatePlaylist(context.Background(), cjk64, strings.Repeat("文", 512)); ErrorCode(err) == "invalid_title" || ErrorCode(err) == "invalid_description" {
		t.Fatalf("64-rune title / 512-rune description must pass rune validation, got %v", err)
	}

	// 2. PHP associative objects & false values decode cleanly across reviews/playlists/detail!
	revs, err := client.GetSongReviews(context.Background(), 10)
	if err != nil || len(revs.Reviews) != 2 || revs.Reviews[0].ID != 10 || revs.Reviews[1].ID != 20 || !revs.Reviews[1].Recommended {
		t.Fatalf("PHP associative reviews decode failed: %+v err=%v", revs, err)
	}
	emptyRevs, err := client.GetSongReviews(context.Background(), 11)
	if err != nil || len(emptyRevs.Reviews) != 0 {
		t.Fatalf("PHP reviews:false decode failed: %+v err=%v", emptyRevs, err)
	}
	pls, err := client.ListUserPlaylists(context.Background(), 7)
	if err != nil || len(pls) != 1 || pls[0].ID != 11 || pls[0].Songs != 2 {
		t.Fatalf("PHP associative playlists decode failed: %+v err=%v", pls, err)
	}
	emptyPls, err := client.ListUserPlaylists(context.Background(), 8)
	if err != nil || len(emptyPls) != 0 {
		t.Fatalf("PHP data:false playlists decode failed: %+v err=%v", emptyPls, err)
	}
	det, err := client.GetPlaylistDetail(context.Background(), 11)
	if err != nil || len(det.SongIDs) != 2 || det.SongIDs[0] != 100 || det.SongIDs[1] != 200 {
		t.Fatalf("PHP associative playlist detail decode failed: %+v err=%v", det, err)
	}

	// 3. FetchNotifications / ClearNotification / ClearAllNotifications / GetUploadOptions MUST reject 502 and 429!
	for _, code := range []int32{http.StatusBadGateway, http.StatusTooManyRequests} {
		statusMode.Store(code)
		if _, err := client.FetchNotifications(context.Background()); err == nil {
			t.Fatalf("FetchNotifications silently succeeded on HTTP %d", code)
		}
		if _, err := client.ClearNotification(context.Background(), 1); err == nil {
			t.Fatalf("ClearNotification silently succeeded on HTTP %d", code)
		}
		if _, err := client.ClearAllNotifications(context.Background()); err == nil {
			t.Fatalf("ClearAllNotifications silently succeeded on HTTP %d", code)
		}
		if _, err := client.GetUploadOptions(context.Background()); err == nil {
			t.Fatalf("GetUploadOptions silently succeeded on HTTP %d", code)
		}
	}
}
