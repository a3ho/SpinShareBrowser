package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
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
